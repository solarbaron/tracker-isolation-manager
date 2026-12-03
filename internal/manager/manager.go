// Package manager owns every silo's life cycle: starting, checking, stopping.
//
// Each silo has one goroutine (see silo.go). Only that goroutine starts or
// stops the silo's torrents, so two commands can never disagree about whether
// torrents may run. Commands wait in a queue. Stop, Apply and Delete also cancel
// whatever the goroutine is doing at that moment.
package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

// Options tune the manager. The zero value is right for real use, except that
// Qbit must be set.
type Options struct {
	// Qbit makes the qBittorrent client of a silo. Without it no silo can pass
	// its settings check.
	Qbit func(s core.Silo) QbitClient
	// ForcedPrefs are the qBittorrent settings every silo must have. Pass
	// qbit.ForcedPrefs, so that there is one list. Without it a shorter one is used.
	ForcedPrefs func() map[string]any
	// HomeIP skips asking for the home address. Tests only.
	HomeIP string
	// HomeEcho is the site that is asked for the home address. It is not the one
	// the silos ask: one site must not see the home address and all exits. Empty =
	// checkip.amazonaws.com, and in test mode the silos' site.
	HomeEcho string
	// HomeLookup replaces the way the home address is looked up. Tests only.
	HomeLookup func(ctx context.Context) (string, error)
	// Dial replaces how the gates are reached. Tests only.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)

	WatchEvery time.Duration // quick look at the containers
	CheckEvery time.Duration // full check; 0 = the check_minutes setting
	QuickEvery time.Duration // full check just after a start or a failure
	QuickFor   time.Duration // how long "just after" lasts

	VPNWait     time.Duration // how long a VPN may take to come up
	VPNPoll     time.Duration
	QbitWait    time.Duration // how long qBittorrent may take to answer after a start
	MaintainMax time.Duration // limit for one round of qBittorrent upkeep
	HTTPTimeout time.Duration // one address question
	StopRetry   time.Duration // pause between tries to stop torrents
	Patience    time.Duration // how long a caller waits while torrents cannot be stopped
	StartGrace  time.Duration // how long the helper may be missing at our own start before an alarm
	PlugWait    time.Duration // pause after the VPN was stopped in a plug test

	HomeEvery     time.Duration // how often the home address is looked up, give or take
	HomeMaxAge    time.Duration // older than this counts as unknown
	AddressMemory time.Duration // how long an address stays reserved for the silo last seen on it
	EventEvery    time.Duration // the same text is recorded at most this often
	HangLimit     time.Duration // a silo's goroutine that is silent this long is treated as stuck
	ShutdownStop  time.Duration // time to stop torrents when the controller exits

	// Pauses of a random length. They keep the home address and the silos' exits
	// from showing up at the same moment, which would show that they belong
	// together. Negative = no pause.
	HomeGap       time.Duration // between a home lookup and a question through a silo: half to one and a half times this
	AskGap        time.Duration // at most this, between the two questions of one check
	StartSpread   time.Duration // at most this, before an enabled silo starts after a controller start
	RecheckSpread time.Duration // at most this, before a silo is checked again after the home address changed

	// DefaultMinFreeGB applies to storage with no limit of its own.
	DefaultMinFreeGB int
}

