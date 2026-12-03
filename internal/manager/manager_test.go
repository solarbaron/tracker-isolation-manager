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
	"tim/internal/helper"
	"tim/internal/spec"
)

func TestStartOrder(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	r.start("alpha")
	r.phase("alpha", core.Running)
	var order []string
	for _, c := range r.log() {
		if !strings.HasPrefix(c, "status") && (len(order) == 0 || order[len(order)-1] != c) {
			order = append(order, c)
		}
	}
	// The first stop is the one for torrents an earlier controller left behind.
	if want := []string{"torrent-stop alpha", "network alpha", "torrent-start alpha"}; !slices.Equal(order, want) {
		t.Fatalf("got %v", order)
	}
	s, _ := r.m.State("alpha")
	if s.TorrentIP != "10.0.0.1" || s.WebIP != "10.0.0.2" || s.Port != 40000 || s.Ratio != 1.5 || s.FreeSpace["tank"] != 500<<30 {
		t.Errorf("%+v", s)
	}
	for _, n := range []string{"torrent_ip", "web_ip", "not_home", "unique_ip", "pinned_ip", "settings"} {
		if c := check(s, n); c == nil || !c.OK {
			t.Errorf("check %s: %+v", n, c)
		}
	}
	st := w.store.silo("alpha")
	if !st.Enabled || st.PinnedWebIP != "10.0.0.2" {
		t.Errorf("not stored: %+v", st)
	}
	if got := fmt.Sprint(f.q.prefs["listen_port"]); got != "40000" {
		t.Errorf("port not synced: %s", got)
	}
	for _, e := range []string{"Starting.", "Checking.", "Running."} {
		// The phase is set first, the event comes a moment later.
		eventually(t, "event "+e, func() bool { return w.store.count("alpha", "info", e) == 1 })
	}
	if !r.m.WebAllowed("alpha") {
		t.Error("the website should be allowed")
	}
}

