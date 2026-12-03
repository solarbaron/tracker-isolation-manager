package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"tim/internal/core"
	"tim/internal/gate"
	"tim/internal/spec"
)

type fakeStore struct {
	mu       sync.Mutex
	silos    map[string]core.Silo
	settings map[string]string
	events   []core.Event
	fail     bool // reading fails
	failAdd  bool
}

var errStore = errors.New("store is broken")

func (f *fakeStore) ListSilos(context.Context) ([]core.Silo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errStore
	}
	var out []core.Silo
	for _, s := range f.silos {
		out = append(out, s)
	}
	return out, nil
}

func (f *fakeStore) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.silos[slug]
	if !ok {
		return nil, fmt.Errorf("silo: %w", core.ErrNotFound)
	}
	return &s, nil
}
func (f *fakeStore) PutSilo(context.Context, *core.Silo) error                     { return nil }
func (f *fakeStore) DeleteSilo(context.Context, string) error                      { return nil }
func (f *fakeStore) PutSetting(context.Context, string, any) error                 { return nil }
func (f *fakeStore) ListEvents(context.Context, string, int) ([]core.Event, error) { return nil, nil }
func (f *fakeStore) GetSetting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.settings[key]
	if ok {
		*out.(*string) = v
	}
	return ok, nil
}

func (f *fakeStore) AddEvent(ctx context.Context, slug, level, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failAdd {
		return errStore
	}
	f.events = append(f.events, core.Event{Slug: slug, Level: level, Text: text})
	return nil
}

func (f *fakeStore) count(slug, level, part string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events {
		if e.Slug == slug && e.Level == level && strings.Contains(e.Text, part) {
			n++
		}
	}
	return n
}

const secret = "s3cretpasskey"

// lab is a mux with real gates for silos a, b and plain, all leading to one
// echo website. Every connection a gate accepts is counted.
type lab struct {
	t      *testing.T
	store  *fakeStore
	m      *mux
	srv    *httptest.Server
	gates  map[string]string // slug: address
	dials  atomic.Int64      // connections to any gate
	direct atomic.Int64      // direct dials by the general login
	mu     sync.Mutex
	out    []string // what the gates dialed
	last   *http.Request
	gateRq http.Header // last header a gate saw
}

type countingListener struct {
	net.Listener
	n *atomic.Int64
}

func (c countingListener) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.n.Add(1)
	}
	return conn, err
}

func key(slug string) string { return strings.Repeat("K", 24) + slug }

func newLab(t *testing.T) *lab {
	l := &lab{t: t, gates: map[string]string{}, store: &fakeStore{silos: map[string]core.Silo{}, settings: map[string]string{GeneralPassKey: "gp"}}}
	site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.last = r.Clone(context.Background())
		l.mu.Unlock()
		switch r.URL.Path {
		case "/407":
			w.Header().Set("Proxy-Authenticate", "Basic")
			w.WriteHeader(407)
			return
		case "/hop":
			w.Header().Set("Keep-Alive", "x")
			w.Header().Set("Proxy-Foo", "x")
			w.Header().Set("X-Mine", "x")
			w.Header().Set("Connection", "x-mine")
		case "/ws":
			c, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			io.Copy(c, rw.Reader)
			return
		}
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "hello %s %s", r.Host, b)
	})
	plainSite, tlsSite := httptest.NewServer(site), httptest.NewTLSServer(site)
	t.Cleanup(plainSite.Close)
	t.Cleanup(tlsSite.Close)
	for _, s := range []struct {
		slug    string
		domains []string
		http    bool
	}{{"a", []string{"tracker-a.org"}, false}, {"b2", []string{"tracker-b.org"}, false}, {"plain", []string{"tracker-p.org"}, true}} {
		slug := s.slug
		if slug == "a" {
			slug = "aa"
		}
		h := &gate.Handler{Key: key(slug), AllowHTTP: s.http, Allow: func(h string) bool { return spec.HostAllowed(h, s.domains) },
			Dial: func(ctx context.Context, n, a string) (net.Conn, error) {
				l.mu.Lock()
				l.out = append(l.out, slug+" "+a)
				l.mu.Unlock()
				to := tlsSite
				if strings.HasSuffix(a, ":80") {
					to = plainSite
				}
				return (&net.Dialer{}).DialContext(ctx, n, to.Listener.Addr().String())
			}}
		g := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			l.mu.Lock()
			l.gateRq = r.Header.Clone()
			l.mu.Unlock()
			h.ServeHTTP(w, r)
		}))
		g.Listener = countingListener{g.Listener, &l.dials}
		g.Start()
		t.Cleanup(g.Close)
		l.gates[slug] = g.Listener.Addr().String()
		l.store.silos[slug] = core.Silo{ProxyPass: "pw-" + slug, Spec: spec.Silo{Slug: slug, Domains: s.domains, GateKey: key(slug), AllowHTTP: s.http}}
	}
	l.m = NewMux(l.store, Options{Gate: func(slug string) (string, string) {
		h, p, _ := net.SplitHostPort(l.gates[slug])
		return h, p
	}, Pause: -1}).(*mux)
	l.m.direct = func(context.Context, string, string) (net.Conn, error) {
		l.direct.Add(1)
		return (&net.Dialer{}).Dial("tcp", tlsSite.Listener.Addr().String())
	}
	l.srv = httptest.NewUnstartedServer(nil)
	l.srv.Config = NewServer(l.m)
	l.srv.Start()
	t.Cleanup(l.srv.Close)
	return l
}

