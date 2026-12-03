package manager

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

type cmdKind int

const (
	cmdStart cmdKind = iota
	cmdStop
	cmdApply
	cmdDelete
	cmdBrowser
	cmdCheck
	cmdAccept
	cmdPlug
	cmdHome
	cmdRefresh // apply settings that need no restart
	cmdLimits  // only the speed limits changed
)

// patient commands are not about safety. They read the newest settings when their
// turn comes, so one of a kind is enough, and a check that is due goes first.
func (k cmdKind) patient() bool { return k == cmdRefresh || k == cmdLimits }

// interrupts reports whether a command cancels what is going on. Anything that
// was in the middle of proving a silo safe has to begin again.
func (k cmdKind) interrupts() bool { return k == cmdStop || k == cmdApply || k == cmdDelete }

type command struct {
	kind cmdKind
	done chan error      // one answer, buffered
	ctx  context.Context // if set: do nothing once the caller has left
	plug chan core.PlugTest
}

var errInterrupted = errors.New("this was interrupted by another command")

// locks keep a silo blocked until a person acts. They survive a restart.
type locks struct {
	Address string `json:"address"` // the web address changed: cleared by AcceptAddress
	Escape  string `json:"escape"`  // a plug test found a leak: cleared by a passed plug test
}

func (l locks) reason() string { return strings.TrimSpace(l.Address + " " + l.Escape) }

type silo struct {
	m    *Manager
	slug string

	cmdMu sync.Mutex // keeps "stored as enabled" and the queue in the same order

	mu     sync.Mutex
	queue  []command
	closed bool
	cancel context.CancelFunc // ends the current operation
	st     core.State
	spec   spec.Silo // last one used
	webOK  bool
	// A stop that arrives during torrent-start is sent to the helper at once. In
	// the helper a stop beats a start, so a slow start cannot hold it up.
	starting bool
	early    chan struct{} // closed when that early stop was answered
	// Set while torrents cannot be stopped.
	trouble      error
	troubleSince time.Time

	wake chan struct{}
	beat atomic.Int64

	// Below: only touched by the goroutine.
	on         bool                 // should run
	torrentsOn bool                 // may be running; true whenever we are not sure
	applied    *core.Silo           // what it runs with
	tried      *spec.Silo           // what the last start used
	gate       *helper.PublicConfig // what the helper said when the gate was started
	pinned     string
	lock       locks
	lockLoaded bool
	lockDirty  bool
	downDue    bool // stopped, but some container still has to be stopped
	nextCheck  time.Time
	quickUntil time.Time
	watchFails int
	foreign    map[string]bool
}

func newSilo(m *Manager, s core.Silo) *silo {
	a := &silo{m: m, slug: s.Spec.Slug, wake: make(chan struct{}, 1), on: s.Enabled, torrentsOn: true, pinned: s.PinnedWebIP, spec: clone(s.Spec)}
	a.st = core.State{Slug: a.slug, Phase: core.Stopped, Parts: map[string]helper.PartState{}, Checks: []core.Check{}, FreeSpace: map[string]int64{}}
	if s.Enabled {
		a.st.Phase = core.Starting
	}
	a.alive()
	return a
}

func lockKey(slug string) string { return "manager.lock." + slug }
func plugKey(slug string) string { return "manager.plugtest." + slug }

func (a *silo) alive() { a.beat.Store(time.Now().UnixNano()) }

func (a *silo) state() core.State {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.st
	s.Parts = maps.Clone(s.Parts)
	s.Checks = slices.Clone(s.Checks)
	s.FreeSpace = maps.Clone(s.FreeSpace)
	if s.PlugTest != nil {
		p := *s.PlugTest
		p.Details = slices.Clone(p.Details)
		s.PlugTest = &p
	}
	return s
}

func (a *silo) phase() core.Phase { a.mu.Lock(); defer a.mu.Unlock(); return a.st.Phase }

func (a *silo) webAllowed() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.webOK }

func (a *silo) lastSpec() spec.Silo { a.mu.Lock(); defer a.mu.Unlock(); return clone(a.spec) }

// --- queue ---

func (a *silo) put(c command) (chan error, error) {
	c.done = make(chan error, 1)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, core.ErrNotFound
	}
	if c.kind.patient() && slices.ContainsFunc(a.queue, func(q command) bool { return q.kind == c.kind }) {
		c.done <- nil
		return c.done, nil
	}
	if c.kind == cmdHome {
		// First, because the silo may be on the home address now.
		a.queue = slices.Insert(a.queue, 0, c)
	} else {
		a.queue = append(a.queue, c)
	}
	if c.kind.interrupts() && a.cancel != nil {
		a.cancel()
	}
	if c.kind.interrupts() && a.starting && a.early == nil {
		early, s := make(chan struct{}), clone(a.spec)
		a.early = early
		go func() {
			defer close(early)
			a.m.either(a.m.ctx, a.slug, s, "torrent-stop", 90*time.Second)
		}()
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
	return c.done, nil
}

