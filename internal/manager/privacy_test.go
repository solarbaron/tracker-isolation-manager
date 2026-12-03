package manager

import (
	"context"
	"errors"
	"io"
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

type helperFunc func(action string) (*helper.Response, error)

func (f helperFunc) Call(_ context.Context, action string, _ helper.Request) (*helper.Response, error) {
	return f(action)
}

// The site that learns the home address must not be the one that learns the exits.
func TestHomeIsAskedAtAnotherSite(t *testing.T) {
	for _, c := range []struct {
		echo     string
		test     bool
		url, dns string
	}{
		{"", false, "https://checkip.amazonaws.com/", "checkip.amazonaws.com:443"},
		{" ip.example ", false, "https://ip.example/", "ip.example:443"},
		{"", true, "http://silos.example/ip", "silos.example:80"},
		{"ip.example", true, "http://ip.example/ip", "ip.example:80"},
	} {
		cfg := &helper.PublicConfig{EchoHost: "silos.example", TestMode: c.test}
		var mu sync.Mutex
		var dialed []string
		m := New(newStore(), helperFunc(func(string) (*helper.Response, error) { return &helper.Response{Config: cfg}, nil }), Options{HomeEcho: c.echo, HomeGap: -1,
			Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				mu.Lock()
				defer mu.Unlock()
				dialed = append(dialed, addr)
				return nil, errors.New("no network here")
			}})
		if got := m.homeURL(cfg); got != c.url {
			t.Errorf("%q test=%v: %s", c.echo, c.test, got)
		}
		if _, err := m.home.get(bg, 0); err == nil {
			t.Error("an address out of nowhere")
		}
		if !slices.Equal(dialed, []string{c.dns}) {
			t.Errorf("%q test=%v: asked %v", c.echo, c.test, dialed)
		}
		// The silos keep their site.
		dialed = nil
		m.torrentAddress(bg, nil, &spec.Silo{Slug: "alpha", GateKey: "k"})
		if !slices.Equal(dialed, []string{"tim-alpha-gate:3130"}) || !strings.Contains(echoURL(cfg), "silos.example") {
			t.Error(dialed)
		}
	}
}

