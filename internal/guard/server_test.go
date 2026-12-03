package guard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tim/internal/bencode"
	"tim/internal/core"
	"tim/internal/spec"
)

const (
	arrPass  = "arrpassword0123456789abcdef"
	qbitPass = "QBITSECRET0123456789abcdef"
	h1       = "0123456789abcdef0123456789abcdef01234567"
)

// memStore is a store with silos and events only.
type memStore struct {
	core.Store
	mu     sync.Mutex
	silos  map[string]*core.Silo
	events []core.Event
}

func (m *memStore) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.silos[slug]; s != nil {
		c := *s
		return &c, nil
	}
	return nil, core.ErrNotFound
}

func (m *memStore) AddEvent(ctx context.Context, slug, level, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, core.Event{Slug: slug, Level: level, Text: text})
	return ctx.Err()
}

// fakeQbit records everything that reaches the real client.
type fakeQbit struct {
	mu    sync.Mutex
	seen  []*http.Request
	forms []url.Values
	files [][]byte
	body  string
	code  int
	ctype string

	logins int
}

func (f *fakeQbit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/v2/auth/login" {
		f.logins++
		w.Header().Set("Set-Cookie", "QBT_SID_8080=UPSTREAMSID; path=/")
		w.WriteHeader(204)
		return
	}
	if r.Header.Get("Cookie") != "QBT_SID_8080=UPSTREAMSID" {
		w.WriteHeader(403)
		return
	}
	r.ParseMultipartForm(64 << 20)
	f.seen = append(f.seen, r)
	f.forms = append(f.forms, r.Form)
	if r.MultipartForm != nil {
		for _, l := range r.MultipartForm.File {
			for _, h := range l {
				x, _ := h.Open()
				b, _ := io.ReadAll(x)
				f.files = append(f.files, b)
			}
		}
	}
	w.Header().Set("Set-Cookie", "QBT_SID_8080=LEAK")
	w.Header().Set("X-Upstream", "leak")
	if f.code != 0 {
		w.WriteHeader(f.code)
	}
	io.WriteString(w, f.body)
}

type lab struct {
	t   *testing.T
	st  *memStore
	q   *fakeQbit
	g   *Server
	url string
	now time.Time
	mu  sync.Mutex
	off atomic.Bool // the silos are not running
}

func (l *lab) clock() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.now }
func (l *lab) pass(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = l.now.Add(d)
}

func newLab(t *testing.T) *lab {
	l := &lab{t: t, q: &fakeQbit{}, now: time.Now()}
	l.st = &memStore{silos: map[string]*core.Silo{
		"alpha": {Spec: spec.Silo{Slug: "alpha", Domains: dom}, ArrPass: arrPass},
		"beta":  {Spec: spec.Silo{Slug: "beta", Domains: []string{"tracker-b.org"}}, ArrPass: "beta" + arrPass},
		"empty": {Spec: spec.Silo{Slug: "empty", Domains: []string{"tracker-c.org"}}},
		"down":  {Spec: spec.Silo{Slug: "down", Domains: []string{"tracker-d.org"}}, ArrPass: arrPass},
	}}
	up := httptest.NewServer(l.q)
	t.Cleanup(up.Close)
	l.g = newServer(l.st, func(slug string) (string, string, string) {
		if slug == "down" {
			return "", "", ""
		}
		return up.URL, "quser", qbitPass
	}, Options{Up: func(slug string) bool { return !l.off.Load() }}, l.clock)
	s := httptest.NewServer(l.g)
	t.Cleanup(s.Close)
	l.url = s.URL
	return l
}

type resp struct {
	code int
	body string
	h    http.Header
}

func (l *lab) do(method, path, ctype, cookie string, body []byte) resp {
	l.t.Helper()
	r, err := http.NewRequest(method, l.url+path, bytes.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	x, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		l.t.Fatal(err)
	}
	defer x.Body.Close()
	b, _ := io.ReadAll(x.Body)
	return resp{x.StatusCode, string(b), x.Header}
}

const form = "application/x-www-form-urlencoded"

func (l *lab) login(slug, pass string) (resp, string) {
	l.t.Helper()
	r := l.do("POST", "/"+slug+"/api/v2/auth/login", form, "", []byte(url.Values{"username": {slug}, "password": {pass}}.Encode()))
	return r, r.h.Get("Set-Cookie")
}

func (l *lab) cookie(slug string) string {
	l.t.Helper()
	s, _ := l.st.GetSilo(context.Background(), slug)
	r, c := l.login(slug, s.ArrPass)
	if r.code != 200 || r.body != "Ok." || c == "" {
		l.t.Fatal("login", r)
	}
	return c
}

func (l *lab) post(slug, api, body string) resp {
	l.t.Helper()
	return l.do("POST", "/"+slug+"/api/v2/"+api, form, l.cookie(slug), []byte(body))
}

