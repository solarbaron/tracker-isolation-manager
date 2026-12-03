package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"tim/internal/api"
	"tim/internal/arr"
	"tim/internal/core"
	"tim/internal/spec"
	"tim/internal/store"
)

// here stands for tim-core: the test servers are on it.
func here(context.Context) (netip.Prefix, error) { return netip.MustParsePrefix("127.0.0.0/8"), nil }

// Two changes at once would undo each other's steps.
func TestProwlarrChangesOneAtATime(t *testing.T) {
	var asked atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(500)
	}))
	defer srv.Close()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := generalPass(ctx, db); err != nil {
		t.Fatal(err)
	}
	a := newArrApps(db, "tim", srv.URL, here)
	if err := a.Save(ctx, api.ArrSettings{Prowlarr: api.ArrServer{URL: srv.URL, Key: "0123456789abcdef0123456789abcdef"}}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(context.Context) error{
		"sync":  func(ctx context.Context) error { _, _, err := a.Sync(ctx); return err },
		"setup": func(ctx context.Context) error { _, _, err := a.Setup(ctx, arr.Login{}, true); return err },
		"add": func(ctx context.Context) error {
			_, err := a.AddTracker(ctx, "alpha", arr.NewTracker{}, nil)
			return err
		},
		"enable": func(ctx context.Context) error { _, err := a.EnableTracker(ctx, "alpha", 1, true); return err },
		"test":   func(ctx context.Context) error { return a.TestTracker(ctx, "alpha", 1) },
		"remove": func(ctx context.Context) error { _, err := a.RemoveTracker(ctx, "alpha", 1); return err },
	} {
		a.one.Lock()
		before, done := asked.Load(), make(chan error, 1)
		go func() {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done <- f(c)
		}()
		select {
		case err := <-done:
			t.Errorf("%s did not wait: %v", name, err)
		case <-time.After(50 * time.Millisecond):
			if asked.Load() != before {
				t.Errorf("%s asked Prowlarr while something else changes it", name)
			}
		}
		a.one.Unlock()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s worked with a broken Prowlarr", name)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	// Setup is for TIM's own Prowlarr only, also if a person changed the address
	// just now.
	var ue *arr.UserError
	for _, own := range []string{"", "http://prowlarr:9696"} {
		b, before := a, asked.Load()
		b.own = own
		if _, _, err := b.Setup(ctx, arr.Login{User: "tim", Pass: "x"}, true); !errors.As(err, &ue) || asked.Load() != before {
			t.Errorf("own %q: %v", own, err)
		}
	}
	// Without Prowlarr a person is told what to do.
	a.Save(ctx, api.ArrSettings{})
	if _, err := a.Trackers(ctx); !errors.As(err, &ue) {
		t.Error(err)
	}
}

// Names of gates and apps are asked for with a dot at the end, so the home
// network's search domain is never added to them.
func TestNamesEndWithADot(t *testing.T) {
	old := net.DefaultResolver
	defer func() { net.DefaultResolver = old }()
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no DNS in this test")
	}}
	for name, hc := range map[string]*http.Client{"tim-alpha-gate": siloHTTP, "sonarr": arrHTTP} {
		_, err := hc.Get("http://" + name + ":8080/")
		var d *net.DNSError
		if !errors.As(err, &d) || d.Name != name+"." {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// fakeProwlarr keeps lists of records like the real one.
type fakeProwlarr struct {
	mu       sync.Mutex
	next     int
	m        map[string][]map[string]any
	host     map[string]any
	noUpdate bool // the definitions cannot be downloaded
	asked    []string
}

func newProwlarr() *fakeProwlarr {
	return &fakeProwlarr{m: map[string][]map[string]any{"appprofile": {{"id": 1, "name": "Standard"}}}, host: map[string]any{"id": 1}}
}

func (f *fakeProwlarr) count(what string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.asked {
		if a == what {
			n++
		}
	}
	return n
}

func (f *fakeProwlarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	f.asked = append(f.asked, r.Method+" "+path)
	list, rest, _ := strings.Cut(path, "/")
	id, _ := strconv.Atoi(rest)
	at := slices.IndexFunc(f.m[list], func(o map[string]any) bool { return o["id"] == id })
	var out any = map[string]any{}
	switch {
	case strings.HasPrefix(path, "config/host"):
		if r.Method == "PUT" {
			f.host = in
		}
		out = f.host
	case path == "system/status":
		out = map[string]any{"version": "3.1.0"}
	case path == "log":
		out = map[string]any{"records": []any{}}
	case path == "indexer/schema":
		out = []any{map[string]any{"definitionName": "seven", "name": "Seven", "implementation": "Cardigann", "protocol": "torrent",
			"privacy": "private", "indexerUrls": []string{"https://a.example.org/"}, "fields": []any{map[string]any{"name": "baseUrl", "type": "select"}}}}
	case rest == "bulk":
		for _, o := range f.m[list] {
			if e, given := in["enable"]; given && slices.Contains(in["ids"].([]any), any(float64(o["id"].(int)))) {
				o["enable"] = e
			}
		}
	case r.Method == "POST":
		f.next++
		in["id"], in["status"] = f.next, "completed"
		if f.noUpdate {
			in["status"] = "failed"
		}
		f.m[list] = append(f.m[list], in)
		out = in
	case rest == "":
		out = f.m[list]
		if f.m[list] == nil {
			out = []any{}
		}
	case at < 0:
		w.WriteHeader(404)
	case r.Method == "DELETE":
		f.m[list] = slices.Delete(f.m[list], at, at+1)
	default:
		if r.Method == "PUT" {
			in["id"] = id
			f.m[list][at] = in
		}
		out = f.m[list][at]
	}
	json.NewEncoder(w).Encode(out)
}

const testKey = "0123456789abcdef0123456789abcdef"

var newSeven = arr.NewTracker{Definition: "seven", Name: "Seven", URL: "https://a.example.org/"}

// appsWith uses a test server as TIM's own Prowlarr.
func appsWith(t *testing.T, h http.Handler) arrApps {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := generalPass(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	a := newArrApps(db, "tim", srv.URL, here)
	if err := a.Save(t.Context(), api.ArrSettings{Prowlarr: api.ArrServer{URL: srv.URL, Key: testKey}}); err != nil {
		t.Fatal(err)
	}
	return a
}

// calls are all the ways to reach Prowlarr.
func (a arrApps) calls() map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"setup": func(ctx context.Context) error {
			_, _, err := a.Setup(ctx, arr.Login{User: "tim", Pass: "x"}, true)
			return err
		},
		"sync":        func(ctx context.Context) error { _, _, err := a.Sync(ctx); return err },
		"audit":       func(ctx context.Context) error { _, err := a.Audit(ctx); return err },
		"indexers":    func(ctx context.Context) error { _, err := a.Indexers(ctx); return err },
		"trackers":    func(ctx context.Context) error { _, err := a.Trackers(ctx); return err },
		"definitions": func(ctx context.Context) error { _, err := a.Definitions(ctx); return err },
		"fields":      func(ctx context.Context) error { _, _, err := a.DefinitionFields(ctx, "seven"); return err },
		"add": func(ctx context.Context) error {
			_, err := a.AddTracker(ctx, "alpha", newSeven, func(arr.Tracker) error { return nil })
			return err
		},
		"fetch": func(ctx context.Context) error {
			silos, c, err := a.prowlarr(ctx)
			if err != nil {
				return err
			}
			return a.fetchDefinitions(ctx, silos, c)
		},
		"enable": func(ctx context.Context) error { _, err := a.EnableTracker(ctx, "alpha", 1, true); return err },
		"test":   func(ctx context.Context) error { return a.TestTracker(ctx, "alpha", 1) },
		"remove": func(ctx context.Context) error { _, err := a.RemoveTracker(ctx, "alpha", 1); return err },
		"cross":  func(ctx context.Context) error { _, err := a.forCross(ctx); return err },
	}
}

// While tim-prowlarr is stopped, the home network may know another machine of that
// name. It must get nothing at all.
func TestOwnProwlarrIsInsideTimCore(t *testing.T) {
	var conns, sonarr atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sonarr.Add(1)
		w.Write([]byte("[]"))
	}))
	defer app.Close()
	a, ctx := appsWith(t, newProwlarr()), t.Context()
	a.db.PutSilo(ctx, &core.Silo{Spec: spec.Silo{Slug: "alpha", Domains: []string{"a.example.org"}}, ProxyPass: "p", ArrPass: "q", Indexers: []int{1}})
	set := func(url string, in func(context.Context) (netip.Prefix, error)) arrApps {
		b := newArrApps(a.db, "tim", url, in)
		b.Save(ctx, api.ArrSettings{Prowlarr: api.ArrServer{URL: url, Key: testKey},
			Apps: []api.ArrApp{{ID: "s", Kind: "sonarr", Name: "sonarr", URL: app.URL, Key: testKey}}})
		return b
	}
	net10 := func(context.Context) (netip.Prefix, error) { return netip.MustParsePrefix("10.9.0.0/16"), nil }
	unknown := func(context.Context) (netip.Prefix, error) {
		return netip.Prefix{}, errors.New("tim-core is not known")
	}
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closed.Close()
	for name, c := range map[string]struct {
		url  string
		in   func(context.Context) (netip.Prefix, error)
		text string
	}{
		"outside":                   {srv.URL, net10, "Prowlarr is not running"},
		"another name":              {strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), net10, "Prowlarr is not running"},
		"tim-core unknown":          {srv.URL, unknown, "tim-core is not known"},
		"tim-core unknown, no name": {"http://prowlarr:9696", unknown, "tim-core is not known"},
		"nobody listens":            {"http://" + closed.Addr().String(), here, "Prowlarr is not running"},
	} {
		b := set(c.url, c.in)
		for call, f := range b.calls() {
			if call != "fetch" {
				// Also the step after it must not be reached.
				api.SetDefinitionsDone(ctx, a.db, testKey)
			} else {
				api.SetDefinitionsDone(ctx, a.db, "another")
			}
			if err := f(ctx); err == nil || !strings.Contains(err.Error(), c.text) {
				t.Errorf("%s, %s: %v", name, call, err)
			}
		}
	}
	if n := conns.Load(); n != 0 {
		t.Errorf("%d connections to a machine outside tim-core", n)
	}
	// Without a client it must not fall back to the one for everything else.
	b := set(srv.URL, here)
	b.ownHTTP = nil
	if _, err := b.Trackers(ctx); err == nil || conns.Load() != 0 {
		t.Error(err, conns.Load())
	}
	// The apps, and a Prowlarr that a person entered, may be anywhere.
	c := appsWith(t, newProwlarr())
	c.ownHTTP = coreHTTP(net10)
	s, _ := c.Load(ctx)
	s.Apps = []api.ArrApp{{ID: "s", Kind: "sonarr", Name: "sonarr", URL: app.URL, Key: testKey}}
	c.Save(ctx, s)
	c.own = "http://prowlarr:9696"
	if _, err := c.Audit(ctx); err != nil || sonarr.Load() == 0 {
		t.Error(err, sonarr.Load())
	}
}