func (a *silo) send(k cmdKind) (chan error, error) { return a.put(command{kind: k}) }

func (a *silo) sendPlug(res chan core.PlugTest) (chan error, error) {
	return a.put(command{kind: cmdPlug, plug: res})
}

// ask sends a command and waits. A caller who gave up has been told that it did
// not work, so the command must not happen later on.
func (a *silo) ask(ctx context.Context, k cmdKind) error {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done, err := a.put(command{kind: k, ctx: cctx})
	if err != nil {
		return err
	}
	return a.wait(ctx, done)
}

// wait ends early if the silo is busy with torrents that cannot be stopped.
// That can take forever, and the person should hear about it.
func (a *silo) wait(ctx context.Context, done chan error) error {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		var giveUp error
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			giveUp = ctx.Err()
		case <-t.C:
			giveUp = a.stuck()
		}
		if giveUp != nil {
			// Both can be ready at once; the result is worth more.
			select {
			case err := <-done:
				return err
			default:
				return giveUp
			}
		}
	}
}

func (a *silo) stuck() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.trouble == nil || time.Since(a.troubleSince) < a.m.o.Patience {
		return nil
	}
	return fmt.Errorf("the torrent client cannot be stopped right now (%w); trying again until it works", a.trouble)
}

func (a *silo) setTrouble(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil && a.trouble == nil {
		a.troubleSince = time.Now()
	}
	a.trouble = err
}

func (a *silo) interrupt() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *silo) pop() (command, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.queue) == 0 {
		return command{}, false
	}
	c := a.queue[0]
	a.queue = a.queue[1:]
	return c, true
}

// checkFirst reports whether a check is due and the next command can wait for it.
func (a *silo) checkFirst() bool {
	if !a.on || time.Now().Before(a.nextCheck) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.queue) > 0 && a.queue[0].kind.patient()
}

// begin opens an operation. It is born cancelled if a command that would cancel
// it is already waiting.
func (a *silo) begin() context.Context {
	ctx, cancel := context.WithCancel(a.m.ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel = cancel
	if slices.ContainsFunc(a.queue, func(c command) bool { return c.kind.interrupts() }) {
		cancel()
	}
	return ctx
}

func (a *silo) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel()
	a.cancel = nil
}

// close refuses all further commands and answers the waiting ones.
func (a *silo) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for _, c := range a.queue {
		c.done <- core.ErrNotFound
	}
	a.queue = nil
}

// --- the goroutine ---

func (a *silo) loop() {
	defer a.close()
	a.init()
	for {
		a.alive()
		if a.m.ctx.Err() != nil {
			a.lastStop()
			return
		}
		// At most one check before each command, or one that does not get through
		// would come again and again.
		if a.checkFirst() {
			a.op(a.tick)
			a.alive()
		}
		if c, ok := a.pop(); ok {
			if a.handle(c) {
				return
			}
			continue
		}
		t := time.NewTimer(a.pause())
		select {
		case <-a.wake:
		case <-a.m.ctx.Done():
		case <-t.C:
			a.op(a.tick)
		}
		t.Stop()
	}
}

// pause is how long to wait for the next look. It ends at the planned check, or
// its random moment would count for nothing.
func (a *silo) pause() time.Duration {
	d := a.m.o.WatchEvery
	if a.on {
		d = min(d, max(time.Until(a.nextCheck), 100*time.Millisecond))
	}
	return d
}

func (a *silo) op(f func(context.Context)) {
	ctx := a.begin()
	defer a.end()
	f(ctx)
}

// init never trusts what an earlier controller left behind.
func (a *silo) init() {
	ctx, cancel := context.WithTimeout(a.m.ctx, 10*time.Second)
	var p *core.PlugTest
	if ok, err := a.m.store.GetSetting(ctx, plugKey(a.slug), &p); ok && err == nil && p != nil && !p.At.IsZero() {
		a.mu.Lock()
		a.st.PlugTest = p
		a.mu.Unlock()
	}
	cancel()
	if !a.stopTorrents(a.m.o.StartGrace) {
		return
	}
	if a.on {
		// Stopping never waits, starting does: all silos at once after a restart
		// would show that they belong together.
		a.nextCheck = time.Now().Add(random(a.m.o.StartSpread))
		a.mark(core.Starting, "Silos start one after another.")
		return
	}
	a.op(func(ctx context.Context) {
		a.downDue = true
		a.watchStopped(ctx)
	})
}

// lastStop runs when the controller exits: nobody would be checking.
func (a *silo) lastStop() {
	if !a.torrentsOn {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.m.o.ShutdownStop)
	defer cancel()
	if err := a.m.torrentStop(ctx, a.slug, a.lastSpec()); err != nil {
		log.Printf("manager: %s: torrents could not be stopped on exit: %v", a.slug, err)
	}
}