func (l *lab) upstream() int { l.q.mu.Lock(); defer l.q.mu.Unlock(); return len(l.q.seen) }

func (l *lab) lastForm() url.Values {
	l.q.mu.Lock()
	defer l.q.mu.Unlock()
	if len(l.q.forms) == 0 {
		return nil
	}
	return l.q.forms[len(l.q.forms)-1]
}

func TestLogin(t *testing.T) {
	l := newLab(t)
	r, c := l.login("alpha", arrPass)
	if r.code != 200 || r.body != "Ok." || !strings.Contains(c, "Path=/alpha") || !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "SameSite=Strict") {
		t.Fatal(r, c)
	}
	l.q.body = "v5.2.4"
	get := func(slug, cookie string) int {
		return l.do("GET", "/"+slug+"/api/v2/app/version", "", cookie, nil).code
	}
	// cross-seed sends the whole Set-Cookie text back.
	if n := get("alpha", c); n != 200 {
		t.Fatal("own cookie", n)
	}
	// First, and with the same password: only the silo's name may decide.
	if n := get("down", c); n != 403 {
		t.Error("another silo with the same password", n)
	}
	for name, n := range map[string]int{"none": get("alpha", ""), "other silo": get("beta", c), "made up": get("alpha", "SID=abc"), "upstream's": get("alpha", "QBT_SID_8080=UPSTREAMSID")} {
		if n != 403 {
			t.Error(name, n)
		}
	}
	for _, x := range [][2]string{{"alpha", "wrong"}, {"alpha", ""}, {"nosuch", arrPass}, {"empty", ""}, {"beta", arrPass}} {
		if r, c := l.login(x[0], x[1]); r.code != 401 || c != "" {
			t.Error(x, r, c)
		}
	}
	// The user name must be the silo, too.
	if r := l.do("POST", "/alpha/api/v2/auth/login", form, "", []byte("username=beta&password="+arrPass)); r.code != 401 {
		t.Error(r)
	}
	if r := l.do("GET", "/alpha/api/v2/auth/login?username=alpha&password="+arrPass, "", "", nil); r.code != 405 {
		t.Error("password in the address", r)
	}
	for _, b := range []string{"username=alpha&password=x&password=" + arrPass, "username=alpha;password=" + arrPass, strings.Repeat("a", 2<<20)} {
		if r := l.do("POST", "/alpha/api/v2/auth/login", form, "", []byte(b)); r.code != 400 {
			t.Error(r.code)
		}
	}
	// Basic login, as Sonarr also sends, changes nothing.
	q, _ := http.NewRequest("GET", l.url+"/alpha/api/v2/app/version", nil)
	q.SetBasicAuth("alpha", arrPass)
	if x, err := http.DefaultClient.Do(q); err != nil || x.StatusCode != 403 {
		t.Error(err)
	}
	// A changed password, a deleted silo and a logout end sessions.
	l.st.silos["alpha"].ArrPass = "new" + arrPass
	if n := get("alpha", c); n != 403 {
		t.Error("old password", n)
	}
	c = l.cookie("beta")
	l.do("POST", "/beta/api/v2/auth/logout", "", c, nil)
	if n := get("beta", c); n != 403 {
		t.Error("after logout", n)
	}
	c = l.cookie("beta")
	delete(l.st.silos, "beta")
	if n := get("beta", c); n != 403 {
		t.Error("deleted silo", n)
	}
}

func TestSessionLimits(t *testing.T) {
	l := newLab(t)
	l.q.body = "v5.2.4"
	get := func(c string) int { return l.do("GET", "/alpha/api/v2/app/version", "", c, nil).code }
	first := l.cookie("alpha")
	l.pass(time.Second)
	for range maxSessions {
		l.cookie("alpha")
	}
	if len(l.g.sess.m) != maxSessions || get(first) != 403 {
		t.Fatal("the oldest session must go", len(l.g.sess.m))
	}
	c := l.cookie("alpha")
	l.pass(sessionIdle + time.Minute)
	if get(c) != 403 {
		t.Error("idle session")
	}
	c = l.cookie("alpha")
	for range 30 {
		l.pass(time.Hour)
		get(c)
	}
	if get(c) != 403 {
		t.Error("session without end")
	}
	for k := range l.g.sess.m {
		if k == sha256.Sum256(nil) {
			t.Error("empty token")
		}
	}
}