// The address may be spelled in another way, and an old compose.yml does not say
// where TIM's own Prowlarr is. It must still not be another machine.
func TestOtherSpellingsOfProwlarr(t *testing.T) {
	const own = "http://prowlarr:9696"
	for _, c := range []struct {
		own, stored string
		in          bool
	}{
		{own, own, true},
		{own, "http://Prowlarr:9696", true},
		{own, "http://prowlarr.:9696", true},
		{own, "HTTP://PROWLARR.:9696/base", true},
		{"http://Prowlarr.:9696", own, true},
		{"http://prowlarr", "http://prowlarr:80", true},
		{"https://prowlarr:443", "https://prowlarr", true},
		{own, "http://prowlarr:9697", false},
		{own, "https://prowlarr:9696", false},
		{own, "http://prowlarr", false},
		{own, "http://prowlarr.lan:9696", false},
		{own, "http://192.168.1.5:9696", false},
		{own, "http://my-prowlarr:9696", false},
		{"", own, true},
		{"", "http://PROWLARR.:9696", true},
		{"", "https://prowlarr/base", true},
		{"", "http://prowlarr.lan:9696", false},
		{"", "http://192.168.1.5:9696", false},
		{"", "", false},
	} {
		a := appsWith(t, newProwlarr())
		a.own = c.own
		a.ownHTTP = coreHTTP(here)
		a.Save(t.Context(), api.ArrSettings{Prowlarr: api.ArrServer{URL: c.stored, Key: testKey}})
		_, cfg, err := a.config(t.Context())
		if err != nil || (cfg.ProwlarrHTTP == a.ownHTTP) != c.in || (cfg.ProwlarrHTTP != nil) != c.in {
			t.Errorf("own %q, stored %q: %v %v", c.own, c.stored, cfg.ProwlarrHTTP, err)
		}
	}

	// The same with a home network that knows another machine of that name.
	var conns atomic.Int64
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	other.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	other.Start()
	defer other.Close()
	port := other.Listener.Addr().(*net.TCPAddr).Port
	old := net.DefaultResolver
	defer func() { net.DefaultResolver = old }()
	net.DefaultResolver = homeDNS(t)
	net10 := func(context.Context) (netip.Prefix, error) { return netip.MustParsePrefix("10.9.0.0/16"), nil }
	for _, c := range [][2]string{{"http://prowlarr:%", "http://Prowlarr:%"}, {"http://prowlarr:%", "http://prowlarr.:%"}, {"", "http://prowlarr:%"}} {
		at := func(s string) string { return strings.ReplaceAll(s, "%", strconv.Itoa(port)) }
		a := newArrApps(appsWith(t, newProwlarr()).db, "tim", at(c[0]), net10)
		a.Save(t.Context(), api.ArrSettings{Prowlarr: api.ArrServer{URL: at(c[1]), Key: testKey}})
		for name, f := range a.calls() {
			if err := f(t.Context()); err == nil {
				t.Error(c, name, "worked")
			}
		}
		if n := conns.Load(); n != 0 {
			t.Error(c, n, "connections to another machine")
		}
	}
	// It could be reached (control).
	if resp, err := arrHTTP.Get("http://prowlarr:" + strconv.Itoa(port)); err != nil || conns.Load() == 0 {
		t.Error(err)
	} else {
		resp.Body.Close()
	}
}

