package manager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/spec"
)

// website changes which exit the website of a silo uses.
func (w *world) website(slug string, kind spec.WebExitKind) {
	w.with(func() { w.silos[slug].webKind = kind })
	w.store.edit(slug, func(s *core.Silo) { s.Spec.Web.Kind = kind })
}

func (r *rig) entry(ip string) owner {
	r.m.book.mu.Lock()
	defer r.m.book.mu.Unlock()
	return r.m.book.owner[ip]
}

// A website of alpha used the home address. Another silo's website must not be
// next, or the two accounts can be linked.
func TestHomeAddressOfAWebsiteStaysReserved(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", w.home, false)
	w.add("beta", "10.0.0.3", w.home, false)
	w.website("alpha", spec.WebHome)
	r := w.run(slow, hour)
	r.start("alpha")
	r.phase("alpha", core.Running)
	if o := r.entry(w.home); o.Slug != "alpha" || o.Compared || r.m.book.knows(bg, "alpha", w.home) {
		t.Errorf("%+v", o)
	}
	// alpha's website moves to the VPN, and the new address is accepted.
	w.website("alpha", spec.WebVPN)
	w.with(func() { f.webIP = "10.0.0.1" })
	r.m.Apply(bg, "alpha")
	r.phase("alpha", core.Blocked)
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.phase("alpha", core.Running)
	w.website("beta", spec.WebHome)
	blocked := func() {
		t.Helper()
		r.start("beta")
		r.phase("beta", core.Blocked)
		if s, _ := r.m.State("beta"); !strings.Contains(s.Reason, "belongs to silo alpha") {
			t.Error(s.Reason)
		}
		if w.count("torrent-start beta") != 0 {
			t.Error("torrents were started")
		}
	}
	blocked()
	r.stop()
	r = w.run(slow, hour) // also by a new controller
	blocked()
}

// Accepting reserves it too, even if the silo does not come up after that.
func TestAcceptReservesTheHomeAddress(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", w.home, false)
	w.website("alpha", spec.WebHome)
	r := w.run(slow, hour)
	r.start("alpha")
	r.phase("alpha", core.Running)
	w.with(func() { w.home, f.webIP = "10.9.9.8", "10.9.9.8" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
	w.with(func() { f.fail["network"] = errors.New("boom") })
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	if o := r.entry("10.9.9.8"); o.Slug != "alpha" || o.Compared || o.Unsure {
		t.Errorf("%+v", o)
	}
}

// Torrents ran on an exit. A home site that fails just then does not undo that.
func TestUsedExitStaysReserved(t *testing.T) {
	for name, c := range map[string]struct {
		maxAge time.Duration
		fails  int32
	}{
		"home is too old":       {time.Millisecond, -1},
		"home is too old, once": {time.Millisecond, 1},
		"the exit is a new one": {time.Hour, -1},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
			w.add("beta", "10.0.0.50", "10.0.0.4", false)
			var l failing
			r := w.run(slow, l.on, func(o *Options) { o.HomeMaxAge = c.maxAge })
			r.phase("alpha", core.Running)
			time.Sleep(3 * time.Millisecond)
			l.n.Store(c.fails)
			w.with(func() { f.torrentIP = "10.0.0.50" })
			r.m.CheckNow(bg, "alpha")
			r.phase("alpha", core.Blocked)
			if r.m.book.knows(bg, "alpha", "10.0.0.50") {
				t.Error("it counts as a known exit")
			}
			w.with(func() { f.torrentIP = "10.0.0.51" })
			l.n.Store(0)
			r.m.CheckNow(bg, "alpha")
			r.phase("alpha", core.Running)

			saved := map[string]owner{}
			w.store.GetSetting(bg, bookKey, &saved)
			if saved["10.0.0.50"].Slug != "alpha" {
				t.Errorf("not saved: %v", saved)
			}
			r.start("beta")
			r.phase("beta", core.Blocked)
			if s, _ := r.m.State("beta"); !strings.Contains(s.Reason, "belongs to silo alpha") {
				t.Error(s.Reason)
			}
			// alpha comes back to it, and now it can be compared.
			w.with(func() { f.torrentIP = "10.0.0.50" })
			r.m.CheckNow(bg, "alpha")
			r.phase("alpha", core.Running)
			if o := r.entry("10.0.0.50"); !o.Compared || o.Unsure {
				t.Errorf("%+v", o)
			}
		})
	}
	// Nothing was used yet, so nothing is reserved.
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.homeE = errors.New("no answer")
	r := w.run(slow)
	r.phase("alpha", core.Blocked)
	if r.inBook("10.0.0.1") {
		t.Error("an address that no torrent used is reserved")
	}
}