func (o *Options) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.WatchEvery, 30*time.Second)
	set(&o.QuickEvery, 30*time.Second)
	set(&o.QuickFor, 5*time.Minute)
	set(&o.VPNWait, 2*time.Minute)
	set(&o.VPNPoll, 2*time.Second)
	set(&o.QbitWait, 2*time.Minute)
	set(&o.MaintainMax, 2*time.Minute)
	// The gate gives an exit 18 seconds, so this must be longer to see its answer.
	set(&o.HTTPTimeout, 25*time.Second)
	set(&o.StopRetry, 2*time.Second)
	set(&o.Patience, 3*time.Second)
	set(&o.StartGrace, 20*time.Second)
	set(&o.PlugWait, 5*time.Second)
	set(&o.HomeEvery, 10*time.Minute)
	set(&o.HomeMaxAge, 15*time.Minute)
	set(&o.AddressMemory, 30*24*time.Hour)
	set(&o.EventEvery, 10*time.Minute)
	set(&o.HangLimit, 15*time.Minute)
	set(&o.ShutdownStop, 8*time.Second)
	pause := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	pause(&o.HomeGap, 4*time.Second)
	pause(&o.AskGap, 3*time.Second)
	pause(&o.StartSpread, 45*time.Second)
	pause(&o.RecheckSpread, time.Minute)
	if o.ForcedPrefs == nil {
		o.ForcedPrefs = forcedPrefs
	}
	if o.DefaultMinFreeGB == 0 {
		o.DefaultMinFreeGB = 20
	}
}

// Settings is the JSON value of the setting "settings".
type Settings struct {
	CheckMinutes       int            `json:"check_minutes"`
	MinFreeGB          map[string]int `json:"min_free_gb"`
	BrowserIdleMinutes int            `json:"browser_idle_minutes"`
}

// minFree is in bytes. 0 switches the rule off.
func (s Settings) minFree(storage string, fallbackGB int) int64 {
	gb, ok := s.MinFreeGB[storage]
	if !ok {
		gb = fallbackGB
	}
	return int64(max(gb, 0)) << 30
}

type Manager struct {
	store core.Store
	h     core.Helper
	o     Options
	home  *home
	book  *book

	dialer net.Dialer // reaches the gates, and the home address site

	ctx    context.Context // ends when the controller shuts down
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	silos  map[string]*silo
	closed bool
	cfg    *helper.PublicConfig
	cfgAt  time.Time
	free   map[string]freeValue // by storage name

	// storeMu makes "read a silo, change it, write it back" one step.
	storeMu sync.Mutex

	evMu   sync.Mutex
	evSeen map[string]time.Time
}

type freeValue struct {
	bytes int64
	at    time.Time
}

var _ core.Manager = (*Manager)(nil)

func New(store core.Store, h core.Helper, o Options) *Manager {
	o.defaults()
	m := &Manager{store: store, h: h, o: o, silos: map[string]*silo{}, free: map[string]freeValue{}, evSeen: map[string]time.Time{}}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.dialer.Timeout = 10 * time.Second
	m.home = newHome(m)
	m.book = &book{m: m}
	return m
}

// Run takes over all silos: torrents left running by an earlier controller are
// stopped, and enabled silos are started through the full checks. It returns
// when ctx ends, after stopping all torrents (nobody would be checking them).
func (m *Manager) Run(ctx context.Context) error {
	for {
		err := m.loadAll(ctx)
		if err == nil {
			break
		}
		log.Printf("manager: the database could not be read: %v", err)
		select {
		case <-ctx.Done():
			m.shutdown()
			return ctx.Err()
		case <-time.After(m.o.StopRetry):
		}
	}
	m.wg.Go(func() { m.home.get(m.ctx, 0) }) // known even if no silo is started
	watch := time.NewTicker(m.o.WatchEvery)
	defer watch.Stop()
	home := time.NewTimer(around(m.o.HomeEvery))
	defer home.Stop()
	for {
		select {
		case <-ctx.Done():
			m.shutdown()
			return ctx.Err()
		case <-home.C:
			home.Reset(around(m.o.HomeEvery))
			m.wg.Go(func() { m.home.get(m.ctx, 0) })
		case <-watch.C:
			m.watchdog()
		}
	}
}

func (m *Manager) loadAll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ss, err := m.store.ListSilos(ctx)
	if err != nil {
		return err
	}
	for _, s := range ss {
		m.ensure(s)
	}
	return nil
}

func (m *Manager) shutdown() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(m.o.ShutdownStop + 5*time.Second):
	}
}