// handle runs one command. It reports whether the silo is gone.
func (a *silo) handle(c command) (gone bool) {
	if c.ctx != nil && c.ctx.Err() != nil {
		c.done <- c.ctx.Err()
		return false
	}
	ctx := a.begin()
	defer a.end()
	var err error
	switch c.kind {
	case cmdStart:
		a.on = true
		if a.phase() != core.Running {
			a.quickUntil = time.Now().Add(a.m.o.QuickFor)
			a.setPhase(core.Starting, "")
			c.done <- nil // the caller does not wait for the rest
			a.bringUp(ctx)
			return false
		}
	case cmdStop:
		err = a.stop()
	case cmdApply:
		a.apply(ctx, true)
	case cmdRefresh:
		a.apply(ctx, false)
	case cmdLimits:
		a.limits(ctx)
	case cmdDelete:
		if err = a.delete(); err == nil {
			a.mu.Lock()
			a.closed = true
			a.mu.Unlock()
			c.done <- nil
			return true
		}
	case cmdBrowser:
		err = a.browser(ctx)
	case cmdCheck:
		if !a.on {
			err = errors.New("this silo is stopped")
		} else if a.full(ctx); ctx.Err() != nil {
			err = errInterrupted
		}
	case cmdAccept:
		err = a.accept(ctx)
	case cmdPlug:
		var p core.PlugTest
		if p, err = a.plugTest(ctx); err == nil {
			c.plug <- p
		}
	case cmdHome:
		a.homeChanged(ctx)
	}
	c.done <- err
	return false
}

func (a *silo) tick(ctx context.Context) {
	switch {
	case !a.on:
		a.watchStopped(ctx)
	case !time.Now().Before(a.nextCheck):
		a.full(ctx)
	default:
		a.watch(ctx)
	}
}

// --- phases and events ---

// mark changes the phase without telling anyone yet. It is quick, so it can go
// before a stop; the event comes after.
func (a *silo) mark(p core.Phase, reason string) (announce func()) {
	a.mu.Lock()
	old, oldReason := a.st.Phase, a.st.Reason
	a.st.Phase, a.st.Reason = p, reason
	a.mu.Unlock()
	if p == old && (reason == oldReason || p != core.Blocked && p != core.Failed) {
		return func() {}
	}
	level, text := "info", ""
	switch p {
	case core.Starting:
		text = "Starting."
	case core.Checking:
		text = "Checking."
		if reason != "" {
			text = "Checking: " + reason + "."
		}
	case core.Running:
		text = "Running. All checks passed."
	case core.Stopped:
		text = "Stopped."
	case core.Blocked:
		level, text = "alarm", "Blocked, torrents are stopped. "+reason
	case core.Failed:
		level, text = "warn", "Not running. "+reason
	}
	return func() { a.m.event(a.slug, level, text) }
}

func (a *silo) setPhase(p core.Phase, reason string) { a.mark(p, reason)() }

// --- stopping torrents ---

var deadStates = map[string]bool{"": true, "missing": true, "created": true, "exited": true, "dead": true, "removing": true}

// torrentStop stops the torrent client once and looks whether it really stopped.
func (m *Manager) torrentStop(ctx context.Context, slug string, s spec.Silo) error {
	err := m.either(ctx, slug, s, "torrent-stop", 90*time.Second)
	if err == nil && m.stillRuns(ctx, s) {
		err = errors.New("it is still running after a stop")
	}
	return err
}

// stillRuns looks at the torrent client after a stop that reported success. If
// nothing can be seen, that report has to do.
func (m *Manager) stillRuns(ctx context.Context, s spec.Silo) bool {
	r, err := m.call(ctx, 10*time.Second, "status", helper.Request{Silo: s})
	return err == nil && !deadStates[r.Parts["qbit"].State]
}

// either runs an action that only needs the silo's name. The helper checks the
// whole silo first, so settings that became invalid (say, a storage place that
// was removed) would otherwise make it impossible to stop.
func (m *Manager) either(ctx context.Context, slug string, s spec.Silo, action string, max time.Duration) error {
	_, err := m.call(ctx, max, action, helper.Request{Silo: s})
	if err == nil || ctx.Err() != nil {
		return err
	}
	c, cerr := m.config(ctx)
	if cerr != nil || len(c.Storage) == 0 {
		return err
	}
	if _, err2 := m.call(ctx, max, action, helper.Request{Silo: nameOnly(slug, slices.Min(slices.Collect(maps.Keys(c.Storage))))}); err2 == nil {
		return nil
	}
	return err
}