// What was reserved like that was a leak. It must not block the website that may
// use the home address.
func TestUsedHomeAddressIsFreeAgain(t *testing.T) {
	const leak = "10.0.0.77"
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.add("beta", "10.0.0.3", leak, false)
	w.website("beta", spec.WebHome)
	var l failing
	r := w.run(slow, hour, l.on)
	r.phase("alpha", core.Running)
	l.n.Store(-1)
	w.with(func() { w.home, f.torrentIP = leak, leak })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
	if o := r.entry(leak); o.Slug != "alpha" || !o.Unsure || o.Compared {
		t.Fatalf("%+v", o)
	}
	l.n.Store(0)
	r.start("beta")
	r.phase("beta", core.Running)
	saved := map[string]owner{}
	w.store.GetSetting(bg, bookKey, &saved)
	if o := saved[leak]; o.Slug != "beta" || o.Compared || o.Unsure {
		t.Errorf("%+v", o)
	}
}

func TestBookOfUsedAddresses(t *testing.T) {
	w := newWorld(t)
	for _, s := range []string{"alpha", "beta"} {
		w.store.PutSilo(nil, &core.Silo{Spec: testSpec(s)})
	}
	m := New(w.store, w, w.options())
	claim := func(slug, home string, mine, used []string) map[string]string {
		t.Helper()
		taken, err := m.book.claim(bg, slug, home, mine, used, nil)
		if err != nil {
			t.Fatal(err)
		}
		return taken
	}
	one := []string{"10.0.0.1"}
	claim("alpha", "10.9.9.9", one, nil)
	claim("alpha", "", nil, one)
	if !m.book.knows(bg, "alpha", "10.0.0.1") {
		t.Error("a known exit was forgotten")
	}
	if claim("beta", "", nil, one)["10.0.0.1"] != "alpha" || m.book.owner["10.0.0.1"].Slug != "alpha" {
		t.Error("taken away from alpha")
	}
	// A known exit that turns out to be the home address is not trusted any more,
	// but nobody else gets it.
	claim("alpha", "10.0.0.1", one, nil)
	if m.book.knows(bg, "alpha", "10.0.0.1") || claim("beta", "10.0.0.1", one, nil)["10.0.0.1"] != "alpha" {
		t.Error(m.book.owner)
	}
	// Torrents that leak there for a moment do not free it.
	claim("alpha", "", nil, one)
	if claim("beta", "10.0.0.1", one, nil)["10.0.0.1"] != "alpha" {
		t.Error(m.book.owner)
	}
	// An old trust is over. The reservation begins again.
	m.book.owner["10.0.0.2"] = owner{Slug: "alpha", At: time.Now().Add(-31 * 24 * time.Hour), Compared: true}
	two := []string{"10.0.0.2"}
	claim("alpha", "", nil, two)
	if m.book.knows(bg, "alpha", "10.0.0.2") || claim("beta", "", two, nil)["10.0.0.2"] != "alpha" {
		t.Error(m.book.owner)
	}
	// What is free again stays free after a restart.
	three := []string{"10.0.0.3"}
	claim("alpha", "", nil, three)
	claim("beta", "10.0.0.3", nil, nil)
	saved := map[string]owner{}
	w.store.GetSetting(bg, bookKey, &saved)
	if _, ok := saved["10.0.0.3"]; ok {
		t.Error(saved)
	}
	// Another home address frees nothing, and what cannot be saved is not freed.
	claim("beta", "10.9.9.9", nil, nil)
	if !m.book.owner["10.0.0.2"].Unsure {
		t.Error(m.book.owner)
	}
	w.store.noWrites = func(string) bool { return true }
	if _, err := m.book.claim(bg, "beta", "10.0.0.2", two, nil, nil); err == nil || m.book.owner["10.0.0.2"].Slug != "alpha" {
		t.Error(err, m.book.owner)
	}
	w.store.noWrites = nil
	if len(claim("beta", "10.0.0.2", two, nil)) != 0 || m.book.owner["10.0.0.2"].Slug != "beta" {
		t.Error(m.book.owner)
	}
}

