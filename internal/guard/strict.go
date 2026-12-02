package guard

import (
	"bytes"
	"strconv"
	"strings"

	"tim/internal/bencode"
)

const (
	maxDepth  = 32
	maxTokens = 1_000_000
)

// scanner walks a torrent without building anything from it. It accepts only
// the one standard way of writing each value, so that our reader and libtorrent
// cannot see two different things. Order of keys is free: many trackers get it
// wrong, and without repeated keys it changes nothing.
type scanner struct {
	b      []byte
	i      int
	tokens int
	onKey  func(path []string, key string) error
	path   []string
}

var errScan = refuse("not a valid torrent file")

func (s *scanner) str() ([]byte, error) {
	j := s.i
	for j < len(s.b) && s.b[j] >= '0' && s.b[j] <= '9' {
		j++
	}
	n := j - s.i
	if n == 0 || n > 9 || j >= len(s.b) || s.b[j] != ':' || n > 1 && s.b[s.i] == '0' {
		return nil, errScan
	}
	l, _ := strconv.Atoi(string(s.b[s.i:j]))
	if l > len(s.b)-j-1 {
		return nil, errScan
	}
	s.i = j + 1 + l
	return s.b[j+1 : s.i], nil
}

func (s *scanner) num() error {
	e := bytes.IndexByte(s.b[s.i:min(len(s.b), s.i+24)], 'e')
	if e < 2 {
		return errScan
	}
	t := string(s.b[s.i+1 : s.i+e])
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != t {
		return errScan
	}
	s.i += e + 1
	return nil
}

func (s *scanner) value(depth int) error {
	s.tokens++
	if depth > maxDepth || s.tokens > maxTokens || s.i >= len(s.b) {
		return errScan
	}
	switch c := s.b[s.i]; {
	case c >= '0' && c <= '9':
		_, err := s.str()
		return err
	case c == 'i':
		return s.num()
	case c == 'l':
		s.i++
		for {
			if s.i >= len(s.b) {
				return errScan
			}
			if s.b[s.i] == 'e' {
				s.i++
				return nil
			}
			if err := s.value(depth + 1); err != nil {
				return err
			}
		}
	case c == 'd':
		s.i++
		for {
			if s.i >= len(s.b) {
				return errScan
			}
			if s.b[s.i] == 'e' {
				s.i++
				return nil
			}
			s.tokens++
			k, err := s.str()
			if err != nil {
				return err
			}
			key := string(k)
			if s.onKey != nil {
				if err := s.onKey(s.path, key); err != nil {
					return err
				}
			}
			s.path = append(s.path, key)
			if err := s.value(depth + 1); err != nil {
				return err
			}
			s.path = s.path[:len(s.path)-1]
		}
	}
	return errScan
}

// routing keys decide where a torrent finds peers.
var routing = map[string]bool{"announce": true, "announce-list": true, "nodes": true, "url-list": true, "httpseeds": true, "magnet-uri": true, "info": true}

// scanTorrent returns the raw values of the top level.
func scanTorrent(data []byte) (map[string][]byte, error) {
	if len(data) > MaxTorrent {
		return nil, refuse("the torrent file is too large")
	}
	if len(data) == 0 || data[0] != 'd' {
		return nil, errScan
	}
	s := &scanner{b: data, onKey: func(path []string, key string) error {
		switch {
		case len(path) == 0:
			if norm := strings.ToLower(strings.TrimSpace(key)); routing[norm] && norm != key {
				return refuse("it holds a tracker entry that is written in an unusual way")
			}
			if key == "magnet-uri" {
				return refuse("it hides a magnet link")
			}
		case path[0] == "info":
			if len(path) == 1 {
				switch strings.ToLower(strings.TrimSpace(key)) {
				case "announce", "announce-list", "nodes", "url-list", "httpseeds", "magnet-uri":
					return refuse("it hides tracker entries in an unusual place")
				case "meta version", "file tree":
					// qBittorrent names these by another hash than ours, so we
					// would lose track of which torrent this is.
					return refuse("it uses the v2 torrent format, which is not supported")
				case "ssl-cert":
					return refuse("it asks for its own certificates")
				}
			}
			if key == "symlink path" {
				return refuse("it contains links to other files")
			}
		}
		return nil
	}}
	// Walk the top level by hand to remember where each value is.
	top := map[string][]byte{}
	s.i = 1
	for {
		if s.i >= len(data) {
			return nil, errScan
		}
		if data[s.i] == 'e' {
			s.i++
			break
		}
		s.tokens++
		k, err := s.str()
		if err != nil {
			return nil, err
		}
		key := string(k)
		if _, dup := top[key]; dup {
			return nil, refuse("it repeats an entry")
		}
		if err := s.onKey(nil, key); err != nil {
			return nil, err
		}
		from := s.i
		s.path = append(s.path[:0], key)
		if err := s.value(2); err != nil {
			return nil, err
		}
		top[key] = data[from:s.i]
	}
	if s.i != len(data) {
		return nil, errScan
	}
	if i := top["info"]; len(i) == 0 || i[0] != 'd' {
		return nil, errScan
	}
	if v, ok := top["nodes"]; ok && string(v) != "le" {
		return nil, refuse("it carries DHT nodes")
	}
	for _, k := range []string{"url-list", "httpseeds"} {
		if v, ok := top[k]; ok && string(v) != "0:" && string(v) != "le" {
			return nil, refuse("it carries web seeds, which could point anywhere")
		}
	}
	return top, nil
}

// CleanTorrent checks a torrent and writes it again from the parts that were
// checked. Everything unknown outside "info" is left out, and "info" is kept
// byte for byte, so the torrent stays the same one for the tracker.
func CleanTorrent(data []byte, domains []string) ([]byte, *bencode.Torrent, error) {
	t, err := CheckTorrent(data, domains)
	if err != nil {
		return nil, t, err
	}
	top, err := scanTorrent(data)
	if err != nil {
		return nil, t, err
	}
	var o bytes.Buffer
	o.Grow(len(top["info"]) + 4096)
	put := func(k string, raw []byte) {
		o.WriteString(strconv.Itoa(len(k)) + ":" + k)
		o.Write(raw)
	}
	isStr := func(b []byte) bool { return len(b) > 0 && len(b) < 8192 && b[0] >= '0' && b[0] <= '9' }
	o.WriteByte('d')
	if v := top["announce"]; isStr(v) {
		put("announce", v)
	}
	if v := top["announce-list"]; len(v) > 0 {
		put("announce-list", v)
	}
	for _, k := range []string{"comment", "created by"} {
		if isStr(top[k]) {
			put(k, top[k])
		}
	}
	if v := top["creation date"]; len(v) > 0 && v[0] == 'i' {
		put("creation date", v)
	}
	put("info", top["info"])
	o.WriteByte('e')

	// Read the result once more. It must be the same torrent for the same trackers.
	n, err := CheckTorrent(o.Bytes(), domains)
	if err != nil || n.InfoHash != t.InfoHash || strings.Join(n.Trackers, "\n") != strings.Join(t.Trackers, "\n") {
		return nil, t, refuse("it could not be read the same way twice")
	}
	return o.Bytes(), t, nil
}
