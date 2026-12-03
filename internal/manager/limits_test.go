package manager

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
)

func (q *fakeQbit) now() (l core.Limits, calls int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.limits, q.limited
}

func setLimits(down, up int64) func(*core.Silo) error {
	return func(s *core.Silo) error { s.Limits = core.Limits{Down: down, Up: up}; return nil }
}

// doings are the helper calls that change something.
func (w *world) doings() []string {
	return slices.DeleteFunc(w.log(), func(c string) bool { return strings.HasPrefix(c, "status") })
}

func TestLimitsAreSetAtTheStart(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	w.store.edit("alpha", func(s *core.Silo) { s.Limits = core.Limits{Down: 100, Up: 50} })
	r := w.run(slow)
	r.start("alpha")
	r.phase("alpha", core.Running)
	if l, n := f.q.now(); l != (core.Limits{Down: 100, Up: 50}) || n != 1 {
		t.Fatal(l, n)
	}
}

// A silo of an older version has no limits.
func TestNoLimitsMeansNoLimits(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.q.limits = core.Limits{Down: 9, Up: 9}
	r := w.run(slow)
	r.phase("alpha", core.Running)
	if l, n := f.q.now(); l != (core.Limits{}) || n != 1 {
		t.Fatal(l, n)
	}
}

// A changed limit is nothing to stop torrents or ask for addresses for.
func TestLimitsOnlyUpdate(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	doings, asked := w.doings(), w.asked("alpha")
	checks := func() core.Check { s, _ := r.m.State("alpha"); return *check(s, "torrent_ip") }
	before := checks()
	same := func(what string) {
		t.Helper()
		if d := w.doings(); !slices.Equal(d, doings) {
			t.Errorf("%s: the helper was asked for %v", what, d[len(doings):])
		}
		if n := w.asked("alpha"); n != asked {
			t.Errorf("%s: the addresses were asked again", what)
		}
		if s, _ := r.m.State("alpha"); s.Phase != core.Running || checks() != before {
			t.Errorf("%s: %s %v", what, s.Phase, checks())
		}
	}
	has := func(down, up int64) {
		t.Helper()
		eventually(t, "the limit is set", func() bool { l, _ := f.q.now(); return l == core.Limits{Down: down, Up: up} })
	}
	// Update alone is enough.
	if err := r.m.Update(bg, "alpha", setLimits(1000, 200)); err != nil {
		t.Fatal(err)
	}
	has(1000, 200)
	same("Update")
	// The web page sends all settings back and calls Apply after it. A list that
	// was missing may come back as an empty one.
	w.store.edit("alpha", func(s *core.Silo) { s.Limits.Up = 300; s.Indexers = []int{} })
	if err := r.m.Apply(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	has(1000, 300)
	same("Apply")
	for i := range int64(20) {
		if err := r.m.Update(bg, "alpha", setLimits(i, i)); err != nil {
			t.Fatal(err)
		}
		r.m.Apply(bg, "alpha")
	}
	has(19, 19)
	same("many")
	// Gone again.
	r.m.Update(bg, "alpha", setLimits(0, 0))
	has(0, 0)
	same("no limit")
	// So are a new name and new rules.
	r.m.Update(bg, "alpha", func(s *core.Silo) error { s.Rules.MinRatio, s.Name = 2, "New"; return nil })
	r.m.Apply(bg, "alpha")
	r.m.settle("alpha")
	same("rules")
	// A full check must still happen when asked for.
	r.m.CheckNow(bg, "alpha")
	if w.asked("alpha") == asked {
		t.Error("the check did nothing, so this test proves nothing")
	}
}

// settle waits until the queue of a silo is empty.
func (m *Manager) settle(slug string) {
	for {
		m.mu.Lock()
		a := m.silos[slug]
		m.mu.Unlock()
		a.mu.Lock()
		n, busy := len(a.queue), a.cancel != nil
		a.mu.Unlock()
		if n == 0 && !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// A start that is under way is not thrown away because of a limit.
func TestLimitsDuringAStart(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", false)
	r := w.run(slow)
	r.phase("alpha", core.Stopped)
	release := make(chan struct{})
	w.with(func() { f.hold["torrent-start"] = release })
	r.start("alpha")
	eventually(t, "in the middle", func() bool { return w.count("torrent-start alpha") == 1 })
	if err := r.m.Update(bg, "alpha", setLimits(7, 8)); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Apply(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	r.phase("alpha", core.Running)
	eventually(t, "the limit is set", func() bool { l, _ := f.q.now(); return l == core.Limits{Down: 7, Up: 8} })
	r.m.settle("alpha")
	if w.count("torrent-start alpha") != 1 || w.count("torrent-stop alpha") != 1 { // the one at our start
		t.Error("the start was repeated:", w.doings())
	}
}

// Nor is a blocked silo checked earlier, and a stopped one stays as it is.
func TestLimitsOfASiloThatDoesNotRun(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "", "10.0.0.2", true)
	g := w.add("beta", "10.0.0.3", "10.0.0.4", false)
	r := w.run(slow)
	r.phase("alpha", core.Blocked)
	r.phase("beta", core.Stopped)
	doings, asked := w.doings(), w.asked("alpha")
	for _, s := range []string{"alpha", "beta"} {
		r.m.Update(bg, s, setLimits(5, 5))
		r.m.Apply(bg, s)
		r.m.settle(s)
	}
	if d := w.doings(); !slices.Equal(d, doings) || w.asked("alpha") != asked {
		t.Error("something was done:", d[len(doings):])
	}
	for _, q := range []*fakeQbit{f.q, g.q} {
		if _, n := q.now(); n != 0 {
			t.Error("a torrent client that does not run was asked")
		}
	}
	w.with(func() { f.torrentIP = "10.0.0.1" })
	r.m.CheckNow(bg, "alpha")
	r.phase("alpha", core.Running)
	if l, _ := f.q.now(); l.Down != 5 {
		t.Error(l)
	}
}

// Other changes in the same save still lead to a full start.
func TestLimitsTogetherWithASafetyChange(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow)
	r.phase("alpha", core.Running)
	r.m.Update(bg, "alpha", func(s *core.Silo) error {
		s.Limits.Down, s.Spec.Domains = 77, []string{"new.example"}
		return nil
	})
	r.m.Apply(bg, "alpha")
	eventually(t, "restart", func() bool { return w.count("torrent-start alpha") == 2 })
	r.phase("alpha", core.Running)
	if l, _ := f.q.now(); l.Down != 77 {
		t.Error(l)
	}
	// Also if someone else made the manager read the new spec in between.
	r.m.Update(bg, "alpha", func(s *core.Silo) error { s.Spec.Domains = []string{"third.example"}; return nil })
	if err := r.m.AcceptAddress(bg, "alpha"); err != nil {
		t.Fatal(err)
	}
	r.m.Apply(bg, "alpha")
	eventually(t, "restart", func() bool { return w.count("torrent-start alpha") == 3 })
	r.phase("alpha", core.Running)
}

func TestLimitsArePutBack(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	w.store.edit("alpha", func(s *core.Silo) { s.Limits = core.Limits{Down: 100, Up: 50} })
	r := w.run()
	r.phase("alpha", core.Running)
	f.q.with(func() { f.q.limits = core.Limits{} })
	eventually(t, "put back", func() bool { l, _ := f.q.now(); return l.Down == 100 })
	if n := w.store.count("alpha", "", "put back"); n != 0 {
		t.Error("a limit is not a safety setting")
	}
}

func TestLimitsThatCannotBeSetOnlyWarn(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	f.q.err["limits"] = errors.New("no http://x.example/announce/PASSKEY")
	r := w.run()
	r.phase("alpha", core.Running)
	n := w.asked("alpha")
	eventually(t, "more checks", func() bool { return w.asked("alpha") > n+6 })
	s, _ := r.m.State("alpha")
	if s.Phase != core.Running || check(s, "settings") == nil || !check(s, "settings").OK {
		t.Error(s.Phase, s.Checks)
	}
	if w.store.count("alpha", "alarm", "") != 0 || w.store.count("alpha", "warn", "speed limits could not be set") != 1 || w.store.count("", "", "PASSKEY") != 0 {
		es, _ := w.store.ListEvents(nil, "", 0)
		t.Error(es)
	}
	f.q.with(func() { delete(f.q.err, "limits") })
	eventually(t, "set later", func() bool { _, n := f.q.now(); return n > 0 })
}

// qBittorrent hangs, and someone saves limits again and again. Nothing piles up,
// and a check that is due does not wait behind them.
func TestLimitsDoNotHoldUpChecks(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow, hour)
	r.phase("alpha", core.Running)
	r.m.settle("alpha")
	a := r.m.silos["alpha"]

	entered, release := make(chan time.Duration, 99), make(chan struct{})
	free := func() {
		select {
		case release <- struct{}{}:
		case <-time.After(10 * time.Second):
			t.Fatal("nobody waits")
		}
	}
	t.Cleanup(func() { close(release) })
	f.q.with(func() {
		f.q.onLimits = func(ctx context.Context) {
			end, _ := ctx.Deadline()
			entered <- time.Until(end)
			<-release
		}
	})
	save := func(n int64) {
		for i := range n {
			r.m.Update(bg, "alpha", setLimits(i+1, i+1))
			r.m.Apply(bg, "alpha")
		}
	}
	waiting := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.queue)
	}
	save(1)
	if d := <-entered; d > 5*time.Second || d < 3*time.Second {
		t.Errorf("a client that hangs gets %v", d)
	}
	save(20)
	if n := waiting(); n != 2 { // one to read the limits, one to read the rest
		t.Fatalf("%d commands wait", n)
	}
	// The last limits count, although their command was not added.
	free()
	<-entered
	free()
	<-entered
	free()
	r.m.settle("alpha")
	if l, _ := f.q.now(); l.Down != 20 {
		t.Error(l)
	}

	// Torrents leak, and the check is due.
	save(1)
	<-entered
	save(6)
	w.with(func() { f.torrentIP = w.home })
	// Only read by the silo's own goroutine, which hangs in the first command now.
	a.nextCheck = time.Now()
	free()
	eventually(t, "torrents stopped", func() bool { return !w.up("alpha") })
	r.phase("alpha", core.Blocked)
	if n := len(entered); n != 0 {
		t.Errorf("%d more limits came first", n)
	}
	r.m.settle("alpha")
	if n := waiting(); n != 0 {
		t.Errorf("%d commands are left", n)
	}
}