func TestLoginRateLimit(t *testing.T) {
	l := newLab(t)
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() { l.login("alpha", "wrong") })
	}
	wg.Wait()
	if r, _ := l.login("alpha", arrPass); r.code != 403 {
		t.Fatal("not blocked", r)
	}
	if r, _ := l.login("beta", "beta"+arrPass); r.code != 200 {
		t.Fatal("another silo must not be blocked", r)
	}
	l.pass(failWindow + time.Second)
	if r, _ := l.login("alpha", arrPass); r.code != 200 {
		t.Fatal("still blocked", r)
	}
	if n := len(l.st.events); n != 1 {
		t.Error("one event is enough", n)
	}
	for i := range maxFailers + 100 {
		l.g.fails.take(fmt.Sprint(i))
	}
	if len(l.g.fails.m) > maxFailers {
		t.Error("memory is not bounded")
	}
}

func TestPaths(t *testing.T) {
	l := newLab(t)
	c := l.cookie("alpha")
	for _, p := range []string{
		"/", "/alpha", "/alpha/", "/alpha/api/v2/", "//alpha/api/v2/torrents/info", "/alpha//api/v2/torrents/info", "/alpha/api/v2/torrents/info/",
		"/alpha/api/v2/torrents/%69nfo", "/alpha/api/v2/../v2/torrents/info", "/alpha/api/v2/torrents%2finfo", "/%61lpha/api/v2/torrents/info",
		"/beta/../alpha/api/v2/torrents/info", "/ALPHA/api/v2/torrents/info", "/api/v2/torrents/info", "/alpha/api/v1/torrents/info", "/alpha/api/v2/torrents/info;x=1", "/alpha/index.html",
	} {
		if r := l.do("GET", p, "", c, nil); r.code != 404 {
			t.Error(p, r.code)
		}
	}
	for _, m := range []string{"PUT", "DELETE", "HEAD", "OPTIONS", "PATCH"} {
		if r := l.do(m, "/alpha/api/v2/torrents/info", "", c, nil); r.code != 405 {
			t.Error(m, r.code)
		}
	}
	if l.upstream() != 0 {
		t.Error("something was passed on")
	}
}

func TestDefaultDeny(t *testing.T) {
	l := newLab(t)
	for _, api := range strings.Fields(`torrents/addTrackers torrents/editTracker torrents/removeTrackers torrents/addPeers transfer/banPeers
		torrents/addWebSeeds torrents/editWebSeed torrents/removeWebSeeds torrents/webseeds torrents/export torrents/fetchMetadata torrents/parseMetadata
		torrents/saveMetadata torrents/setLocation torrents/setSavePath torrents/setDownloadPath torrents/rename torrents/renameFile torrents/renameFolder
		torrents/setAutoManagement torrents/setSSLParameters torrents/SSLParameters torrents/reannounce torrents/removeCategories torrents/deleteTags
		torrents/pieceHashes torrents/count sync/maindata sync/torrentPeers app/shutdown app/cookies app/setCookies app/rotateAPIKey app/deleteAPIKey app/sendTestEmail
		app/getDirectoryContent app/networkInterfaceList app/networkInterfaceAddressList app/buildInfo app/processInfo rss/addFeed rss/items search/start search/installPlugin
		log/main log/peers torrentcreator/addTask clientdata/store clientdata/load torrents/Info Torrents/info nosuch/call`) {
		for _, m := range []string{"GET", "POST"} {
			r := l.do(m, "/alpha/api/v2/"+api, form, l.cookie("alpha"), []byte("hashes="+h1))
			if r.code != 404 {
				t.Error(m, api, r.code)
			}
		}
	}
	if r := l.post("alpha", "app/setPreferences", `json={"dht":true}`); r.code != 409 {
		t.Error("setPreferences", r.code)
	}
	// Changing calls must be POST, so that a link can never trigger one.
	for api, c := range calls {
		if c.change {
			if r := l.do("GET", "/alpha/api/v2/"+api+"?hashes="+h1, "", l.cookie("alpha"), nil); r.code != 405 {
				t.Error(api, r.code)
			}
		}
	}
	if r := l.do("GET", "/alpha/api/v2/torrents/add?urls=x", "", l.cookie("alpha"), nil); r.code != 404 {
		t.Error(r)
	}
	if l.upstream() != 0 {
		t.Error("something was passed on")
	}
	if n := len(l.st.events); n == 0 || n > maxEvents {
		t.Error("events", n)
	}
	for _, e := range l.st.events {
		if e.Level != "warn" || e.Slug != "alpha" {
			t.Error(e)
		}
	}
}