func nameOnly(slug, storage string) spec.Silo {
	k := strings.Repeat("x", 24)
	return spec.Silo{Slug: slug, Domains: []string{"stop.invalid"}, VPN: map[string]string{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom"},
		Web: spec.WebExit{Kind: spec.WebVPN}, GateKey: k, CtrlKey: k, QbitUser: "tim", QbitPass: k, Storage: []string{storage}}
}

// stopTorrents does not give up until the torrents are stopped. It only returns
// false when the controller exits. After grace it raises an alarm, cuts the VPN
// and takes the whole silo down.
func (a *silo) stopTorrents(grace time.Duration) bool {
	begin := time.Now()
	alarmed := false
	var down chan error
	defer a.setTrouble(nil)
	for {
		a.alive()
		s := a.lastSpec()
		err := a.m.torrentStop(a.m.ctx, a.slug, s)
		if err == nil {
			if down != nil {
				// Wait for it, or it could stop the VPN in the middle of a later start.
				select {
				case <-down:
				case <-a.m.ctx.Done():
				}
			}
			break
		}
		if a.m.ctx.Err() != nil {
			return false
		}
		a.setTrouble(err)
		if time.Since(begin) >= grace {
			if !alarmed {
				alarmed = true
				a.mark(core.Blocked, "The torrent client could not be stopped: "+err.Error()+". Trying again until it works.")
				a.m.event(a.slug, "alarm", "The torrent client could not be stopped. Cutting the VPN and trying again until it works.")
			}
			a.m.cutVPN(&s) // works without the helper
			if down == nil {
				down = make(chan error, 1)
				a.m.wg.Go(func() { down <- a.m.either(a.m.ctx, a.slug, s, "down", 2*time.Minute) })
			}
		}
		stopped := false
		select {
		case <-a.m.ctx.Done():
			return false
		case derr := <-down:
			down = nil
			// "down" stops the torrent client too.
			stopped = derr == nil && !a.m.stillRuns(a.m.ctx, s)
			if !stopped {
				sleep(a.m.ctx, a.m.o.StopRetry)
			}
		case <-time.After(a.m.o.StopRetry):
		}
		if stopped {
			break
		}
	}
	a.torrentsOn = false
	a.mu.Lock()
	a.st.DownSpeed, a.st.UpSpeed, a.st.Port = 0, 0, 0
	a.mu.Unlock()
	if alarmed {
		a.m.event(a.slug, "warn", "The torrent client is stopped now.")
	}
	return true
}

// block is the answer to every failed safety check. The stop comes first.
func (a *silo) block(reason string, v *verdict) {
	was := a.phase()
	announce := a.mark(core.Blocked, reason)
	if v != nil && v.torrentBad && a.torrentsOn {
		a.cut()
	}
	if !a.stopTorrents(0) {
		return
	}
	a.mark(core.Blocked, reason) // stopTorrents may have put its own reason there
	if v != nil && (v.webBad || a.lock.reason() != "") {
		a.m.call(a.m.ctx, 30*time.Second, "browser-stop", helper.Request{Silo: a.lastSpec()})
	}
	announce()
	if was != core.Blocked {
		a.quickUntil = time.Now().Add(a.m.o.QuickFor)
	}
	a.schedule()
}

// cut comes before a stop if the torrent address is wrong. A client that is told
// to stop says goodbye to its trackers. Without a VPN it cannot.
func (a *silo) cut() {
	s := a.lastSpec()
	a.m.cutVPN(&s)
}

func (a *silo) fail(reason string) {
	was := a.phase()
	if a.torrentsOn && !a.stopTorrents(0) {
		return
	}
	a.setPhase(core.Failed, reason)
	if was != core.Failed {
		a.quickUntil = time.Now().Add(a.m.o.QuickFor)
	}
	a.schedule()
}

// schedule sets the next full check. A little chance keeps the silos from all
// asking at the same second, which would show that they belong together.
func (a *silo) schedule() {
	every := a.m.o.CheckEvery
	if every <= 0 {
		every = time.Duration(a.m.settings(a.m.ctx).CheckMinutes) * time.Minute
	}
	if time.Now().Before(a.quickUntil) {
		every = min(every, a.m.o.QuickEvery)
	}
	a.nextCheck = time.Now().Add(around(every))
}

// --- loading ---

func (a *silo) load(ctx context.Context) (*core.Silo, error) {
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := a.m.store.GetSilo(lctx, a.slug)
	if err != nil {
		return nil, err
	}
	if !a.lockLoaded {
		var l locks
		if _, err := a.m.store.GetSetting(lctx, lockKey(a.slug), &l); err != nil {
			return nil, err
		}
		a.lock, a.lockLoaded = l, true
	}
	// Only AcceptAddress may change a pinned address. Anything else is an old
	// copy that someone wrote back.
	if a.pinned == "" {
		a.pinned = s.PinnedWebIP
	} else if s.PinnedWebIP != a.pinned {
		s.PinnedWebIP = a.pinned
		if err := a.savePin(ctx, a.pinned); err != nil {
			return nil, err
		}
	}
	if a.lockDirty {
		a.saveLock(a.lock)
	}
	a.mu.Lock()
	a.spec = clone(s.Spec)
	a.mu.Unlock()
	return s, nil
}

func (a *silo) savePin(ctx context.Context, ip string) error {
	return a.m.Update(ctx, a.slug, func(s *core.Silo) error { s.PinnedWebIP = ip; return nil })
}

// saveLock takes effect even if it cannot be saved now; load tries again.
func (a *silo) saveLock(l locks) error {
	a.lock = l
	ctx, cancel := context.WithTimeout(a.m.ctx, 10*time.Second)
	defer cancel()
	err := a.m.store.PutSetting(ctx, lockKey(a.slug), l)
	a.lockDirty = err != nil
	if err != nil {
		a.m.event(a.slug, "warn", "The lock of this silo could not be saved.")
	}
	return err
}

func (a *silo) status(ctx context.Context) (map[string]helper.PartState, error) {
	r, err := a.m.call(ctx, 15*time.Second, "status", helper.Request{Silo: a.lastSpec()})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.st.Parts = maps.Clone(r.Parts)
	a.mu.Unlock()
	return r.Parts, nil
}

func (a *silo) record(v *verdict) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.TorrentIP, a.st.WebIP = v.torrent, v.web
	a.st.Checks = slices.Clone(v.checks)
	a.webOK = v.webOK && a.lock.reason() == ""
}