// Each of these must end blocked, with torrents off, both at a start and in a
// running silo.
func TestEveryFailingCheck(t *testing.T) {
	cases := map[string]struct {
		check string
		spoil func(w *world, f *fakeSilo)
		heal  func(w *world, f *fakeSilo)
	}{
		"torrent exit down":     {"torrent_ip", func(_ *world, f *fakeSilo) { f.torrentIP = "" }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"web exit down":         {"web_ip", func(_ *world, f *fakeSilo) { f.webIP = "" }, func(_ *world, f *fakeSilo) { f.webIP = "10.0.0.2" }},
		"gate gone":             {"torrent_ip", func(_ *world, f *fakeSilo) { f.gateGone = true }, func(_ *world, f *fakeSilo) { f.gateGone = false }},
		"nonsense answer":       {"torrent_ip", func(_ *world, f *fakeSilo) { f.torrentIP = "<html>" }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"ipv6 answer":           {"torrent_ip", func(_ *world, f *fakeSilo) { f.torrentIP = "2001:db8::1" }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"torrents from home":    {"not_home", func(w *world, f *fakeSilo) { f.torrentIP = w.home }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"home in disguise":      {"not_home", func(w *world, f *fakeSilo) { f.torrentIP = "::ffff:" + w.home }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"website from home":     {"not_home", func(w *world, f *fakeSilo) { f.webIP = w.home }, nil}, // also a changed pinned address
		"home unknown":          {"not_home", func(w *world, _ *fakeSilo) { w.homeE = errors.New("no answer") }, func(w *world, _ *fakeSilo) { w.homeE = nil }},
		"torrents of another":   {"unique_ip", func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.8" }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"torrents on their web": {"unique_ip", func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.9" }, func(_ *world, f *fakeSilo) { f.torrentIP = "10.0.0.1" }},
		"qbit settings unread":  {"settings", func(_ *world, f *fakeSilo) { f.q.with(func() { f.q.err["prefs"] = errors.New("x") }) }, func(_ *world, f *fakeSilo) { f.q.with(func() { delete(f.q.err, "prefs") }) }},
		"qbit settings stuck":   {"settings", func(_ *world, f *fakeSilo) { f.q.with(func() { f.q.sticky["dht"] = true }) }, func(_ *world, f *fakeSilo) { f.q.with(func() { delete(f.q.sticky, "dht") }) }},
		"qbit settings unwritten": {"settings", func(_ *world, f *fakeSilo) {
			f.q.with(func() { f.q.sticky["pex"] = true; f.q.err["setprefs"] = errors.New("x") })
		}, func(_ *world, f *fakeSilo) {
			f.q.with(func() { delete(f.q.sticky, "pex"); delete(f.q.err, "setprefs") })
		}},
		"torrents unlisted": {"settings", func(_ *world, f *fakeSilo) { f.q.with(func() { f.q.err["list"] = errors.New("x") }) }, func(_ *world, f *fakeSilo) { f.q.with(func() { delete(f.q.err, "list") }) }},
	}
	for name, c := range cases {
		for _, running := range []bool{false, true} {
			if name == "gate gone" && !running {
				continue // the VPN never came up then: see TestVPNNeverComesUp
			}
			t.Run(fmt.Sprintf("%s/running=%v", name, running), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				f := w.add("alpha", "10.0.0.1", "10.0.0.2", running)
				w.add("beta", "10.0.0.8", "10.0.0.9", true)
				r := w.run()
				r.phase("beta", core.Running)
				if running {
					r.phase("alpha", core.Running)
				}
				w.with(func() { c.spoil(w, f) })
				if !running {
					r.start("alpha")
				}
				r.phase("alpha", core.Blocked)
				eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
				s, _ := r.m.State("alpha")
				if k := check(s, c.check); k == nil || k.OK || s.Reason == "" {
					t.Errorf("check %s should have failed: %+v %q", c.check, s.Checks, s.Reason)
				}
				eventually(t, "an alarm", func() bool { return w.store.count("alpha", "alarm", "Blocked") > 0 })
				if name != "home unknown" && !w.up("beta") {
					t.Error("the other silo was stopped too")
				}
				if c.heal != nil {
					w.with(func() { c.heal(w, f) })
					r.phase("alpha", core.Running)
				}
			})
		}
	}
}

func TestSettingsAreChangedBack(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	f.q.with(func() { f.q.prefs["dht"] = true; f.q.prefs["current_network_interface"] = "eth0" })
	eventually(t, "put back", func() bool {
		var ok bool
		f.q.with(func() { ok = f.q.prefs["dht"] == false && f.q.prefs["current_network_interface"] == "tun0" })
		return ok
	})
	eventually(t, "warning", func() bool { return w.store.count("alpha", "warn", "put back") == 1 })
	r.phase("alpha", core.Running)
	// A setting that this version does not have is skipped, unless it matters.
	if got := wrongPrefs(forcedPrefs(), map[string]any{}); !slices.Equal(got, slices.Sorted(slices.Values(critical))) {
		t.Errorf("%v", got)
	}
}

func TestUniqueAddressRace(t *testing.T) {
	for range 15 {
		w := newWorld(t)
		w.add("alpha", "10.0.0.1", "10.0.0.1", true)
		w.add("beta", "10.0.0.1", "10.0.0.1", true)
		w.add("gamma", "10.0.0.5", "10.0.0.1", true)
		r := w.run(slow)
		eventually(t, "all decided", func() bool {
			n := 0
			for _, s := range r.m.States() {
				if s.Phase == core.Running || s.Phase == core.Blocked {
					n++
				}
			}
			return n == 3
		})
		running := 0
		for _, s := range r.m.States() {
			if s.Phase == core.Running {
				running++
			}
		}
		if running != 1 {
			t.Fatalf("%d silos run on one address", running)
		}
		r.stop()
	}
}

func TestBookUnderLoad(t *testing.T) {
	w := newWorld(t)
	m := New(w.store, w, w.options())
	var slugs []string
	for i := range 20 {
		s := fmt.Sprintf("silo%d", i)
		w.store.PutSilo(nil, &core.Silo{Spec: testSpec(s)})
		slugs = append(slugs, s)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := map[string][]string{}
	for _, s := range slugs {
		wg.Go(func() {
			for ip := range 10 {
				a := fmt.Sprint("10.0.0.", ip)
				taken, err := m.book.claim(bg, s, "", []string{a}, nil, nil)
				if err != nil {
					t.Error(err)
				}
				if taken[a] == "" {
					mu.Lock()
					won[a] = append(won[a], s)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	for ip, s := range won {
		if len(s) != 1 {
			t.Errorf("%s went to %v", ip, s)
		}
	}
	if len(won) != 10 {
		t.Error(len(won))
	}
}

func TestAddressStaysReserved(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.1", true)
	w.add("beta", "10.0.0.2", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	r.phase("beta", core.Running)
	if err := r.m.StopAll(bg); err != nil {
		t.Fatal(err)
	}
	r.phase("alpha", core.Stopped)
	r.phase("beta", core.Stopped)
	r.stop()

	// A new controller, and beta comes up where alpha was.
	w.with(func() { w.silos["beta"].torrentIP = "10.0.0.1" })
	r = w.run()
	r.start("beta")
	r.phase("beta", core.Blocked)
	if s, _ := r.m.State("beta"); !strings.Contains(s.Reason, "alpha") {
		t.Error(s.Reason)
	}
	if err := r.m.Delete(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.phase("beta", core.Running) // the address is free again
}

func TestReservedAddressRunsOut(t *testing.T) {
	w := newWorld(t)
	w.store.PutSilo(nil, &core.Silo{Spec: testSpec("alpha")})
	w.store.PutSilo(nil, &core.Silo{Spec: testSpec("beta")})
	w.store.PutSetting(nil, bookKey, map[string]owner{
		"10.0.0.1": {Slug: "alpha", At: time.Now().Add(-31 * 24 * time.Hour)},
		"10.0.0.2": {Slug: "alpha", At: time.Now().Add(-29 * 24 * time.Hour)},
		"10.0.0.3": {Slug: "deleted", At: time.Now()},
	})
	m := New(w.store, w, w.options())
	ips := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
	taken, err := m.book.claim(bg, "beta", "", ips, nil, nil)
	if err != nil || len(taken) != 1 || taken["10.0.0.2"] != "alpha" {
		t.Fatal(taken, err)
	}
}

// What cannot be remembered or compared has not been checked.
func TestBookNeedsTheDatabase(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	w.store.noWrites = func(k string) bool { return k == bookKey }
	r := w.run()
	r.start("alpha")
	r.phase("alpha", core.Blocked)
	if s, _ := r.m.State("alpha"); check(s, "unique_ip") == nil || check(s, "unique_ip").OK {
		t.Error(s.Checks)
	}
	w.store.mu.Lock()
	w.store.noWrites = nil
	w.store.mu.Unlock()
	r.phase("alpha", core.Running)
}

func TestQbitBroken(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
	r.phase("alpha", core.Running)
	n := w.count("torrent-stop alpha")
	w.with(func() { p := f.parts["qbit"]; p.Broken = true; f.parts["qbit"] = p })
	eventually(t, "restarted", func() bool {
		return w.count("torrent-stop alpha") > n && w.count("torrent-start alpha") == 2
	})
	r.phase("alpha", core.Running)
	if w.store.count("alpha", "warn", "VPN restarted") != 1 {
		t.Error("no event")
	}
}

func TestContainersVanish(t *testing.T) {
	for part, phase := range map[string]core.Phase{"vpn": core.Blocked, "gate": core.Blocked, "qbit": core.Failed} {
		t.Run(part, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
			r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = 300*time.Millisecond, 300*time.Millisecond })
			r.phase("alpha", core.Running)
			w.with(func() { f.parts[part] = helper.PartState{State: "exited"} })
			r.phase("alpha", phase)
			eventually(t, "torrents stopped", func() bool { return !w.up("alpha") }) // the phase is set first
			r.phase("alpha", core.Running)
		})
	}
}

func TestVPNRestartsDuringChecks(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	var once sync.Once
	f.before["torrent-start"] = func() {
		once.Do(func() {
			w.with(func() { f.parts["vpn"] = helper.PartState{State: "running", Since: w.now.Add(time.Hour)} })
		})
	}
	r := w.run()
	r.start("alpha")
	eventually(t, "noticed", func() bool { return w.store.count("alpha", "alarm", "restarted during the checks") == 1 })
	r.phase("alpha", core.Running)
}

func TestHelperErrors(t *testing.T) {
	for action, phase := range map[string]core.Phase{"network": core.Failed, "torrent-start": core.Failed, "status": core.Blocked} {
		t.Run(action, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
			r := w.run()
			r.phase("alpha", core.Stopped)
			w.with(func() { f.fail[action] = errors.New("boom http://x.example/announce/PASSKEY") })
			r.start("alpha")
			r.phase("alpha", phase)
			if w.up("alpha") {
				t.Error("torrents run")
			}
			s, _ := r.m.State("alpha")
			if es, _ := w.store.ListEvents(nil, "", 0); strings.Contains(fmt.Sprint(es, s), "PASSKEY") {
				t.Error("a passkey was shown")
			}
			w.with(func() { delete(f.fail, action) })
			r.phase("alpha", core.Running)
		})
	}
}

func TestStatusUnreadableWhileRunning(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
	r.phase("alpha", core.Running)
	w.with(func() { f.fail["status"] = errors.New("boom") })
	r.phase("alpha", core.Blocked)
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
}

func TestTorrentStopFails(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	w.with(func() {
		f.fail["torrent-stop"], f.fail["down"] = errors.New("boom"), errors.New("boom")
		f.torrentIP = ""
	})
	eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "could not be stopped") > 0 })
	eventually(t, "tries again and again", func() bool { return w.count("torrent-stop alpha") > 20 })
	eventually(t, "takes everything down", func() bool { return w.count("down alpha") > 2 })
	eventually(t, "cuts the VPN without the helper", func() bool { return w.count("vpn-stopped alpha") > 0 })
	if s, _ := r.m.State("alpha"); s.Phase != core.Blocked || !strings.Contains(s.Reason, "could not be stopped") {
		t.Errorf("%s %s", s.Phase, s.Reason)
	}
	w.with(func() { delete(f.fail, "down") }) // "down" alone is enough
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
	w.with(func() { delete(f.fail, "torrent-stop"); f.torrentIP = "10.0.0.1" })
	r.phase("alpha", core.Running) // also switches the VPN on again
	if n := w.store.count("alpha", "alarm", "The torrent client could not be stopped. Cutting"); n != 1 {
		t.Errorf("%d equal alarms", n)
	}
}

func TestStopThatDoesNothingIsNoticed(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	w.with(func() { f.stopUseless, f.downUseless = true, true; f.torrentIP = "" })
	eventually(t, "does not believe it", func() bool { return w.count("down alpha") > 3 && w.count("torrent-stop alpha") > 3 })
	if s, _ := r.m.State("alpha"); !strings.Contains(s.Reason, "could not be stopped") {
		t.Error(s.Reason)
	}
	w.with(func() { f.downUseless = false })
	eventually(t, "goes down the hard way", func() bool { return !w.up("alpha") })
	if w.count("down alpha") == 0 {
		t.Error("down was not used")
	}
}

// Settings that became invalid must not make a silo impossible to stop.
func TestStopWithInvalidSettings(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.store.edit("alpha", func(s *core.Silo) { s.Spec.Storage = []string{"removed"} })
	w.with(func() { w.silos["alpha"].parts["qbit"] = helper.PartState{State: "running"} })
	r := w.run(slow)
	eventually(t, "stopped", func() bool { return !w.up("alpha") })
	r.phase("alpha", core.Failed)
	if err := r.m.Stop(bg, "alpha"); err != nil {
		t.Error(err)
	}
	if err := r.m.Delete(bg, "alpha"); err != nil {
		t.Error(err)
	}
}

func TestControllerRestart(t *testing.T) {
	w := newWorld(t)
	for _, s := range []string{"alpha", "beta"} {
		f := w.add(s, "10.0.0.1"+s[:0]+fmt.Sprint(len(s)), "10.0.1."+fmt.Sprint(len(s)), s == "alpha")
		// Left running by the controller before.
		for _, p := range []string{"qbit", "vpn", "gate"} {
			f.parts[p] = helper.PartState{State: "running"}
		}
		f.status = "running"
	}
	release := make(chan struct{})
	w.silos["alpha"].hold["network"] = release
	r := w.run(slow)
	eventually(t, "both stopped", func() bool { return !w.up("alpha") && !w.up("beta") })
	if c := w.log()[0]; !strings.HasPrefix(c, "torrent-stop") {
		t.Errorf("first call was %s", c)
	}
	r.phase("alpha", core.Starting)
	if w.up("alpha") {
		t.Error("torrents ran before the checks")
	}
	close(release)
	r.phase("alpha", core.Running)
	eventually(t, "the stopped silo is taken down", func() bool { return w.count("down beta") == 1 })
	r.phase("beta", core.Stopped)
}

func TestHelperMissingAtStart(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.parts["qbit"] = helper.PartState{State: "running"}
	w.gone = true
	r := w.run()
	eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "could not be stopped") > 0 })
	w.with(func() { w.gone = false })
	r.phase("alpha", core.Running)
}

func TestDatabaseMissingAtStart(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.store.broken = true
	r := w.run()
	time.Sleep(20 * time.Millisecond)
	w.store.mu.Lock()
	w.store.broken = false
	w.store.mu.Unlock()
	r.phase("alpha", core.Running)
}

func TestShutdownStopsTorrents(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	r.stop()
	if w.up("alpha") {
		t.Error("torrents run with nobody watching")
	}
	if !w.store.silo("alpha").Enabled {
		t.Error("a shutdown must not switch a silo off")
	}
}

func TestPinnedAddressChange(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	if err := r.m.BrowserStart(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	w.with(func() { f.webIP = "10.0.0.3" })
	r.phase("alpha", core.Blocked)
	eventually(t, "browser closed", func() bool { return w.count("browser-stop alpha") > 0 })
	eventually(t, "website refused", func() bool { return !r.m.WebAllowed("alpha") })
	if err := r.m.BrowserStart(bg, "alpha"); err == nil {
		t.Error("the browser opened on an address nobody accepted")
	}
	// Going back by itself is not enough, not even after restarts.
	w.with(func() { f.webIP = "10.0.0.2" })
	n := w.count("torrent-start alpha")
	still := func(r *rig) {
		t.Helper()
		k := w.count("network alpha")
		eventually(t, "more tries", func() bool { return w.count("network alpha") > k+2 })
		r.phase("alpha", core.Blocked)
		if w.count("torrent-start alpha") != n {
			t.Fatal("it went back by itself")
		}
	}
	still(r)
	r.stop()
	r = w.run()
	still(r)
	if err := r.m.Stop(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.start("alpha")
	r.phase("alpha", core.Blocked)
	still(r)

	w.with(func() { f.webIP = "10.0.0.4" })
	eventually(t, "new address seen", func() bool { s, _ := r.m.State("alpha"); return s.WebIP == "10.0.0.4" && s.Phase == core.Blocked })
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.phase("alpha", core.Running)
	if p := w.store.silo("alpha").PinnedWebIP; p != "10.0.0.4" {
		t.Error(p)
	}
}

func TestAcceptRefusesBadAddresses(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.add("beta", "10.0.0.8", "10.0.0.9", true)
	r := w.run()
	r.phase("alpha", core.Running)
	r.phase("beta", core.Running)
	for _, ip := range []string{w.home, "10.0.0.8", "10.0.0.9"} {
		w.with(func() { f.webIP = ip })
		eventually(t, "seen", func() bool { s, _ := r.m.State("alpha"); return s.WebIP == ip && s.Phase == core.Blocked })
		if err := r.m.AcceptAddress(bg, "alpha"); err == nil {
			t.Errorf("accepted %s", ip)
		}
	}
	if p := w.store.silo("alpha").PinnedWebIP; p != "10.0.0.2" {
		t.Error(p)
	}
	if err := r.m.Stop(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := r.m.AcceptAddress(bg, "alpha"); err == nil {
		t.Error("accepted an address nobody has seen")
	}
}

// An old copy of a silo that is written back must not undo a pin.
func TestPinSurvivesStaleWrites(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	w.store.edit("alpha", func(s *core.Silo) { s.PinnedWebIP = "" })
	w.with(func() { f.webIP = "10.0.0.3" })
	r.phase("alpha", core.Blocked)
	r.m.CheckNow(bg, "alpha")
	if p := w.store.silo("alpha").PinnedWebIP; p != "10.0.0.2" {
		t.Error(p)
	}
}

func TestHomeWebExit(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.9.9.9", false)
	f.webKind = spec.WebHome
	w.store.edit("alpha", func(s *core.Silo) { s.Spec.Web.Kind = spec.WebHome })
	r := w.run()
	r.start("alpha")
	r.phase("alpha", core.Running)
	w.with(func() { f.torrentIP = w.home })
	r.phase("alpha", core.Blocked)
}

func TestHomeAddressChanges(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.add("beta", "10.0.0.3", "10.0.0.4", true)
	// Only the home lookup may notice: no timed checks.
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
	r.phase("alpha", core.Running)
	r.phase("beta", core.Running)
	w.with(func() { w.home = "10.0.0.1" })
	r.phase("alpha", core.Blocked)
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
	r.phase("beta", core.Running)
	if w.store.count("", "warn", "home address changed") != 1 {
		t.Error("no event")
	}
	// The torrents must not get to say goodbye from a wrong address.
	calls := w.log()
	cut, stop := slices.Index(calls, "vpn-stopped alpha"), 0
	for i, c := range calls {
		if c == "torrent-stop alpha" && i > slices.Index(calls, "torrent-start alpha") {
			stop = i
			break
		}
	}
	if cut < 0 || cut > stop {
		t.Errorf("VPN cut at %d, torrents stopped at %d", cut, stop)
	}
}

func TestHomeChangesDuringChecks(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	// Between the checks and the start: the store is asked to save the pin then.
	r.m.home.get(bg, 0)
	var once sync.Once
	w.store.mu.Lock()
	w.store.noWrites = func(k string) bool {
		if k == bookKey {
			once.Do(func() {
				r.m.home.mu.Lock()
				r.m.home.ip = "10.0.0.1"
				r.m.home.mu.Unlock()
			})
		}
		return false
	}
	w.store.mu.Unlock()
	r.start("alpha")
	r.phase("alpha", core.Blocked)
	if w.count("torrent-start alpha") != 0 {
		t.Error("torrents were started")
	}
}

func TestStopDuringStart(t *testing.T) {
	for _, at := range []string{"network", "status", "torrent-start"} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
			r := w.run(slow)
			r.phase("alpha", core.Stopped)
			release, reached := make(chan struct{}), make(chan struct{}, 100)
			w.with(func() { f.hold[at] = release; f.before[at] = func() { reached <- struct{}{} } })
			r.start("alpha")
			<-reached
			if at == "torrent-start" {
				// The start is still hanging when the stop must already be there.
				n := w.count("torrent-stop alpha") // before the goroutine, or it may count the stop too
				go func() {
					for w.count("torrent-stop alpha") == n {
						time.Sleep(time.Millisecond)
					}
					close(release)
				}()
			} else {
				time.AfterFunc(50*time.Millisecond, func() { close(release) })
			}
			if err := r.m.Stop(bg, "alpha"); err != nil {
				t.Fatal(err)
			}
			r.phase("alpha", core.Stopped)
			if w.up("alpha") {
				t.Error("torrents run")
			}
			if at != "torrent-start" && w.count("torrent-start alpha") != 0 {
				t.Error("torrents were started after the stop")
			}
			if calls := w.log(); slices.Index(calls, "down alpha") < 0 {
				t.Error("not taken down")
			}
			if w.store.silo("alpha").Enabled {
				t.Error("still enabled")
			}
		})
	}
}

// The last moment before torrents start: all checks passed, the web address is
// being saved.
func TestStopJustBeforeTorrentsStart(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	saving, goOn := make(chan struct{}), make(chan struct{})
	var puts atomic.Int32
	w.store.mu.Lock()
	w.store.onPut = func() {
		if puts.Add(1) == 2 { // the first one is "enabled"
			close(saving)
			<-goOn
		}
	}
	w.store.mu.Unlock()
	r.start("alpha")
	<-saving
	done := make(chan error, 1)
	go func() { done <- r.m.Stop(bg, "alpha") }()
	r.m.mu.Lock()
	a := r.m.silos["alpha"]
	r.m.mu.Unlock()
	eventually(t, "stop queued", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.queue) == 1 })
	close(goOn)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if w.count("torrent-start alpha") != 0 {
		t.Error("torrents were started after the stop")
	}
}