func (l *lab) client(user, pass string) *http.Client {
	pu, _ := url.Parse(l.srv.URL)
	if user != "" {
		pu.User = url.UserPassword(user, pass)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

func auth(user, pass string) string {
	return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
}

func (l *lab) conn() net.Conn {
	c, err := net.Dial("tcp", l.srv.Listener.Addr().String())
	if err != nil {
		l.t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	l.t.Cleanup(func() { c.Close() })
	return c
}

// raw sends text as it is and returns the answer.
func (l *lab) raw(text string) *http.Response {
	l.t.Helper()
	c := l.conn()
	io.WriteString(c, text)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		l.t.Fatalf("%.80q: %v", text, err)
	}
	return resp
}

func (l *lab) connect(user, pass, addr string) int {
	l.t.Helper()
	return l.raw("CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n" + auth(user, pass) + "\r\n").StatusCode
}

func (l *lab) noDials() {
	l.t.Helper()
	if n, d := l.dials.Load(), l.direct.Load(); n != 0 || d != 0 {
		l.t.Fatalf("something was dialed: gates %d, direct %d", n, d)
	}
}

func (l *lab) noSecrets() {
	l.t.Helper()
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	for _, e := range l.store.events {
		if strings.Contains(e.Text, secret) || strings.Contains(e.Text, "pw-") || strings.Contains(e.Text, "KKKK") {
			l.t.Errorf("event leaks a secret: %s", e.Text)
		}
	}
}

func body(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	r, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return r.StatusCode, string(b)
}

func TestConnectGoesThroughOwnGate(t *testing.T) {
	l := newLab(t)
	for slug, host := range map[string]string{"aa": "tracker-a.org", "b2": "sub.tracker-b.org"} {
		code, b := body(t, l.client(slug, "pw-"+slug), "https://"+host+"/x?passkey="+secret)
		if code != 200 || b != "hello "+host+" " {
			t.Errorf("%s: %d %q", slug, code, b)
		}
	}
	for _, a := range []string{"TRACKER-A.org.:443", "tracker-a.org:0443"} {
		if code := l.connect("aa", "pw-aa", a); code != 200 {
			t.Errorf("%s: %d", a, code)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, o := range l.out {
		if o != "aa tracker-a.org:443" && o != "b2 sub.tracker-b.org:443" {
			t.Errorf("a gate dialed %q", o)
		}
	}
	if len(l.store.events) != 0 {
		t.Errorf("events: %v", l.store.events)
	}
}

func TestChallengeThenLogin(t *testing.T) {
	// What .NET does: ask without a login, then again with one. Go closes the
	// connection after refusing a CONNECT and says so.
	l := newLab(t)
	const ask = "CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: tracker-a.org:443\r\n"
	for i := 0; i < 2*maxTries; i++ { // not counted as guesses
		r := l.raw(ask + "\r\n")
		if r.StatusCode != 407 || !strings.HasPrefix(r.Header.Get("Proxy-Authenticate"), "Basic realm=") || !r.Close {
			t.Fatalf("%d %v", r.StatusCode, r.Header)
		}
	}
	l.noDials()
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 200 {
		t.Fatal(code)
	}
	if r := l.raw("GET http://tracker-p.org/ HTTP/1.1\r\nHost: tracker-p.org\r\n\r\n"); r.StatusCode != 407 {
		t.Errorf("plain http without a login: %d", r.StatusCode)
	}
}

func TestBadLogins(t *testing.T) {
	l := newLab(t)
	l.store.silos["empty"] = core.Silo{Spec: spec.Silo{Slug: "empty", Domains: []string{"tracker-e.org"}, GateKey: key("e")}}
	l.store.silos[GeneralUser] = core.Silo{ProxyPass: "pw", Spec: spec.Silo{Slug: GeneralUser, Domains: []string{"tracker-g.org"}, GateKey: key("g")}}
	l.gates["empty"], l.gates[GeneralUser] = l.gates["aa"], l.gates["aa"]
	for _, u := range [][2]string{{"aa", "wrong"}, {"aa", ""}, {"aa", "pw-b2"}, {"nobody", "x"}, {"", "x"}, {"../aa", "pw-aa"},
		{"AA", "pw-aa"}, {"empty", ""}, {GeneralUser, "wrong"}, {GeneralUser, ""}, {GeneralUser, "pw"}} {
		for _, host := range []string{"tracker-a.org", "tracker-e.org", "tracker-g.org", "prowlarr.servarr.com"} {
			l.m.logins = limiter{}
			if code := l.connect(u[0], u[1], host+":443"); code != 407 {
				t.Errorf("%q to %s: %d", u, host, code)
			}
		}
	}
	for _, h := range []string{"Proxy-Authorization: Bearer x\r\n", "Proxy-Authorization: Basic %%%\r\n", "Proxy-Authorization:\r\n",
		auth("aa", "pw-aa") + auth("aa", "pw-aa"), auth("aa", strings.Repeat("x", 2000))} {
		l.m.logins = limiter{}
		if r := l.raw("CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: x\r\n" + h + "\r\n"); r.StatusCode != 407 {
			t.Errorf("%.40q: %d", h, r.StatusCode)
		}
	}
	l.noDials()
	l.noSecrets()
}

func TestGeneralPasswordUnset(t *testing.T) {
	for _, set := range []func(f *fakeStore){
		func(f *fakeStore) { delete(f.settings, GeneralPassKey) },
		func(f *fakeStore) { f.settings[GeneralPassKey] = "" },
	} {
		l := newLab(t)
		set(l.store)
		for _, p := range []string{"", "gp"} {
			if code := l.connect(GeneralUser, p, "prowlarr.servarr.com:443"); code != 407 {
				t.Errorf("%q: %d", p, code)
			}
		}
		l.noDials()
	}
}

func TestBruteForce(t *testing.T) {
	l := newLab(t)
	for i := 1; i <= maxTries; i++ {
		want := 407
		if i == maxTries {
			want = 429
		}
		if code := l.connect("aa", "guess"+strconv.Itoa(i), "tracker-a.org:443"); code != want {
			t.Fatalf("try %d: %d", i, code)
		}
	}
	for i := 0; i < 3; i++ {
		if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 429 {
			t.Fatalf("not locked: %d", code)
		}
	}
	l.noDials()
	if n := l.store.count("aa", "warn", "Too many wrong passwords"); n != 1 {
		t.Errorf("%d lock events", n)
	}
	// Other logins still work.
	if code := l.connect("b2", "pw-b2", "tracker-b.org:443"); code != 200 {
		t.Errorf("b2: %d", code)
	}
	l.m.logins.mu.Lock()
	for _, e := range l.m.logins.m {
		e.until = time.Now().Add(-time.Second)
	}
	l.m.logins.mu.Unlock()
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 200 {
		t.Errorf("still locked after the wait: %d", code)
	}
	// Guessing in parallel gets no extra tries, and unknown names share one count.
	var lim limiter
	var checked atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lim.try("k", func() bool { checked.Add(1); return false })
		}()
	}
	wg.Wait()
	if checked.Load() != maxTries {
		t.Errorf("%d passwords were checked", checked.Load())
	}
	for i := 0; i < maxTries; i++ {
		l.connect("nobody"+strconv.Itoa(i), "x", "tracker-a.org:443")
	}
	if code := l.connect("nobodynew", "x", "tracker-a.org:443"); code != 429 {
		t.Errorf("unknown names: %d", code)
	}
	if n := l.store.count("", "warn", "nobody"); n != 0 {
		t.Error("an unknown name got into an event")
	}
	for i := 0; i < 2*maxLogins; i++ {
		lim.try(strconv.Itoa(i), func() bool { return false })
	}
	if len(lim.m) > maxLogins {
		t.Errorf("limiter grew to %d", len(lim.m))
	}
}

func TestSiloRefusals(t *testing.T) {
	l := newLab(t)
	long := strings.Repeat("a", 300) + ".tracker-a.org"
	for addr, want := range map[string]int{
		"tracker-a.org.evil.com:443": 403, "eviltracker-a.org:443": 403, "prowlarr.servarr.com:443": 403,
		"127.0.0.1:443": 403, "[::1]:443": 403, "8.8.8.8:443": 403, "localhost:443": 403, "tim-aa-gate:3129": 403,
		"tracker-a.org:8080": 403, "tracker-a.org:80": 403, "tracker-a.org:22": 403,
		"tracker-a.org..:443": 403, "x..tracker-a.org:443": 403, ".tracker-a.org:443": 403, "tracker_a.org:443": 403, long + ":443": 403,
		"tracKer-a.org:443": 400, "tracker-a.org:0": 400, "tracker-a.org:99999": 400, "tracker-a.org": 400,
		"tracker-a.org:443/x": 400, "u@tracker-a.org:443": 400, "/x": 400,
	} {
		if code := l.connect("aa", "pw-aa", addr); code != want {
			t.Errorf("%.60s: %d, want %d", addr, code, want)
		}
	}
	// The Host header must not matter.
	if r := l.raw("CONNECT tracker-b.org:443 HTTP/1.1\r\nHost: tracker-a.org:443\r\n" + auth("aa", "pw-aa") + "\r\n"); r.StatusCode != 403 {
		t.Errorf("host header: %d", r.StatusCode)
	}
	for _, c := range []struct {
		line string
		want int
	}{
		{"GET http://tracker-a.org/?" + secret, 403}, // plain http is off here
		{"GET https://tracker-a.org/", 400},
		{"GET ftp://tracker-a.org/", 400},
		{"GET /announce", 400},
		{"GET http://" + secret + ":x@tracker-a.org/", 400},
		{"GET http://tracker-a.org/" + strings.Repeat("x", maxURL), 414},
	} {
		if r := l.raw(c.line + " HTTP/1.1\r\nHost: tracker-a.org\r\n" + auth("aa", "pw-aa") + "\r\n"); r.StatusCode != c.want {
			t.Errorf("%.50s: %d, want %d", c.line, r.StatusCode, c.want)
		}
	}
	for _, c := range []struct {
		line string
		want int
	}{
		{"GET http://tracker-a.org/", 403}, {"GET http://127.0.0.1/", 403}, {"PUT http://tracker-p.org/", 405},
		{"OPTIONS http://tracker-p.org/", 405},
		{"POST http://tracker-p.org/ HTTP/1.1\r\nContent-Length: 99999999", 413},
	} {
		line := c.line
		if !strings.Contains(line, "HTTP/1.1") {
			line += " HTTP/1.1"
		}
		if r := l.raw(line + "\r\nHost: tracker-p.org\r\n" + auth("plain", "pw-plain") + "\r\n"); r.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", c.line, r.StatusCode, c.want)
		}
	}
	l.noDials()
	l.noSecrets()
	l.store.mu.Lock()
	for _, e := range l.store.events {
		if e.Level == "alarm" && !strings.Contains(e.Text, "tracker-b.org") && !strings.Contains(e.Text, `"plain"`) {
			t.Errorf("alarm for %s", e.Text)
		}
	}
	l.store.mu.Unlock()
}

func TestHeaderLimits(t *testing.T) {
	l := newLab(t)
	big := "X-A: " + strings.Repeat("x", 100<<10) + "\r\n"
	if r := l.raw("CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: x\r\n" + auth("aa", "pw-aa") + big + "\r\n"); r.StatusCode != 431 {
		t.Errorf("server: %d", r.StatusCode)
	}
	// Also when the server itself has no limit.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://tracker-p.org/", nil)
	r.Header.Set("X-A", strings.Repeat("x", maxHeaders))
	l.m.ServeHTTP(w, r)
	if w.Code != 431 {
		t.Errorf("handler: %d", w.Code)
	}
	l.noDials()
}

func TestCrossSiloAlarm(t *testing.T) {
	l := newLab(t)
	for i := 0; i < 5; i++ {
		if code := l.connect("aa", "pw-aa", "tracker-b.org:443"); code != 403 {
			t.Fatal(code)
		}
	}
	if r := l.raw("GET http://tracker-b.org/" + secret + " HTTP/1.1\r\nHost: x\r\n" + auth("plain", "pw-plain") + "\r\n"); r.StatusCode != 403 {
		t.Fatal(r.StatusCode)
	}
	l.noDials()
	l.noSecrets()
	if n := l.store.count("aa", "alarm", `tracker-b.org, which belongs to silo "b2", with the login of silo "aa"`); n != 1 {
		t.Errorf("%d alarms for aa: %v", n, l.store.events)
	}
	if n := l.store.count("plain", "alarm", "tracker-b.org"); n != 1 {
		t.Errorf("%d alarms for plain", n)
	}
	// A domain two silos claim is refused for both.
	s := l.store.silos["b2"]
	s.Spec.Domains = append(s.Spec.Domains, "tracker-a.org")
	l.store.silos["b2"] = s
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 403 {
		t.Error(code)
	}
	if code := l.connect("b2", "pw-b2", "tracker-a.org:443"); code != 403 {
		t.Error(code)
	}
	l.noDials()
}

func TestAlarmIsRetriedWhenNotSaved(t *testing.T) {
	l := newLab(t)
	l.store.failAdd = true
	l.connect("aa", "pw-aa", "tracker-b.org:443")
	l.store.failAdd = false
	l.connect("aa", "pw-aa", "tracker-b.org:443")
	if n := l.store.count("aa", "alarm", "tracker-b.org"); n != 1 {
		t.Errorf("%d alarms", n)
	}
	l.noDials()
}

func TestAlarmSurvivesHangUp(t *testing.T) {
	l := newLab(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("CONNECT", "tracker-b.org:443", nil).WithContext(ctx)
	r.URL = &url.URL{Host: "tracker-b.org:443"}
	r.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("aa:pw-aa")))
	l.m.ServeHTTP(httptest.NewRecorder(), r)
	if n := l.store.count("aa", "alarm", "tracker-b.org"); n != 1 {
		t.Errorf("%d alarms", n)
	}
}