func TestHomeAnswer(t *testing.T) {
	answer := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) }))
	defer s.Close()
	m := New(newStore(), helperFunc(func(string) (*helper.Response, error) {
		return &helper.Response{Config: &helper.PublicConfig{EchoHost: "silos.example", TestMode: true}}, nil
	}), Options{HomeEcho: "ip.example", Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", s.Listener.Addr().String())
	}})
	for in, want := range map[string]string{"198.51.100.7\n": "198.51.100.7", "198.51.100.7, 10.0.0.1\n": "", "2001:db8::1\n": "", "<html>\n": "", "": ""} {
		answer = in
		if got, err := m.askAddress(bg, nil, nil); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// lookups counts home lookups and notes when the last one was over.
type lookups struct {
	n    atomic.Int32
	last atomic.Int64
}

func (l *lookups) on(o *Options) {
	old := o.HomeLookup
	o.HomeLookup = func(ctx context.Context) (string, error) {
		defer func() { l.n.Add(1); l.last.Store(time.Now().UnixNano()) }()
		return old(ctx)
	}
}

// Checks use what is known. The home site is not asked whenever a silo is.
func TestChecksUseTheStoredHomeAddress(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	var l lookups
	r := w.run(slow, l.on, func(o *Options) { o.HomeMaxAge = time.Hour })
	r.phase("alpha", core.Running)
	before := l.n.Load() // one at our start, one because the exits were new
	for range 5 {
		r.m.CheckNow(bg, "alpha")
	}
	if n := l.n.Load(); n != before || w.asked("alpha") < 10 {
		t.Errorf("%d lookups for %d questions", n-before, w.asked("alpha"))
	}
	r.phase("alpha", core.Running)
}

// A home address that is too old counts as unknown: look first, wait, then ask.
func TestHomeLookupAndQuestionsAreApart(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	var l lookups
	r := w.run(slow, l.on, func(o *Options) {
		o.HomeMaxAge, o.HomeGap = time.Millisecond, 200*time.Millisecond
	})
	r.phase("alpha", core.Stopped)
	eventually(t, "the lookup at our start", func() bool { return l.n.Load() == 1 })
	time.Sleep(5 * time.Millisecond)
	var gap atomic.Int64
	w.with(func() {
		f.onAsk = func(port string) {
			if port == "3130" {
				gap.CompareAndSwap(0, time.Now().UnixNano()-l.last.Load())
			}
		}
	})
	r.start("alpha")
	r.phase("alpha", core.Running)
	if l.n.Load() < 2 {
		t.Error("an old address was used")
	}
	if g := time.Duration(gap.Load()); g < 100*time.Millisecond || g > 2*time.Second {
		t.Errorf("asked %v after the home lookup", g)
	}
	// Also if it was not this check that looked.
	gap.Store(0)
	r.m.home.get(bg, 0)
	r.m.CheckNow(bg, "alpha")
	if g := time.Duration(gap.Load()); g < 100*time.Millisecond {
		t.Errorf("asked %v after somebody else's home lookup", g)
	}
}

func TestHomeStaysUnknown(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.homeE = errors.New("no answer")
	r := w.run(slow)
	r.phase("alpha", core.Blocked)
	if s, _ := r.m.State("alpha"); check(s, "not_home") == nil || check(s, "not_home").OK {
		t.Error(s.Checks)
	}
	if w.count("torrent-start alpha") != 0 {
		t.Error("torrents were started")
	}
}

// The stored home address can be minutes old. If the home address changed and
// the VPN leaks at the same time, the leak shows the new one.
func TestLeakRightAfterTheHomeAddressChanged(t *testing.T) {
	for _, part := range []string{"torrents", "website"} {
		t.Run(part, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
			// Only the leaking address is a new one.
			w.store.PutSetting(nil, bookKey, map[string]owner{"10.0.0.1": {Slug: "alpha", At: time.Now(), Compared: true}, "10.0.0.2": {Slug: "alpha", At: time.Now(), Compared: true}})
			var l lookups
			r := w.run(slow, l.on, func(o *Options) { o.HomeMaxAge = time.Hour })
			eventually(t, "the lookup at our start", func() bool { return l.n.Load() == 1 && r.m.HomeIP() != "" })
			w.with(func() {
				w.home = "10.0.0.77"
				if part == "torrents" {
					f.torrentIP = w.home
				} else {
					f.webIP = w.home // the first time, so nothing is pinned yet
				}
			})
			r.start("alpha")
			r.phase("alpha", core.Blocked)
			if s, _ := r.m.State("alpha"); check(s, "not_home").OK {
				t.Error(s.Checks)
			}
			if w.count("torrent-start alpha") != 0 {
				t.Error("torrents were started")
			}
		})
	}
	// The same while it runs.
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow, func(o *Options) { o.HomeMaxAge = time.Hour })
	r.phase("alpha", core.Running)
	w.with(func() { w.home, f.torrentIP = "10.0.0.77", "10.0.0.77" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
}

// The torrent and the web question are not asked in the same moment.
func TestQuestionsOneAfterTheOther(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	var mu sync.Mutex
	open, most := 0, 0
	var gaps []time.Duration
	var last time.Time
	f.onAsk = func(port string) {
		mu.Lock()
		if port == "3128" {
			gaps = append(gaps, time.Since(last))
		}
		open++
		most = max(most, open)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		open--
		last = time.Now()
		mu.Unlock()
	}
	r := w.run(slow, func(o *Options) { o.AskGap = 60 * time.Millisecond })
	r.phase("alpha", core.Running)
	for range 14 {
		r.m.CheckNow(bg, "alpha")
	}
	mu.Lock()
	defer mu.Unlock()
	if most != 1 {
		t.Errorf("%d questions at once", most)
	}
	if hi := slices.Max(gaps); hi < 15*time.Millisecond { // all 15 in the first quarter: never by chance
		t.Errorf("no pause: %v", gaps)
	}
}

// Asking one after the other must not let torrents run longer on a dead exit.
func TestTorrentsStopBeforeTheSecondQuestion(t *testing.T) {
	for name, spoil := range map[string]func(w *world, f *fakeSilo){
		"exit down":    func(_ *world, f *fakeSilo) { f.torrentIP = "" },
		"home unknown": func(w *world, _ *fakeSilo) { w.homeE = errors.New("no answer") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
			r := w.run(slow, func(o *Options) { o.HomeMaxAge = time.Millisecond })
			r.phase("alpha", core.Running)
			time.Sleep(3 * time.Millisecond) // what is known about home is too old now
			hold := make(chan struct{})
			w.with(func() {
				spoil(w, f)
				f.onAsk = func(port string) {
					if port == "3128" {
						<-hold
					}
				}
			})
			done := make(chan error, 1)
			go func() { done <- r.m.CheckNow(bg, "alpha") }()
			eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
			if s, _ := r.m.State("alpha"); s.Phase == core.Running || s.Phase == core.Blocked {
				t.Error("the check is not over yet:", s.Phase)
			}
			close(hold)
			if err := <-done; err != nil {
				t.Error(err)
			}
			r.phase("alpha", core.Blocked)
			eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "Blocked") == 1 })
		})
	}
}

