package manager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

// inBook reports whether an address is in the book of any silo.
func (r *rig) inBook(ip string) bool {
	r.m.book.mu.Lock()
	defer r.m.book.mu.Unlock()
	_, ok := r.m.book.owner[ip]
	return ok
}

// hour keeps the home address in use for the whole test.
func hour(o *Options) { o.HomeMaxAge = time.Hour }

// failing makes home lookups fail: n of them, or all if n is negative.
type failing struct{ n atomic.Int32 }

func (f *failing) on(o *Options) {
	old := o.HomeLookup
	o.HomeLookup = func(ctx context.Context) (string, error) {
		if n := f.n.Load(); n != 0 {
			f.n.Store(n - 1)
			return "", errors.New("lookup checkip.example: no such host")
		}
		return old(ctx)
	}
}

// The home address has changed, the stored one is old, and the VPN leaks. No
// trouble at that moment may make the leak a known exit.
func TestLeakNeverBecomesAKnownExit(t *testing.T) {
	const leak = "10.0.0.77"
	for _, running := range []bool{false, true} {
		for name, c := range map[string]struct {
			spoil, heal func(w *world, f *fakeSilo, l *failing)
		}{
			"web exit down": {
				func(_ *world, f *fakeSilo, _ *failing) { f.webIP = "" },
				func(_ *world, f *fakeSilo, _ *failing) { f.webIP = "10.0.0.2" },
			},
			"torrent exit down": { // so only the website shows the leak
				func(_ *world, f *fakeSilo, _ *failing) { f.torrentIP, f.webIP = "", leak },
				func(_ *world, f *fakeSilo, _ *failing) { f.torrentIP = leak },
			},
			"home site down once": {
				func(_ *world, _ *fakeSilo, l *failing) { l.n.Store(1) },
				func(*world, *fakeSilo, *failing) {},
			},
			"home site down": {
				func(_ *world, _ *fakeSilo, l *failing) { l.n.Store(-1) },
				func(_ *world, _ *fakeSilo, l *failing) { l.n.Store(0) },
			},
		} {
			t.Run(name, func(t *testing.T) {
				w := newWorld(t)
				f := w.add("alpha", "10.0.0.1", "10.0.0.2", running)
				var l failing
				r := w.run(slow, hour, l.on)
				eventually(t, "home is known", func() bool { return r.m.HomeIP() != "" })
				if running {
					r.phase("alpha", core.Running)
				}
				starts := w.count("torrent-start alpha")
				w.with(func() { w.home, f.torrentIP = leak, leak; c.spoil(w, f, &l) })
				if running {
					r.m.CheckNow(bg, "alpha")
				} else {
					r.start("alpha")
				}
				r.phase("alpha", core.Blocked)
				eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
				w.with(func() { c.heal(w, f, &l) })
				for range 3 {
					r.m.CheckNow(bg, "alpha")
					if s, _ := r.m.State("alpha"); s.Phase != core.Blocked {
						t.Fatal(s.Phase)
					}
				}
				if r.inBook(leak) {
					t.Error("the home address is in the book")
				}
				if w.count("torrent-start alpha") != starts {
					t.Error("torrents were started")
				}
			})
		}
	}
}