// watchdog covers the case nothing else can: a goroutine that hangs inside a
// call would silently end all checks of its silo.
func (m *Manager) watchdog() {
	for _, a := range m.all() {
		quiet := time.Since(time.Unix(0, a.beat.Load()))
		if quiet < m.o.HangLimit {
			continue
		}
		m.event(a.slug, "alarm", "The checks of this silo are stuck. Stopping its torrents.")
		m.wg.Go(func() {
			ctx, cancel := context.WithTimeout(m.ctx, 90*time.Second)
			defer cancel()
			m.torrentStop(ctx, a.slug, a.lastSpec())
		})
	}
}

func (m *Manager) alive(slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.silos[slug]; a != nil {
		a.alive()
	}
}

func (m *Manager) all() []*silo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*silo, 0, len(m.silos))
	for _, k := range slices.Sorted(maps.Keys(m.silos)) {
		out = append(out, m.silos[k])
	}
	return out
}

// ensure returns the silo's goroutine, starting it if there is none.
func (m *Manager) ensure(s core.Silo) *silo {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.silos[s.Spec.Slug]; a != nil {
		return a
	}
	a := newSilo(m, s)
	if m.closed {
		a.close()
		return a
	}
	m.silos[s.Spec.Slug] = a
	m.wg.Go(a.loop)
	return a
}

func (m *Manager) get(ctx context.Context, slug string) (*silo, error) {
	m.mu.Lock()
	a := m.silos[slug]
	m.mu.Unlock()
	if a != nil {
		return a, nil
	}
	s, err := m.store.GetSilo(ctx, slug)
	if err != nil {
		return nil, err
	}
	return m.ensure(*s), nil
}

// Update changes a stored silo in one step. Everyone who edits silos while the
// manager runs should use it, so that no edit is lost. Changed speed limits take
// effect at once; everything else needs Apply.
func (m *Manager) Update(ctx context.Context, slug string, f func(*core.Silo) error) error {
	limits, err := m.update(ctx, slug, f)
	if err != nil || !limits {
		return err
	}
	m.mu.Lock()
	a := m.silos[slug]
	m.mu.Unlock()
	if a != nil {
		a.send(cmdLimits)
	}
	return nil
}

func (m *Manager) update(ctx context.Context, slug string, f func(*core.Silo) error) (limits bool, err error) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := m.store.GetSilo(ctx, slug)
	if err != nil {
		return false, err
	}
	old := s.Limits
	if err := f(s); err != nil {
		return false, err
	}
	return s.Limits != old, m.store.PutSilo(ctx, s)
}

func (m *Manager) setEnabled(ctx context.Context, slug string, on bool) error {
	return m.Update(ctx, slug, func(s *core.Silo) error { s.Enabled = on; return nil })
}

func (m *Manager) State(slug string) (core.State, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, err := m.get(ctx, slug)
	if err != nil {
		return core.State{}, false
	}
	return a.state(), true
}

func (m *Manager) States() []core.State {
	m.loadAll(context.Background())
	out := []core.State{}
	for _, a := range m.all() {
		out = append(out, a.state())
	}
	return out
}

// HomeIP is the home address that exits are compared with, or "" while it is
// not known (never learned, or too old to count).
func (m *Manager) HomeIP() string {
	ip, ok := m.home.cached(m.o.HomeMaxAge)
	m.mu.Lock()
	c := m.cfg
	m.mu.Unlock()
	if !ok || c != nil && m.oneSite(c) != nil {
		return ""
	}
	return ip
}

// Running reports whether a silo's torrents run and its last check passed. It
// asks nobody, so it can be called before every request to a silo: the names of
// containers that are not there must not be looked up.
func (m *Manager) Running(slug string) bool {
	m.mu.Lock()
	a := m.silos[slug]
	m.mu.Unlock()
	return a != nil && a.phase() == core.Running
}