// A new home address: silos are checked again at different moments, except the
// one that uses it.
func TestHomeChangeIsSpread(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.add("beta", "10.0.0.3", "10.0.0.4", true)
	g := w.add("gamma", "10.0.0.5", "10.0.0.6", true)
	r := w.run(slow, func(o *Options) { o.RecheckSpread = time.Hour })
	for _, s := range []string{"alpha", "beta", "gamma"} {
		r.phase(s, core.Running)
	}
	// gamma is in the middle of a check that hangs.
	hold := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(hold) }))
	busy := make(chan struct{})
	w.with(func() { g.onAsk = func(string) { busy <- struct{}{}; <-hold } })
	go r.m.CheckNow(bg, "gamma")
	<-busy
	w.with(func() { g.onAsk = nil })
	asked := w.asked("beta")
	other := w.asked("alpha")

	w.with(func() { w.home = "10.0.0.5" })
	begin := time.Now()
	r.m.home.get(bg, 0)
	r.phase("gamma", core.Blocked)
	eventually(t, "torrents stopped", func() bool { return !w.up("gamma") })
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	if r.m.WebAllowed("gamma") {
		t.Error("the website is still allowed")
	}
	// By its web address too.
	w.with(func() { w.home = "10.0.0.2" })
	r.m.home.get(bg, 0)
	r.phase("alpha", core.Blocked)
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
	time.Sleep(250 * time.Millisecond) // a look that is due comes within 100 ms
	if w.asked("alpha") != other {
		t.Error("the silo was asked right after the home lookup")
	}
	r.m.settle("beta")
	r.phase("beta", core.Running)
	if w.asked("beta") != asked {
		t.Error("the other silo was asked right after the home lookup")
	}
	r.stop()

	// With a short spread the other silo is checked again by itself.
	r = w.run(slow, func(o *Options) { o.RecheckSpread = 50 * time.Millisecond })
	r.phase("beta", core.Running)
	asked = w.asked("beta")
	w.with(func() { w.home = "10.0.0.99" })
	r.m.home.get(bg, 0)
	eventually(t, "checked again", func() bool { return w.asked("beta") > asked })
}

// The website of this silo may use the home address, its torrents may not.
func TestHomeChangeWithHomeWebsite(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.9.9.9", false)
	f.webKind = spec.WebHome
	w.store.edit("alpha", func(s *core.Silo) { s.Spec.Web.Kind = spec.WebHome })
	r := w.run(slow, func(o *Options) { o.HomeMaxAge, o.RecheckSpread = time.Hour, time.Hour })
	r.start("alpha")
	r.phase("alpha", core.Running)
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	// The home address must not count as a known exit, or a leak later on would
	// not be noticed until the next home lookup.
	if r.m.book.knows(bg, "alpha", "10.9.9.9") || !r.m.book.knows(bg, "alpha", "10.0.0.1") {
		t.Error("the book holds the wrong addresses")
	}
	w.with(func() { w.home = "10.0.0.50" })
	r.m.home.get(bg, 0)
	w.with(func() { w.home = "10.9.9.9" }) // back, so its website is on the home address again
	r.m.home.get(bg, 0)
	r.m.settle("alpha")
	r.phase("alpha", core.Running)
	// Home moves on to an address that shows up at the torrents.
	w.with(func() { w.home, f.torrentIP = "10.9.9.8", "10.9.9.8" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Blocked)
}

// All silos at once after a restart of this computer would show that they
// belong together. Stopping what was left running never waits.
func TestStartsAreSpread(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	for _, p := range []string{"qbit", "vpn", "gate"} {
		f.parts[p] = helper.PartState{State: "running"}
	}
	f.status = "running"
	r := w.run(func(o *Options) { o.StartSpread = time.Hour })
	eventually(t, "stopped", func() bool { return !w.up("alpha") })
	time.Sleep(150 * time.Millisecond)
	if n := w.count("network alpha"); n != 0 || w.asked("alpha") != 0 {
		t.Fatal("started at once")
	}
	r.phase("alpha", core.Starting)
	// Meanwhile nobody else may start its torrents.
	w.with(func() { f.parts["qbit"] = helper.PartState{State: "running"} })
	eventually(t, "stopped", func() bool { return !w.up("alpha") })
	// A person does not have to wait.
	r.start("alpha")
	r.phase("alpha", core.Running)
	r.stop()

	r = w.run(slow, func(o *Options) { o.StartSpread = 300 * time.Millisecond })
	r.phase("alpha", core.Running) // by itself
	r.stop()
	// Saving a name or a limit in the meantime does not end the wait.
	r = w.run(slow, func(o *Options) { o.StartSpread = time.Hour })
	eventually(t, "stopped", func() bool { return !w.up("alpha") })
	n := w.count("network alpha")
	r.m.Update(bg, "alpha", setLimits(4, 4))
	r.m.Apply(bg, "alpha")
	r.m.settle("alpha")
	if w.count("network alpha") != n {
		t.Error("started early")
	}
}

// The random moment of a check must count, also between two looks at the containers.
func TestChecksDoNotWaitForTheNextLook(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow, func(o *Options) {
		o.CheckEvery, o.QuickEvery, o.QuickFor = 120*time.Millisecond, 120*time.Millisecond, time.Nanosecond
	})
	r.phase("alpha", core.Running)
	n := w.asked("alpha")
	eventually(t, "checks", func() bool { return w.asked("alpha") >= n+6 })
}

