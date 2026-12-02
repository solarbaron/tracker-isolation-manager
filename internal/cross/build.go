// Package cross decides what each silo's cross-seed may look at, when it runs,
// and what became of its matches.
package cross

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"tim/internal/core"
	"tim/internal/helper"
)

// Item is one torrent in a silo's client, as qBittorrent reports it.
type Item struct {
	Hash     string
	Name     string
	Path     string // content_path
	Category string
	Tags     string
	State    string
	Progress float64
	AddedOn  int64
}

// SkipTag on a torrent keeps it out of every cross-seed search.
const SkipTag = "no-cross"

// Prowlarr is where searches go. It is reached over tim-core.
type Prowlarr struct{ URL, Key string }

// The helper reads at most 1 MB per request.
const maxItemBytes = 700 << 10

var done = map[string]bool{"uploading": true, "stalledUP": true, "stoppedUP": true, "pausedUP": true, "queuedUP": true, "forcedUP": true}

func (i Item) finished() bool { return i.Progress >= 1 && done[i.State] }

func (i Item) tagged(t string) bool {
	for _, x := range strings.Split(i.Tags, ",") {
		if strings.TrimSpace(x) == t {
			return true
		}
	}
	return false
}

// Allowed explains why a silo may not look for matches.
func Allowed(s *core.Silo) error {
	switch {
	case !s.Cross.Receive:
		return errors.New("cross-seeding is switched off for this silo")
	case s.Rules.CrossSeedAllowed != "yes":
		return errors.New("this tracker's rules do not say yes to cross-seeding")
	case len(s.Indexers) == 0:
		return errors.New("no Prowlarr search is linked to this silo")
	}
	return nil
}

// WithDefaults fills in what was never set.
func WithDefaults(c core.Cross) core.Cross {
	if c.LinkType == "" {
		c.LinkType = "reflink"
	}
	if c.Match == "" {
		c.Match = "strict"
	}
	if c.DelaySecs == 0 {
		c.DelaySecs = 60
	}
	if c.Limit == 0 {
		c.Limit = 50
	}
	return c
}

// Sources lists the silos whose finished files t may use.
func Sources(t *core.Silo, all []core.Silo) []core.Silo {
	var out []core.Silo
	for _, s := range all {
		if s.Cross.Share && s.Spec.Slug != t.Spec.Slug {
			out = append(out, s)
		}
	}
	return out
}

// Build makes the request for one search. items holds each silo's torrents by
// slug. storage is the helper's name -> folder list.
func Build(t *core.Silo, all []core.Silo, items map[string][]Item, storage map[string]string, p Prowlarr, limit int, shuffle func(int, func(i, j int))) (*helper.CrossSetup, error) {
	if err := Allowed(t); err != nil {
		return nil, err
	}
	if p.URL == "" || p.Key == "" {
		return nil, errors.New("Prowlarr is not set up yet")
	}
	c := WithDefaults(t.Cross)
	out := &helper.CrossSetup{LinkType: c.LinkType, Match: c.Match, DelaySecs: c.DelaySecs, Limit: min(c.Limit, limit)}
	for _, i := range t.Indexers {
		out.Torznab = append(out.Torznab, strings.TrimRight(p.URL, "/")+"/"+strconv.Itoa(i)+"/api?apikey="+p.Key)
	}
	have := map[string]bool{}
	for _, i := range items[t.Spec.Slug] {
		have[i.Name] = true
	}
	type found struct{ silo, storage, rel string }
	var fs []found
	for _, s := range Sources(t, all) {
		for _, i := range items[s.Spec.Slug] {
			if !i.finished() || i.Category == helper.CrossCategory || i.tagged(SkipTag) || have[i.Name] {
				continue
			}
			for _, n := range t.Spec.Storage {
				root, ok := storage[n]
				if !ok {
					continue
				}
				rel, ok := strings.CutPrefix(filepath.Clean(i.Path), helper.SiloDir(root, s.Spec.Slug)+"/")
				if !ok || rel == "cross" || strings.HasPrefix(rel, "cross/") {
					continue
				}
				fs = append(fs, found{s.Spec.Slug, n, rel})
				break
			}
		}
	}
	// Order is random: it must not show which torrents belong together, and what
	// does not fit today gets its turn another day.
	shuffle(len(fs), func(i, j int) { fs[i], fs[j] = fs[j], fs[i] })
	by := map[[2]string]*helper.CrossSource{}
	size := 0
	for _, f := range fs {
		if size += len(f.rel) + 8; size > maxItemBytes {
			break
		}
		k := [2]string{f.silo, f.storage}
		if by[k] == nil {
			by[k] = &helper.CrossSource{Silo: f.silo, Storage: f.storage}
		}
		by[k].Items = append(by[k].Items, f.rel)
	}
	for _, s := range by {
		out.Sources = append(out.Sources, *s)
	}
	sort.Slice(out.Sources, func(i, j int) bool {
		a, b := out.Sources[i], out.Sources[j]
		return a.Silo+" "+a.Storage < b.Silo+" "+b.Storage
	})
	for _, n := range t.Spec.Storage {
		if l := c.Library[n]; len(l) > 0 {
			if out.Library == nil {
				out.Library = map[string][]string{}
			}
			out.Library[n] = l
		}
	}
	if len(out.Sources) == 0 && len(out.Library) == 0 {
		return nil, fmt.Errorf("no other silo shares finished files that %s could use", t.Spec.Slug)
	}
	return out, nil
}
