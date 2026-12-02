// Package bencode is a small, strict, bounds-checked bencode reader. It parses
// untrusted .torrent files, so it limits depth and never trusts lengths.
package bencode

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"strconv"
)

var ErrBad = errors.New("not a valid torrent file")

const maxDepth = 32

type Dict map[string]any
type List []any

type parser struct {
	b        []byte
	i        int
	depth    int
	infoFrom int
	infoTo   int
}

func (p *parser) str() (string, error) {
	j := p.i
	for j < len(p.b) && p.b[j] >= '0' && p.b[j] <= '9' {
		j++
	}
	if j == p.i || j >= len(p.b) || p.b[j] != ':' || j-p.i > 10 {
		return "", ErrBad
	}
	n, err := strconv.Atoi(string(p.b[p.i:j]))
	if err != nil || n > len(p.b)-j-1 {
		return "", ErrBad
	}
	s := string(p.b[j+1 : j+1+n])
	p.i = j + 1 + n
	return s, nil
}

func (p *parser) value() (any, error) {
	if p.i >= len(p.b) {
		return nil, ErrBad
	}
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, ErrBad
	}
	switch c := p.b[p.i]; {
	case c >= '0' && c <= '9':
		return p.str()
	case c == 'i':
		j := p.i + 1
		for j < len(p.b) && p.b[j] != 'e' && j-p.i < 24 {
			j++
		}
		if j >= len(p.b) || p.b[j] != 'e' {
			return nil, ErrBad
		}
		n, err := strconv.ParseInt(string(p.b[p.i+1:j]), 10, 64)
		if err != nil {
			return nil, ErrBad
		}
		p.i = j + 1
		return n, nil
	case c == 'l':
		p.i++
		l := List{}
		for {
			if p.i >= len(p.b) {
				return nil, ErrBad
			}
			if p.b[p.i] == 'e' {
				p.i++
				return l, nil
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
	case c == 'd':
		p.i++
		d := Dict{}
		for {
			if p.i >= len(p.b) {
				return nil, ErrBad
			}
			if p.b[p.i] == 'e' {
				p.i++
				return d, nil
			}
			k, err := p.str()
			if err != nil {
				return nil, err
			}
			// A repeated key could show one announce URL to us and
			// another to the torrent client.
			if _, dup := d[k]; dup {
				return nil, ErrBad
			}
			from := p.i
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			if p.depth == 1 && k == "info" {
				p.infoFrom, p.infoTo = from, p.i
			}
			d[k] = v
		}
	}
	return nil, ErrBad
}

type Torrent struct {
	Name     string
	InfoHash string
	Private  bool
	Trackers []string
	Nodes    bool // carries DHT bootstrap nodes
	WebSeeds bool
}

func ParseTorrent(b []byte) (*Torrent, error) {
	p := &parser{b: b}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.i != len(b) {
		return nil, ErrBad // trailing data
	}
	d, ok := v.(Dict)
	if !ok {
		return nil, ErrBad
	}
	info, ok := d["info"].(Dict)
	if !ok {
		return nil, ErrBad
	}
	t := &Torrent{}
	t.Name, _ = info["name"].(string)
	if n, ok := info["private"].(int64); ok && n == 1 {
		t.Private = true
	}
	sum := sha1.Sum(b[p.infoFrom:p.infoTo])
	t.InfoHash = hex.EncodeToString(sum[:])
	seen := map[string]bool{}
	add := func(v any) error {
		s, ok := v.(string)
		if !ok {
			return ErrBad
		}
		if s != "" && !seen[s] {
			seen[s] = true
			t.Trackers = append(t.Trackers, s)
		}
		return nil
	}
	if a, ok := d["announce"]; ok {
		if err := add(a); err != nil {
			return nil, err
		}
	}
	if al, ok := d["announce-list"]; ok {
		tiers, ok := al.(List)
		if !ok {
			return nil, ErrBad
		}
		for _, tier := range tiers {
			l, ok := tier.(List)
			if !ok {
				return nil, ErrBad
			}
			for _, u := range l {
				if err := add(u); err != nil {
					return nil, err
				}
			}
		}
	}
	if n, ok := d["nodes"].(List); ok && len(n) > 0 {
		t.Nodes = true
	}
	for _, k := range []string{"url-list", "httpseeds"} {
		switch x := d[k].(type) {
		case string:
			t.WebSeeds = t.WebSeeds || x != ""
		case List:
			t.WebSeeds = t.WebSeeds || len(x) > 0
		}
	}
	return t, nil
}
