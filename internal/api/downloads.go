package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"tim/internal/core"
	"tim/internal/helper"
)

// ErrExists: the torrent client already has this torrent.
var ErrExists = errors.New("the torrent is already there")

const (
	downloadEvery = 5 * time.Second
	downloadTries = 60 // about five minutes
	// A hostile browser could save endless files. The event list must not fill up.
	refusalsPerHour = 20
)

// downloads moves .torrent files from the silo browsers to the silos' own
// torrent clients. The helper removes a file once it is read, so a file that
// cannot be added yet waits here.
type downloads struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	busy    map[string]bool
	waiting map[string][]saved
	refused map[string]*hourly
}

type saved struct {
	name  string
	data  []byte
	tries int
}

type hourly struct {
	start time.Time
	n     int
}

func (d *downloads) init() {
	d.busy, d.waiting, d.refused = map[string]bool{}, map[string][]saved{}, map[string]*hourly{}
}

// collect looks at every silo once. A slow silo does not hold up the others.
func (s *Server) collect(ctx context.Context) {
	if s.d.TakeDownloads == nil || s.d.Torrents == nil || s.d.CheckTorrent == nil {
		return
	}
	d := &s.loads
	for _, st := range s.d.Manager.States() {
		slug, browser := st.Slug, st.Parts["browser"].State == "running"
		d.mu.Lock()
		ready := !d.busy[slug] && st.Phase == core.Running && (browser || len(d.waiting[slug]) > 0)
		if ready {
			d.busy[slug] = true
		}
		d.mu.Unlock()
		if !ready {
			continue
		}
		d.wg.Go(func() {
			defer func() {
				d.mu.Lock()
				delete(d.busy, slug)
				d.mu.Unlock()
			}()
			c, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()
			s.collectFrom(c, slug, browser)
		})
	}
}

func (s *Server) running(slug string) bool {
	st, found := s.d.Manager.State(slug)
	return found && st.Phase == core.Running
}

func (s *Server) collectFrom(ctx context.Context, slug string, browser bool) {
	d := &s.loads
	x, err := s.d.Store.GetSilo(ctx, slug)
	if err != nil {
		return
	}
	d.mu.Lock()
	todo := d.waiting[slug]
	delete(d.waiting, slug)
	d.mu.Unlock()
	// New files are only taken when nothing waits, so memory stays bounded. While
	// the silo is not running they stay where they are.
	if len(todo) == 0 && browser && s.running(slug) {
		l, err := s.d.TakeDownloads(ctx, x)
		if err != nil {
			log.Printf("api: downloads of %s could not be read: %s", slug, scrub(helper.Redact(err.Error()), x))
			return
		}
		for _, f := range l {
			todo = append(todo, saved{name: f.Name, data: f.Data})
		}
	}
	var later []saved
	for _, f := range todo {
		if ctx.Err() != nil || !s.running(slug) || !s.addSaved(ctx, x, &f) {
			later = append(later, f)
		}
	}
	if len(later) > 0 {
		d.mu.Lock()
		d.waiting[slug] = later
		d.mu.Unlock()
	}
}

// addSaved reports whether the file is dealt with, one way or the other.
func (s *Server) addSaved(ctx context.Context, x *core.Silo, f *saved) bool {
	slug, name := x.Spec.Slug, cleanText(f.name, x)
	clean, err := s.d.CheckTorrent(f.data, x.Spec.Domains)
	if err != nil {
		s.refusal(ctx, slug, "A torrent from the silo's browser was not added: "+name+": "+cleanText(err.Error(), x))
		return true
	}
	err = s.d.Torrents.Add(ctx, x, clean, "browser")
	switch {
	case err == nil:
		s.event(ctx, slug, "info", "A torrent from the silo's browser was added: "+name)
		return true
	case errors.Is(err, ErrExists):
		s.refusal(ctx, slug, "A torrent from the silo's browser was already there: "+name)
		return true
	}
	if f.tries++; f.tries < downloadTries {
		return false
	}
	s.refusal(ctx, slug, "A torrent from the silo's browser could not be added. Please download it again: "+name+": "+cleanText(err.Error(), x))
	return true
}

func (s *Server) refusal(ctx context.Context, slug, text string) {
	d, now := &s.loads, s.d.Now()
	d.mu.Lock()
	h := d.refused[slug]
	if h == nil || now.Sub(h.start) >= time.Hour {
		h = &hourly{start: now}
		d.refused[slug] = h
	}
	h.n++
	n := h.n
	d.mu.Unlock()
	switch {
	case n < refusalsPerHour:
		s.event(ctx, slug, "warn", text)
	case n == refusalsPerHour:
		s.event(ctx, slug, "warn", "Many files from the silo's browser were not added. More of these are not listed for an hour.")
	}
}

// finish waits for work that is going on and says what got lost.
func (d *downloads) finish(s *Server) {
	d.wg.Wait()
	d.mu.Lock()
	lost := d.waiting
	d.waiting = map[string][]saved{}
	d.mu.Unlock()
	for slug, l := range lost {
		s.event(context.Background(), slug, "warn", fmt.Sprintf("TIM was stopped before %d torrent(s) from the silo's browser could be added. Please download them again.", len(l)))
	}
}

// cleanText makes a text from a silo's browser fit for the event list.
func cleanText(t string, x *core.Silo) string {
	t = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, t)
	if r := []rune(t); len(r) > 150 {
		t = string(r[:150]) + "…"
	}
	return scrub(helper.Redact(t), x)
}