func TestChangingCalls(t *testing.T) {
	l := newLab(t)
	in := "/tank/silos/alpha/torrents/x"
	for _, x := range []struct{ api, body, want string }{
		{"torrents/pause", "hashes=" + h1, "/api/v2/torrents/stop hashes=" + h1},
		{"torrents/resume", "hashes=" + h1 + "|" + h1, "/api/v2/torrents/start hashes=" + h1 + "%7C" + h1},
		{"torrents/stop", "hashes=" + h1 + "&evil=1", "/api/v2/torrents/stop hashes=" + h1},
		{"torrents/recheck", "hashes=" + h1, "/api/v2/torrents/recheck hashes=" + h1},
		{"torrents/topPrio", "hashes=" + h1, "/api/v2/torrents/topPrio hashes=" + h1},
		{"torrents/delete", "hashes=" + h1, "/api/v2/torrents/delete deleteFiles=false&hashes=" + h1},
		{"torrents/delete", "deleteFiles=True&hashes=" + h1, "/api/v2/torrents/delete deleteFiles=true&hashes=" + h1},
		{"torrents/setForceStart", "value=True&hashes=" + h1, "/api/v2/torrents/setForceStart hashes=" + h1 + "&value=true"},
		{"torrents/setShareLimits", "ratioLimit=1.5&shareLimitAction=RemoveWithContent&hashes=" + h1, "/api/v2/torrents/setShareLimits hashes=" + h1 + "&inactiveSeedingTimeLimit=-2&ratioLimit=1.5&seedingTimeLimit=-2&shareLimitAction=Default"},
		{"torrents/createCategory", "category=tv", "/api/v2/torrents/createCategory category=tv&savePath="},
		{"torrents/createCategory", "category=tv/sonarr&savePath=" + in + "&downloadPath=/config&downloadPathEnabled=true", "/api/v2/torrents/createCategory category=tv%2Fsonarr&savePath=" + url.QueryEscape(in)},
		{"torrents/editCategory", "category=tv&savePath=" + in, "/api/v2/torrents/editCategory category=tv&savePath=" + url.QueryEscape(in)},
		{"torrents/setCategory", "category=&hashes=" + h1, "/api/v2/torrents/setCategory category=&hashes=" + h1},
		{"torrents/addTags", "tags=a, b&hashes=" + h1, "/api/v2/torrents/addTags hashes=" + h1 + "&tags=a%2Cb"},
		{"torrents/createTags", "tags=cross-seed", "/api/v2/torrents/createTags tags=cross-seed"},
	} {
		r := l.post("alpha", x.api, x.body)
		if r.code != 200 {
			t.Error(x.api, r)
			continue
		}
		q := l.q.seen[len(l.q.seen)-1]
		if got := q.URL.Path + " " + l.lastForm().Encode(); got != x.want || q.Method != "POST" {
			t.Errorf("%s: %s", x.api, got)
		}
		if r.h.Get("Set-Cookie") != "" || r.h.Get("X-Upstream") != "" {
			t.Error("headers were passed on")
		}
	}
	n := l.upstream()
	for _, x := range [][2]string{
		{"torrents/delete", "hashes=all&deleteFiles=true"}, {"torrents/delete", "hashes="}, {"torrents/delete", ""}, {"torrents/delete", "hashes=" + h1 + "|all"},
		{"torrents/delete", "hashes=" + h1 + "&hashes=all"}, {"torrents/delete", "hashes=" + h1 + "&deleteFiles=maybe"}, {"torrents/stop", "hashes=ALL"},
		{"torrents/setShareLimits", "ratioLimit=NaN&hashes=" + h1}, {"torrents/setShareLimits", "seedingTimeLimit=1e9&hashes=" + h1},
		{"torrents/createCategory", "category=.."}, {"torrents/createCategory", "category=a/../../config"}, {"torrents/createCategory", "category=/abs"}, {"torrents/createCategory", `category=a\b`},
		{"torrents/createCategory", "category="}, {"torrents/createCategory", "category=a%0ab"}, {"torrents/setCategory", "category=../x&hashes=" + h1},
		{"torrents/createCategory", "category=x&savePath=/config"}, {"torrents/editCategory", "category=x&savePath=relative"},
		{"torrents/createCategory", "category=x&savePath=/tank/silos/beta/torrents"}, {"torrents/createCategory", "category=x&savePath=/tank/silos/alpha/torrents/../../beta"},
	} {
		if r := l.post("alpha", x[0], x[1]); r.code != 400 {
			t.Error(x, r)
		}
	}
	if l.upstream() != n {
		t.Error("a refused call was passed on")
	}
	// A name in the query and in the body.
	if r := l.do("POST", "/alpha/api/v2/torrents/delete?hashes="+h1, form, l.cookie("alpha"), []byte("hashes="+h1)); r.code != 400 {
		t.Error(r)
	}
}