// homeDNS answers every question with this computer.
func homeDNS(t *testing.T) *net.Resolver {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(b[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			m.Response, m.Additionals = true, nil
			if q := m.Questions[0]; q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 1}, Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}}}
			}
			if out, err := m.Pack(); err == nil {
				pc.WriteTo(out, from)
			}
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}

// A name nobody knows is asked for with a dot at the end, and the text is plain.
func TestProwlarrIsNotKnown(t *testing.T) {
	old := net.DefaultResolver
	defer func() { net.DefaultResolver = old }()
	asked := make(chan string, 100)
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		asked <- "DNS"
		return nil, errors.New("no DNS in this test")
	}}
	a := appsWith(t, newProwlarr())
	a.own = "http://prowlarr:9696"
	a.Save(t.Context(), api.ArrSettings{Prowlarr: api.ArrServer{URL: a.own, Key: testKey}})
	if _, err := a.Trackers(t.Context()); err == nil || err.Error() != "Prowlarr is not running" || len(asked) == 0 {
		t.Error(err, len(asked))
	}
	// While our own network is not known, not even the name is asked for.
	for len(asked) > 0 {
		<-asked
	}
	a.ownHTTP = noHTTP
	if _, err := a.Trackers(t.Context()); err == nil || len(asked) > 0 {
		t.Error(err, len(asked))
	}
	// A caller that gives up is not told that Prowlarr is down.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	a.ownHTTP = coreHTTP(here)
	if err := a.calls()["cross"](gone); err == nil || strings.Contains(err.Error(), "not running") {
		t.Error(err)
	}
}