// Someone who gave up was told it did not work, so it must not happen later.
func TestCallerWhoLeft(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	release := make(chan struct{})
	w.with(func() { f.hold["network"] = release })
	r.start("alpha")
	eventually(t, "busy", func() bool { return w.count("network alpha") == 1 })
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if err := r.m.BrowserStart(ctx, "alpha"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(release)
	r.phase("alpha", core.Running)
	r.m.CheckNow(bg, "alpha") // the queue is empty after this
	if w.count("browser-start alpha") != 0 {
		t.Error("the browser opened for nobody")
	}
	if err := r.m.BrowserStart(bg, "alpha"); err != nil {
		t.Error(err)
	}
}

// A stop from outside (the watchdog, a person) ends a start. That is not a
// safety failure, so the silo tries again by itself.
func TestStoppedWhileStarting(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	f.before["torrent-start"] = sync.OnceFunc(func() { w.with(func() { f.stops++ }) })
	r := w.run()
	r.start("alpha")
	eventually(t, "noticed", func() bool { return w.store.count("alpha", "warn", "stopped while starting") == 1 })
	r.phase("alpha", core.Running)
}

func TestStopWaitsOnlyAsLongAsItsContext(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	release := make(chan struct{})
	w.with(func() { f.hold["down"] = release })
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if err := r.m.Stop(ctx, "alpha"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(release)
	r.phase("alpha", core.Stopped) // it went on
}

// A broken database must not keep torrents running.
func TestStopWithBrokenDatabase(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	w.store.mu.Lock()
	w.store.broken = true
	w.store.mu.Unlock()
	if err := r.m.StopAll(bg); err == nil {
		t.Error("the person must learn that it was not saved")
	}
	if w.up("alpha") {
		t.Error("torrents run")
	}
}

func TestStartStopMany(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	w.add("beta", "10.0.0.3", "10.0.0.4", false)
	r := w.run()
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() {
			slug := []string{"alpha", "beta"}[i%2]
			switch i % 5 {
			case 0:
				r.m.Start(bg, slug)
			case 1:
				r.m.Stop(bg, slug)
			case 2:
				r.m.Apply(bg, slug)
			case 3:
				r.m.CheckNow(bg, slug)
			case 4:
				r.m.State(slug)
			}
		})
	}
	wg.Wait()
	if err := r.m.StopAll(bg); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"alpha", "beta"} {
		r.phase(s, core.Stopped)
		if w.up(s) || w.store.silo(s).Enabled {
			t.Error(s)
		}
	}
	// The stored wish and the real state agree.
	r.start("alpha")
	r.phase("alpha", core.Running)
	if !w.store.silo("alpha").Enabled {
		t.Error("not enabled")
	}
}