func TestGoodPath(t *testing.T) {
	for p, ok := range map[string]bool{
		"": true, "/tank/silos/alpha/torrents": true, "/tank/silos/alpha/torrents/": true, "/tank/silos/alpha/torrents/cross/T": true, "/mnt/a b/silos/alpha/torrents/ü": true,
		"/tank": false, "/": false, "/config": false, "/silos/alpha/torrents": false, "tank/silos/alpha/torrents": false, "/tank/silos/alpha": false, "/tank/silos/alpha/torrentsx": false,
		"/tank/silos/alpha2/torrents": false, "/tank/silos/beta/torrents/silos/alpha/torrents": false, "/tank/silos/alpha/torrents/..": false, "/tank/silos/alpha/torrents/../../beta/torrents": false,
		"/tank/./silos/alpha/torrents": false, "//tank/silos/alpha/torrents": false, "/tank//silos/alpha/torrents": false, "/tank/silos/alpha/torrents//x": false, `/tank/silos/alpha/torrents\..\x`: false,
		"/tank/silos/alpha/torrents/a\x00b": false, "/tank/silos/alpha/torrents/a\nb": false, " /tank/silos/alpha/torrents": false, "/tank/silos/alpha/torrents/x ": false, "C:/silos/alpha/torrents": false,
		"~/silos/alpha/torrents": false, "file:///tank/silos/alpha/torrents": false, "/tank/silos/alpha/torrents/\xff": false, "/tank/silos/alpha/torrents/" + strings.Repeat("a", 2000): false,
	} {
		if (goodPath(p, "alpha") == nil) != ok {
			t.Errorf("%q", p)
		}
	}
}

func TestAnswersHideSecrets(t *testing.T) {
	l := newLab(t)
	get := func(api string, v any) {
		t.Helper()
		// cross-seed asks with POST, the others with GET. Both reach qBittorrent as GET.
		for _, m := range []string{"GET", "POST"} {
			r := l.do(m, "/alpha/api/v2/"+api, map[string]string{"POST": "text/plain;charset=UTF-8"}[m], l.cookie("alpha"), nil)
			if r.code != 200 || strings.Contains(r.body, "PASSKEY") || strings.Contains(r.body, "9.9.9.9") || strings.Contains(r.body, "hunter2") {
				t.Fatal(api, r)
			}
			if v != nil && json.Unmarshal([]byte(r.body), v) != nil {
				t.Fatal(r.body)
			}
			if q := l.q.seen[len(l.q.seen)-1]; q.Method != "GET" {
				t.Fatal(q.Method)
			}
		}
	}
	l.q.body = `[{"hash":"` + h1 + `","name":"n","size":9007199254740993,"tracker":"https://t.tracker-a.org:8080/PASSKEY/announce?x=PASSKEY","magnet_uri":"magnet:?tr=PASSKEY","comment":"PASSKEY",
		"trackers":[{"url":"** [DHT] **"},{"url":"https://t.tracker-a.org/PASSKEY/announce","msg":"bad PASSKEY","status":2,"tier":0}],"files":[{"name":"f","size":1,"new":"PASSKEY"}],"future_field":"PASSKEY"}]`
	var l1 []struct {
		Size     json.Number
		Tracker  string
		Trackers []struct{ URL, Msg string }
		Files    []struct{ Name string }
	}
	get("torrents/info?includeTrackers=true&includeFiles=true&sort=tracker", &l1)
	if x := l1[0]; x.Size != "9007199254740993" || x.Tracker != "https://t.tracker-a.org:8080/" || len(x.Trackers) != 1 || x.Trackers[0].URL != "https://t.tracker-a.org/" || x.Files[0].Name != "f" {
		t.Fatalf("%+v", x)
	}
	if f := l.q.forms[0].Encode(); f != "includeFiles=true&includeTrackers=true" {
		t.Error(f)
	}
	l.q.body = `[{"url":"https://u:PASSKEY@t.tracker-a.org/x"},{"url":"https://PASSKEYABCDEF0123456789.tracker-a.org/x"},{"url":["PASSKEY"]},{"url":"https://t.tracker-a.org/PASSKEY","status":4}]`
	get("torrents/trackers?hash="+h1, nil)
	l.q.body = `{"save_path":"/x","web_ui_password":"hunter2","proxy_password":"hunter2","web_ui_api_key":"hunter2","dht":false,"announce_ip":"9.9.9.9"}`
	var m map[string]any
	get("app/preferences", &m)
	if len(m) != 2 {
		t.Error(m)
	}
	l.q.body = `{"dl_info_speed":1,"last_external_address_v4":"9.9.9.9"}`
	get("transfer/info", nil)
	l.q.body = `{"hash":"` + h1 + `","comment":"PASSKEY","save_path":"/x","seeding_time":5}`
	get("torrents/properties?hash="+h1, nil)
	l.q.body = `{"tv":{"name":"tv","savePath":"","other":"PASSKEY"}}`
	get("torrents/categories", nil)
	for _, r := range l.q.seen {
		if r.Header.Get("Cookie") != "QBT_SID_8080=UPSTREAMSID" || r.Header.Get("Authorization") != "" || r.Header.Get("Origin") != "" {
			t.Error("client headers were passed on", r.Header)
		}
	}
	// Broken answers and errors become our own words.
	l.q.body = "<html>PASSKEY"
	for _, api := range []string{"torrents/info", "app/version", "app/preferences", "torrents/categories"} {
		if r := l.do("GET", "/alpha/api/v2/"+api, "", l.cookie("alpha"), nil); r.code != 502 || strings.Contains(r.body, "PASSKEY") {
			t.Error(r)
		}
	}
	for up, want := range map[int]int{403: 502, 401: 502, 500: 502, 302: 502, 404: 404, 409: 409} {
		l.q.code = up
		if r := l.do("GET", "/alpha/api/v2/torrents/properties?hash="+h1, "", l.cookie("alpha"), nil); r.code != want || strings.Contains(r.body, "PASSKEY") {
			t.Error(up, r)
		}
	}
	if r := l.do("GET", "/down/api/v2/app/version", "", l.cookie("down"), nil); r.code != 503 {
		t.Error(r)
	}
}

