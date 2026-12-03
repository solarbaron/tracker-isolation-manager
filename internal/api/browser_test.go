package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

// container is a pretend silo browser that tries to break out.
type container struct {
	*httptest.Server
	mu   sync.Mutex
	seen []*http.Request
}

func (c *container) last() *http.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 {
		return nil
	}
	return c.seen[len(c.seen)-1]
}

func newContainer(t *testing.T) *container {
	c := &container{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, r)
		c.mu.Unlock()
		h := w.Header()
		h.Set("Set-Cookie", cookieName+"=stolen; Path=/")
		h.Set("Content-Security-Policy", "default-src *")
		h.Set("Service-Worker-Allowed", "/")
		h.Set("Clear-Site-Data", `"*"`)
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Set("Cache-Control", "public, max-age=999999")
		h.Set("Refresh", "0; url=/")
		switch r.URL.Path {
		case "/websockify":
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: x\r\nSet-Cookie: a=b\r\n\r\n")
			for {
				line, err := buf.ReadString('\n')
				if err != nil {
					return
				}
				io.WriteString(conn, "echo "+line)
			}
		case "/jump":
			w.Header().Set("Location", r.URL.Query().Get("to"))
			w.WriteHeader(302)
		default:
			h.Set("Content-Type", "text/html")
			fmt.Fprintf(w, "page %s", r.URL.RequestURI())
		}
	}))
	t.Cleanup(c.Close)
	return c
}

func browserWorld(t *testing.T) (*world, *container, string) {
	c := newContainer(t)
	w := newWorld(t, func(d *Deps) {
		d.BrowserURL = func(slug string) *url.URL {
			if slug != "alpha" {
				t.Errorf("connected to %s", slug)
			}
			u, _ := url.Parse(c.URL)
			return u
		}
	})
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	w.want(200, "POST", "/api/silos", input("beta", "b.example.org"))
	for _, slug := range []string{"alpha", "beta"} {
		w.man.states[slug] = core.State{Phase: core.Running, Parts: map[string]helper.PartState{"browser": {State: "running"}}}
	}
	return w, c, w.ticket("alpha")
}

func (w *world) ticket(slug string, opts ...func(*http.Request)) string {
	w.t.Helper()
	return w.want(200, "POST", "/api/silos/"+slug+"/browser-ticket", nil, opts...)["path"].(string)
}

// inside is a request as the sandboxed page makes it: no cookie, no X-TIM.
func inside(r *http.Request) {
	r.Header.Del("Cookie")
	r.Header.Del("X-TIM")
	r.Header.Set("Origin", "null")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
}

func TestBrowserView(t *testing.T) {
	w, c, path := browserWorld(t)
	if !strings.HasPrefix(path, "/silo/alpha/browser/") || len(path) < 60 {
		t.Fatal(path)
	}
	rec := w.do("GET", path+"app/ui.js?v=1", nil, inside, header("Accept", "x/y"), header("User-Agent", "My Browser"),
		header("Cookie", "tim_session=good; other=1"), header("Authorization", "Basic abc"), header("Referer", "http://"+testHost+path), header("X-Forwarded-For", "1.2.3.4"), header("Accept-Language", "nl"))
	if rec.Code != 200 || rec.Body.String() != "page /app/ui.js?v=1" {
		t.Fatal(rec.Code, rec.Body)
	}
	got := c.last()
	for k := range got.Header {
		if k != "Accept" && k != "Accept-Encoding" {
			t.Errorf("the container saw %s: %v", k, got.Header[k])
		}
	}
	if u, _ := url.Parse(c.URL); got.Host != u.Host {
		t.Errorf("host %s", got.Host)
	}
	h := rec.Header()
	for _, k := range []string{"Set-Cookie", "Service-Worker-Allowed", "Clear-Site-Data", "Access-Control-Allow-Credentials", "Refresh"} {
		if h.Get(k) != "" {
			t.Errorf("%s came through", k)
		}
	}
	csp := h.Values("Content-Security-Policy")
	if len(csp) != 1 || !strings.HasPrefix(csp[0], "sandbox allow-scripts;") || strings.Contains(csp[0], "allow-same-origin") || strings.Contains(csp[0], "*") {
		t.Errorf("policy: %v", csp)
	}
	if h.Get("Cache-Control") != "no-store" || h.Get("Access-Control-Allow-Origin") != "null" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Error(h)
	}
	// Every answer under this prefix must be sandboxed, errors as well.
	for _, p := range []string{path + "jump", "/silo/alpha/browser", "/silo/alpha/browser/wrong/", "/silo/x!/browser/", path + "a..b"} {
		if v := w.do("GET", p, nil).Header().Get("Content-Security-Policy"); !strings.HasPrefix(v, "sandbox allow-scripts;") {
			t.Errorf("%s: %s", p, v)
		}
	}
	if rec := w.do("GET", strings.TrimSuffix(path, "/"), nil); rec.Code != 302 || rec.Header().Get("Location") != path {
		t.Error(rec.Code, rec.Header())
	}
}