func TestApply(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.add("beta", "10.0.0.3", "10.0.0.4", false)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	// Only a rule changed: torrents stay up.
	r.m.Update(bg, "alpha", func(s *core.Silo) error { s.Rules.MinRatio = 2; return nil })
	if err := r.m.Apply(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.m.CheckNow(bg, "alpha")
	if n := w.count("torrent-start alpha"); n != 1 {
		t.Errorf("%d starts", n)
	}
	// The domains changed: full restart, torrents off first.
	r.m.Update(bg, "alpha", func(s *core.Silo) error { s.Spec.Domains = []string{"new.example"}; return nil })
	if err := r.m.Apply(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "restart", func() bool { return w.count("torrent-start alpha") == 2 })
	r.phase("alpha", core.Running)
	// A stopped silo stays stopped.
	if err := r.m.Apply(bg, "beta"); err != nil {
		t.Fatal(err)
	}
	r.m.CheckNow(bg, "beta")
	if w.count("network beta") != 0 {
		t.Error("a stopped silo was started")
	}
	if err := r.m.Apply(bg, "nobody"); !errors.Is(err, core.ErrNotFound) {
		t.Error(err)
	}
}

func TestDelete(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Running)
	w.with(func() { f.fail["remove"] = errors.New("boom") })
	if err := r.m.Delete(bg, "alpha"); err == nil {
		t.Fatal("an error was swallowed")
	}
	if w.up("alpha") {
		t.Error("torrents run")
	}
	if _, err := w.store.GetSilo(nil, "alpha"); err != nil {
		t.Error("the record is gone, but containers may be left")
	}
	r.phase("alpha", core.Stopped)
	w.with(func() { delete(f.fail, "remove") })
	if err := r.m.Delete(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.m.State("alpha"); ok {
		t.Error("still known")
	}
	for name, err := range map[string]error{"start": r.m.Start(bg, "alpha"), "stop": r.m.Stop(bg, "alpha"), "check": r.m.CheckNow(bg, "alpha"), "delete": r.m.Delete(bg, "alpha")} {
		if !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	calls := w.log()
	if slices.Index(calls, "torrent-stop alpha") > slices.Index(calls, "remove alpha") {
		t.Error("removed before stopped")
	}
}

// Without a helper nobody may wait for long, and a Delete that was reported as
// failed must not happen later on.
func TestNoHelperAnswersFast(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow, func(o *Options) { o.StartGrace = time.Hour })
	r.phase("alpha", core.Running)
	w.with(func() { w.gone = true })
	begin := time.Now()
	if err := r.m.BrowserStart(bg, "alpha"); err == nil {
		t.Error("browser: an error was swallowed")
	}
	for name, f := range map[string]func(context.Context, string) error{"delete": r.m.Delete, "stop": r.m.Stop} {
		if err := f(bg, "alpha"); err == nil || !strings.Contains(err.Error(), "cannot be stopped") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	w.with(func() { w.gone = false })
	r.phase("alpha", core.Stopped) // stopping went on
	if w.up("alpha") || w.count("remove alpha") != 0 {
		t.Error("torrents run, or a failed delete happened after all")
	}
	if err := r.m.Delete(bg, "alpha"); err != nil {
		t.Error(err)
	}
}

func TestHomeIP(t *testing.T) {
	w := newWorld(t)
	r := w.run() // no silos at all
	eventually(t, "learned", func() bool { return r.m.HomeIP() == "10.9.9.9" })
	for _, ip := range []string{"10.9.9.8", "10.9.9.7", "10.9.9.6"} { // again and again
		w.with(func() { w.home = ip })
		eventually(t, "changed", func() bool { return r.m.HomeIP() == ip })
	}
	w.with(func() { w.homeE = errors.New("no answer") })
	eventually(t, "too old", func() bool { return r.m.HomeIP() == "" })
}

func TestDeleteDuringStart(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	w.with(func() { f.hold["network"] = make(chan struct{}) })
	r.start("alpha")
	eventually(t, "in the middle", func() bool { return w.count("network alpha") == 1 })
	if err := r.m.Delete(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	if w.count("torrent-start alpha") != 0 || w.up("alpha") {
		t.Error("torrents were started")
	}
}

func TestForeignTracker(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.q.list = []core.Torrent{{Hash: "good", Name: "Good", Progress: 1, State: "uploading"}, {Hash: "bad", Name: "Bad", Progress: 1, State: "uploading"}}
	f.q.trackers["good"] = []string{"** [DHT] **", "https://t.alpha.example/announce/SECRET1"}
	f.q.trackers["bad"] = []string{"https://alpha.example/announce", "https://other.example:443/announce/SECRET2"}
	r := w.run()
	r.phase("alpha", core.Running)
	eventually(t, "paused", func() bool {
		var p []string
		f.q.with(func() { p = slices.Clone(f.q.paused) })
		return slices.Contains(p, "bad") && !slices.Contains(p, "good")
	})
	eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "other.example") == 1 })
	es, _ := w.store.ListEvents(nil, "", 0)
	if strings.Contains(fmt.Sprint(es), "SECRET") {
		t.Error("a passkey was shown")
	}
	// Not being able to pause it is a safety failure.
	f.q.with(func() { f.q.list[1].State = "uploading"; f.q.err["pause"] = errors.New("x") })
	r.phase("alpha", core.Blocked)
	f.q.with(func() { delete(f.q.err, "pause") })
	r.phase("alpha", core.Running)
	// So is not being able to look.
	f.q.with(func() { f.q.err["trackers"] = errors.New("x") })
	r.phase("alpha", core.Blocked)
}