// The key must not follow a redirect.
func TestProwlarrRedirects(t *testing.T) {
	var got atomic.Int64
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.Add(1) }))
	defer evil.Close()
	for _, code := range []int{301, 302, 303, 307, 308} {
		a := appsWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, evil.URL+r.URL.Path, code) }))
		for name, f := range a.calls() {
			if err := f(t.Context()); err == nil {
				t.Error(code, name)
			}
		}
		for _, hc := range []*http.Client{a.ownHTTP, arrHTTP} {
			if resp, err := hc.Get(a.own); err != nil || resp.StatusCode != code {
				t.Error(code, err)
			}
		}
	}
	if got.Load() != 0 {
		t.Error("followed a redirect", got.Load())
	}
}

// Nothing is read without end, also not before the answer itself.
func TestProwlarrHeaders(t *testing.T) {
	a := appsWith(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Long", strings.Repeat("x", 200_000))
		w.Write([]byte("[]"))
	}))
	for _, hc := range []*http.Client{a.ownHTTP, arrHTTP} {
		if _, err := hc.Get(a.own); err == nil {
			t.Error("took a header without end")
		}
	}
}

// TIM's own network is the one that has its own address on it.
func TestCoreSubnet(t *testing.T) {
	defer func(d time.Duration) { coreWait = d }(coreWait)
	coreWait = 20 * time.Millisecond
	c := &coreNet{found: make(chan struct{})}
	if p, err := c.subnet(t.Context()); err == nil {
		t.Error("not known yet, but got", p)
	}
	c.set("203.0.113.9") // not ours any more
	if p, err := c.subnet(t.Context()); err == nil {
		t.Error("not ours, but got", p)
	}
	c.set("127.0.0.1")
	if p, err := c.subnet(t.Context()); err != nil || p != netip.MustParsePrefix("127.0.0.0/8") {
		t.Error(p, err)
	}
	// The loop that opens our ports finds the address.
	c = &coreNet{alias: "127.0.0.1", found: make(chan struct{})}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	coreWait = 5 * time.Second
	go c.run(ctx, map[string]*http.Server{})
	if p, err := c.subnet(ctx); err != nil || p != netip.MustParsePrefix("127.0.0.0/8") {
		t.Error(p, err)
	}
	// At the start it waits for it, but not longer than the caller.
	coreWait = time.Minute
	c = &coreNet{found: make(chan struct{})}
	time.AfterFunc(20*time.Millisecond, func() { c.set("127.0.0.1") })
	if p, err := c.subnet(t.Context()); err != nil || p.Bits() != 8 {
		t.Error(p, err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	if _, err := (&coreNet{found: make(chan struct{})}).subnet(gone); err == nil || time.Since(start) > 5*time.Second {
		t.Error("a caller that gave up waited", time.Since(start))
	}
}

// Several open pages must not add up: each read of Prowlarr takes memory.
func TestOneReadAtATime(t *testing.T) {
	var now, most atomic.Int64
	slow := make(chan struct{})
	a := appsWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		defer now.Add(-1)
		select {
		case <-slow:
		case <-r.Context().Done():
		}
		w.WriteHeader(500)
	}))
	var wg sync.WaitGroup
	for _, name := range []string{"trackers", "definitions", "fields", "indexers", "audit", "trackers"} {
		wg.Go(func() { a.calls()[name](t.Context()) })
	}
	time.Sleep(100 * time.Millisecond)
	// Waiting ends when the page is closed.
	short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	for _, name := range []string{"trackers", "definitions", "fields", "indexers", "audit"} {
		if err := a.calls()[name](short); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(name, err)
		}
	}
	close(slow)
	wg.Wait()
	if most.Load() != 1 {
		t.Error("reads at the same time:", most.Load())
	}
}

