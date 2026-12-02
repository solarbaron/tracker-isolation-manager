package manager

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/probe"
	"tim/internal/spec"
)

func plugWorld(t *testing.T) (*world, *fakeSilo, *rig) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
	r.phase("alpha", core.Running)
	return w, f, r
}

func detail(p core.PlugTest, name string) *core.Check {
	i := slices.IndexFunc(p.Details, func(c core.Check) bool { return c.Name == name })
	if i < 0 {
		return nil
	}
	return &p.Details[i]
}

func TestPlugTestPasses(t *testing.T) {
	w, _, r := plugWorld(t)
	from := len(w.log())
	p, err := r.m.PlugTest(bg, "alpha")
	if err != nil || !p.OK {
		t.Fatal(err, p)
	}
	var order []string
	for _, c := range w.log()[from:] {
		if !strings.HasPrefix(c, "status") {
			order = append(order, strings.TrimSuffix(c, " alpha"))
		}
	}
	want := []string{"torrent-stop", "probe", "probe", "vpn-stopped", "probe", "vpn-running", "network", "torrent-start"}
	if !slices.Equal(order, want) {
		t.Errorf("got %v", order)
	}
	if want := []string{"torrent-tunnel-up", "browser", "torrent"}; !slices.Equal(w.parts, want) {
		t.Errorf("probes %v", w.parts)
	}
	for _, n := range []string{"probe_tunnel_up", "probe_browser", "vpn_stopped", "probe_tunnel_down", "torrent_exit_dead", "web_exit_dead", "vpn_restarted", "torrent_ip", "unique_ip", "back"} {
		if c := detail(p, n); c == nil || !c.OK {
			t.Errorf("%s: %+v", n, c)
		}
	}
	r.phase("alpha", core.Running)
	// Kept across restarts.
	r.stop()
	r = w.run()
	r.phase("alpha", core.Running)
	if s, _ := r.m.State("alpha"); s.PlugTest == nil || !s.PlugTest.OK {
		t.Error("the result was lost")
	}
}

func TestPlugTestFindsALeak(t *testing.T) {
	for name, leak := range map[string]func(*fakeSilo){
		"around the tunnel": func(f *fakeSilo) {
			f.probes["torrent-tunnel-up"] = probe.Result{Tried: 5, Escapes: []string{"from eth0 tcp 1.1.1.1:443"}}
		},
		"browser":       func(f *fakeSilo) { f.probes["browser"] = probe.Result{Tried: 5, Escapes: []string{"default tcp"}} },
		"with VPN off":  func(f *fakeSilo) { f.probes["torrent"] = probe.Result{Tried: 5, Escapes: []string{"name lookup"}} },
		"website alive": func(f *fakeSilo) { f.leakyWeb = true },
	} {
		t.Run(name, func(t *testing.T) {
			w, f, r := plugWorld(t)
			w.with(func() { leak(f) })
			p, err := r.m.PlugTest(bg, "alpha")
			if err != nil || p.OK {
				t.Fatal(err, p)
			}
			r.phase("alpha", core.Blocked)
			if w.up("alpha") {
				t.Error("torrents came back after a proven leak")
			}
			if w.count("vpn-running alpha") == 0 {
				t.Error("the VPN was left off")
			}
			if w.store.count("alpha", "alarm", "pull-the-plug test failed") != 1 {
				t.Error("no alarm")
			}
			if r.m.WebAllowed("alpha") {
				t.Error("website allowed after a leak")
			}
			// Still blocked after a check and after a restart, until a test passes.
			r.m.CheckNow(bg, "alpha")
			r.phase("alpha", core.Blocked)
			r.stop()
			r = w.run()
			r.phase("alpha", core.Blocked)
			w.with(func() { clear(f.probes); f.leakyWeb = false })
			if p, err := r.m.PlugTest(bg, "alpha"); err != nil || !p.OK {
				t.Fatal(err, p)
			}
			r.phase("alpha", core.Running)
		})
	}
}