func (a *silo) addCheck(c core.Check) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.Checks = append(slices.DeleteFunc(slices.Clone(a.st.Checks), func(x core.Check) bool { return x.Name == c.Name }), c)
}

func (a *silo) noWeb() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.webOK = false
}

// --- starting ---

// bringUp is the only way to running torrents. Everything in it happens in one
// go: if ctx ends at any point, nothing proved so far counts.
func (a *silo) bringUp(ctx context.Context) {
	defer func() {
		// Whatever way we leave: torrents only stay up in the phase Running.
		if a.torrentsOn && a.phase() != core.Running {
			a.stopTorrents(0)
		}
	}()
	if a.torrentsOn {
		a.mark(core.Starting, "")
		if !a.stopTorrents(0) {
			return
		}
	}
	gaveUp := func() bool { return ctx.Err() != nil }
	// A retry stays "blocked" until it works, so the page does not flicker.
	phase := func(p core.Phase) {
		if cur := a.phase(); cur != core.Blocked && cur != core.Failed {
			a.setPhase(p, "")
		}
	}
	phase(core.Starting)
	if a.phase() == core.Starting {
		a.quickUntil = time.Now().Add(a.m.o.QuickFor)
	}
	s, err := a.load(ctx)
	if gaveUp() {
		return
	}
	if errors.Is(err, core.ErrNotFound) {
		a.stop() // deleted by someone else
		return
	}
	if err != nil {
		a.fail("The silo's settings could not be read.")
		return
	}
	a.tried = &s.Spec
	a.alive()
	if _, err := a.m.call(ctx, 5*time.Minute, "network", helper.Request{Silo: s.Spec}); err != nil {
		if !gaveUp() {
			a.noWeb()
			a.fail("The VPN and the gate could not be started: " + err.Error() + ".")
		}
		return
	}
	// Asked now, because the gate only lets through the address site that the
	// helper has now.
	c, err := a.m.configAt(ctx, 0)
	if gaveUp() {
		return
	}
	if err != nil {
		a.noWeb()
		a.fail("The helper's settings could not be read: " + err.Error() + ".")
		return
	}
	a.gate = c
	a.alive()
	if err := a.m.waitVPN(ctx, &s.Spec); err != nil {
		if !gaveUp() {
			a.noWeb()
			a.status(ctx)
			a.fail(sentence(err) + ".")
		}
		return
	}
	phase(core.Checking)
	before, err := a.status(ctx)
	if gaveUp() {
		return
	}
	if err != nil {
		a.block("The state of the containers could not be read.", nil)
		return
	}
	a.alive()
	v := a.m.checkAddresses(ctx, a.gate, &s.Spec, a.pinned, 5, nil)
	a.alive()
	if gaveUp() {
		return
	}
	a.judge(&v)
	a.record(&v)
	if !v.ok() {
		a.block(v.reason(), &v)
		return
	}
	if r := a.lock.reason(); r != "" {
		a.block(r, &v)
		return
	}
	if v.pin {
		if err := a.savePin(ctx, v.web); err != nil {
			if !gaveUp() {
				a.block("The web address could not be saved.", nil)
			}
			return
		}
		a.pinned, s.PinnedWebIP = v.web, v.web
	}
	if !a.startTorrents(ctx, s, v.home) {
		return
	}
	a.alive()
	after, err := a.status(ctx)
	if gaveUp() {
		return
	}
	switch {
	case err != nil:
		a.block("The state of the containers could not be read.", nil)
		return
	case !after["vpn"].Since.Equal(before["vpn"].Since):
		// The addresses we checked belong to a VPN that no longer exists.
		a.block("The VPN restarted during the checks.", nil)
		return
	case after["qbit"].Broken || deadStates[after["qbit"].State]:
		a.fail("The torrent client did not stay up.")
		return
	}
	q, err := a.client(s)
	if err == nil {
		err = a.waitQbit(ctx, q)
	}
	if gaveUp() {
		return
	}
	set := core.Check{Name: "settings", Detail: "qBittorrent did not answer.", At: time.Now()}
	if err == nil {
		set = a.maintain(ctx, s, q)
	}
	if gaveUp() {
		return
	}
	a.addCheck(set)
	if !set.OK {
		a.block(set.Detail, nil)
		return
	}
	a.applied = s
	a.watchFails = 0
	a.setPhase(core.Running, "")
	a.schedule()
}