// No tracker is added before Prowlarr has every definition. This is also true for a
// Prowlarr that TIM does not set up by itself.
func TestAddTrackerFetchesDefinitionsFirst(t *testing.T) {
	t.Parallel() // a successful download takes a few seconds
	check := func(t *testing.T, own bool) {
		t.Parallel()
		f, ctx := newProwlarr(), t.Context()
		a := appsWith(t, f)
		if !own {
			a.own = "http://prowlarr:9696"
		}
		a.db.PutSilo(ctx, &core.Silo{Spec: spec.Silo{Slug: "alpha", Domains: []string{"a.example.org"}}, ProxyPass: "p", ArrPass: "q"})
		f.noUpdate = true
		if own {
			if _, st, err := a.Setup(ctx, arr.Login{}, false); err == nil || st.DefinitionsDone {
				t.Error(st, err)
			}
		}
		add := func() error {
			_, err := a.AddTracker(ctx, "alpha", newSeven, func(arr.Tracker) error { return nil })
			return err
		}
		var ue *arr.UserError
		if err := add(); !errors.As(err, &ue) || !strings.Contains(err.Error(), "has not downloaded its list of trackers yet") || f.count("POST indexer") > 0 {
			t.Error(own, err, f.asked)
		}
		f.noUpdate = false
		n := f.count("POST command")
		if err := add(); err != nil || f.count("POST command") != n+1 || f.count("POST indexer") != 1 {
			t.Error(own, err, f.asked)
		}
		// It is remembered for this key, and for no other.
		if done, err := api.DefinitionsDone(ctx, a.db, testKey); err != nil || !done {
			t.Error(own, done, err)
		}
		for _, k := range []string{"", strings.Repeat("f", 32)} {
			if done, _ := api.DefinitionsDone(ctx, a.db, k); done {
				t.Error("done for another key")
			}
		}
		s, _ := a.Load(ctx)
		s.Prowlarr.Key = strings.Repeat("e", 32) // a newly installed one
		a.Save(ctx, s)
		f.noUpdate = true
		if err := add(); !errors.As(err, &ue) || f.count("POST indexer") != 1 {
			t.Error(own, err)
		}
	}
	t.Run("own", func(t *testing.T) { check(t, true) })
	t.Run("another", func(t *testing.T) { check(t, false) })
}

