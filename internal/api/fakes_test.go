package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

type fakeStore struct {
	mu     sync.Mutex
	silos  map[string]*core.Silo
	set    map[string][]byte
	events []core.Event
}

func newStore() *fakeStore {
	return &fakeStore{silos: map[string]*core.Silo{}, set: map[string][]byte{}}
}

func (f *fakeStore) ListSilos(context.Context) ([]core.Silo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []core.Silo{}
	for _, k := range slices.Sorted(maps.Keys(f.silos)) {
		out = append(out, *deepCopy(f.silos[k]))
	}
	return out, nil
}

func (f *fakeStore) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if x := f.silos[slug]; x != nil {
		return deepCopy(x), nil
	}
	return nil, core.ErrNotFound
}

func (f *fakeStore) PutSilo(_ context.Context, s *core.Silo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.silos[s.Spec.Slug] = deepCopy(s)
	return nil
}

func (f *fakeStore) DeleteSilo(_ context.Context, slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.silos[slug] == nil {
		return core.ErrNotFound
	}
	delete(f.silos, slug)
	return nil
}

func (f *fakeStore) GetSetting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, found := f.set[key]
	if !found {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

func (f *fakeStore) PutSetting(_ context.Context, key string, v any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.Marshal(v)
	f.set[key] = b
	return err
}

func (f *fakeStore) AddEvent(_ context.Context, slug, level, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, core.Event{ID: int64(len(f.events) + 1), Slug: slug, Level: level, Text: text})
	return nil
}

func (f *fakeStore) ListEvents(_ context.Context, slug string, limit int) ([]core.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []core.Event{}
	for i := len(f.events) - 1; i >= 0 && len(out) < limit; i-- {
		if slug == "" || f.events[i].Slug == slug {
			out = append(out, f.events[i])
		}
	}
	return out, nil
}

var errShort = errors.New("the password is too short")

type fakeAuth struct {
	mu       sync.Mutex
	password string
	totp     bool
	sessions map[string]bool
	lastIP   string
	n        int
	kept     string
}

type keepKey struct{}

func (f *fakeAuth) SetUp(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.password != "", nil
}

func (f *fakeAuth) ChoosePassword(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(p) < 12 {
		return errShort
	}
	f.password = p
	return nil
}

func (f *fakeAuth) ChangePassword(ctx context.Context, old, new string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if old != f.password {
		return core.ErrBadLogin
	}
	f.password = new
	keep, _ := ctx.Value(keepKey{}).(string)
	f.kept = keep
	maps.DeleteFunc(f.sessions, func(k string, _ bool) bool { return k != keep })
	return nil
}

func (f *fakeAuth) Login(_ context.Context, ip, password, code string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastIP = ip
	if password == "toomany" {
		return "", core.ErrTooMany
	}
	if password != f.password {
		return "", core.ErrBadLogin
	}
	if f.totp && code == "" {
		return "", core.ErrNeedCode
	}
	if f.totp && code != "123456" {
		return "", core.ErrBadLogin
	}
	f.n++
	t := fmt.Sprintf("token-%d", f.n)
	f.sessions[t] = true
	return t, nil
}

func (f *fakeAuth) Valid(_ context.Context, t string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[t]
}

func (f *fakeAuth) Logout(_ context.Context, t string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, t)
	return nil
}

func (f *fakeAuth) TOTPEnabled(context.Context) (bool, error) { return f.totp, nil }
func (f *fakeAuth) TOTPStart(context.Context) (string, string, error) {
	return "SETUPSECRET", "otpauth://totp/x", nil
}
func (f *fakeAuth) TOTPConfirm(_ context.Context, code string) error {
	if code != "123456" {
		return core.ErrBadLogin
	}
	return nil
}
func (f *fakeAuth) TOTPDisable(_ context.Context, p, c string) error {
	if p != f.password || c != "123456" {
		return core.ErrBadLogin
	}
	return nil
}