// A new exit that cannot be compared is a failed check. It is no alarm forever:
// the silo runs once the home site answers.
func TestNewExitWaitsForTheHomeSite(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	var l failing
	r := w.run(slow, hour, l.on)
	r.phase("alpha", core.Running)
	l.n.Store(-1)
	r.m.CheckNow(bg, "alpha") // known exits need no lookup
	r.phase("alpha", core.Running)

	w.with(func() { f.torrentIP = "10.0.0.3" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
	s, _ := r.m.State("alpha")
	if c := check(s, "not_home"); c == nil || c.OK || !strings.Contains(c.Detail, "no such host") {
		t.Errorf("%+v", c)
	}
	if r.m.book.knows(bg, "alpha", "10.0.0.3") {
		t.Error("it counts as a known exit")
	}
	l.n.Store(0)
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Running)
	if !r.m.book.knows(bg, "alpha", "10.0.0.3") {
		t.Error("it is not in the book")
	}
}

// The website of this silo may use the home address. That is no reason to take a
// new home address for an exit.
func TestHomeWebsiteDoesNotTeachTheBook(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.77", false)
	f.webKind = spec.WebHome
	w.store.edit("alpha", func(s *core.Silo) { s.Spec.Web.Kind = spec.WebHome })
	// The torrent address is a known one, so it is no reason to look again.
	w.store.PutSetting(nil, bookKey, map[string]owner{"10.0.0.1": {Slug: "alpha", At: time.Now(), Compared: true}})
	r := w.run(slow, hour)
	eventually(t, "home is known", func() bool { return r.m.HomeIP() != "" })
	w.with(func() { w.home = "10.0.0.77" }) // nobody has noticed yet
	r.start("alpha")
	r.phase("alpha", core.Running)
	if r.m.book.knows(bg, "alpha", "10.0.0.77") {
		t.Fatal("the home address counts as a known exit")
	}
	// Such a leak would pass for a known exit.
	w.with(func() { f.torrentIP = "10.0.0.77" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
}

// Versions up to 0.1.1 put the home address into the book for such a silo.
func TestOldBookIsNotTrusted(t *testing.T) {
	for name, o := range map[string]owner{
		"old version":     {Slug: "alpha", At: time.Now()},
		"too long ago":    {Slug: "alpha", At: time.Now().Add(-31 * 24 * time.Hour), Compared: true},
		"of another silo": {Slug: "beta", At: time.Now().Add(-31 * 24 * time.Hour), Compared: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
			w.add("beta", "10.0.0.3", "10.0.0.4", false)
			// The web address is a known one, so it is no reason to look again.
			w.store.PutSetting(nil, bookKey, map[string]owner{"10.0.0.2": {Slug: "alpha", At: time.Now(), Compared: true}})
			r := w.run(slow, hour)
			eventually(t, "home is known", func() bool { return r.m.HomeIP() != "" })
			r.m.book.knows(bg, "alpha", "") // reads the stored book
			r.m.book.mu.Lock()
			r.m.book.owner["10.0.0.77"] = o
			r.m.book.mu.Unlock()
			w.with(func() { w.home, f.torrentIP = "10.0.0.77", "10.0.0.77" })
			r.start("alpha")
			r.phase("alpha", core.Blocked)
			if w.count("torrent-start alpha") != 0 {
				t.Error("torrents were started")
			}
		})
	}
	// It is trusted again after it was compared, and stays reserved until then.
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	w.add("beta", "10.0.0.1", "10.0.0.4", false)
	w.store.PutSetting(nil, bookKey, map[string]owner{"10.0.0.1": {Slug: "alpha", At: time.Now()}, "10.0.0.2": {Slug: "alpha", At: time.Now(), Compared: true}})
	r := w.run(slow, hour)
	r.start("beta")
	r.phase("beta", core.Blocked)
	r.start("alpha")
	r.phase("alpha", core.Running)
	if !r.m.book.knows(bg, "alpha", "10.0.0.1") {
		t.Error("not known")
	}
	saved := map[string]owner{}
	w.store.GetSetting(bg, bookKey, &saved)
	if !saved["10.0.0.1"].Compared {
		t.Errorf("not saved: %v", saved)
	}
}

// Accepting puts the address into the book, so the same rule holds.
func TestAcceptNeedsTheHomeSite(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	var l failing
	r := w.run(slow, hour, l.on)
	r.phase("alpha", core.Running)
	w.with(func() { f.webIP = "10.0.0.3" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
	l.n.Store(-1)
	if err := r.m.AcceptAddress(bg, "alpha"); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("accepted, or without a reason: %v", err)
	}
	if p := w.store.silo("alpha").PinnedWebIP; p != "10.0.0.2" || r.inBook("10.0.0.3") {
		t.Errorf("pinned %s", p)
	}
	// Seen a moment ago, but since then it has become the home address.
	l.n.Store(0)
	w.with(func() { w.home = "10.0.0.3" })
	if err := r.m.AcceptAddress(bg, "alpha"); err == nil {
		t.Error("accepted the home address")
	}
	w.with(func() { w.home = "10.9.9.9" })
	r.m.home.get(bg, 0)
	r.m.CheckNow(bg, "alpha") // reads the address again
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Error(err)
	}
	r.phase("alpha", core.Running)
}

// Torrents on the home address: nothing is waited for, not even the web exit.
func TestLeakStopsBeforeTheWebQuestion(t *testing.T) {
	for _, stored := range []bool{true, false} { // is the new home address known already?
		for _, kind := range []spec.WebExitKind{spec.WebVPN, spec.WebHome} {
			t.Run(fmt.Sprintf("%s/stored=%v", kind, stored), func(t *testing.T) {
				w := newWorld(t)
				web := "10.0.0.2"
				if kind == spec.WebHome {
					web = w.home
				}
				f := w.add("alpha", "10.0.0.1", web, true)
				f.webKind = kind
				w.store.edit("alpha", func(s *core.Silo) { s.Spec.Web.Kind = kind })
				r := w.run(slow, hour)
				r.phase("alpha", core.Running)
				if err := r.m.BrowserStart(bg, "alpha"); err != nil {
					t.Fatal(err)
				}
				hold := make(chan struct{})
				free := sync.OnceFunc(func() { close(hold) })
				t.Cleanup(free)
				var asked atomic.Int32
				begin := len(w.log())
				w.with(func() {
					if !stored {
						w.home = "10.0.0.77"
					}
					f.torrentIP = w.home
					f.onAsk = func(port string) {
						if port == "3128" {
							asked.Add(1)
							<-hold
						}
					}
				})
				done := make(chan error, 1)
				go func() { done <- r.m.CheckNow(bg, "alpha") }()
				eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
				calls := w.log()[begin:]
				if cut, stop := slices.Index(calls, "vpn-stopped alpha"), slices.Index(calls, "torrent-stop alpha"); cut < 0 || cut > stop {
					t.Errorf("VPN cut at %d, torrents stopped at %d", cut, stop)
				}
				if r.m.WebAllowed("alpha") {
					t.Error("the website is still allowed")
				}
				if kind == spec.WebHome {
					eventually(t, "the web question", func() bool { return asked.Load() == 1 })
					if s, _ := r.m.State("alpha"); s.Phase != core.Checking {
						t.Error("the check is not over yet:", s.Phase)
					}
					free()
				}
				if err := <-done; err != nil {
					t.Error(err)
				}
				r.phase("alpha", core.Blocked)
				s, _ := r.m.State("alpha")
				if c := check(s, "not_home"); c == nil || c.OK || c.Detail != "Torrents would use your home address." {
					t.Errorf("%+v", c)
				}
				eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "Torrents would use your home address.") == 1 })
				if kind == spec.WebVPN {
					// Its website shares the tunnel: nothing to ask, and the browser must go
					// before the VPN comes back.
					if asked.Load() != 0 {
						t.Error("the web question was asked through a tunnel that was cut")
					}
					if w.count("browser-stop alpha") == 0 {
						t.Error("the browser stays open")
					}
				}
				// All is well again: it comes back by itself.
				w.with(func() { f.torrentIP, f.onAsk = "10.0.0.1", nil })
				if kind == spec.WebVPN {
					r.m.CheckNow(bg, "alpha")
					r.phase("alpha", core.Running)
				}
			})
		}
	}
}