// WebAllowed reports whether website traffic of a silo is safe right now: its
// web address was read, is not the home address (unless it should be), is not
// shared and has not changed. Anything that forwards website traffic for a silo
// should ask here first.
func (m *Manager) WebAllowed(slug string) bool {
	m.mu.Lock()
	a := m.silos[slug]
	m.mu.Unlock()
	return a != nil && a.webAllowed()
}

// Start returns once the wish is stored. Watch State for the rest.
func (m *Manager) Start(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	a.cmdMu.Lock()
	defer a.cmdMu.Unlock()
	if err := m.setEnabled(ctx, slug, true); err != nil {
		return err
	}
	_, err = a.send(cmdStart)
	return err
}

// Stop returns when the silo is down. If ctx ends first, or the torrents cannot
// be stopped right now (say, the helper is gone), it returns an error and
// stopping goes on in the background.
func (m *Manager) Stop(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	done, saveErr, err := m.beginStop(ctx, a)
	if err != nil {
		return err
	}
	return errors.Join(a.wait(ctx, done), saveErr)
}

func (m *Manager) beginStop(ctx context.Context, a *silo) (done chan error, saveErr, err error) {
	a.interrupt() // at once, without waiting for another command's database write
	a.cmdMu.Lock()
	defer a.cmdMu.Unlock()
	// The stop is queued before anything is saved: a broken database must not
	// keep torrents running.
	done, err = a.send(cmdStop)
	if err == nil {
		saveErr = m.setEnabled(context.WithoutCancel(ctx), a.slug, false)
	}
	return done, saveErr, err
}