// A test that could not be carried out fails, but proves no leak.
func TestPlugTestInconclusive(t *testing.T) {
	for name, c := range map[string]struct {
		detail string
		spoil  func(*fakeSilo)
	}{
		"probe fails":        {"probe_tunnel_up", func(f *fakeSilo) { f.fail["probe"] = errors.New("no image") }},
		"probe did nothing":  {"probe_browser", func(f *fakeSilo) { f.probes["browser"] = probe.Result{} }},
		"VPN will not stop":  {"vpn_stopped", func(f *fakeSilo) { f.stuckVPN = true }},
		"gate cannot answer": {"torrent_exit_dead", func(f *fakeSilo) {}},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, r := plugWorld(t)
			if c.detail == "vpn_stopped" {
				// Not the 20 seconds of real life.
				r.m.o.VPNPoll = time.Millisecond
			}
			w.with(func() { c.spoil(f) })
			if c.detail == "torrent_exit_dead" {
				// The gate is cut off during the last probe, and back soon after.
				w.with(func() {
					f.before["probe"] = func() {
						w.mu.Lock()
						defer w.mu.Unlock()
						if f.status == "stopped" {
							f.gateGone = true
							time.AfterFunc(100*time.Millisecond, func() { w.with(func() { f.gateGone = false }) })
						}
					}
				})
			}
			p, err := r.m.PlugTest(bg, "alpha")
			if err != nil || p.OK {
				t.Fatal(err, p)
			}
			if d := detail(p, c.detail); d == nil || d.OK {
				t.Errorf("%+v", p.Details)
			}
			r.phase("alpha", core.Running) // checks passed, so it may run
		})
	}
}

func TestPlugTestRefusals(t *testing.T) {
	w, f, r := plugWorld(t)
	f.q.with(func() { f.q.list = []core.Torrent{{Hash: "a", Progress: 0.5, State: "stalledDL"}} })
	if _, err := r.m.PlugTest(bg, "alpha"); err == nil || !strings.Contains(err.Error(), "downloading") {
		t.Error(err)
	}
	f.q.with(func() { f.q.list[0].State = "stoppedDL"; f.q.err["list"] = errors.New("x") })
	if _, err := r.m.PlugTest(bg, "alpha"); err == nil {
		t.Error("it could not know whether a download is going on")
	}
	if !w.up("alpha") || w.count("vpn-stopped alpha") != 0 {
		t.Error("a refused test changed something")
	}
	f.q.with(func() { delete(f.q.err, "list"); f.q.trackers["a"] = []string{"https://alpha.example/"} })
	if p, err := r.m.PlugTest(bg, "alpha"); err != nil || !p.OK {
		t.Error(err, p)
	}
	r.m.Stop(bg, "alpha")
	if _, err := r.m.PlugTest(bg, "alpha"); err == nil {
		t.Error("a test of a stopped silo")
	}
	if _, err := r.m.PlugTest(bg, "nobody"); !errors.Is(err, core.ErrNotFound) {
		t.Error(err)
	}
}

func TestPlugTestChecksFailAfterwards(t *testing.T) {
	w, f, r := plugWorld(t)
	w.with(func() {
		f.before["probe"] = func() { w.with(func() { f.torrentIP = w.home }) } // comes back somewhere else
	})
	p, err := r.m.PlugTest(bg, "alpha")
	if err != nil || p.OK {
		t.Fatal(err, p)
	}
	if w.up("alpha") {
		t.Error("torrents came back without passed checks")
	}
	if c := detail(p, "not_home"); c == nil || c.OK {
		t.Errorf("%+v", p.Details)
	}
}

func TestStopDuringPlugTest(t *testing.T) {
	w, f, r := plugWorld(t)
	w.with(func() { f.hold["probe"] = make(chan struct{}) })
	res := make(chan error, 1)
	go func() { _, err := r.m.PlugTest(bg, "alpha"); res <- err }()
	eventually(t, "probing", func() bool { return w.count("probe alpha") == 1 })
	if err := r.m.Stop(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := <-res; err == nil {
		t.Error("an interrupted test has no result")
	}
	if w.count("vpn-running alpha") == 0 {
		t.Error("the VPN was not switched on again")
	}
	if w.up("alpha") {
		t.Error("torrents run")
	}
	r.phase("alpha", core.Stopped)
}

func TestPlugTestCallerLeaves(t *testing.T) {
	_, f, r := plugWorld(t)
	_ = f
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := r.m.PlugTest(ctx, "alpha"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	eventually(t, "recorded all the same", func() bool { s, _ := r.m.State("alpha"); return s.PlugTest != nil && s.PlugTest.OK })
	r.phase("alpha", core.Running)
}

func TestPlugTestWithProxy(t *testing.T) {
	for _, via := range []bool{false, true} {
		w := newWorld(t)
		f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
		w.store.edit("alpha", func(s *core.Silo) {
			s.Spec.Web = spec.WebExit{Kind: spec.WebProxy, ProxyURL: "socks5://u:p@proxy.example:1080", ViaVPN: via}
		})
		if !via {
			f.webKind = spec.WebProxy // does not depend on the VPN
		}
		r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
		r.phase("alpha", core.Running)
		p, err := r.m.PlugTest(bg, "alpha")
		if err != nil || !p.OK {
			t.Fatal(err, p)
		}
		if (detail(p, "web_exit_dead") != nil) != via {
			t.Errorf("via=%v: %+v", via, p.Details)
		}
		r.stop()
	}
}
