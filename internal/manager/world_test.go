package manager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/probe"
	"tim/internal/spec"
)

// --- a store in memory ---

type memStore struct {
	mu       sync.Mutex
	silos    map[string]core.Silo
	settings map[string][]byte
	events   []core.Event
	broken   bool // every call fails
	noWrites func(key string) bool
	onPut    func() // runs before a silo is saved
}

var errStore = errors.New("disk is full")

func newStore() *memStore {
	return &memStore{silos: map[string]core.Silo{}, settings: map[string][]byte{}}
}

func (s *memStore) ListSilos(context.Context) ([]core.Silo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return nil, errStore
	}
	var out []core.Silo
	for _, k := range slices.Sorted(maps.Keys(s.silos)) {
		out = append(out, clone(s.silos[k]))
	}
	return out, nil
}
func (s *memStore) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return nil, errStore
	}
	v, ok := s.silos[slug]
	if !ok {
		return nil, core.ErrNotFound
	}
	v = clone(v)
	return &v, nil
}
func (s *memStore) PutSilo(_ context.Context, v *core.Silo) error {
	s.mu.Lock()
	f := s.onPut
	s.mu.Unlock()
	if f != nil {
		f()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return errStore
	}
	s.silos[v.Spec.Slug] = clone(*v)
	return nil
}
func (s *memStore) DeleteSilo(_ context.Context, slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.silos, slug)
	return nil
}
func (s *memStore) GetSetting(_ context.Context, k string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return false, errStore
	}
	b, ok := s.settings[k]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}
func (s *memStore) PutSetting(_ context.Context, k string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken || s.noWrites != nil && s.noWrites(k) {
		return errStore
	}
	s.settings[k] = b
	return nil
}
func (s *memStore) AddEvent(_ context.Context, slug, level, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, core.Event{ID: int64(len(s.events)), At: time.Now(), Slug: slug, Level: level, Text: text})
	return nil
}
func (s *memStore) ListEvents(_ context.Context, slug string, _ int) ([]core.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Event
	for _, e := range s.events {
		if slug == "" || e.Slug == slug {
			out = append(out, e)
		}
	}
	return out, nil
}
func (s *memStore) count(slug, level, part string) (n int) {
	es, _ := s.ListEvents(nil, slug, 0)
	for _, e := range es {
		if (level == "" || e.Level == level) && strings.Contains(e.Text, part) {
			n++
		}
	}
	return n
}
func (s *memStore) silo(slug string) core.Silo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.silos[slug])
}
func (s *memStore) edit(slug string, f func(*core.Silo)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := clone(s.silos[slug])
	f(&v)
	s.silos[slug] = v
}

// --- a world of silos: helper, gates, VPNs and torrent clients ---

type fakeSilo struct {
	torrentIP, webIP string // "" = the exit is down (502)
	gateGone         bool   // the gate cannot be reached at all
	status           string // of the VPN
	stuckVPN         bool   // does not obey "stopped"
	leakyWeb         bool   // the website works with the VPN off
	port             int
	oldPort          bool // only knows the old port address
	parts            map[string]helper.PartState
	fail             map[string]error         // helper actions that fail
	hold             map[string]chan struct{} // helper actions that wait
	before           map[string]func()        // runs first, outside the lock
	probes           map[string]probe.Result
	stopUseless      bool // torrent-stop says yes and does nothing
	downUseless      bool // so does down
	webKind          spec.WebExitKind
	q                *fakeQbit
	tRead, wRead     bool // addresses were read since torrents were last off
	stops            int
	asks             []string          // questions, by gate port
	sites            []string          // the sites that were asked for
	echo             string            // the address site that the gate was started with
	onAsk            func(port string) // runs first, outside the lock
}

type world struct {
	t        *testing.T
	mu       sync.Mutex
	home     string
	homeE    error
	echo     string // the address site in the helper's settings
	silos    map[string]*fakeSilo
	calls    []string
	srv      map[string]*httptest.Server
	store    *memStore
	gone     bool // the helper does not answer
	noConfig bool // it does not tell its settings
	now      time.Time
	bad      []string // safety rules that were broken
	parts    []string // Part of each probe call
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, home: "10.9.9.9", echo: "echo.example", silos: map[string]*fakeSilo{}, srv: map[string]*httptest.Server{}, store: newStore(), now: time.Unix(1000, 0)}
	t.Cleanup(func() {
		w.mu.Lock()
		srv := slices.Collect(maps.Values(w.srv))
		w.mu.Unlock()
		for _, s := range srv { // without the lock: closing waits for handlers that need it
			s.Close()
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, b := range w.bad {
			t.Errorf("SAFETY: %s", b)
		}
	})
	return w
}