// Torrents on another silo's address: nothing else is waited for.
func TestOtherSilosAddressStopsBeforeTheWebQuestion(t *testing.T) {
	for _, kind := range []spec.WebExitKind{spec.WebVPN, spec.WebHome} {
		for _, gone := range []bool{false, true} { // is alpha deleted in the meantime?
			if gone && kind == spec.WebVPN {
				continue // its check ends at once
			}
			t.Run(fmt.Sprintf("%s/gone=%v", kind, gone), func(t *testing.T) {
				w := newWorld(t)
				w.add("alpha", "10.0.0.1", "10.0.0.2", true)
				web := "10.0.0.4"
				if kind == spec.WebHome {
					web = w.home
				}
				f := w.add("beta", "10.0.0.3", web, true)
				w.website("beta", kind)
				hold := make(chan struct{})
				free := sync.OnceFunc(func() { close(hold) })
				t.Cleanup(free)
				var holding atomic.Bool
				r := w.run(slow, hour, func(o *Options) {
					old := o.HomeLookup
					o.HomeLookup = func(ctx context.Context) (string, error) {
						if holding.Load() {
							<-hold
						}
						return old(ctx)
					}
				})
				r.phase("alpha", core.Running)
				r.phase("beta", core.Running)
				begin := len(w.log())
				holding.Store(true)
				var asked atomic.Int32
				w.with(func() {
					f.torrentIP = "10.0.0.1"
					f.onAsk = func(port string) {
						if port == "3128" {
							asked.Add(1)
							<-hold
						}
					}
				})
				done := make(chan error, 1)
				go func() { done <- r.m.CheckNow(bg, "beta") }()
				eventually(t, "torrents stopped", func() bool { return !w.up("beta") })
				if r.m.WebAllowed("beta") {
					t.Error("the website is still allowed")
				}
				if s, _ := r.m.State("beta"); s.Phase != core.Checking || !strings.Contains(s.Reason, "another silo") {
					t.Error("the check is not over yet:", s.Phase, s.Reason)
				}
				calls := w.log()[begin:]
				if cut, stop := slices.Index(calls, "vpn-stopped beta"), slices.Index(calls, "torrent-stop beta"); cut < 0 || cut > stop {
					t.Errorf("VPN cut at %d, torrents stopped at %d", cut, stop)
				}
				if gone {
					if err := r.m.Delete(bg, "alpha"); err != nil {
						t.Fatal(err)
					}
				}
				free()
				if err := <-done; err != nil {
					t.Error(err)
				}
				r.phase("beta", core.Blocked)
				s, _ := r.m.State("beta")
				if c := check(s, "unique_ip"); c == nil || c.OK || !strings.Contains(c.Detail, "The torrent address 10.0.0.1 belongs to silo alpha.") {
					t.Errorf("%+v", c)
				}
				if r.m.book.knows(bg, "beta", "10.0.0.1") {
					t.Error("beta took the address")
				}
				if kind == spec.WebVPN {
					if asked.Load() != 0 {
						t.Error("the web question was asked through a tunnel that was cut")
					}
					if w.count("browser-stop beta") == 0 {
						t.Error("the browser stays open")
					}
				}
				// All is well again: it comes back by itself.
				w.with(func() { f.torrentIP, f.onAsk = "10.0.0.3", nil })
				r.m.CheckNow(bg, "beta")
				r.phase("beta", core.Running)
			})
		}
	}
}

// Torrents were seen on the home address. A home address that changes during the
// web question does not make that an exit.
func TestLeakStaysALeak(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", w.home, true)
	w.website("alpha", spec.WebHome)
	old := w.home
	for name, spoil := range map[string]func(l *failing){
		"changed":         func(*failing) {},
		"and then failed": func(l *failing) { l.n.Store(1) },
	} {
		t.Run(name, func(t *testing.T) {
			w.with(func() { w.home, f.torrentIP, f.webIP, f.onAsk = old, "10.0.0.1", old, nil })
			w.store.PutSetting(nil, bookKey, map[string]owner{})
			w.store.PutSetting(nil, lockKey("alpha"), locks{})
			var l failing
			r := w.run(slow, hour, l.on)
			defer r.stop()
			r.phase("alpha", core.Running)
			r.m.book.mu.Lock()
			delete(r.m.book.owner, old) // what the website used is not what this is about
			r.m.book.mu.Unlock()
			w.with(func() {
				f.torrentIP = old
				f.onAsk = func(port string) {
					if port == "3128" {
						w.with(func() { w.home, f.webIP = "10.9.9.8", "10.9.9.8" })
						spoil(&l)
					}
				}
			})
			r.m.CheckNow(bg, "alpha")
			r.phase("alpha", core.Blocked)
			if r.inBook(old) {
				t.Errorf("it is in the book: %+v", r.entry(old))
			}
			s, _ := r.m.State("alpha")
			if c := check(s, "not_home"); c == nil || c.OK || c.Detail != "Torrents would use your home address." {
				t.Errorf("%+v", c)
			}
		})
	}
}