// field and file build parts by hand, so that odd ones can be made.
func field(k, v string) string {
	return "Content-Disposition: form-data; name=\"" + k + "\"\r\n\r\n" + v
}

func file(name string, b []byte) string {
	return "Content-Disposition: form-data; name=\"torrents\"; filename=\"" + name + "\"\r\nContent-Type: application/x-bittorrent\r\n\r\n" + string(b)
}

func multi(parts ...string) []byte {
	o := ""
	for _, p := range parts {
		o += "--BOUND\r\n" + p + "\r\n"
	}
	return []byte(o + "--BOUND--\r\n")
}

const mtype = "multipart/form-data; boundary=BOUND"

func TestAdd(t *testing.T) {
	l := newLab(t)
	l.q.body = `{"success_count":1,"failure_count":0,"pending_count":0,"added_torrent_ids":["` + h1 + `"],"extra":"LEAK"}`
	good := build(ann+"9:publisher3:abc", "")
	foreign := build("8:announce"+s("https://tracker-b.org/PASSKEY123/announce"), "")
	send := func(body []byte) resp {
		return l.do("POST", "/alpha/api/v2/torrents/add", mtype, l.cookie("alpha"), body)
	}

	// Sonarr, then cross-seed v6 and v7.
	r := send(multi(file("Some Show S01 ü.torrent", good), field("category", "tv"), field("stopped", "False"), field("ratioLimit", "1.5"), field("seedingTimeLimit", "60"), field("contentLayout", "Original")))
	if r.code != 200 || strings.Contains(r.body, "LEAK") || !strings.Contains(r.body, h1) {
		t.Fatal(r)
	}
	if f := l.lastForm().Encode(); f != "category=tv&contentLayout=Original&ratioLimit=1.5&seedingTimeLimit=60&stopped=false" {
		t.Error(f)
	}
	cross := "/tank/silos/alpha/torrents/cross"
	r = send(multi(file("x.cross-seed.torrent", good), field("downloadPath", cross), field("savepath", cross), field("autoTMM", "false"), field("category", "tim-cross"), field("tags", "cross-seed"),
		field("skip_checking", "false"), field("stopped", "true"), field("foo", "bar"), field("shareLimitAction", "RemoveWithContent"), field("downloader", "x"), field("cookie", "x"), field("upLimit", "1")))
	if r.code != 200 {
		t.Fatal(r)
	}
	if f := l.lastForm().Encode(); f != "autoTMM=false&category=tim-cross&downloadPath="+url.QueryEscape(cross)+"&savepath="+url.QueryEscape(cross)+"&stopped=true&tags=cross-seed" {
		t.Error(f)
	}
	for _, f := range l.q.files {
		if bytes.Contains(f, []byte("publisher")) || !bytes.Contains(f, []byte(goodURL)) {
			t.Error("the file was not written again")
		}
	}
	if len(l.q.files) != 2 || len(l.st.events) != 0 {
		t.Fatal(len(l.q.files), l.st.events)
	}

	// Neither too many fields nor too many files, but too many together.
	var many []string
	for i := range maxParts - maxFiles + 5 {
		many = append(many, field(fmt.Sprint("f", i), "x"))
	}
	for range maxFiles {
		many = append(many, file("a", good))
	}
	n := l.upstream()
	for name, body := range map[string][]byte{
		"foreign":                 multi(file("a", foreign)),
		"good then foreign":       multi(file("a", good), file("b", foreign)),
		"foreign under same name": multi(file("a", good), file("a", foreign)),
		"foreign in other field":  multi(file("a", good), strings.Replace(file("b", foreign), `"torrents"`, `"other"`, 1)),
		"foreign without name":    multi(file("a", good), "Content-Disposition: form-data; name=\"torrents\"\r\n\r\n"+string(foreign)),
		"foreign, empty name":     multi(file("a", good), file("", foreign)),
		"foreign, encoded name":   multi(file("a", good), "Content-Disposition: form-data; name=\"x\"; filename*=UTF-8''x\r\n\r\n"+string(foreign)),
		"magnet":                  multi(field("urls", "magnet:?xt=urn:btih:"+h1+"&tr=https://tracker-b.org/PASSKEY123")),
		"magnet and good":         multi(file("a", good), field("urls", "magnet:?xt=urn:btih:"+h1)),
		"http and good":           multi(file("a", good), field("urls", goodURL)),
		"upper case urls":         multi(file("a", good), field("URLS", goodURL)),
		"hash only":               multi(field("urls", h1)),
		"nothing":                 multi(field("category", "tv")),
		"outside":                 multi(file("a", good), field("savepath", "/config")),
		"outside, download":       multi(file("a", good), field("downloadPath", "/tank/silos/beta/torrents")),
		"dots":                    multi(file("a", good), field("savepath", cross+"/../../../x")),
		"relative":                multi(file("a", good), field("savepath", "silos/alpha/torrents")),
		"bad category":            multi(file("a", good), field("category", "../x")),
		"bad layout":              multi(file("a", good), field("contentLayout", "x")),
		"bad bool":                multi(file("a", good), field("stopped", "perhaps")),
		"two values":              multi(file("a", good), field("savepath", cross), field("savepath", "/config")),
		"no boundary end":         multi(file("a", good))[:100],
		"two dispositions":        multi(file("a", good), "Content-Disposition: form-data; name=\"a\"\r\n"+file("a", foreign)),
		"broken disposition":      multi(file("a", good), "Content-Disposition: form-data; name=\"a\"; name=\"torrents\"\r\n\r\nx"),
		"encoded part":            multi("Content-Transfer-Encoding: base64\r\n" + file("a", good)),
		"quoted part":             multi("Content-Transfer-Encoding: quoted-printable\r\n" + file("a", good)),
		"no name":                 multi("Content-Type: x/y\r\n\r\nz"),
		"too many parts":          multi(many...),
		"too many files":          multi(strings.Split(strings.Repeat("\x00"+file("a", good), maxFiles+1), "\x00")[1:]...),
		"too large":               multi(file("a", make([]byte, MaxTorrent+1))),
		"empty":                   {},
		"html":                    multi(file("a", []byte("<html>login</html>"))),
	} {
		if r := send(body); r.code != 415 || strings.Contains(r.body, "PASSKEY") {
			t.Error(name, r)
		}
	}
	for _, x := range [][2]string{{form, "urls=magnet:?xt=1"}, {form, "category=x"}, {"application/json", "{}"}, {"multipart/form-data", "x"}, {"multipart/mixed; boundary=BOUND", string(multi(file("a", good)))}, {"", "x"}} {
		if r := l.do("POST", "/alpha/api/v2/torrents/add", x[0], l.cookie("alpha"), []byte(x[1])); r.code != 415 {
			t.Error(x, r)
		}
	}
	if r := l.do("POST", "/alpha/api/v2/torrents/add?urls=magnet:x", mtype, l.cookie("alpha"), multi(file("a", good))); r.code != 415 {
		t.Error("urls in the query", r)
	}
	if l.upstream() != n {
		t.Fatal("a refused torrent was passed on")
	}
	// Alpha's torrent is foreign to beta.
	if r := l.do("POST", "/beta/api/v2/torrents/add", mtype, l.cookie("beta"), multi(file("a", good))); r.code != 415 || !strings.Contains(r.body, "t.tracker-a.org does not belong") {
		t.Error(r)
	}
	seen := false
	for _, e := range l.st.events {
		seen = seen || strings.Contains(e.Text, "tracker-b.org does not belong to this silo")
		if strings.Contains(e.Text, "PASSKEY") || strings.Contains(e.Text, arrPass) || strings.Contains(e.Text, qbitPass) || e.Level != "warn" {
			t.Error(e)
		}
	}
	if !seen {
		t.Error("no event for the foreign tracker", l.st.events)
	}
	l.q.code, l.q.body = 409, ""
	if r := send(multi(file("a", good))); r.code != 409 {
		t.Error("a duplicate must count as a failure", r)
	}
}

