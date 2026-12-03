package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fill turns a route pattern into an address.
func fill(p string) string {
	return strings.NewReplacer("{slug}", "alpha", "{hash}", strings.Repeat("a", 40), "{action}", "start", "{id}", "7").Replace(p)
}

func TestRoutesMatchContract(t *testing.T) {
	b, err := os.ReadFile("../../docs/CONTRACT.md")
	if err != nil {
		t.Skip("no contract here")
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(GET|POST|PUT|DELETE) (/api/[^`?]*)").FindAllStringSubmatch(string(b), -1) {
		listed[m[1]+" "+m[2]] = true
	}
	if len(listed) < 30 {
		t.Fatalf("only %d calls found in the contract", len(listed))
	}
	have := map[string]bool{}
	for _, rt := range newWorld(t).routes {
		have[rt.method+" "+rt.pattern] = true
	}
	for k := range listed {
		if !have[k] {
			t.Errorf("the contract lists %s, the server does not have it", k)
		}
	}
	for k := range have {
		if !listed[k] && k != "POST /api/silos/{slug}/browser-ticket" {
			t.Errorf("the server has %s, the contract does not list it", k)
		}
	}
}

func TestLoginNeededEverywhere(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	var public []string
	for _, rt := range w.routes {
		if rt.public {
			public = append(public, rt.pattern)
			continue
		}
		before := len(w.man.calls)
		for name, o := range map[string]func(*http.Request){"no cookie": noCookie, "wrong cookie": badCookie} {
			if rec := w.do(rt.method, fill(rt.pattern), "{}", o); rec.Code != 401 {
				t.Errorf("%s %s with %s: %d", rt.method, rt.pattern, name, rec.Code)
			}
		}
		if len(w.man.calls) != before {
			t.Errorf("%s %s did something without a login", rt.method, rt.pattern)
		}
	}
	if !slices.Equal(public, []string{"/api/session", "/api/setup", "/api/login"}) {
		t.Errorf("open to everyone: %v", public)
	}
	for _, p := range []string{"/api", "/api/", "/api/nope", "/api/silos/alpha/nope"} {
		if rec := w.do("GET", p, nil, noCookie); rec.Code != 401 {
			t.Errorf("GET %s: %d", p, rec.Code)
		}
	}
	// A login is not enough for the browser view, see browser_test.go.
	for _, p := range []string{"/silo/alpha/browser", "/silo/alpha/browser/", "/silo/alpha/browser/websockify", "/silo/alpha/browser/" + randomKey(43) + "/"} {
		if rec := w.do("GET", p, nil); rec.Code != 403 {
			t.Errorf("GET %s: %d", p, rec.Code)
		}
	}
	if w.get("alpha").Enabled {
		t.Error("changed without a login")
	}
}

func TestCSRF(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	events := len(w.st.events)
	for _, rt := range w.routes {
		if rt.method == "GET" {
			if rec := w.do("GET", fill(rt.pattern), nil, header("Sec-Fetch-Site", "same-site")); rec.Code != 403 {
				t.Errorf("GET %s from another port: %d", rt.pattern, rec.Code)
			}
			continue
		}
		for name, o := range map[string]func(*http.Request){
			"no header":      func(r *http.Request) { r.Header.Del("X-TIM") },
			"wrong header":   header("X-TIM", "yes"),
			"foreign origin": header("Origin", "http://evil.example.net"),
			"other port":     header("Origin", "http://192.168.1.5:8080"),
			"null origin":    header("Origin", "null"),
			"empty origin":   header("Origin", ""),
			"cross-site":     header("Sec-Fetch-Site", "cross-site"),
			"same-site":      header("Sec-Fetch-Site", "same-site"),
		} {
			if rec := w.do(rt.method, fill(rt.pattern), "{}", o); rec.Code != 403 {
				t.Errorf("%s %s with %s: %d", rt.method, rt.pattern, name, rec.Code)
			}
		}
	}
	if len(w.man.calls) != 0 || len(w.st.events) != events {
		t.Errorf("a refused request did something: %v", w.man.calls)
	}
	w.want(200, "POST", "/api/silos/alpha/start", nil, header("Origin", "http://"+testHost), header("Sec-Fetch-Site", "same-origin"))
	if rec := w.do("POST", "/", "{}", func(r *http.Request) { r.Header.Del("X-TIM") }); rec.Code != 403 {
		t.Errorf("POST to the page: %d", rec.Code)
	}
}

func TestOriginBehindHTTPS(t *testing.T) {
	w := newWorld(t, func(d *Deps) { d.SecureCookie = true; d.AllowedHosts = []string{"tim.example.org"} })
	host := func(h string) func(*http.Request) { return func(r *http.Request) { r.Host = h } }
	for _, c := range []struct {
		host, origin string
		status       int
	}{
		{"tim.example.org", "https://tim.example.org", 200},
		{"tim.example.org:443", "https://tim.example.org", 200},
		{"TIM.example.org", "https://tim.example.org", 200},
		{"tim.example.org", "http://tim.example.org", 403},
		{"tim.example.org", "https://tim.example.org:8443", 403},
	} {
		if rec := w.do("POST", "/api/stop-all", nil, host(c.host), header("Origin", c.origin)); rec.Code != c.status {
			t.Errorf("%v: %d", c, rec.Code)
		}
	}
}

func TestHostNames(t *testing.T) {
	for _, c := range []struct {
		allowed string
		host    string
		ok      bool
	}{
		{"", "192.168.1.5:8420", true},
		{"", "[fd00::5]:8420", true},
		{"", "[::1]", true},
		{"", "localhost:8420", true},
		{"", "server:8420", true},
		{"", "server.lan", true},
		{"", "server.local.", true},
		{"", "evil.example.net", false},
		{"", "192.168.1.5.evil.net:8420", false},
		{"", "notlan", true},
		{"", "evil.notlan", false},
		{"", "", false},
		{"tim.example.org", "tim.example.org:443", true},
		{"tim.example.org", "TIM.example.org.", true},
		{"tim.example.org", "a.tim.example.org", false},
		{"tim.example.org", "server", false},
		{"tim.example.org", "192.168.1.5", true},
		{"tim.example.org", "localhost", true},
	} {
		w := newWorld(t, func(d *Deps) { d.AllowedHosts = strings.Split(c.allowed, ",") })
		for _, p := range []string{"/", "/api/session", "/silo/alpha/browser/"} {
			rec := w.do("GET", p, nil, func(r *http.Request) { r.Host = c.host })
			if (rec.Code != http.StatusMisdirectedRequest) != c.ok {
				t.Errorf("allowed %q, host %q, %s: %d", c.allowed, c.host, p, rec.Code)
			}
		}
	}
}

func TestClientIP(t *testing.T) {
	nets := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	for _, c := range []struct {
		trusted       []netip.Prefix
		remote, want  string
		forwardedFors []string
	}{
		{nil, "10.0.0.1:5", "10.0.0.1", []string{"1.2.3.4"}},
		{nets, "10.0.0.1:5", "1.2.3.4", []string{"1.2.3.4"}},
		{nets, "10.0.0.1:5", "1.2.3.4", []string{"9.9.9.9, 1.2.3.4"}},
		{nets, "10.0.0.1:5", "1.2.3.4", []string{"9.9.9.9", "1.2.3.4, 10.0.0.2"}},
		{nets, "192.0.2.1:5", "192.0.2.1", []string{"1.2.3.4"}},
		{nets, "10.0.0.1:5", "10.0.0.1", []string{"1.2.3.4, rubbish"}},
		{nets, "10.0.0.1:5", "10.0.0.1", nil},
		{nets, "[fd00::1%eth0]:5", "2001:db8::7", []string{"2001:db8::7"}},
		{nets, "[::ffff:10.0.0.1]:5", "1.2.3.4", []string{"1.2.3.4"}},
	} {
		w := newWorld(t, func(d *Deps) { d.TrustedProxies = c.trusted })
		w.do("POST", "/api/login", dict{"password": "wrong"}, func(r *http.Request) {
			r.RemoteAddr = c.remote
			for _, f := range c.forwardedFors {
				r.Header.Add("X-Forwarded-For", f)
			}
		})
		if w.auth.lastIP != c.want {
			t.Errorf("%+v: got %s", c, w.auth.lastIP)
		}
	}
}

func TestHeaders(t *testing.T) {
	w := newWorld(t)
	for _, p := range []string{"/", "/assets/a-12.js", "/api/overview", "/api/nope", "/nothing.js"} {
		h := w.do("GET", p, nil).Header()
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self';") || strings.Contains(csp, "unsafe-eval") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s: policy %q", p, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: %v", p, h)
		}
		if strings.HasPrefix(p, "/api") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s may be cached", p)
		}
	}
	h := w.do("GET", "/silo/alpha/browser/", nil).Header()
	if h.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Errorf("browser: %v", h)
	}
}

func TestCookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		w := newWorld(t, func(d *Deps) { d.SecureCookie = secure })
		rec := w.do("POST", "/api/login", dict{"password": testPassword}, noCookie)
		c := rec.Result().Cookies()
		if rec.Code != 200 || len(c) != 1 || c[0].Name != cookieName || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Secure != secure || c[0].Path != "/" || c[0].Domain != "" {
			t.Fatalf("%d %+v", rec.Code, c)
		}
		if secure != (rec.Header().Get("Strict-Transport-Security") != "") {
			t.Error("wrong Strict-Transport-Security")
		}
		out := w.do("POST", "/api/logout", nil, func(r *http.Request) { r.Header.Set("Cookie", cookieName+"="+c[0].Value) })
		if k := out.Result().Cookies(); out.Code != 200 || len(k) != 1 || k[0].MaxAge >= 0 {
			t.Errorf("logout: %d %+v", out.Code, k)
		}
		if w.auth.sessions[c[0].Value] {
			t.Error("the session still works after the logout")
		}
	}
}

func TestSessionFlow(t *testing.T) {
	w := newWorld(t)
	w.auth.password = ""
	s := w.want(200, "GET", "/api/session", nil, noCookie)
	if s["set_up"] != false || s["logged_in"] != false {
		t.Fatal(s)
	}
	if e := w.want(400, "POST", "/api/setup", dict{"password": "short"}, noCookie); e["error"] != "The password is too short." {
		t.Fatal(e)
	}
	if rec := w.do("POST", "/api/setup", dict{"password": testPassword}, noCookie); rec.Code != 200 || len(rec.Result().Cookies()) != 1 {
		t.Fatal(rec.Code)
	}
	w.want(409, "POST", "/api/setup", dict{"password": "another long password"}, noCookie)
	if w.auth.password != testPassword {
		t.Fatal("the password was replaced")
	}
	w.auth.totp = true
	if e := w.want(401, "POST", "/api/login", dict{"password": testPassword}, noCookie); e["need_code"] != true {
		t.Fatal(e)
	}
	if e := w.want(401, "POST", "/api/login", dict{"password": "wrong", "code": "1"}, noCookie); e["need_code"] != nil {
		t.Fatal(e)
	}
	w.want(429, "POST", "/api/login", dict{"password": "toomany"}, noCookie)
	old := w.auth.n
	w.auth.sessions["old"] = true
	w.want(200, "POST", "/api/login", dict{"password": testPassword, "code": "123456"}, func(r *http.Request) { r.Header.Set("Cookie", cookieName+"=old") })
	if w.auth.n != old+1 || w.auth.sessions["old"] {
		t.Fatal("the old session was kept")
	}
	// A wrong password inside a session is not the end of the session.
	w.want(403, "POST", "/api/password", dict{"old": "wrong", "new": "x"})
	w.want(200, "POST", "/api/password", dict{"old": testPassword, "new": "a whole new password"})
	if w.auth.kept != "good" || !w.auth.sessions["good"] || len(w.auth.sessions) != 1 {
		t.Fatalf("kept %q, %v", w.auth.kept, w.auth.sessions)
	}
	w.want(403, "POST", "/api/totp/confirm", dict{"code": "000000"})
	w.want(200, "POST", "/api/totp/confirm", dict{"code": "123456"})
	w.want(403, "POST", "/api/totp/disable", dict{"password": "wrong", "code": "123456"})
	w.want(200, "POST", "/api/totp/disable", dict{"password": "a whole new password", "code": "123456"})
}

func TestBodyLimits(t *testing.T) {
	w := newWorld(t)
	w.want(413, "POST", "/api/login", `{"password":"`+strings.Repeat("x", maxJSON)+`"}`, noCookie)
	e := w.want(400, "POST", "/api/login", `{"password": 12345678`, noCookie)
	if strings.Contains(e["error"].(string), "1234") {
		t.Error("the error repeats the body")
	}
	w.want(400, "POST", "/api/login", `[]`, noCookie)
}

func TestPage(t *testing.T) {
	w := newWorld(t)
	for p, want := range map[string]int{"/": 200, "/silos/alpha": 200, "/silo/alpha": 200, "/silo/alpha/browsers": 200, "/assets": 200, "/assets/": 200,
		"/favicon.svg": 200, "/assets/a-12.js": 200, "/assets/none.js": 404, "/.hidden": 404, "/..%2f..%2fetc/passwd": 200, "/%2e%2e/secret.txt": 404} {
		rec := w.do("GET", p, nil, noCookie)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", p, rec.Code, want)
		}
		if b := rec.Body.String(); strings.Contains(b, "a-12.js") || strings.Contains(b, "hidden") || strings.Contains(b, "root:") {
			t.Errorf("%s shows a list or a hidden file: %s", p, b)
		}
	}
	if c := w.do("GET", "/assets/a-12.js", nil).Header(); !strings.Contains(c.Get("Cache-Control"), "immutable") || !strings.HasPrefix(c.Get("Content-Type"), "text/javascript") {
		t.Error(c)
	}
	if c := w.do("GET", "/", nil).Header().Get("Cache-Control"); c != "no-cache" {
		t.Error(c)
	}
	w.want(405, "POST", "/", nil)
	empty := newWorld(t, func(d *Deps) { d.Web = nil })
	empty.want(503, "GET", "/", nil)
}

func TestCrashIsHidden(t *testing.T) {
	w := newWorld(t, func(d *Deps) { d.HomeIP = func() string { panic("secret-in-panic") } })
	rec := w.do("GET", "/api/overview", nil)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret-in-panic") {
		t.Fatal(rec.Code, rec.Body)
	}
}

// A long action must outlive the time limit for reading the request.
func TestServedOverTCP(t *testing.T) {
	w := newWorld(t)
	srv := httptest.NewServer(w)
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/stop-all", strings.NewReader("{}"))
	req.Header.Set("X-TIM", "1")
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "good"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 || !w.man.called("stopall") {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
}