// startTorrents is the last gate before torrents run.
func (a *silo) startTorrents(ctx context.Context, s *core.Silo, home string) bool {
	if now := a.m.home.known(); now != home {
		a.block("The home address changed during the checks.", nil)
		return false
	}
	a.mu.Lock()
	ok := ctx.Err() == nil
	a.starting = ok
	a.mu.Unlock()
	if !ok {
		return false
	}
	a.torrentsOn = true
	// Not cancelled by a command: a start that is cut off half way could still
	// take effect after the stop that follows. The early stop ends it instead.
	_, err := a.m.call(context.WithoutCancel(ctx), 5*time.Minute, "torrent-start", helper.Request{Silo: s.Spec})
	a.mu.Lock()
	early := a.early
	a.starting, a.early = false, nil
	a.mu.Unlock()
	if early != nil {
		<-early // or it could hit a later start
	}
	if ctx.Err() != nil {
		return false // bringUp stops the torrents
	}
	if err != nil {
		a.fail("The torrent client could not be started: " + err.Error() + ".")
		return false
	}
	return true
}

// judge turns a changed pinned address into a lock.
func (a *silo) judge(v *verdict) {
	if v.changed != "" {
		l := a.lock
		l.Address = v.changed + " Accept the new address to go on."
		if l != a.lock {
			a.saveLock(l)
		}
	}
}

func (a *silo) client(s *core.Silo) (QbitClient, error) {
	if a.m.o.Qbit != nil {
		if q := a.m.o.Qbit(*s); q != nil {
			return q, nil
		}
	}
	return nil, errors.New("no qBittorrent client")
}

func (a *silo) waitQbit(ctx context.Context, q QbitClient) error {
	end := time.Now().Add(a.m.o.QbitWait)
	for {
		qctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := q.Prefs(qctx)
		cancel()
		a.alive()
		if err == nil || ctx.Err() != nil || time.Now().After(end) {
			return err
		}
		sleep(ctx, a.m.o.VPNPoll)
	}
}

// --- checking ---

// full is one complete cycle.
func (a *silo) full(ctx context.Context) {
	if a.phase() != core.Running {
		a.bringUp(ctx)
		return
	}
	s := a.applied
	if !a.healthy(ctx) || ctx.Err() != nil {
		return
	}
	if c, err := a.m.config(ctx); err == nil && echoURL(c) != echoURL(a.gate) {
		// The gate would refuse the new site, which would look like a dead exit.
		a.m.event(a.slug, "info", "The site that tells the addresses of the silos was changed. Starting again with the new one.")
		a.restart(ctx)
		return
	}
	// The same site for the whole check, even if the helper's settings change now.
	v := a.m.checkAddresses(ctx, a.gate, &s.Spec, a.pinned, 1, func(cut bool, why string) {
		if !a.torrentsOn {
			return
		}
		a.mark(core.Checking, why) // block tells the person
		if cut {
			a.noWeb()
			a.cut()
		}
		a.stopTorrents(0)
	})
	if ctx.Err() != nil {
		return
	}
	a.judge(&v)
	old := a.lastCheck("settings")
	a.record(&v)
	if !v.ok() {
		a.block(v.reason(), &v)
		return
	}
	if old != nil {
		a.addCheck(*old) // keep showing it until the new result is there
	}
	set := core.Check{Name: "settings", Detail: "qBittorrent did not answer.", At: time.Now()}
	if q, err := a.client(s); err == nil {
		set = a.maintain(ctx, s, q)
	}
	if ctx.Err() != nil {
		return
	}
	a.addCheck(set)
	if !set.OK {
		a.block(set.Detail, nil)
		return
	}
	a.schedule()
}

func (a *silo) lastCheck(name string) *core.Check {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.st.Checks {
		if c.Name == name {
			return &c
		}
	}
	return nil
}

// healthy looks at the containers of a running silo and reacts to trouble. It
// reports whether the silo is still running.
func (a *silo) healthy(ctx context.Context) bool {
	parts, err := a.status(ctx)
	if ctx.Err() != nil {
		return false
	}
	switch {
	case err != nil:
		a.block("The state of the containers could not be read.", nil)
	case parts["vpn"].State != "running":
		a.noWeb()
		a.block("The VPN container is not running.", nil)
	case parts["gate"].State != "running":
		a.noWeb()
		a.block("The gate is not running.", nil)
	case parts["qbit"].Broken:
		a.m.event(a.slug, "warn", "The VPN restarted underneath the torrent client. Stopping it, checking again, then starting it.")
		a.mark(core.Checking, "the VPN restarted")
		if a.stopTorrents(0) {
			a.bringUp(ctx)
		}
	case deadStates[parts["qbit"].State]:
		a.fail("The torrent client stopped by itself.")
	default:
		return true
	}
	return false
}