// The name of a browser that is off must never reach the home network's DNS.
func TestBrowserThatIsOffIsNotLookedUp(t *testing.T) {
	asked := 0
	w := newWorld(t, func(d *Deps) {
		d.BrowserURL = func(string) *url.URL { asked++; return &url.URL{Scheme: "http", Host: "127.0.0.1:1"} }
	})
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	path := w.ticket("alpha")
	for name, st := range map[string]core.State{
		"stopped silo":    {Phase: core.Stopped},
		"no browser":      {Phase: core.Running},
		"browser stopped": {Phase: core.Running, Parts: map[string]helper.PartState{"browser": {State: "exited"}}},
	} {
		w.man.states["alpha"] = st
		if rec := w.do("GET", path, nil, inside); rec.Code != 502 || !strings.Contains(rec.Body.String(), "Start it") || asked != 0 {
			t.Errorf("%s: %d %s, asked %d times", name, rec.Code, rec.Body, asked)
		}
	}
	w.man.states["alpha"] = core.State{Phase: core.Running, Parts: map[string]helper.PartState{"browser": {State: "running"}}}
	if w.do("GET", path, nil, inside); asked != 1 {
		t.Errorf("a running browser was asked %d times", asked)
	}
}

func TestBrowserRefuses(t *testing.T) {
	w, c, path := browserWorld(t)
	ws := func(r *http.Request) {
		inside(r)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
	}
	own := "http://" + testHost
	for name, x := range map[string]struct {
		path string
		code int
		opts []func(*http.Request)
	}{
		"another silo":         {strings.Replace(path, "alpha", "beta", 1), 403, nil},
		"unknown silo":         {strings.Replace(path, "alpha", "nobody", 1), 403, nil},
		"only logged in":       {"/silo/alpha/browser/", 403, nil},
		"wrong ticket":         {path[:len(path)-2] + "!/", 403, nil},
		"other website":        {path, 403, []func(*http.Request){header("Origin", "http://evil.example.net")}},
		"websocket no origin":  {path + "websockify", 403, []func(*http.Request){ws, func(r *http.Request) { r.Header.Del("Origin") }}},
		"websocket own origin": {path + "websockify", 403, []func(*http.Request){ws, header("Origin", own)}},
		"websocket foreign":    {path + "websockify", 403, []func(*http.Request){ws, header("Origin", "http://evil.example.net")}},
		"websocket no ticket":  {"/silo/alpha/browser/websockify", 403, []func(*http.Request){ws}},
		"other upgrade":        {path, 403, []func(*http.Request){inside, header("Connection", "Upgrade"), header("Upgrade", "h2c")}},
		"service worker":       {path + "service-worker.js", 403, []func(*http.Request){header("Service-Worker", "script")}},
		"dots":                 {path + "x/../../y", 404, nil},
		"coded dots":           {path + "%2e%2e/y", 404, nil},
		"double slash":         {path + "/evil", 404, nil},
		"coded backslash":      {path + "%5cx", 404, nil},
		"wrong host":           {path, 421, []func(*http.Request){func(r *http.Request) { r.Host = "evil.example.net" }}},
	} {
		if rec := w.do("GET", x.path, nil, x.opts...); rec.Code != x.code {
			t.Errorf("%s: %d, want %d", name, rec.Code, x.code)
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS", "CONNECT"} {
		if rec := w.do(m, path, nil); rec.Code != 405 {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
	if c.last() != nil {
		t.Errorf("the container was reached: %v", c.last().URL)
	}
	w.want(401, "POST", "/api/silos/alpha/browser-ticket", nil, noCookie)
	w.want(404, "POST", "/api/silos/nobody/browser-ticket", nil)
	// What a hostile page could try against the API: it has no cookie and the origin "null".
	for _, rt := range w.routes {
		if rec := w.do(rt.method, fill(rt.pattern), "{}", inside, header("X-TIM", "1"), header("Cookie", cookieName+"=good")); rec.Code != 403 {
			t.Errorf("%s %s from the sandbox: %d", rt.method, rt.pattern, rec.Code)
		}
	}
}

func TestBrowserRedirects(t *testing.T) {
	w, c, path := browserWorld(t)
	for to, want := range map[string]string{
		"/login/":              path + "login/",
		c.URL + "/a?b=c":       path + "a?b=c",
		"sub/page":             "sub/page",
		"http://evil.net/x":    "",
		"//evil.net/x":         "",
		"javascript:alert(1)":  "",
		"http://u:p@evil.net/": "",
		"%zz":                  "",
	} {
		rec := w.do("GET", path+"jump?to="+url.QueryEscape(to), nil, inside)
		if got := rec.Header().Get("Location"); got != want {
			t.Errorf("%s -> %q, want %q", to, got, want)
		}
	}
}

func TestBrowserTicketEnds(t *testing.T) {
	get := func(w *world, path string) int { return w.do("GET", path, nil, inside).Code }
	for name, x := range map[string]struct {
		end  func(w *world, path string)
		code int
	}{
		"fresh":             {func(w *world, _ string) {}, 200},
		"9 minutes idle":    {func(w *world, _ string) { w.now = w.now.Add(9 * time.Minute) }, 200},
		"10 minutes idle":   {func(w *world, _ string) { w.now = w.now.Add(10 * time.Minute) }, 403},
		"in use for 11 h":   {func(w *world, p string) { keepUsing(w, p, 11*time.Hour) }, 200},
		"in use for 12 h":   {func(w *world, p string) { keepUsing(w, p, 12*time.Hour) }, 403},
		"logout":            {func(w *world, _ string) { w.want(200, "POST", "/api/logout", nil) }, 403},
		"logged out inside": {func(w *world, _ string) { w.auth.Logout(context.Background(), "good") }, 403},
		"browser stopped":   {func(w *world, _ string) { w.want(200, "POST", "/api/silos/alpha/browser-stop", nil) }, 403},
		"silo stopped":      {func(w *world, _ string) { w.want(200, "POST", "/api/silos/alpha/stop", nil) }, 403},
		"all stopped":       {func(w *world, _ string) { w.want(200, "POST", "/api/stop-all", nil) }, 403},
		"silo deleted":      {func(w *world, _ string) { w.want(200, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"}) }, 403},
		"other silo":        {func(w *world, _ string) { w.want(200, "POST", "/api/silos/beta/browser-stop", nil) }, 200},
		"another login":     {func(w *world, _ string) { w.want(200, "POST", "/api/login", dict{"password": testPassword}, noCookie) }, 200},
		"password changed here": {func(w *world, _ string) {
			w.want(200, "POST", "/api/password", dict{"old": testPassword, "new": "a whole new password"})
		}, 200},
		"password changed elsewhere": {func(w *world, _ string) {
			w.auth.sessions["phone"] = true
			w.want(200, "POST", "/api/password", dict{"old": testPassword, "new": "a whole new password"}, func(r *http.Request) { r.Header.Set("Cookie", cookieName+"=phone") })
		}, 403},
		"too many tickets": {func(w *world, _ string) {
			for range maxTickets {
				w.now = w.now.Add(time.Millisecond)
				w.ticket("beta")
			}
		}, 403},
	} {
		w, _, path := browserWorld(t)
		x.end(w, path)
		if got := get(w, path); got != x.code {
			t.Errorf("%s: %d, want %d", name, got, x.code)
		}
		if len(w.views.tickets) > maxTickets {
			t.Errorf("%d tickets", len(w.views.tickets))
		}
	}
}

func keepUsing(w *world, path string, d time.Duration) {
	for end := w.now.Add(d); w.now.Before(end); {
		w.now = w.now.Add(5 * time.Minute)
		w.do("GET", path, nil, inside)
	}
}

func TestBrowserWebsocket(t *testing.T) {
	for name, end := range map[string]func(w *world){
		"logout":       func(w *world) { w.want(200, "POST", "/api/logout", nil) },
		"browser-stop": func(w *world) { w.want(200, "POST", "/api/silos/alpha/browser-stop", nil) },
		"session over": func(w *world) {
			w.auth.Logout(context.Background(), "good")
			w.views.recheck(context.Background(), w.auth, w.now)
		},
		"12 hours": func(w *world) { w.views.recheck(context.Background(), w.auth, w.now.Add(ticketLife)) },
	} {
		w, _, path := browserWorld(t)
		srv := httptest.NewServer(w)
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(conn, "GET %swebsockify HTTP/1.1\r\nHost: %s\r\nOrigin: null\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: x\r\nSec-WebSocket-Version: 13\r\n\r\n", path, testHost)
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 101 || resp.Header.Get("Set-Cookie") != "" {
			t.Fatal(name, resp, err)
		}
		io.WriteString(conn, "hello\n")
		if line, _ := br.ReadString('\n'); line != "echo hello\n" {
			t.Fatal(name, line)
		}
		// Open for an hour without a new request: still in use.
		w.views.recheck(context.Background(), w.auth, w.now.Add(time.Hour))
		if w.views.idle("alpha", time.Time{}, w.now.Add(time.Hour), 30*time.Minute) {
			t.Error(name, "an open view counts as idle")
		}
		io.WriteString(conn, "again\n")
		if line, _ := br.ReadString('\n'); line != "echo again\n" {
			t.Fatal(name, line)
		}
		end(w)
		if _, err := br.ReadString('\n'); err == nil {
			t.Error(name, "the view stayed open")
		} else if ne, isNet := err.(net.Error); isNet && ne.Timeout() {
			t.Error(name, "the view stayed open")
		}
		conn.Close()
		srv.Close()
	}
}

func TestIdleBrowserIsStopped(t *testing.T) {
	w, _, path := browserWorld(t)
	start := w.now
	w.man.states["alpha"] = core.State{Parts: map[string]helper.PartState{"browser": {State: "running", Since: start}}}
	w.man.states["beta"] = core.State{Parts: map[string]helper.PartState{"browser": {State: "missing"}}}
	step := func(d time.Duration, stopped bool) {
		t.Helper()
		w.now = start.Add(d)
		w.stopIdle(context.Background())
		if w.man.called("bstop alpha") != stopped {
			t.Fatalf("after %s: stopped %v", d, !stopped)
		}
	}
	step(29*time.Minute, false)
	w.views.touch("alpha", w.now)
	step(58*time.Minute, false)
	w.st.PutSetting(context.Background(), SettingsKey, Settings{BrowserIdleMinutes: 0})
	step(10*time.Hour, false)
	w.st.PutSetting(context.Background(), SettingsKey, Settings{BrowserIdleMinutes: 30})
	step(10*time.Hour, true)
	if w.man.called("bstop beta") {
		t.Error("stopped a browser that was not there")
	}
	if rec := w.do("GET", path, nil, inside); rec.Code != 403 {
		t.Error("the ticket still works")
	}
}

func TestBrowserURLIsFixed(t *testing.T) {
	s := New(Deps{})
	if u := s.d.BrowserURL("alpha"); u.String() != "http://tim-alpha-browser:5800" {
		t.Error(u)
	}
}

func TestBrowserNameEndsWithADot(t *testing.T) {
	old := net.DefaultResolver
	defer func() { net.DefaultResolver = old }()
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no DNS in this test")
	}}
	_, err := (&http.Client{Transport: browserTransport}).Get("http://tim-alpha-browser:5800/")
	var d *net.DNSError
	if !errors.As(err, &d) || d.Name != "tim-alpha-browser." {
		t.Error(err)
	}
}