// Cross-seed only gets the key while TIM's own Prowlarr answers.
func TestForCross(t *testing.T) {
	a, ctx := appsWith(t, newProwlarr()), t.Context()
	if p, err := a.forCross(ctx); err != nil || p.Key != testKey || p.URL != a.own {
		t.Error(p, err)
	}
	a.ownHTTP = noHTTP
	if p, err := a.forCross(ctx); err == nil || p.Key != "" {
		t.Error(p, err)
	}
	a.own = "http://prowlarr:9696" // another one: not asked, as before
	if p, err := a.forCross(ctx); err != nil || p.Key != testKey {
		t.Error(p, err)
	}
	for _, s := range []api.ArrServer{{}, {URL: "http://x:1"}} {
		a.Save(ctx, api.ArrSettings{Prowlarr: s})
		if _, err := a.forCross(ctx); !errors.Is(err, errNoProwlarr) {
			t.Error(err)
		}
	}
}

// A tracker that could not be saved must not stay in Prowlarr: nobody would know
// of it.
func TestAddTrackerIsSavedOrUndone(t *testing.T) {
	f, ctx := newProwlarr(), t.Context()
	f.next = 4
	a := appsWith(t, f)
	a.db.PutSilo(ctx, &core.Silo{Spec: spec.Silo{Slug: "alpha", Domains: []string{"a.example.org"}}, ProxyPass: "p", ArrPass: "q"})
	// Beta lists a number from an earlier Prowlarr. It must not stop the clean-up.
	a.db.PutSilo(ctx, &core.Silo{Spec: spec.Silo{Slug: "beta", Domains: []string{"b.example.org"}}, ProxyPass: "r", ArrPass: "s",
		Indexers: []int{5, 6, 7, 8, 9, 10}})
	api.SetDefinitionsDone(ctx, a.db, testKey)
	in := newSeven

	broken := errors.New("disk full")
	seen := 0
	if _, err := a.AddTracker(ctx, "alpha", in, func(t arr.Tracker) error { seen = t.ID; return broken }); !errors.Is(err, broken) || seen == 0 {
		t.Fatal(err, seen)
	}
	if l := f.m["indexer"]; len(l) != 0 || seen < 5 {
		t.Errorf("it stayed in Prowlarr: %v (number %d)", l, seen)
	}
	got, err := a.AddTracker(ctx, "alpha", in, func(arr.Tracker) error {
		if a.one.TryLock() {
			a.one.Unlock()
			t.Error("a Sync could run before the tracker is saved")
		}
		return nil
	})
	if l := f.m["indexer"]; err != nil || len(l) != 1 || l[0]["enable"] != false || got.ID != l[0]["id"] || got.Enabled {
		t.Errorf("%v %+v %v", err, got, l)
	}
}