// watch is the quick look between two full checks.
func (a *silo) watch(ctx context.Context) {
	parts, err := a.status(ctx)
	if ctx.Err() != nil {
		return
	}
	if a.phase() != core.Running {
		// Belt and braces: someone else started it, or a stop did not last.
		if err == nil && !deadStates[parts["qbit"].State] {
			a.m.event(a.slug, "alarm", "The torrent client was running without passed checks. Stopping it.")
			a.torrentsOn = true
			a.stopTorrents(0)
		}
		return
	}
	if err != nil {
		// Once may be a helper restart. Twice is a failed check.
		if a.watchFails++; a.watchFails > 1 {
			a.block("The state of the containers could not be read.", nil)
		}
		return
	}
	a.watchFails = 0
	if q := parts["qbit"]; parts["vpn"].State != "running" || parts["gate"].State != "running" || q.Broken || deadStates[q.State] {
		a.healthy(ctx)
		return
	}
	a.quickNumbers(ctx)
}

// quickNumbers keeps speeds fresh and catches a disk that fills up quickly.
// Trouble here is left to the full check.
func (a *silo) quickNumbers(ctx context.Context) {
	q, err := a.client(a.applied)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tr, err := q.Transfer(ctx)
	if err != nil {
		return
	}
	a.numbers(a.applied, tr)
	if tr.FreeSpace < 0 {
		return
	}
	if st := a.applied.Spec.Storage; len(st) > 0 && tr.FreeSpace < a.m.settings(ctx).minFree(st[0], a.m.o.DefaultMinFreeGB) {
		if list, err := q.List(ctx); err == nil {
			a.freeSpace(ctx, a.applied, q, list)
		}
	}
}

// watchStopped makes sure a stopped silo is really stopped.
func (a *silo) watchStopped(ctx context.Context) {
	parts, err := a.status(ctx)
	if err != nil || ctx.Err() != nil {
		return
	}
	live := false
	for _, n := range []string{"qbit", "vpn", "gate", "browser", "cross"} {
		live = live || !deadStates[parts[n].State]
	}
	if !deadStates[parts["qbit"].State] {
		a.torrentsOn = true
		a.m.event(a.slug, "alarm", "The torrent client of this stopped silo was running. Stopping it.")
		if !a.stopTorrents(0) {
			return
		}
	}
	if a.downDue && live {
		a.stop()
		return
	}
	if a.downDue {
		a.downDue = false
		a.setPhase(core.Stopped, "")
	}
}

func (a *silo) homeChanged(ctx context.Context) {
	if !a.on {
		return
	}
	if t, w := a.using(a.m.home.known()); t || w {
		a.noWeb()
		a.block("The home address changed and is now the one this silo uses.", &verdict{torrentBad: t, webBad: w})
		return
	}
	// Not all silos at the same moment, and not right after the home lookup.
	if at := time.Now().Add(random(a.m.o.RecheckSpread)); at.Before(a.nextCheck) {
		a.nextCheck = at
	}
}

// using reports whether the silo's torrents or its website were last seen on an
// address that they must not use if it is the home address.
func (a *silo) using(home string) (torrent, web bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if home == "" {
		return false, false
	}
	return a.st.TorrentIP == home, a.st.WebIP == home && a.spec.Web.Kind != spec.WebHome
}

func (a *silo) usesAddress(home string) bool {
	t, w := a.using(home)
	return t || w
}

// --- commands ---

func (a *silo) stop() error {
	a.on = false
	a.noWeb()
	if !a.stopTorrents(0) {
		return errors.New("the controller is shutting down")
	}
	a.alive()
	err := a.m.either(a.m.ctx, a.slug, a.lastSpec(), "down", 4*time.Minute)
	a.mu.Lock()
	a.st.Checks, a.st.TorrentIP, a.st.WebIP, a.st.Torrents, a.st.Ratio = []core.Check{}, "", "", 0, 0
	a.mu.Unlock()
	a.applied, a.tried = nil, nil
	if err != nil {
		a.downDue = true
		a.setPhase(core.Failed, "Torrents are stopped, but the rest could not be stopped: "+err.Error()+".")
		return err
	}
	a.downDue = false
	a.setPhase(core.Stopped, "")
	a.status(a.m.ctx)
	return nil
}

// apply restarts the silo if its spec changed. Without force, a silo that is not
// running and whose spec is the same is left to its timer.
func (a *silo) apply(ctx context.Context, force bool) {
	if !a.on {
		// Keep the copy fresh: stopping and logs use it.
		a.load(ctx)
		return
	}
	s, err := a.load(ctx)
	if err == nil && a.phase() == core.Running && a.applied != nil && sameSpec(s.Spec, a.applied.Spec) {
		a.applied = s
		a.setLimits(ctx, s)
		return
	}
	// Nothing was tried yet: the start that is planned will read everything.
	if err == nil && !force && (a.tried == nil || sameSpec(s.Spec, *a.tried)) {
		return
	}
	a.restart(ctx)
}