func TestForwardedPort(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.oldPort = true
	r := w.run()
	r.phase("alpha", core.Running)
	w.with(func() { f.port = 41000 })
	port := func() string {
		var p string
		f.q.with(func() { p = fmt.Sprint(f.q.prefs["listen_port"]) })
		return p
	}
	eventually(t, "new port", func() bool { s, _ := r.m.State("alpha"); return port() == "41000" && s.Port == 41000 })
	w.with(func() { f.port = 0 }) // the VPN lost it: keep what we have
	eventually(t, "no port", func() bool { s, _ := r.m.State("alpha"); return s.Port == 0 })
	if port() != "41000" {
		t.Error(port())
	}
	s := testSpec("alpha")
	delete(s.VPN, "VPN_PORT_FORWARDING")
	s.VPN["FIREWALL_VPN_INPUT_PORTS"] = "5555,6666"
	if p, err := r.m.forwardedPort(bg, &s); p != 5555 || err != nil {
		t.Error(p, err)
	}
}

func TestFreeSpace(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.store.PutSetting(nil, "settings", Settings{MinFreeGB: map[string]int{"tank": 100}})
	f.q.list = []core.Torrent{
		{Hash: "done", Progress: 1, State: "uploading", SavePath: "/tank/silos/alpha/torrents"},
		{Hash: "busy", Progress: 0.5, State: "downloading", SavePath: "/tank/silos/alpha/torrents/x"},
		{Hash: "stuck", Progress: 0.5, State: "stalledDL", SavePath: "/elsewhere"},
	}
	for _, t := range f.q.list {
		f.q.trackers[t.Hash] = []string{"https://alpha.example/a"}
	}
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Hour, time.Hour })
	r.phase("alpha", core.Running)
	if w.store.count("alpha", "", "nearly full")+len(f.q.paused) != 0 {
		t.Error("too early")
	}
	f.q.with(func() { f.q.tr.FreeSpace = 99 << 30 })
	eventually(t, "paused", func() bool {
		var p []string
		f.q.with(func() { p = slices.Sorted(slices.Values(f.q.paused)) })
		return slices.Equal(slices.Compact(p), []string{"busy", "stuck"})
	})
	eventually(t, "warning", func() bool { return w.store.count("alpha", "warn", "less than 100 GB") == 1 })
	r.phase("alpha", core.Running)
	// Another storage place on the same silo is judged by its own number.
	s := core.Silo{Spec: spec.Silo{Slug: "alpha", Storage: []string{"tank", "music"}}}
	roots := map[string]string{"tank": "/tank", "music": "/music"}
	for p, want := range map[string]string{"/music/silos/alpha/torrents/a": "music", "/music/silos/alphabet": "tank", "/tank/silos/alpha/torrents": "tank"} {
		if got := storageOf(p, &s, roots); got != want {
			t.Errorf("%s: %s", p, got)
		}
	}
}