// A new torrent address is compared first, and the sites are not asked at the
// same moment.
func TestNewTorrentAddressIsComparedFirst(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	type step struct {
		what string
		at   time.Time
	}
	var mu sync.Mutex
	var steps []step
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, step{what, time.Now()})
	}
	r := w.run(slow, hour, func(o *Options) {
		o.HomeGap = 100 * time.Millisecond
		old := o.HomeLookup
		o.HomeLookup = func(ctx context.Context) (string, error) { note("home"); return old(ctx) }
	})
	r.phase("alpha", core.Running)
	time.Sleep(160 * time.Millisecond) // long after the last lookup
	steps = nil
	w.with(func() { f.torrentIP, f.onAsk = "10.0.0.3", note })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Running)
	var order []string
	for i, s := range steps {
		order = append(order, s.what)
		if i > 0 && s.at.Sub(steps[i-1].at) < 45*time.Millisecond {
			t.Errorf("%s only %v after %s", s.what, s.at.Sub(steps[i-1].at), steps[i-1].what)
		}
	}
	if !slices.Equal(order, []string{"3130", "home", "3128"}) {
		t.Error(order)
	}
	// One exit for both needs one lookup.
	steps = nil
	w.with(func() { f.torrentIP, f.webIP = "10.0.0.4", "10.0.0.4" })
	r.m.CheckNow(bg, "alpha")
	order = nil
	for _, s := range steps {
		order = append(order, s.what)
	}
	if !slices.Equal(order, []string{"3130", "home", "3128"}) {
		t.Error(order)
	}
}

// Each try can take minutes. Together they must not look like a check that hangs.
func TestSlowTriesAreNotStuck(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "", true)
	f.onAsk = func(port string) {
		if port == "3128" {
			time.Sleep(150 * time.Millisecond)
		}
	}
	r := w.run(slow, hour, func(o *Options) { o.WatchEvery, o.HangLimit = 10*time.Millisecond, 500*time.Millisecond })
	r.phase("alpha", core.Blocked)
	if w.asked("alpha") < 10 {
		t.Error("too few tries to prove anything")
	}
	if n := w.store.count("alpha", "alarm", "stuck"); n != 0 {
		t.Error("the checks were taken for stuck")
	}
}

