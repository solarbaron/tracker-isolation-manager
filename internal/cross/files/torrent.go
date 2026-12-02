package files

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

var errTorrent = errors.New("not a valid torrent file")

type decoder struct {
	b []byte
	i int
}

// value reads one bencoded value. The guard is stricter and still has to
// accept the torrent: this only finds out which files are in it.
func (d *decoder) value(depth int) (any, error) {
	if d.i >= len(d.b) || depth > 32 {
		return nil, errTorrent
	}
	until := func(end byte, max int) (string, error) {
		for j := d.i; j < len(d.b) && j-d.i <= max; j++ {
			if d.b[j] == end {
				s := string(d.b[d.i:j])
				d.i = j + 1
				return s, nil
			}
		}
		return "", errTorrent
	}
	switch c := d.b[d.i]; c {
	case 'i':
		d.i++
		s, err := until('e', 20)
		if err != nil {
			return nil, err
		}
		return strconv.ParseInt(s, 10, 64)
	case 'l', 'd':
		d.i++
		var l []any
		for {
			if d.i >= len(d.b) {
				return nil, errTorrent
			}
			if d.b[d.i] == 'e' {
				d.i++
				break
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		if c == 'l' {
			return l, nil
		}
		m := map[string]any{}
		if len(l)%2 != 0 {
			return nil, errTorrent
		}
		for i := 0; i < len(l); i += 2 {
			k, ok := l[i].(string)
			if _, dup := m[k]; !ok || dup {
				return nil, errTorrent
			}
			m[k] = l[i+1]
		}
		return m, nil
	}
	s, err := until(':', 9)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > len(d.b)-d.i {
		return nil, errTorrent
	}
	v := string(d.b[d.i : d.i+n])
	d.i += n
	return v, nil
}

// TorrentFiles lists the files of a torrent as the client will look for them.
func TorrentFiles(b []byte) ([]File, error) {
	d := &decoder{b: b}
	v, err := d.value(0)
	if err != nil || d.i != len(b) {
		return nil, errTorrent
	}
	top, _ := v.(map[string]any)
	info, _ := top["info"].(map[string]any)
	if info == nil || info["file tree"] != nil || info["meta version"] != nil {
		return nil, errTorrent
	}
	name := text(info, "name")
	add := func(out []File, rel string, m map[string]any) ([]File, error) {
		n, ok := m["length"].(int64)
		attr, _ := m["attr"].(string)
		if strings.Contains(attr, "p") {
			return out, nil // padding, never a real file
		}
		if !ok || n < 0 || m["symlink path"] != nil || strings.Contains(attr, "l") || !CleanRel(rel) || len(out) >= maxFiles {
			return nil, errTorrent
		}
		return append(out, File{rel, n}), nil
	}
	if strings.Contains(name, "/") || !CleanRel(name) {
		return nil, errTorrent
	}
	fs, many := info["files"].([]any)
	if !many {
		return add(nil, name, info)
	}
	var out []File
	for _, x := range fs {
		m, _ := x.(map[string]any)
		l, ok := m["path.utf-8"].([]any)
		if !ok {
			l, _ = m["path"].([]any)
		}
		rel := name
		for _, c := range l {
			s, ok := c.(string)
			if !ok || s == "" || strings.Contains(s, "/") {
				return nil, errTorrent
			}
			rel += "/" + s
		}
		if len(l) == 0 || len(l) > maxDepth {
			return nil, errTorrent
		}
		if out, err = add(out, rel, m); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, errTorrent
	}
	return out, nil
}

func text(m map[string]any, k string) string {
	if s, ok := m[k+".utf-8"].(string); ok {
		return s
	}
	s, _ := m[k].(string)
	return s
}

// Match finds a source file for every file of the torrent. Strict wants the
// same path and size. Flexible wants the size, and the name if several fit:
// the client then checks every byte.
func Match(want, have []File, strict bool) (map[string]string, bool) {
	out := map[string]string{}
	used := make([]bool, len(have))
	for _, w := range want {
		pick, n := -1, 0
		for i, h := range have {
			if used[i] || h.Size != w.Size {
				continue
			}
			if h.Rel == w.Rel {
				pick, n = i, 1
				break
			}
			if !strict {
				n++
				if pick < 0 {
					pick = i
				} else if path.Base(h.Rel) == path.Base(w.Rel) && path.Base(have[pick].Rel) != path.Base(w.Rel) {
					pick = i
				}
			}
		}
		if pick < 0 || n > 1 && path.Base(have[pick].Rel) != path.Base(w.Rel) {
			return nil, false
		}
		used[pick] = true
		out[w.Rel] = have[pick].Rel
	}
	return out, len(want) > 0
}