func testSpec(slug string) spec.Silo {
	k := strings.Repeat(slug[:1], 24)
	return spec.Silo{Slug: slug, Domains: []string{slug + ".example"}, VPN: map[string]string{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom", "VPN_PORT_FORWARDING": "on"},
		Web: spec.WebExit{Kind: spec.WebVPN}, GateKey: "gate" + k, CtrlKey: "ctrl" + k, QbitUser: "tim", QbitPass: k, Storage: []string{"tank"}}
}

func (w *world) add(slug, torrentIP, webIP string, enabled bool) *fakeSilo {
	f := &fakeSilo{torrentIP: torrentIP, webIP: webIP, status: "stopped", port: 40000, parts: map[string]helper.PartState{},
		fail: map[string]error{}, hold: map[string]chan struct{}{}, before: map[string]func(){}, probes: map[string]probe.Result{}, q: newQbit(), webKind: spec.WebVPN}
	w.mu.Lock()
	w.silos[slug] = f
	w.mu.Unlock()
	w.store.PutSilo(nil, &core.Silo{Spec: testSpec(slug), Name: slug, Enabled: enabled})
	return f
}

func (w *world) with(f func()) { w.mu.Lock(); defer w.mu.Unlock(); f() }

func (w *world) log() []string { w.mu.Lock(); defer w.mu.Unlock(); return slices.Clone(w.calls) }

func (w *world) count(call string) (n int) {
	for _, c := range w.log() {
		if c == call {
			n++
		}
	}
	return n
}

// breach must be called with the lock held.
func (w *world) breach(f string, a ...any) { w.bad = append(w.bad, fmt.Sprintf(f, a...)) }

func (w *world) up(slug string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.silos[slug].parts["qbit"].State == "running"
}

// Call is the fake helper.
func (w *world) Call(ctx context.Context, action string, r helper.Request) (*helper.Response, error) {
	if action == "config" {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.gone || w.noConfig {
			return nil, errors.New("the helper did not answer")
		}
		return &helper.Response{Config: &helper.PublicConfig{Storage: map[string]string{"tank": "/tank", "music": "/music"}, EchoHost: w.echo, TestMode: true}}, nil
	}
	slug := r.Silo.Slug
	w.mu.Lock()
	f := w.silos[slug]
	w.calls = append(w.calls, action+" "+slug)
	if action == "probe" {
		w.parts = append(w.parts, r.Part)
	}
	if f == nil || w.gone {
		w.mu.Unlock()
		return nil, errors.New("the helper did not answer")
	}
	if err := r.Silo.Validate(); err != nil {
		w.mu.Unlock()
		return nil, err
	}
	if r.Silo.Web.Kind == spec.WebHome && f.webKind != spec.WebHome {
		w.mu.Unlock()
		return nil, errors.New("the home address is not allowed for this silo")
	}
	for _, n := range r.Silo.Storage {
		if n != "tank" && n != "music" {
			w.mu.Unlock()
			return &helper.Response{Error: "storage is not set up"}, errors.New("storage is not set up")
		}
	}
	if action == "torrent-stop" || action == "down" || action == "remove" {
		f.stops++
	}
	stops := f.stops
	hold, before := f.hold[action], f.before[action]
	w.mu.Unlock()
	if before != nil {
		before()
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := f.fail[action]; err != nil {
		return nil, err
	}
	w.now = w.now.Add(time.Second)
	set := func(part, state string) {
		if f.parts[part].State != state {
			f.parts[part] = helper.PartState{State: state, Since: w.now}
		}
	}
	out := &helper.Response{}
	switch action {
	case "network":
		if f.parts["qbit"].State == "running" {
			w.breach("%s: network was called with torrents running", slug)
		}
		if f.parts["vpn"].State != "running" {
			f.status = "running"
		}
		set("vpn", "running")
		set("gate", "running")
		f.echo = w.echo
		f.tRead, f.wRead = false, false
	case "torrent-start":
		if f.stops != stops {
			return nil, errors.New("stopped while starting")
		}
		if !f.tRead || !f.wRead {
			w.breach("%s: torrents started before the addresses were read", slug)
		}
		if !w.safe(slug) {
			w.breach("%s: torrents started on an unsafe exit (torrent %q web %q)", slug, f.torrentIP, f.webIP)
		}
		set("qbit", "running")
	case "torrent-stop":
		if !f.stopUseless {
			set("qbit", "exited")
		}
		f.tRead, f.wRead = false, false
	case "down", "remove":
		for _, p := range []string{"qbit", "browser", "gate", "vpn"} {
			if p != "qbit" || !f.downUseless {
				set(p, "exited")
			}
		}
		f.status = "stopped"
		if action == "remove" {
			f.parts = map[string]helper.PartState{}
		}
	case "browser-start":
		set("browser", "running")
	case "browser-stop":
		set("browser", "missing")
	case "status":
		out.Parts = maps.Clone(f.parts)
	case "logs":
		out.Logs = "log of " + r.Part
	case "probe":
		p, ok := f.probes[r.Part]
		if !ok {
			p = probe.Result{Tried: 12}
		}
		if r.Part == "torrent" && f.status != "stopped" {
			w.breach("%s: the probe ran with the VPN on", slug)
		}
		if f.parts["qbit"].State == "running" {
			w.breach("%s: a probe ran with torrents on", slug)
		}
		out.Probe = &p
	}
	return out, nil
}

// safe is the truth the manager has to find out. Called with the lock held.
func (w *world) safe(slug string) bool {
	f := w.silos[slug]
	if f.torrentIP == "" || f.webIP == "" || w.home == "" || f.torrentIP == w.home || f.webIP == w.home && f.webKind != spec.WebHome {
		return false
	}
	for o, g := range w.silos {
		if o == slug || g.parts["qbit"].State != "running" {
			continue
		}
		for _, x := range []string{f.torrentIP, f.webIP} {
			if x == g.torrentIP || x == g.webIP {
				return false
			}
		}
	}
	return true
}

// Dial stands in for the network: it knows every gate's ports.
func (w *world) Dial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	slug := strings.TrimSuffix(strings.TrimPrefix(host, "tim-"), "-gate")
	w.mu.Lock()
	f := w.silos[slug]
	if f == nil || f.gateGone || f.parts["gate"].State != "running" {
		w.mu.Unlock()
		return nil, errors.New("connection refused")
	}
	s := w.srv[addr]
	if s == nil {
		s = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { w.serve(rw, r, slug, f, port) }))
		w.srv[addr] = s
	}
	w.mu.Unlock()
	return (&net.Dialer{}).DialContext(ctx, "tcp", s.Listener.Addr().String())
}