// restart is not an alarm: torrents stop and come back through the full checks.
func (a *silo) restart(ctx context.Context) {
	a.noWeb()
	announce := a.mark(core.Starting, "")
	if !a.stopTorrents(0) {
		return
	}
	a.mark(core.Starting, "")
	announce()
	a.bringUp(ctx)
}

// limits reads only the speed limits again. Any other change waits for Apply.
func (a *silo) limits(ctx context.Context) {
	if a.phase() != core.Running || a.applied == nil {
		return // the next start reads them
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := a.m.store.GetSilo(lctx, a.slug)
	if err != nil {
		a.m.event(a.slug, "warn", "The speed limits could not be read.")
		return
	}
	a.applied.Limits = s.Limits
	a.setLimits(ctx, a.applied)
}

// setLimits makes qBittorrent obey the speed limits. They are about comfort, not
// safety, so a failure is only a warning; the next round tries again. They must
// not hold up a check for long, so a client that hangs gets little time.
func (a *silo) setLimits(ctx context.Context, s *core.Silo) {
	q, err := a.client(s)
	if err == nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err = q.SetLimits(lctx, s.Limits.Down, s.Limits.Up)
	}
	if err != nil && ctx.Err() == nil {
		a.m.event(a.slug, "warn", "The speed limits could not be set: "+helper.Redact(err.Error())+".")
	}
}

// sameSpec takes an empty list and a missing one as the same.
func sameSpec(a, b spec.Silo) bool {
	for _, s := range []*spec.Silo{&a, &b} {
		if len(s.Domains) == 0 {
			s.Domains = nil
		}
		if len(s.Storage) == 0 {
			s.Storage = nil
		}
		if len(s.VPN) == 0 {
			s.VPN = nil
		}
	}
	return reflect.DeepEqual(a, b)
}

func (a *silo) delete() error {
	if a.on || a.torrentsOn {
		if err := a.stop(); err != nil {
			return err
		}
	}
	if err := a.m.either(a.m.ctx, a.slug, a.lastSpec(), "remove", 4*time.Minute); err != nil {
		return fmt.Errorf("the containers could not be removed: %w", err)
	}
	ctx, cancel := context.WithTimeout(a.m.ctx, 15*time.Second)
	defer cancel()
	a.m.storeMu.Lock()
	err := a.m.store.DeleteSilo(ctx, a.slug)
	a.m.storeMu.Unlock()
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	// A later silo with this name must not inherit anything. Failing is harmless:
	// at worst a lock or a reserved address stays.
	a.m.book.forget(ctx, a.slug)
	a.m.store.PutSetting(ctx, lockKey(a.slug), locks{})
	a.m.store.PutSetting(ctx, plugKey(a.slug), core.PlugTest{})
	a.m.mu.Lock()
	delete(a.m.silos, a.slug)
	a.m.mu.Unlock()
	a.m.event(a.slug, "info", "Deleted. Torrent files were left alone.")
	return nil
}

func (a *silo) browser(ctx context.Context) error {
	if !a.on {
		return errors.New("start the silo first")
	}
	if !a.webAllowed() {
		return errors.New("the web address is not known to be safe right now, so the browser stays off")
	}
	_, err := a.m.call(ctx, 5*time.Minute, "browser-start", helper.Request{Silo: a.lastSpec()})
	a.status(a.m.ctx)
	return err
}

func (a *silo) accept(ctx context.Context) error {
	a.mu.Lock()
	web := a.st.WebIP
	a.mu.Unlock()
	if !a.on || web == "" {
		return errors.New("the web address is not known; start the silo first")
	}
	if _, err := a.load(ctx); err != nil {
		return err
	}
	home, err := a.m.home.since(ctx, time.Now())
	if err != nil {
		return errors.New("the home address is not known, so the new address cannot be compared with it: " + helper.Redact(err.Error()))
	}
	if web == home && a.lastSpec().Web.Kind != spec.WebHome {
		return errors.New("this is your home address")
	}
	others, err := a.m.book.claim(ctx, a.slug, home, []string{web}, nil, nil)
	if err != nil {
		return err
	}
	if o := others[web]; o != "" {
		return fmt.Errorf("silo %s uses this address", o)
	}
	if err := a.savePin(ctx, web); err != nil {
		return err
	}
	a.pinned = web
	if l := a.lock; l.Address != "" {
		l.Address = ""
		if err := a.saveLock(l); err != nil {
			return err
		}
	}
	a.m.event(a.slug, "info", "The web address "+web+" was accepted.")
	if a.phase() != core.Running {
		a.setPhase(core.Starting, "")
	}
	a.full(ctx)
	return nil
}

func sentence(err error) string {
	s := err.Error()
	return strings.ToUpper(s[:1]) + s[1:]
}