func TestGeneral(t *testing.T) {
	l := newLab(t)
	c := l.client(GeneralUser, "gp")
	for host := range generalHosts {
		if code, _ := body(t, c, "https://"+host+"/v1/ping"); code != 200 {
			t.Errorf("%s: %d", host, code)
		}
	}
	if l.direct.Swap(0) != 2 || l.dials.Load() != 0 {
		t.Fatal("wrong exit")
	}
	for i := 0; i < 3; i++ {
		for _, a := range []string{"github.com:443", "sub.prowlarr.servarr.com:443", "servarr.com:443", "prowlarr.servarr.com:8443",
			"prowlarr.servarr.com:80", "127.0.0.1:443", "[::1]:443", "localhost:443", "tim-aa-gate:443", "1.1.1.1:443"} {
			if code := l.connect(GeneralUser, "gp", a); code != 403 {
				t.Errorf("%s: %d", a, code)
			}
		}
		if r := l.raw("GET http://prowlarr.servarr.com/?" + secret + " HTTP/1.1\r\nHost: x\r\n" + auth(GeneralUser, "gp") + "\r\n"); r.StatusCode != 403 {
			t.Errorf("plain: %d", r.StatusCode)
		}
	}
	l.noDials()
	l.noSecrets()
	for _, h := range []string{"github.com", " servarr.com", "sub.prowlarr.servarr.com", " prowlarr.servarr.com", "1.1.1.1"} {
		if n := l.store.count("", "warn", h); n != 1 {
			t.Errorf("%s: %d events", h, n)
		}
	}
	// An hour later it is reported again.
	l.m.notes.mu.Lock()
	for k, at := range l.m.notes.m {
		l.m.notes.m[k] = at.Add(-eventEvery)
	}
	l.m.notes.mu.Unlock()
	l.connect(GeneralUser, "gp", "github.com:443")
	if n := l.store.count("", "warn", "github.com"); n != 2 {
		t.Errorf("%d events", n)
	}
}