func (w *world) serve(rw http.ResponseWriter, r *http.Request, slug string, f *fakeSilo, port string) {
	if port == "3128" || port == "3130" {
		w.mu.Lock()
		f.asks = append(f.asks, port)
		f.sites = append(f.sites, r.URL.Host)
		on := f.onAsk
		w.mu.Unlock()
		if on != nil {
			on(port)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	sp := testSpec(slug)
	switch port {
	case "3128", "3130":
		if port == "3130" && r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("tim:"+sp.GateKey)) {
			http.Error(rw, "key", 407)
			return
		}
		if port == "3128" && r.Header.Get("Proxy-Authorization") != "" {
			w.breach("%s: the key was sent to the browser port", slug)
		}
		// The web port lets every site through.
		if site := r.URL.Host; r.URL.String() != "http://"+site+"/ip" || site != f.echo && (port == "3130" || site != w.echo) {
			http.Error(rw, "wrong site "+r.URL.String(), 403)
			return
		}
		ip := f.torrentIP
		if port == "3128" {
			ip = f.webIP
			f.wRead = true
		} else {
			f.tRead = true
		}
		dead := f.status != "running" && !(port == "3128" && (f.webKind != spec.WebVPN || f.leakyWeb))
		if ip == "" || dead {
			http.Error(rw, "TIM: the exit is down", 502)
			return
		}
		io.WriteString(rw, ip+"\n")
	case "8000":
		if r.Header.Get("X-API-Key") != sp.CtrlKey {
			http.Error(rw, "key", 401)
			return
		}
		switch {
		case r.URL.Path == "/v1/vpn/status" && r.Method == "PUT":
			var in struct{ Status string }
			json.NewDecoder(r.Body).Decode(&in)
			w.calls = append(w.calls, "vpn-"+in.Status+" "+slug)
			if !(in.Status == "stopped" && f.stuckVPN) {
				f.status = in.Status
			}
			fmt.Fprintf(rw, `{"outcome":%q}`, in.Status)
		case r.URL.Path == "/v1/vpn/status":
			fmt.Fprintf(rw, `{"status":%q}`, f.status)
		case r.URL.Path == "/v1/portforward" && !f.oldPort, r.URL.Path == "/v1/openvpn/portforwarded" && f.oldPort:
			fmt.Fprintf(rw, `{"port":%d}`, f.port)
		default:
			http.NotFound(rw, r)
		}
	default:
		http.NotFound(rw, r)
	}
}

// asked counts the questions about a silo's addresses.
func (w *world) asked(slug string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.silos[slug].asks)
}

// --- a torrent client ---

type fakeQbit struct {
	mu       sync.Mutex
	prefs    map[string]any
	sticky   map[string]any // values it refuses to change
	list     []core.Torrent
	trackers map[string][]string
	tr       Transfer
	err      map[string]error
	paused   []string
	sets     int
	limits   core.Limits
	limited  int                   // calls of SetLimits
	onLimits func(context.Context) // runs first, outside the lock
}