func TestSomeoneElseStartsTorrents(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	g := w.add("beta", "", "10.0.0.3", true)
	r := w.run()
	r.phase("beta", core.Blocked)
	r.phase("alpha", core.Stopped)
	w.with(func() {
		f.parts["qbit"] = helper.PartState{State: "running"}
		g.parts["qbit"] = helper.PartState{State: "running"}
	})
	eventually(t, "stopped", func() bool { return !w.up("alpha") && !w.up("beta") })
	// beta's own retry may have stopped it before the watch saw it.
	eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "was running") == 1 })
}

func TestEventsAreNotRepeated(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "", "10.0.0.2", true)
	r := w.run()
	r.phase("alpha", core.Blocked)
	k := w.count("network alpha")
	eventually(t, "retries", func() bool { return w.count("network alpha") > k+4 })
	if n := w.store.count("alpha", "alarm", ""); n != 1 {
		es, _ := w.store.ListEvents(nil, "", 0)
		t.Errorf("%d alarms: %v", n, es)
	}
	m := New(w.store, w, Options{EventEvery: 30 * time.Millisecond})
	for range 3 {
		m.event("x", "info", "same")
	}
	m.event("y", "info", "same")
	m.event("x", "warn", "same")
	time.Sleep(40 * time.Millisecond)
	m.event("x", "info", "same")
	if n := w.store.count("x", "info", "same"); n != 2 {
		t.Error(n)
	}
	if w.store.count("y", "info", "same") != 1 || w.store.count("x", "warn", "same") != 1 {
		t.Error("too eager")
	}
}