func TestGeneralRefusesTrackers(t *testing.T) {
	l := newLab(t)
	l.m.general = map[string]bool{"tracker-b.org": true, "api.tracker-b.org": true, "prowlarr.servarr.com": true}
	for _, a := range []string{"tracker-b.org:443", "API.tracker-b.org.:443", "tracker-b.org:443"} {
		if code := l.connect(GeneralUser, "gp", a); code != 403 {
			t.Errorf("%s: %d", a, code)
		}
	}
	// Even an own update site, once a silo claims it.
	s := l.store.silos["aa"]
	s.Spec.Domains = []string{"servarr.com"}
	l.store.silos["aa"] = s
	if code := l.connect(GeneralUser, "gp", "prowlarr.servarr.com:443"); code != 403 {
		t.Error(code)
	}
	if n := l.store.count("b2", "alarm", "tracker-b.org"); n != 2 { // two hosts
		t.Errorf("%d alarms: %v", n, l.store.events)
	}
	l.noDials()
}

func TestStoreDown(t *testing.T) {
	l := newLab(t)
	l.store.fail = true
	for _, c := range [][3]string{{"aa", "pw-aa", "tracker-a.org:443"}, {GeneralUser, "gp", "prowlarr.servarr.com:443"}} {
		if code := l.connect(c[0], c[1], c[2]); code != 503 {
			t.Errorf("%v: %d", c, code)
		}
	}
	l.noDials()
}