func (m *Manager) StopAll(ctx context.Context) error {
	errs := []error{m.loadAll(ctx)}
	all := m.all()
	for _, a := range all {
		a.interrupt()
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, a := range all {
		wg.Go(func() {
			if err := m.Stop(ctx, a.slug); err != nil && !errors.Is(err, core.ErrNotFound) {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", a.slug, err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Apply returns at once. A silo whose spec changed is stopped and goes through a
// full start with the new one. Anything else (the name, rules, speed limits) has
// nothing to do with safety, so nothing is stopped and nothing is checked again.
func (m *Manager) Apply(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	k := cmdApply
	gctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if s, err := m.store.GetSilo(gctx, slug); err == nil && sameSpec(s.Spec, a.lastSpec()) {
		k = cmdRefresh
	}
	_, err = a.send(k)
	return err
}

// Delete removes the silo's containers and its record, never torrent files. If
// it returns an error, nothing was deleted and nothing will be later on.
func (m *Manager) Delete(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	done, saveErr, err := m.beginStop(ctx, a)
	if err != nil {
		return err
	}
	if err := a.wait(ctx, done); err != nil || saveErr != nil {
		return errors.Join(err, saveErr)
	}
	return a.ask(ctx, cmdDelete)
}

// BrowserStart is refused while the web address is not known to be safe.
func (m *Manager) BrowserStart(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	return a.ask(ctx, cmdBrowser)
}

// BrowserStop does not queue: taking a browser away is safe at any moment.
func (m *Manager) BrowserStop(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	_, err = m.call(ctx, time.Minute, "browser-stop", helper.Request{Silo: a.lastSpec()})
	return err
}

// PlugTest turns the silo's VPN off on purpose and proves that nothing gets
// out. It takes a minute or two. Torrents are stopped during the test and come
// back only after all checks passed. It is refused while a torrent is
// downloading; there is no way to force it, pause the download first. If ctx
// ends, the test still finishes and is recorded.
func (m *Manager) PlugTest(ctx context.Context, slug string) (core.PlugTest, error) {
	a, err := m.get(ctx, slug)
	if err != nil {
		return core.PlugTest{}, err
	}
	res := make(chan core.PlugTest, 1)
	done, err := a.sendPlug(res)
	if err != nil {
		return core.PlugTest{}, err
	}
	if err := a.wait(ctx, done); err != nil {
		return core.PlugTest{}, err
	}
	return <-res, nil
}

// CheckNow returns after a full check. A failed check is not an error here; it
// shows in the state.
func (m *Manager) CheckNow(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	return a.ask(ctx, cmdCheck)
}

// AcceptAddress pins the web address shown in the state, not a newer one the
// person has never seen.
func (m *Manager) AcceptAddress(ctx context.Context, slug string) error {
	a, err := m.get(ctx, slug)
	if err != nil {
		return err
	}
	return a.ask(ctx, cmdAccept)
}

func (m *Manager) Logs(ctx context.Context, slug, part string) (string, error) {
	a, err := m.get(ctx, slug)
	if err != nil {
		return "", err
	}
	r, err := m.call(ctx, time.Minute, "logs", helper.Request{Silo: a.lastSpec(), Part: part})
	if err != nil {
		return "", err
	}
	return r.Logs, nil
}

// call asks the helper and never returns a nil response without an error.
func (m *Manager) call(ctx context.Context, max time.Duration, action string, r helper.Request) (*helper.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	resp, err := m.h.Call(ctx, action, r)
	if err != nil {
		return nil, errors.New(helper.Redact(err.Error()))
	}
	if resp == nil {
		return nil, errors.New("the helper gave an empty answer")
	}
	if resp.Error != "" {
		return nil, errors.New(helper.Redact(resp.Error))
	}
	return resp, nil
}

// config is what the helper told us about itself. Asked again now and then,
// because a restarted helper may have new settings.
func (m *Manager) config(ctx context.Context) (*helper.PublicConfig, error) {
	return m.configAt(ctx, 10*time.Minute)
}

func (m *Manager) configAt(ctx context.Context, maxAge time.Duration) (*helper.PublicConfig, error) {
	m.mu.Lock()
	cfg, at := m.cfg, m.cfgAt
	m.mu.Unlock()
	if cfg != nil && time.Since(at) < maxAge {
		return cfg, nil
	}
	r, err := m.call(ctx, 15*time.Second, "config", helper.Request{})
	if err == nil && (r.Config == nil || r.Config.EchoHost == "") {
		err = errors.New("the helper's settings are incomplete")
	}
	if err != nil {
		if cfg != nil {
			return cfg, nil
		}
		return nil, err
	}
	m.mu.Lock()
	m.cfg, m.cfgAt = r.Config, time.Now()
	m.mu.Unlock()
	return r.Config, nil
}

func (m *Manager) settings(ctx context.Context) Settings {
	var s Settings
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := m.store.GetSetting(ctx, "settings", &s); err != nil {
		log.Printf("manager: settings could not be read, using the defaults: %v", err)
	}
	if s.CheckMinutes < 1 {
		s.CheckMinutes = 5
	}
	// An absurd value must not switch the checks off.
	s.CheckMinutes = min(s.CheckMinutes, 60)
	return s
}

// event records something for the person. The same text about the same silo is
// recorded at most every EventEvery.
func (m *Manager) event(slug, level, text string) {
	text = helper.Redact(text)
	k := slug + "\x00" + level + "\x00" + text
	now := time.Now()
	m.evMu.Lock()
	if at, ok := m.evSeen[k]; ok && now.Sub(at) < m.o.EventEvery {
		m.evMu.Unlock()
		return
	}
	m.evSeen[k] = now
	maps.DeleteFunc(m.evSeen, func(_ string, at time.Time) bool { return now.Sub(at) >= m.o.EventEvery })
	m.evMu.Unlock()
	// Not tied to any command, and never long: an event must not hold up safety.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.store.AddEvent(ctx, slug, level, text); err != nil {
		log.Printf("manager: event not saved (%v): %s %s: %s", err, slug, level, text)
	}
}

func clone[T any](v T) T {
	b, _ := json.Marshal(v)
	var out T
	json.Unmarshal(b, &out)
	return out
}