func TestShortName(t *testing.T) {
	for in, want := range map[string]string{"Show\x00\n": "Show  ", "https://t/KEY": "name hidden", "x PassKey=1": "name hidden", strings.Repeat("ü", 200): strings.Repeat("ü", 100)} {
		if got := shortName(in); got != want {
			t.Errorf("%q", got)
		}
	}
}

// The name of a gate that is not there would be looked up in the home network.
func TestSiloThatIsNotRunning(t *testing.T) {
	l := newLab(t)
	l.off.Store(true)
	get := func() resp { return l.do("GET", "/alpha/api/v2/app/version", "", l.cookie("alpha"), nil) } // the login works
	for name, r := range map[string]resp{
		"read":   get(),
		"change": l.post("alpha", "torrents/stop", "hashes="+h1),
		"add":    l.do("POST", "/alpha/api/v2/torrents/add", mtype, l.cookie("alpha"), multi(file("a", build(ann, "")))),
	} {
		if r.code != 503 || r.body != "This silo is not running" {
			t.Error(name, r.code, r.body)
		}
	}
	l.q.mu.Lock()
	n := l.q.logins
	l.q.mu.Unlock()
	if l.upstream() != 0 || n != 0 {
		t.Fatal("the torrent client was dialed")
	}
	// A foreign torrent is still refused and recorded.
	if r := l.do("POST", "/alpha/api/v2/torrents/add", mtype, l.cookie("alpha"), multi(file("a", build("8:announce"+s("https://tracker-b.org/announce"), "")))); r.code != 415 {
		t.Error(r)
	}
	l.off.Store(false)
	l.q.body = "v5.2.4"
	if r := get(); r.code != 200 || l.upstream() != 1 {
		t.Error("not back:", r)
	}
	l.off.Store(true)
	if r := get(); r.code != 503 || l.upstream() != 1 {
		t.Error("an old connection was used:", r)
	}
}