func TestNotReady(t *testing.T) {
	l := newLab(t)
	l.m.ready = func(slug string) error {
		if slug == "b2" {
			return nil
		}
		return errors.New("blocked")
	}
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 503 {
		t.Error(code)
	}
	if code, _ := body(t, l.client("plain", "pw-plain"), "http://tracker-p.org/"); code != 503 {
		t.Error(code)
	}
	l.noDials()
	if code := l.connect("b2", "pw-b2", "tracker-b.org:443"); code != 200 {
		t.Error(code)
	}
}

// fakeDNS answers every question with ip.
func fakeDNS(t *testing.T, ip [4]byte) *net.Resolver {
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
			var q dnsmessage.Message
			if q.Unpack(b[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			a := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RecursionAvailable: true}, Questions: q.Questions}
			if q.Questions[0].Type == dnsmessage.TypeA {
				a.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 1},
					Body: &dnsmessage.AResource{A: ip}}}
			}
			if out, err := a.Pack(); err == nil {
				pc.WriteTo(out, from)
			}
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}

func TestGeneralRefusesPrivateAnswers(t *testing.T) {
	for _, ip := range [][4]byte{{127, 0, 0, 1}, {10, 0, 0, 5}, {192, 168, 1, 1}, {172, 17, 0, 1}, {169, 254, 169, 254}, {100, 64, 0, 1}, {0, 0, 0, 0}} {
		l := newLab(t)
		l.m.direct = directDial(fakeDNS(t, ip))
		if code := l.connect(GeneralUser, "gp", "prowlarr.servarr.com:443"); code != 502 {
			t.Errorf("%v: %d", ip, code)
		}
		if n := l.store.count("", "warn", "inside the home network"); n != 1 {
			t.Errorf("%v: %d events", ip, n)
		}
	}
	// The same check stands on its own.
	for _, a := range []string{"127.0.0.1:443", "10.0.0.1:443", "1.1.1.1:80"} {
		if _, err := directDial(nil)(context.Background(), "tcp", a); !errors.Is(err, errPrivate) {
			t.Errorf("%s: %v", a, err)
		}
	}
}

func TestGateMustBePrivate(t *testing.T) {
	if _, err := viaGate("1.1.1.1:3129", "k")(context.Background(), "tcp", "tracker-a.org:443"); err == nil || !strings.Contains(err.Error(), "public") {
		t.Error(err)
	}
}

