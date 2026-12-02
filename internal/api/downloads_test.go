package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

func TestDownloads(t *testing.T) {
	var files []helper.Download
	var taken []string
	w := newWorld(t, func(d *Deps) {
		d.TakeDownloads = func(_ context.Context, s *core.Silo) ([]helper.Download, error) {
			taken = append(taken, s.Spec.Slug)
			l := files
			files = nil
			return l, nil
		}
	})
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	state := func(p core.Phase, browser string) {
		w.man.mu.Lock()
		w.man.states["alpha"] = core.State{Phase: p, Parts: map[string]helper.PartState{"browser": {State: browser}}}
		w.man.mu.Unlock()
	}
	round := func() { w.collect(context.Background()); w.loads.wg.Wait() }
	last := func() core.Event { return w.st.events[len(w.st.events)-1] }
	file := func(name, data string) { files = []helper.Download{{Name: name, Data: []byte(data)}} }

	// Not running, or no browser: the files stay where they are.
	for _, p := range []core.Phase{core.Stopped, core.Starting, core.Checking, core.Blocked, core.Failed} {
		state(p, "running")
		round()
	}
	state(core.Running, "exited")
	round()
	if len(taken) != 0 {
		t.Fatal("taken from", taken)
	}

	state(core.Running, "running")
	file("my file.torrent", "good")
	round()
	if string(w.tor.added) != "clean:good" || w.tor.calls[0] != "add browser" || last().Level != "info" || !strings.Contains(last().Text, "was added: my file.torrent") {
		t.Fatal(w.tor.calls, last())
	}

	w.tor.added, w.tor.calls = nil, nil
	file("x\n\x1b[31m.torrent", "a bad one")
	round()
	if w.tor.added != nil || last().Level != "warn" || !strings.Contains(last().Text, "does not belong to this silo") || strings.ContainsAny(last().Text, "\n\x1b") {
		t.Fatal(last())
	}

	w.tor.err = fmt.Errorf("add: %w", ErrExists)
	file("same.torrent", "good")
	round()
	if !strings.Contains(last().Text, "already there") {
		t.Fatal(last())
	}

	// The client fails: the file waits, and nothing new is taken meanwhile.
	w.tor.err = errors.New("no answer")
	file("later.torrent", "good")
	round()
	n := len(taken)
	round()
	if len(taken) != n || len(w.loads.waiting["alpha"]) != 1 {
		t.Fatal(len(taken), w.loads.waiting)
	}
	// Blocked in the meantime: it must not be added, and not be lost.
	w.tor.err, w.tor.calls = nil, nil
	state(core.Blocked, "running")
	round()
	if len(w.tor.calls) != 0 || len(w.loads.waiting["alpha"]) != 1 {
		t.Fatal(w.tor.calls)
	}
	state(core.Running, "missing") // the browser may be gone by then
	round()
	if len(w.tor.calls) != 1 || len(w.loads.waiting["alpha"]) != 0 {
		t.Fatal(w.tor.calls)
	}

	// Giving up after a while.
	w.tor.err = errors.New("no answer")
	state(core.Running, "running")
	file("never.torrent", "good")
	for range downloadTries {
		round()
	}
	if len(w.loads.waiting["alpha"]) != 0 || !strings.Contains(last().Text, "download it again") {
		t.Fatal(last())
	}

	// A hostile browser must not flood the event list.
	before := len(w.st.events)
	for range 200 {
		file("spam.torrent", "a bad one")
		round()
	}
	if got := len(w.st.events) - before; got > refusalsPerHour {
		t.Errorf("%d events", got)
	}
	w.now = w.now.Add(time.Hour)
	before = len(w.st.events)
	file("spam.torrent", "a bad one")
	round()
	if len(w.st.events) != before+1 {
		t.Error("still quiet after an hour")
	}

	// Stopping TIM tells what got lost.
	file("lost.torrent", "good")
	round()
	w.loads.finish(w.Server)
	if !strings.Contains(last().Text, "Please download them again") {
		t.Error(last())
	}
}

func TestRunEnds(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run does not end")
	}
}