func TestBrowserAndLogs(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run()
	if err := r.m.BrowserStart(bg, "alpha"); err == nil {
		t.Error("a browser for a stopped silo")
	}
	r.start("alpha")
	r.phase("alpha", core.Running)
	if err := r.m.BrowserStart(bg, "alpha"); err != nil {
		t.Error(err)
	}
	if err := r.m.BrowserStop(bg, "alpha"); err != nil {
		t.Error(err)
	}
	if l, err := r.m.Logs(bg, "alpha", "vpn"); err != nil || l != "log of vpn" {
		t.Error(l, err)
	}
	// The torrent exit is down, the website is fine: the person may still browse.
	w.with(func() { f.torrentIP = "" })
	r.phase("alpha", core.Blocked)
	eventually(t, "website allowed", func() bool { return r.m.WebAllowed("alpha") })
	r.m.Stop(bg, "alpha")
	if r.m.WebAllowed("alpha") {
		t.Error("website allowed on a stopped silo")
	}
}

func TestStuckChecksAreNoticed(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(func(o *Options) { o.HangLimit = 300 * time.Millisecond })
	r.phase("alpha", core.Running)
	hang := make(chan struct{})
	defer close(hang)
	w.with(func() { f.before["status"] = sync.OnceFunc(func() { <-hang }) })
	eventually(t, "stopped from outside", func() bool { return !w.up("alpha") })
	eventually(t, "alarm", func() bool { return w.store.count("alpha", "alarm", "stuck") > 0 })
}