type fakeManager struct {
	mu     sync.Mutex
	states map[string]core.State
	calls  []string
	err    error
	logs   string
	store  core.Store
}

func (f *fakeManager) call(what string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, what)
	return f.err
}

func (f *fakeManager) called(what string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, what)
}

func (f *fakeManager) State(slug string) (core.State, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, found := f.states[slug]
	return s, found
}

func (f *fakeManager) States() []core.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []core.State{}
	for k, s := range f.states {
		s.Slug = k
		out = append(out, s)
	}
	return out
}

func (f *fakeManager) Start(_ context.Context, s string) error { return f.call("start " + s) }
func (f *fakeManager) Stop(_ context.Context, s string) error  { return f.call("stop " + s) }
func (f *fakeManager) StopAll(context.Context) error           { return f.call("stopall") }
func (f *fakeManager) Apply(_ context.Context, s string) error { return f.call("apply " + s) }
func (f *fakeManager) Delete(ctx context.Context, s string) error {
	if err := f.call("delete " + s); err != nil {
		return err
	}
	return f.store.DeleteSilo(ctx, s)
}
func (f *fakeManager) BrowserStart(_ context.Context, s string) error { return f.call("bstart " + s) }
func (f *fakeManager) BrowserStop(_ context.Context, s string) error  { return f.call("bstop " + s) }
func (f *fakeManager) PlugTest(_ context.Context, s string) (core.PlugTest, error) {
	return core.PlugTest{OK: true}, f.call("plug " + s)
}
func (f *fakeManager) CheckNow(_ context.Context, s string) error { return f.call("check " + s) }
func (f *fakeManager) AcceptAddress(_ context.Context, s string) error {
	return f.call("accept " + s)
}
func (f *fakeManager) Logs(_ context.Context, s, part string) (string, error) {
	return f.logs, f.call("logs " + s + " " + part)
}

type fakeTorrents struct {
	list  []core.Torrent
	err   error
	calls []string
	added []byte
}

func (f *fakeTorrents) List(context.Context, *core.Silo) ([]core.Torrent, error) {
	return slices.Clone(f.list), f.err
}
func (f *fakeTorrents) Add(_ context.Context, _ *core.Silo, b []byte, cat string) error {
	f.added = b
	f.calls = append(f.calls, "add "+cat)
	return f.err
}
func (f *fakeTorrents) do(what, h string) error {
	f.calls = append(f.calls, what+" "+h)
	return f.err
}
func (f *fakeTorrents) Pause(_ context.Context, _ *core.Silo, h string) error {
	return f.do("pause", h)
}
func (f *fakeTorrents) Resume(_ context.Context, _ *core.Silo, h string) error {
	return f.do("resume", h)
}
func (f *fakeTorrents) Recheck(_ context.Context, _ *core.Silo, h string) error {
	return f.do("recheck", h)
}
func (f *fakeTorrents) Delete(_ context.Context, _ *core.Silo, h string, files bool) error {
	return f.do(fmt.Sprintf("delete files=%v", files), h)
}

type fakeArr struct {
	set ArrSettings
	err error
}

func (f *fakeArr) Load(context.Context) (ArrSettings, error)   { return f.set, nil }
func (f *fakeArr) Save(_ context.Context, s ArrSettings) error { f.set = s; return nil }
func (f *fakeArr) Indexers(context.Context) ([]Indexer, error) {
	return []Indexer{{ID: 1, Name: "x", Host: "a.example.org"}}, f.err
}
func (f *fakeArr) Audit(context.Context) ([]Finding, error) { return nil, f.err }
func (f *fakeArr) Sync(context.Context) ([]string, []Finding, error) {
	return []string{"one"}, nil, f.err
}

type fakeCross struct{ err error }