// A check that is due and cannot get through must not keep a stop waiting.
func TestStopBehindLimits(t *testing.T) {
	w := newWorld(t)
	f := w.add("alpha", "10.0.0.1", "10.0.0.2", true)
	r := w.run(slow, hour)
	r.phase("alpha", core.Running)
	r.m.settle("alpha")
	a := r.m.silos["alpha"]
	entered, release := make(chan struct{}, 99), make(chan struct{})
	f.q.with(func() {
		f.q.onLimits = func(context.Context) { entered <- struct{}{}; <-release }
	})
	r.m.Update(bg, "alpha", setLimits(1, 1))
	<-entered
	r.m.Update(bg, "alpha", setLimits(2, 2))
	a.nextCheck = time.Now()
	asked := w.asked("alpha")
	done := make(chan error, 1)
	go func() { done <- r.m.Stop(bg, "alpha") }()
	eventually(t, "the stop waits", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.queue) == 2
	})
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stop never came")
	}
	r.phase("alpha", core.Stopped)
	if w.asked("alpha") != asked {
		t.Error("a check came first")
	}
}

// A check that is due all the time must not keep commands waiting forever.
func TestLimitsWhileTheCheckIsAlwaysDue(t *testing.T) {
	w := newWorld(t)
	w.add("alpha", "", "10.0.0.2", true)
	r := w.run(func(o *Options) { o.CheckEvery, o.QuickEvery = time.Nanosecond, time.Nanosecond })
	r.phase("alpha", core.Blocked)
	a := r.m.silos["alpha"]
	for range 5 {
		r.m.Update(bg, "alpha", setLimits(5, 5))
		r.m.Apply(bg, "alpha")
		eventually(t, "nothing waits", func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return len(a.queue) == 0
		})
	}
}