// One site must never see both the home address and the exits.
func TestOneSiteForBoth(t *testing.T) {
	for _, c := range []struct {
		home, silos, fixed string
		test, same         bool
	}{
		{"", "checkip.amazonaws.com", "", false, true},
		{"", "CheckIP.Amazonaws.com.", "", false, true},
		{" API.ipify.org. ", "api.ipify.org", "", false, true},
		{"api.ipify.org/", "api.ipify.org", "", false, true},
		{"", "api.ipify.org", "", false, false},
		{"ip.example", "checkip.amazonaws.com", "", false, false},
		{"", "checkip.amazonaws.com", "", true, false}, // tests have one pretend site
		{"api.ipify.org", "api.ipify.org", "203.0.113.7", false, false},
	} {
		cfg := &helper.PublicConfig{EchoHost: c.silos, TestMode: c.test}
		var dials atomic.Int32
		m := New(newStore(), helperFunc(func(string) (*helper.Response, error) { return &helper.Response{Config: cfg}, nil }), Options{HomeEcho: c.home, HomeIP: c.fixed, HomeGap: -1,
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("no network here")
			}})
		_, err := m.home.get(bg, 0)
		if !c.same {
			if err != nil && strings.Contains(err.Error(), "same site") {
				t.Errorf("%+v: %v", c, err)
			}
			if c.fixed == "" && dials.Load() != 1 {
				t.Errorf("%+v: the site was not asked", c)
			}
			if c.fixed != "" && m.HomeIP() != c.fixed {
				t.Errorf("%+v: %s", c, m.HomeIP())
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "TIM_HOME_ECHO_HOST") || dials.Load() != 0 {
			t.Errorf("%+v: %v, %d dials", c, err, dials.Load())
		}
		// Also if it was learned before the settings changed.
		m.home.ip, m.home.at = "203.0.113.7", time.Now()
		if ip, err := m.home.get(bg, time.Hour); err == nil || m.HomeIP() != "" {
			t.Errorf("%+v: %q %v %q", c, ip, err, m.HomeIP())
		}
		v := m.checkAddresses(bg, cfg, &spec.Silo{Slug: "alpha", GateKey: "k"}, "", 1, nil)
		if i := slices.IndexFunc(v.checks, func(c core.Check) bool { return c.Name == "not_home" }); i < 0 || v.checks[i].OK || !strings.Contains(v.checks[i].Detail, "same site") {
			t.Errorf("%+v: %v", c, v.checks)
		}
	}
}

// A person has to see why the home address is not known. No secret may be in it.
func TestReasonOfAFailedHomeLookup(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.homeE = errors.New("asking https://me:hunter2@ip.example/secret failed: no route")
	r := w.run(slow)
	r.phase("alpha", core.Blocked)
	s, _ := r.m.State("alpha")
	c := check(s, "not_home")
	if c == nil || c.OK || !strings.Contains(c.Detail, "no route") || strings.Contains(c.Detail, "hunter2") || strings.Contains(c.Detail, "/secret") {
		t.Errorf("%+v", c)
	}
	// Asked directly, so nothing about gates and exits.
	s502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer s502.Close()
	m := New(newStore(), w, Options{Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", s502.Listener.Addr().String())
	}})
	if _, err := m.home.get(bg, 0); err == nil || err.Error() != "the address site answered 502" {
		t.Error(err)
	}
	// A name that is no name.
	cfg := &helper.PublicConfig{EchoHost: "silos.example"}
	m = New(newStore(), helperFunc(func(string) (*helper.Response, error) { return &helper.Response{Config: cfg}, nil }), Options{HomeEcho: "me:hun ter2@ip.example", HomeGap: -1})
	if _, err := m.home.get(bg, 0); err == nil || !strings.Contains(err.Error(), "not valid") || strings.Contains(err.Error(), "ter2") {
		t.Error(err)
	}
}

// forgetConfig makes the manager ask the helper for its settings again.
func (m *Manager) forgetConfig() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfgAt = time.Time{}
}

func (w *world) lastSites(slug string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.silos[slug].sites
	return slices.Clone(s[max(0, len(s)-2):])
}