func TestGateDown(t *testing.T) {
	l := newLab(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	l.gates["aa"], l.gates["plain"] = dead, dead
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 502 {
		t.Error(code)
	}
	if code, _ := body(t, l.client("plain", "pw-plain"), "http://tracker-p.org/"); code != 502 {
		t.Error(code)
	}
	l.noDials() // neither the other gates nor the direct exit stepped in

	// A gate that doesn't accept our key, talks nonsense, or hangs up.
	for _, answer := range []string{"HTTP/1.1 407 No\r\nProxy-Authenticate: Basic\r\n\r\n", "HTTP/1.1 403 No\r\n\r\n", "garbage\r\n\r\n", "",
		"HTTP/1.1 200 OK\r\nX: " + strings.Repeat("x", 2*maxHeaders) + "\r\n\r\n"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				http.ReadRequest(bufio.NewReader(c))
				io.WriteString(c, answer)
				c.Close()
			}
		}()
		l.gates["aa"] = ln.Addr().String()
		if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 502 {
			t.Errorf("%.30q: %d", answer, code)
		}
		ln.Close()
	}
	s := l.store.silos["b2"]
	s.Spec.GateKey = ""
	l.store.silos["b2"] = s
	if code := l.connect("b2", "pw-b2", "tracker-b.org:443"); code != 502 {
		t.Error(code)
	}
	l.noDials()
}

func TestPlainHTTP(t *testing.T) {
	l := newLab(t)
	c := l.client("plain", "pw-plain")
	req, _ := http.NewRequest("POST", "http://Tracker-P.org/login?k="+secret, strings.NewReader("form=1"))
	for k, v := range map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Forwarded-Host": "x", "Via": "1.1 x", "Forwarded": "for=x", "X-Real-Ip": "1.2.3.4",
		"Connection": "close, X-Drop", "X-Drop": "1", "Keep-Alive": "5", "Te": "trailers", "Proxy-Connection": "keep-alive", "Cookie": "c=1", "User-Agent": "Prowlarr"} {
		req.Header.Set(k, v)
	}
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || string(b) != "hello tracker-p.org form=1" {
		t.Fatalf("%d %q", r.StatusCode, b)
	}
	l.mu.Lock()
	seenByGate, seenBySite := l.gateRq, l.last.Header
	l.mu.Unlock()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("tim:"+key("plain")))
	if got := seenByGate["Proxy-Authorization"]; !reflect.DeepEqual(got, []string{want}) {
		t.Errorf("the gate saw login %v", got)
	}
	for _, h := range []http.Header{seenByGate, seenBySite} {
		for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "Via", "Forwarded", "X-Real-Ip", "X-Drop", "Keep-Alive", "Te", "Proxy-Connection"} {
			if h.Get(k) != "" {
				t.Errorf("%s got through", k)
			}
		}
		if h.Get("Cookie") != "c=1" || h.Get("User-Agent") != "Prowlarr" {
			t.Errorf("lost a header: %v", h)
		}
	}
	if seenBySite.Get("Proxy-Authorization") != "" {
		t.Error("a login reached the site")
	}

	r, err = c.Get("http://tracker-p.org/hop")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	for _, k := range []string{"Keep-Alive", "Proxy-Foo"} {
		if r.Header.Get(k) != "" {
			t.Errorf("%s came back", k)
		}
	}
	if code, _ := body(t, c, "http://tracker-p.org/407"); code != 502 {
		t.Errorf("407 from the site became %d", code)
	}
	// A body without a stated length is cut off too.
	pr, pw := io.Pipe()
	go func() {
		io.Copy(pw, io.LimitReader(zeros{}, maxBody+1))
		pw.Close()
	}()
	req, _ = http.NewRequest("POST", "http://tracker-p.org/", pr)
	if r, err := c.Do(req); err == nil {
		r.Body.Close()
		if r.StatusCode == 200 {
			t.Error("a huge body got through")
		}
	}
	pr.Close()
	l.noSecrets()
	if l.direct.Load() != 0 {
		t.Error("direct dial")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

func TestTunnelSendsNothingOfOurs(t *testing.T) {
	// The CONNECT our client sends must not be passed on, only a fresh one.
	l := newLab(t)
	r := l.raw("CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: 1.2.3.4\r\nVia: x\r\nUser-Agent: p\r\n" + auth("aa", "pw-aa") + "\r\n")
	if r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.gateRq) != 1 || l.gateRq.Get("Proxy-Authorization") == "" {
		t.Errorf("the gate saw %v", l.gateRq)
	}
}