func TestRandomLengths(t *testing.T) {
	lo, hi := time.Hour, time.Duration(0)
	for range 2000 {
		d := around(100 * time.Second)
		lo, hi = min(lo, d), max(hi, d)
	}
	if lo < 80*time.Second || lo > 84*time.Second || hi > 120*time.Second || hi < 116*time.Second {
		t.Error(lo, hi)
	}
	if random(0) != 0 || random(-1) != 0 || random(time.Second) >= time.Second {
		t.Error("random")
	}
	var o Options
	o.defaults()
	if o.HomeGap != 4*time.Second || o.AskGap != 3*time.Second || o.StartSpread != 45*time.Second || o.RecheckSpread != time.Minute {
		t.Error(o.HomeGap, o.AskGap, o.StartSpread, o.RecheckSpread)
	}
	if o.HomeMaxAge != 15*time.Minute || o.HomeEvery != 10*time.Minute {
		t.Error(o.HomeMaxAge, o.HomeEvery)
	}
	m := New(newStore(), nil, Options{})
	for range 200 {
		if d := m.homeGap(); d < 2*time.Second || d > 6*time.Second {
			t.Fatal(d)
		}
	}
	m = New(newStore(), nil, Options{HomeGap: -1, AskGap: -1, StartSpread: -1, RecheckSpread: -1})
	if m.homeGap() != 0 || m.o.AskGap != -1 || m.o.StartSpread != -1 || m.o.RecheckSpread != -1 {
		t.Error("negative must mean no pause")
	}
}

// Names of containers are never completed with the home network's domain.
func TestGateNamesStayInside(t *testing.T) {
	m := New(newStore(), nil, Options{})
	m.dialer.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no network here") }}
	for in, want := range map[string]string{"tim-alpha-gate:3130": "tim-alpha-gate.", "checkip.amazonaws.com:443": "checkip.amazonaws.com"} {
		_, err := m.dial(bg, "tcp", in)
		var d *net.DNSError
		if !errors.As(err, &d) || d.Name != want {
			t.Errorf("%s: %v", in, err)
		}
	}
}

// A gate that is not there is not dialed while waiting for the VPN.
func TestNoLookupsForAGateThatIsGone(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	var dials atomic.Int32
	o := w.options()
	o.VPNWait = 30 * time.Millisecond
	o.Dial = func(ctx context.Context, n, a string) (net.Conn, error) { dials.Add(1); return w.Dial(ctx, n, a) }
	m := New(w.store, w, o)
	s := testSpec("alpha")
	for _, st := range []string{"", "exited", "created"} {
		w.with(func() { f.parts["gate"] = helper.PartState{State: st} })
		if err := m.waitVPN(bg, &s); err == nil || dials.Load() != 0 {
			t.Errorf("%q: %v, %d dials", st, err, dials.Load())
		}
	}
	w.with(func() { f.parts["gate"], f.status = helper.PartState{State: "running"}, "running" })
	if err := m.waitVPN(bg, &s); err != nil || dials.Load() != 1 {
		t.Error(err, dials.Load())
	}
	// The helper may be away for a moment. Then it is simply tried.
	w.with(func() { f.fail["status"] = errors.New("boom") })
	if err := m.waitVPN(bg, &s); err != nil {
		t.Error(err)
	}
}

func TestRunning(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	if r.m.Running("alpha") || r.m.Running("nobody") {
		t.Error("not running yet")
	}
	r.start("alpha")
	r.phase("alpha", core.Running)
	if !r.m.Running("alpha") {
		t.Error("running")
	}
	w.with(func() { f.torrentIP = "" })
	r.m.CheckNow(bg, "alpha")
	if r.m.Running("alpha") {
		t.Error("blocked")
	}
	r.m.mu.Lock()
	n := len(r.m.silos)
	r.m.mu.Unlock()
	if n != 1 {
		t.Error("asking made a silo")
	}
}