// A home site that hangs: those who wait for the answer get it too. One try after
// the other would let the last silo's torrents run on for minutes.
func TestFailedHomeLookupIsShared(t *testing.T) {
	var n atomic.Int32
	entered, release := make(chan struct{}, 99), make(chan error)
	m := New(newStore(), nil, Options{HomeLookup: func(ctx context.Context) (string, error) {
		n.Add(1)
		entered <- struct{}{}
		select {
		case err := <-release:
			return "", err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}})
	boom := errors.New("no such host")
	ask := func(ctx context.Context, f func(context.Context) (string, error), times int) chan error {
		out := make(chan error, times)
		for range times {
			go func() { _, err := f(ctx); out <- err }()
		}
		return out
	}
	late := time.After(20 * time.Second)
	one := func(c chan error) (err error) {
		t.Helper()
		select {
		case err = <-c:
		case <-late:
			t.Fatal("no answer")
		}
		return err
	}
	all := func(c chan error, times int) {
		t.Helper()
		for range times {
			if err := one(c); !errors.Is(err, boom) {
				t.Error(err)
			}
		}
	}
	begun := func() {
		t.Helper()
		select {
		case <-entered:
		case <-late:
			t.Fatal("no lookup")
		}
	}
	fail := func() {
		t.Helper()
		select {
		case release <- boom:
		case <-late:
			t.Fatal("no lookup")
		}
	}
	get := func(ctx context.Context) (string, error) { return m.home.get(ctx, time.Hour) }
	first := ask(bg, get, 1)
	begun()
	rest := ask(bg, get, 9)
	time.Sleep(200 * time.Millisecond) // they wait now
	fail()
	all(first, 1)
	all(rest, 9)
	if n.Load() != 1 {
		t.Fatalf("%d lookups", n.Load())
	}
	// Who comes later asks again.
	first = ask(bg, get, 1)
	begun()
	fail()
	all(first, 1)

	// A lookup that began before an address was read says nothing about it.
	first = ask(bg, get, 1)
	begun()
	time.Sleep(time.Millisecond)
	read := time.Now()
	rest = ask(bg, func(ctx context.Context) (string, error) { return m.home.since(ctx, read) }, 5)
	time.Sleep(200 * time.Millisecond)
	fail()
	all(first, 1)
	begun() // one more, for all five
	fail()
	all(rest, 5)
	if n.Load() != 4 {
		t.Fatalf("%d lookups", n.Load())
	}
	// A silo that was stopped gives up. That is no answer for the others.
	ctx, cancel := context.WithCancel(bg)
	first = ask(ctx, get, 1)
	begun()
	rest = ask(bg, get, 3)
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := one(first); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	begun()
	fail()
	all(rest, 3)
	if n.Load() != 6 {
		t.Fatalf("%d lookups", n.Load())
	}
}

// The same with silos: all torrents stop after one lookup, not after ten.
func TestManySilosAndNoHomeSite(t *testing.T) {
	w := newWorld(t)
	var slugs []string
	for i := range 10 {
		s := fmt.Sprintf("silo%c", 'a'+i)
		slugs = append(slugs, s)
		w.add(s, fmt.Sprintf("10.0.1.%d", i+1), fmt.Sprintf("10.0.2.%d", i+1), true)
	}
	entered, release := make(chan struct{}, 99), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var holding atomic.Bool
	r := w.run(slow, func(o *Options) {
		o.HomeMaxAge = time.Minute
		old := o.HomeLookup
		o.HomeLookup = func(ctx context.Context) (string, error) {
			if holding.Load() {
				entered <- struct{}{}
				<-release
				return "", errors.New("no answer")
			}
			return old(ctx)
		}
	})
	for _, s := range slugs {
		r.phase(s, core.Running)
	}
	holding.Store(true)
	r.m.home.mu.Lock()
	r.m.home.at = time.Now().Add(-time.Hour) // too old
	r.m.home.mu.Unlock()
	looked := map[string]int{}
	for _, s := range slugs {
		looked[s] = w.count("status " + s)
		go r.m.CheckNow(bg, s)
	}
	<-entered
	for _, s := range slugs {
		eventually(t, "the check began", func() bool { return w.count("status "+s) > looked[s] })
	}
	time.Sleep(200 * time.Millisecond) // the others wait now
	release <- struct{}{}
	for _, s := range slugs {
		eventually(t, "torrents stopped", func() bool { return !w.up(s) })
	}
	free()
}

// An exit that turns out to be the home address is no known exit any more, not
// even after the home line had another address for a while.
func TestKnownExitThatIsHomeLosesItsTrust(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow, hour)
	b := r.m.book
	claim := func(home string, mine ...string) {
		t.Helper()
		if _, err := b.claim(bg, "alpha", home, mine, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	claim("10.9.0.2", "10.9.0.1")
	if !b.knows(bg, "alpha", "10.9.0.1") {
		t.Fatal("not known")
	}
	claim("10.9.0.1")
	claim("10.9.0.2")
	if b.knows(bg, "alpha", "10.9.0.1") {
		t.Error("the home address counts as a known exit")
	}
	if o := r.entry("10.9.0.1"); o.Slug != "alpha" {
		t.Errorf("not reserved any more: %+v", o)
	}
	r.stop()
	r = w.run(slow, hour) // it was saved
	if r.m.book.knows(bg, "alpha", "10.9.0.1") {
		t.Error("known again after a restart")
	}
}