func TestVPNNeverComesUp(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	f.gateGone = true
	r := w.run(func(o *Options) { o.VPNWait = 30 * time.Millisecond })
	r.start("alpha")
	r.phase("alpha", core.Failed)
	w.with(func() { f.gateGone = false })
	r.phase("alpha", core.Running)
}

// A controller that died in the middle of a plug test left the VPN off.
func TestVPNFoundSwitchedOff(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.parts["vpn"], f.status = helper.PartState{State: "running"}, "stopped"
	r := w.run()
	r.phase("alpha", core.Running)
	if w.count("vpn-running alpha") == 0 {
		t.Error("how?")
	}
}

func TestOwesSeed(t *testing.T) {
	hours := core.Rules{MinSeedHours: 72}
	both := core.Rules{MinSeedHours: 72, MinRatio: 1}
	for i, c := range []struct {
		r    core.Rules
		t    core.Torrent
		want bool
	}{
		{core.Rules{}, core.Torrent{Progress: 1}, false},
		{hours, core.Torrent{Progress: 1, SeedTime: 71 * 3600}, true},
		{hours, core.Torrent{Progress: 1, SeedTime: 72 * 3600}, false},
		{hours, core.Torrent{Progress: 0}, false},
		{hours, core.Torrent{Progress: 0.4, SeedTime: 99 * 3600}, true},
		{both, core.Torrent{Progress: 1, SeedTime: 99 * 3600, Ratio: 0.5}, true},
		{both, core.Torrent{Progress: 1, SeedTime: 1, Ratio: 5}, true},
		{both, core.Torrent{Progress: 1, SeedTime: 99 * 3600, Ratio: 1}, false},
		{core.Rules{MinRatio: 1}, core.Torrent{Progress: 1, Ratio: -1}, false},
		{core.Rules{MinRatio: 1}, core.Torrent{Progress: 0.5, Ratio: 0}, true},
	} {
		if got := OwesSeed(c.r, c.t); got != c.want {
			t.Errorf("case %d: %v", i, got)
		}
	}
}

func TestStateIsACopy(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	s, _ := r.m.State("alpha")
	s.Parts["vpn"] = helper.PartState{State: "x"}
	s.Checks[0].OK = false
	s.FreeSpace["tank"] = 1
	again, _ := r.m.State("alpha")
	if again.Parts["vpn"].State == "x" || !again.Checks[0].OK || again.FreeSpace["tank"] == 1 {
		t.Error("shared")
	}
}