func TestGateNamesStayInside(t *testing.T) {
	g := newServer(&memStore{}, func(string) (string, string, string) { return "http://tim-alpha-gate:8080", "u", "p" }, Options{}, time.Now)
	g.dialer.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no network here") }}
	_, err := g.client("alpha").Version(context.Background())
	var d *net.DNSError
	if !errors.As(err, &d) || d.Name != "tim-alpha-gate." {
		t.Fatalf("%v", err)
	}
}

// FuzzMultipart sends any body to the upload path. Whatever arrives at
// qBittorrent must be clean.
func FuzzMultipart(f *testing.F) {
	good := build(ann, "")
	bad := build("8:announce"+s("https://tracker-b.org/PASSKEY123/announce"), "")
	for _, b := range [][]byte{
		multi(file("a", good)), multi(file("a", good), field("savepath", "/tank/silos/alpha/torrents/x"), field("foo", "bar")), multi(file("a", good), file("a", bad)),
		multi(file("a", good), field("urls", "magnet:?x")), multi(field("category", "../x"), file("a", good)), []byte("--BOUND\r\n\r\n--BOUND--"),
	} {
		f.Add(b, mtype)
	}
	f.Add([]byte("urls=x&category=y"), form)
	st := &memStore{silos: map[string]*core.Silo{"alpha": {Spec: spec.Silo{Slug: "alpha", Domains: dom}, ArrPass: arrPass}}}
	var got []byte
	var gotType string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "login") {
			w.Header().Set("Set-Cookie", "SID=x")
			w.WriteHeader(204)
			return
		}
		got, _ = io.ReadAll(r.Body)
		gotType = r.Header.Get("Content-Type")
	}))
	f.Cleanup(up.Close)
	g := newServer(st, func(string) (string, string, string) { return up.URL, "u", "p" }, Options{}, time.Now)
	tok := g.sess.start("alpha", arrPass)
	f.Fuzz(func(t *testing.T, body []byte, ctype string) {
		got = nil
		r := httptest.NewRequest("POST", "/alpha/api/v2/torrents/add", bytes.NewReader(body))
		r.Header["Content-Type"] = []string{ctype}
		r.Header.Set("Cookie", "SID="+tok)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code == 200 && got == nil || w.Code != 200 && got != nil {
			t.Fatal(w.Code, "does not fit what was passed on")
		}
		if got == nil {
			if w.Code != 415 {
				t.Fatal(w.Code, w.Body)
			}
			return
		}
		_, b, _ := strings.Cut(gotType, "boundary=")
		mr := multipart.NewReader(bytes.NewReader(got), b)
		files := 0
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			v, _ := io.ReadAll(p)
			if p.FileName() != "" {
				files++
				n, err := bencode.ParseTorrent(v)
				if err != nil || !n.Private || n.Nodes || n.WebSeeds || len(n.Trackers) == 0 {
					t.Fatal("bad file passed on")
				}
				for _, u := range n.Trackers {
					if !spec.HostAllowed(libtorrentHost(u), dom) {
						t.Fatal("foreign tracker passed on")
					}
				}
				continue
			}
			switch k := p.FormName(); k {
			case "savepath", "downloadPath":
				if goodPath(string(v), "alpha") != nil {
					t.Fatal("bad path passed on")
				}
			case "category":
				if !goodCategory(string(v)) {
					t.Fatal("bad category passed on")
				}
			case "tags", "contentLayout", "stopped", "autoTMM", "skip_checking", "sequentialDownload", "firstLastPiecePrio", "ratioLimit", "seedingTimeLimit", "inactiveSeedingTimeLimit":
			default:
				t.Fatal("unexpected field", k)
			}
		}
		if files == 0 {
			t.Fatal("no file")
		}
	})
}