func newQbit() *fakeQbit {
	p := forcedPrefs()
	p["listen_port"] = float64(6881)
	return &fakeQbit{prefs: p, trackers: map[string][]string{}, err: map[string]error{}, sticky: map[string]any{}, tr: Transfer{FreeSpace: 500 << 30, Ratio: 1.5, UpSpeed: 7}}
}

func (q *fakeQbit) with(f func()) { q.mu.Lock(); defer q.mu.Unlock(); f() }

func (q *fakeQbit) List(context.Context) ([]core.Torrent, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.list), q.err["list"]
}
func (q *fakeQbit) Trackers(_ context.Context, h string) ([]string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.trackers[h], q.err["trackers"]
}
func (q *fakeQbit) Prefs(context.Context) (map[string]any, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.err["prefs"]; err != nil {
		return nil, err
	}
	out := maps.Clone(q.prefs)
	maps.Copy(out, q.sticky)
	return out, nil
}
func (q *fakeQbit) SetPrefs(_ context.Context, p map[string]any) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.err["setprefs"]; err != nil {
		return err
	}
	q.sets++
	maps.Copy(q.prefs, p)
	return nil
}
func (q *fakeQbit) Pause(_ context.Context, hs []string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.err["pause"]; err != nil {
		return err
	}
	q.paused = append(q.paused, hs...)
	for i := range q.list {
		if slices.Contains(hs, q.list[i].Hash) {
			q.list[i].State = "stoppedDL"
		}
	}
	return nil
}
func (q *fakeQbit) SetPort(_ context.Context, p int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.prefs["listen_port"] = float64(p)
	return q.err["port"]
}
func (q *fakeQbit) SetLimits(ctx context.Context, down, up int64) error {
	q.mu.Lock()
	on := q.onLimits
	q.mu.Unlock()
	if on != nil {
		on(ctx)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.err["limits"]; err != nil {
		return err
	}
	q.limits = core.Limits{Down: down, Up: up}
	q.limited++
	return nil
}
func (q *fakeQbit) Transfer(context.Context) (Transfer, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tr, q.err["transfer"]
}

// --- running a manager in the world ---

type rig struct {
	*world
	m    *Manager
	stop func()
}

func (w *world) options() Options {
	return Options{
		Dial: w.Dial,
		HomeLookup: func(context.Context) (string, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.home, w.homeE
		},
		Qbit: func(s core.Silo) QbitClient {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.silos[s.Spec.Slug].q
		},
		WatchEvery: 10 * time.Millisecond, CheckEvery: 40 * time.Millisecond, QuickEvery: 20 * time.Millisecond, QuickFor: 100 * time.Millisecond,
		VPNWait: 300 * time.Millisecond, VPNPoll: 5 * time.Millisecond, QbitWait: 100 * time.Millisecond, StopRetry: 5 * time.Millisecond, Patience: 100 * time.Millisecond,
		StartGrace: 50 * time.Millisecond, PlugWait: 5 * time.Millisecond, HTTPTimeout: 2 * time.Second,
		HomeEvery: 20 * time.Millisecond, HomeMaxAge: 60 * time.Millisecond, ShutdownStop: time.Second,
		HomeGap: -1, AskGap: -1, StartSpread: -1, RecheckSpread: -1,
	}
}

func (w *world) run(change ...func(*Options)) *rig {
	w.t.Helper()
	o := w.options()
	for _, f := range change {
		f(&o)
	}
	m := New(w.store, w, o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	w.t.Cleanup(stop)
	return &rig{w, m, stop}
}

// slow keeps the timers from doing anything during a test.
func slow(o *Options) {
	o.WatchEvery, o.CheckEvery, o.QuickEvery, o.HomeEvery = time.Hour, time.Hour, time.Hour, time.Hour
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (r *rig) phase(slug string, p core.Phase) {
	r.t.Helper()
	end := time.Now().Add(10 * time.Second)
	for {
		s, ok := r.m.State(slug)
		if ok && s.Phase == p {
			return
		}
		if time.Now().After(end) {
			r.t.Fatalf("%s is %s (%s), wanted %s\nlast calls: %v", slug, s.Phase, s.Reason, p, r.log()[max(0, len(r.log())-30):])
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (r *rig) start(slug string) {
	r.t.Helper()
	if err := r.m.Start(context.Background(), slug); err != nil {
		r.t.Fatal(err)
	}
}

func check(s core.State, name string) *core.Check {
	for i := range s.Checks {
		if s.Checks[i].Name == name {
			return &s.Checks[i]
		}
	}
	return nil
}

var bg = context.Background()