func TestWebsocket(t *testing.T) {
	l := newLab(t)
	c := l.conn()
	br := bufio.NewReader(c)
	io.WriteString(c, "CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: x\r\n"+auth("aa", "pw-aa")+"\r\n")
	if r, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || r.StatusCode != 200 {
		t.Fatal(r, err)
	}
	tc := tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{InsecureSkipVerify: true})
	io.WriteString(tc, "GET /ws HTTP/1.1\r\nHost: tracker-a.org\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	tr := bufio.NewReader(tc)
	if r, err := http.ReadResponse(tr, nil); err != nil || r.StatusCode != 101 {
		t.Fatal(r, err)
	}
	for _, msg := range []string{"ping", strings.Repeat("x", 100<<10)} {
		go io.WriteString(tc, msg)
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(tr, got); err != nil || string(got) != msg {
			t.Fatal(err)
		}
	}
	tc.Close()

	// Without TLS an upgrade is not passed on, and an answer that upgrades anyway is refused.
	get := func(path string) int {
		return l.raw("GET http://tracker-p.org" + path + " HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" + auth("plain", "pw-plain") + "\r\n").StatusCode
	}
	if code := get("/"); code != 200 {
		t.Error(code)
	}
	l.mu.Lock()
	if l.last.Header.Get("Upgrade") != "" || l.gateRq.Get("Upgrade") != "" {
		t.Error("Upgrade got through")
	}
	l.mu.Unlock()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		http.ReadRequest(bufio.NewReader(c))
		io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		io.Copy(io.Discard, c)
	}()
	l.gates["plain"] = ln.Addr().String()
	if code := get("/ws"); code != 502 {
		t.Errorf("101 became %d", code)
	}
}

func TestIdleTunnelEnds(t *testing.T) {
	// silent is a gate that accepts and then says nothing.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				http.ReadRequest(bufio.NewReader(c))
				io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				io.Copy(io.Discard, c)
			}()
		}
	}()
	l := newLab(t)
	l.gates["aa"] = ln.Addr().String()
	l.m.idle = 400 * time.Millisecond
	c := l.conn()
	br := bufio.NewReader(c)
	io.WriteString(c, "CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: x\r\n"+auth("aa", "pw-aa")+"\r\n")
	if r, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || r.StatusCode != 200 {
		t.Fatal(r, err)
	}
	start := time.Now()
	for time.Since(start) < time.Second { // sending alone keeps it open
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal("closed while in use")
		}
		time.Sleep(50 * time.Millisecond)
	}
	stopped := time.Now()
	if _, err := br.ReadByte(); err != io.EOF || time.Since(stopped) > 5*time.Second || time.Since(start) < time.Second {
		t.Errorf("%v after %v", err, time.Since(stopped))
	}
}

func TestTooManyAtOnce(t *testing.T) {
	l := newLab(t)
	l.m.slots = make(chan struct{}, 1)
	l.m.slots <- struct{}{}
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 503 {
		t.Error(code)
	}
	l.noDials()
	<-l.m.slots
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 200 {
		t.Error(code)
	}
}

func TestPauseDefault(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{0: 6 * time.Second, -1: -1, time.Second: time.Second} {
		if m := NewMux(&fakeStore{}, Options{Pause: in}).(*mux); m.pause != want {
			t.Error(in, m.pause)
		}
	}
}

// Connections that come in the same moment must not go out in the same moment.
func TestPauseSpreads(t *testing.T) {
	l := newLab(t)
	l.m.pause = 600 * time.Millisecond
	took := make(chan time.Duration, 40)
	for i := 0; i < cap(took); i++ {
		go func() {
			start := time.Now()
			if i%2 == 0 {
				l.client("aa", "pw-aa").Get("https://tracker-a.org/")
			} else {
				l.client("plain", "pw-plain").Get("http://tracker-p.org/")
			}
			took <- time.Since(start)
		}()
	}
	var first, last time.Duration = time.Hour, 0
	for i := 0; i < cap(took); i++ {
		d := <-took
		first, last = min(first, d), max(last, d)
	}
	// The chance that 40 random pauses all lie this close together is nil.
	if last-first < 200*time.Millisecond || last > 5*time.Second {
		t.Error(first, last)
	}
	if n := l.dials.Load(); n != 40 {
		t.Error(n)
	}
}