func (f *fakeCross) Status(context.Context, string) (CrossStatus, error) {
	return CrossStatus{Running: true}, f.err
}
func (f *fakeCross) Results(context.Context) ([]CrossResult, error) { return nil, f.err }
func (f *fakeCross) Run(context.Context, string) error              { return f.err }

type world struct {
	*Server
	t    *testing.T
	st   *fakeStore
	auth *fakeAuth
	man  *fakeManager
	tor  *fakeTorrents
	arr  *fakeArr
	x    *fakeCross
	now  time.Time
}

const (
	testHost     = "192.168.1.5:8420"
	testPassword = "correct horse battery"
)

func newWorld(t *testing.T, change ...func(*Deps)) *world {
	t.Helper()
	w := &world{t: t, st: newStore(), tor: &fakeTorrents{}, arr: &fakeArr{}, x: &fakeCross{}, now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	w.auth = &fakeAuth{password: testPassword, sessions: map[string]bool{"good": true}}
	w.man = &fakeManager{states: map[string]core.State{}, store: w.st}
	d := Deps{
		Store: w.st, Auth: w.auth, Manager: w.man, Torrents: w.tor, Arr: w.arr, Cross: w.x,
		CheckTorrent: func(b []byte, domains []string) ([]byte, error) {
			if bytes.Contains(b, []byte("bad")) {
				return nil, errors.New("refused: tracker evil.example.net does not belong to this silo")
			}
			return append([]byte("clean:"), b...), nil
		},
		HelperConfig: func(context.Context) (*helper.PublicConfig, error) {
			return &helper.PublicConfig{Storage: map[string]string{"tank": "/tank", "music": "/music"}}, nil
		},
		HomeIP:      func() string { return "203.0.113.9" },
		WithSession: func(ctx context.Context, t string) context.Context { return context.WithValue(ctx, keepKey{}, t) },
		PlainErrors: []error{errShort},
		Web: fstest.MapFS{
			"index.html":     {Data: []byte("<!doctype html><title>page</title>")},
			"favicon.svg":    {Data: []byte("<svg/>")},
			"assets/a-12.js": {Data: []byte("1")},
			".hidden":        {Data: []byte("hidden")},
		},
		Version: "v9", Now: func() time.Time { return w.now },
	}
	for _, c := range change {
		c(&d)
	}
	w.Server = New(d)
	return w
}

// req makes a request as the page itself would. Use opts to spoil it.
func (w *world) req(method, path string, body any, opts ...func(*http.Request)) *http.Request {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			w.t.Fatal(err)
		}
		rd = bytes.NewReader(j)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Host = testHost
	r.Header.Set("X-TIM", "1")
	r.AddCookie(&http.Cookie{Name: cookieName, Value: "good"})
	for _, o := range opts {
		o(r)
	}
	return r
}

func (w *world) do(method, path string, body any, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, w.req(method, path, body, opts...))
	return rec
}

func (w *world) want(status int, method, path string, body any, opts ...func(*http.Request)) map[string]any {
	w.t.Helper()
	rec := w.do(method, path, body, opts...)
	if rec.Code != status {
		w.t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, status, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func noCookie(r *http.Request)  { r.Header.Del("Cookie") }
func badCookie(r *http.Request) { r.Header.Set("Cookie", cookieName+"=wrong") }
func header(k, v string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(k, v) }
}

type dict = map[string]any

func input(slug string, domains ...string) dict {
	return dict{"slug": slug, "name": "Silo " + slug, "domains": domains, "storage": []string{"tank"},
		"vpn": dict{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom", "WIREGUARD_PRIVATE_KEY": "key-of-" + slug,
			"WIREGUARD_ENDPOINT_IP": "198.51.100.7", "WIREGUARD_ENDPOINT_PORT": "51820"},
		"web": dict{"kind": "vpn"}}
}

func (w *world) get(slug string) *core.Silo {
	w.t.Helper()
	x, err := w.st.GetSilo(context.Background(), slug)
	if err != nil {
		w.t.Fatal(err)
	}
	return x
}