// The helper has a new address site, and the gate still lets through the old one
// only. That is no leak, so no alarm.
func TestNewAddressSite(t *testing.T) {
	quiet := func(t *testing.T, r *rig, networks int) {
		t.Helper()
		r.phase("alpha", core.Running)
		if n := r.store.count("", "alarm", ""); n != 0 {
			es, _ := r.store.ListEvents(nil, "", 0)
			t.Errorf("%d alarms: %v", n, es)
		}
		if n := r.count("network alpha"); n != networks {
			t.Errorf("started %d times", n)
		}
	}
	t.Run("running", func(t *testing.T) {
		w := newWorld(t)
		w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		w.add("beta", "10.0.0.3", "10.0.0.4", true)
		r := w.run(slow, hour)
		r.phase("alpha", core.Running)
		r.phase("beta", core.Running)
		begin := len(w.log())
		w.with(func() { w.echo = "new.example" })
		r.m.CheckNow(bg, "alpha") // not heard of it yet
		quiet(t, r, 1)
		r.m.forgetConfig()
		r.m.CheckNow(bg, "alpha")
		quiet(t, r, 2)
		if s := w.lastSites("alpha"); !slices.Equal(s, []string{"new.example", "new.example"}) {
			t.Error(s)
		}
		var order []string
		for _, c := range w.log()[begin:] {
			if !strings.HasPrefix(c, "status") {
				order = append(order, c)
			}
		}
		if !slices.Equal(order, []string{"torrent-stop alpha", "network alpha", "torrent-start alpha"}) {
			t.Error(order)
		}
		if w.store.count("alpha", "info", "was changed") != 1 || !r.m.WebAllowed("alpha") {
			t.Error("no word about it, or the website stays closed")
		}
		r.m.CheckNow(bg, "alpha") // only once
		quiet(t, r, 2)
		// beta hears of it because of alpha.
		r.m.CheckNow(bg, "beta")
		r.phase("beta", core.Running)
		if s := w.lastSites("beta"); !slices.Equal(s, []string{"new.example", "new.example"}) {
			t.Error(s)
		}
		quiet(t, r, 2)
	})
	// The start uses what the new gate has, not what the helper said earlier.
	t.Run("just before a start", func(t *testing.T) {
		w := newWorld(t)
		w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		r := w.run(slow, hour)
		r.phase("alpha", core.Running)
		r.m.Stop(bg, "alpha")
		w.with(func() { w.echo = "new.example" })
		r.start("alpha")
		quiet(t, r, 2)
	})
	// Another silo asks the helper in the middle of this silo's check.
	t.Run("during a check", func(t *testing.T) {
		w := newWorld(t)
		f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		r := w.run(slow, hour)
		r.phase("alpha", core.Running)
		w.with(func() {
			f.onAsk = func(string) { // at the torrent question, so the web question comes later
				w.with(func() { w.echo = "new.example" })
				r.m.configAt(bg, 0)
			}
		})
		r.m.CheckNow(bg, "alpha")
		quiet(t, r, 1)
		if s := w.lastSites("alpha"); !slices.Equal(s, []string{"echo.example", "echo.example"}) {
			t.Error(s)
		}
		r.m.CheckNow(bg, "alpha")
		quiet(t, r, 2)
	})
	// Without the helper's settings it is not known which site to ask.
	t.Run("not known", func(t *testing.T) {
		w := newWorld(t)
		w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		w.noConfig = true
		r := w.run(slow, hour)
		r.phase("alpha", core.Failed)
		if s, _ := r.m.State("alpha"); !strings.Contains(s.Reason, "settings") || w.asked("alpha") != 0 {
			t.Error(s.Reason, w.asked("alpha"))
		}
		w.with(func() { w.noConfig = false })
		r.m.CheckNow(bg, "alpha")
		quiet(t, r, 2)
	})
	// A leak at the same time is still a leak.
	t.Run("with a leak", func(t *testing.T) {
		w := newWorld(t)
		f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		r := w.run(slow, hour)
		r.phase("alpha", core.Running)
		w.with(func() { w.echo, f.torrentIP = "new.example", w.home })
		r.m.forgetConfig()
		r.m.CheckNow(bg, "alpha")
		r.phase("alpha", core.Blocked)
		eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
		eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "Blocked") == 1 })
	})
	// The pull-the-plug test asks the site of the gate too.
	t.Run("plug test", func(t *testing.T) {
		w := newWorld(t)
		w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		r := w.run(slow, hour)
		r.phase("alpha", core.Running)
		w.with(func() { w.echo = "new.example" })
		r.m.configAt(bg, 0)
		p, err := r.m.PlugTest(bg, "alpha")
		if err != nil || !p.OK {
			t.Error(p, err)
		}
		quiet(t, r, 2)
	})
}