// Refusals and the general login are not held.
func TestPauseOnlyForTrackers(t *testing.T) {
	l := newLab(t)
	l.m.pause = time.Hour
	start := time.Now()
	if a, b := l.connect("aa", "pw-aa", "tracker-b.org:443"), l.connect("aa", "pw-aa", "prowlarr.servarr.com:443"); a != 403 || b != 403 {
		t.Error(a, b)
	}
	if code := l.connect(GeneralUser, "gp", "prowlarr.servarr.com:443"); code != 200 {
		t.Error(code)
	}
	l.m.ready = func(string) error { return errors.New("stopped") }
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 503 {
		t.Error(code)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("held")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

// A client that hangs up gives its place back at once and nothing goes out. One
// that waits keeps its place.
func TestPauseEndsWithTheClient(t *testing.T) {
	l := newLab(t)
	l.m.pause = time.Hour
	l.m.slots = make(chan struct{}, 2)
	const connect = "CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: tracker-a.org:443\r\n"
	const plain = "GET http://tracker-p.org/ HTTP/1.1\r\nHost: tracker-p.org\r\n"
	a, b := l.conn(), l.conn()
	io.WriteString(a, connect+auth("aa", "pw-aa")+"\r\n")
	io.WriteString(b, plain+auth("plain", "pw-plain")+"\r\n")
	eventually(t, "they do not wait", func() bool { return len(l.m.slots) == 2 })
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 503 {
		t.Error("a third one found a place:", code)
	}
	a.Close()
	b.Close()
	eventually(t, "they still wait", func() bool { return len(l.m.slots) == 0 })
	l.noDials()
}

// Waiting must not block others.
func TestPauseHoldsNothing(t *testing.T) {
	l := newLab(t)
	l.m.pause = time.Hour
	c := l.conn()
	io.WriteString(c, "CONNECT tracker-a.org:443 HTTP/1.1\r\nHost: tracker-a.org:443\r\n"+auth("aa", "pw-aa")+"\r\n")
	eventually(t, "it does not wait", func() bool { return len(l.m.slots) == 1 })
	if code := l.connect(GeneralUser, "gp", "indexers.prowlarr.com:443"); code != 200 {
		t.Error(code)
	}
	if code := l.connect("aa", "wrong", "tracker-a.org:443"); code != 407 {
		t.Error(code)
	}
}

// A silo that is blocked during the pause stays quiet.
func TestBlockedDuringPause(t *testing.T) {
	l := newLab(t)
	l.m.pause = 300 * time.Millisecond
	var asked atomic.Int64
	l.m.ready = func(string) error {
		if asked.Add(1) == 1 {
			return nil
		}
		return errors.New("blocked")
	}
	if code := l.connect("aa", "pw-aa", "tracker-a.org:443"); code != 503 {
		t.Error(code)
	}
	l.noDials()
}

// The gate is looked up by its full name, so the search domain is never added.
func TestGateNameIsFull(t *testing.T) {
	old := gateDialer.Resolver
	defer func() { gateDialer.Resolver = old }()
	gateDialer.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no network")
	}}
	_, err := dialGate(context.Background(), "tcp", "tim-aa-gate:3129")
	var de *net.DNSError
	if !errors.As(err, &de) || de.Name != "tim-aa-gate." {
		t.Error(err)
	}
}

func TestEventFlood(t *testing.T) {
	l := newLab(t)
	for i := 0; i < maxKeys+50; i++ {
		l.m.note(context.Background(), &l.m.notes, "", "warn", strconv.Itoa(i), "x")
	}
	if n := len(l.store.events); n != maxKeys+1 {
		t.Errorf("%d events", n)
	}
	if n := l.store.count("", "warn", "Many more"); n != 1 {
		t.Errorf("%d", n)
	}
	l.connect("aa", "pw-aa", "tracker-b.org:443")
	if n := l.store.count("aa", "alarm", "tracker-b.org"); n != 1 {
		t.Error("a flood of notes hid an alarm")
	}
}

func TestConcurrent(t *testing.T) {
	l := newLab(t)
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 5 {
			case 0, 1:
				slug, host := "aa", "tracker-a.org"
				if i%5 == 1 {
					slug, host = "b2", "tracker-b.org"
				}
				r, err := l.client(slug, "pw-"+slug).Get("https://" + host + "/")
				if err != nil {
					t.Error(err)
					return
				}
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if !bytes.HasPrefix(b, []byte("hello "+host)) {
					t.Errorf("%s got %q", slug, b)
				}
			case 2:
				r, err := l.client("plain", "pw-plain").Post("http://tracker-p.org/", "text/plain", strings.NewReader("x"))
				if err != nil {
					t.Error(err)
					return
				}
				r.Body.Close()
			case 3:
				l.client("aa", "pw-aa").Get("https://tracker-b.org/")
			case 4:
				l.client("b2", "wrong").Get("https://tracker-b.org/")
				l.client(GeneralUser, "gp").Get("https://tracker-a.org/")
			}
		}()
	}
	wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, o := range l.out {
		switch o {
		case "aa tracker-a.org:443", "b2 tracker-b.org:443", "plain tracker-p.org:80":
		default:
			t.Errorf("a gate dialed %q", o)
		}
	}
	if l.direct.Load() != 0 {
		t.Error("direct dial")
	}
	if n := l.store.count("aa", "alarm", "with the login"); n != 1 {
		t.Errorf("%d alarms", n)
	}
}

func TestDefaultGate(t *testing.T) {
	h, p := NewMux(&fakeStore{}, Options{}).(*mux).gate("aa")
	if h != "tim-aa-gate." || p != "3129" {
		t.Error(h, p)
	}
}

func TestLookupCore(t *testing.T) {
	try := func(answers ...[]string) (string, error) {
		i := 0
		return lookupCore(func(_ context.Context, name string) ([]string, error) {
			if name != "tim." {
				t.Error("asked for", name)
			}
			a := answers[min(i, len(answers)-1)]
			i++
			if a == nil {
				return nil, errors.New("no such host")
			}
			return a, nil
		}, "tim", 100*time.Millisecond, 5*time.Millisecond)
	}
	if a, err := try(nil, []string{}, []string{"10.1.0.2", "10.2.0.2"}, []string{"10.1.0.2"}); err != nil || a != "10.1.0.2" {
		t.Error(a, err)
	}
	for _, bad := range [][]string{nil, {}, {"10.1.0.2", "10.2.0.2"}, {"0.0.0.0"}, {"::"}, {"8.8.8.8"}, {"junk"}} {
		if a, err := try(bad); err == nil {
			t.Errorf("%v gave %s", bad, a)
		}
	}
	if _, err := LookupCoreAddr(""); err == nil {
		t.Error("empty alias")
	}
}
