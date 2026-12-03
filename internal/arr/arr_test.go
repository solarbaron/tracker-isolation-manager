package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tim/internal/core"
	"tim/internal/spec"
)

func init() { settle = 0 }

// fakeApp serves records captured from the real apps and behaves like them
// where docs/ARR-FINDINGS.md says it matters.
type fakeApp struct {
	mu     sync.Mutex
	lists  map[string][]obj // path -> records
	host   obj
	schema []obj
	// Refuse saving an enabled record, as the apps do while a silo is stopped.
	siloDown bool
	failHost bool
	failPut  string // path whose PUT fails
	calls    []string
	onWrite  func()
	// Prowlarr only.
	login      Login // its page's real login
	noUpdate   bool  // the definitions cannot be downloaded
	commands   []obj
	logs       []obj
	ownUpdate  obj // an update Prowlarr started by itself
	testSays   string
	tested     []obj
	dropCreate bool   // save a new record, but break the answer
	refuse     string // refuse a new record with these words
	createCode int    // save a new record, but answer with this code
	onCreate   func(obj)
}

func loadJSON(t *testing.T, name string, out any) {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(name, err)
	}
}

func (f *fakeApp) get(path string, id int) obj {
	for _, o := range f.lists[path] {
		if o.id() == id {
			return o
		}
	}
	return nil
}

func mask(o obj) obj {
	b, _ := json.Marshal(o)
	var c obj
	json.Unmarshal(b, &c)
	for _, n := range []string{"password", "apiKey"} {
		if c.fieldStr(n) != "" {
			c.setField(n, "********")
		}
	}
	return c
}

func (f *fakeApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/login" {
		f.calls = append(f.calls, "LOGIN")
		to := "/login?returnUrl=/&loginFailed=true"
		if (Login{r.FormValue("username"), r.FormValue("password")}) == f.login && f.login.User != "" {
			http.SetCookie(w, &http.Cookie{Name: "ProwlarrAuth", Value: "x"})
			to = "/"
		}
		w.Header().Set("Location", to)
		w.WriteHeader(302)
		return
	}
	if r.Header.Get("X-Api-Key") != "the-key" {
		w.WriteHeader(401)
		return
	}
	if r.Method != "GET" {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	}
	var in obj
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		json.Unmarshal(b, &in)
	}
	say := func(v any) { json.NewEncoder(w).Encode(v) }
	no := func(msg string) { w.WriteHeader(400); say([]obj{{"errorMessage": msg}}) }
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/v1/config/host"):
		if r.Method == "PUT" {
			if f.failHost {
				no("Allowed Hosts is required when 'Authentication Required' is not 'Enabled'")
				return
			}
			if pw := in.str("password"); pw != f.host.str("password") {
				if pw != in.str("passwordConfirmation") {
					no("Must match Password")
					return
				}
				f.login = Login{in.str("username"), pw}
				in["password"] = "HASH-of-it"
			}
			in["passwordConfirmation"] = ""
			f.host = in
		}
		say(f.host)
		return
	case p == pCommand && r.Method == "POST":
		if c := f.ownUpdate; c != nil && c["status"] == "started" { // not waited for: its failure comes in the middle
			f.logs = append([]obj{{"id": len(f.logs) + 1, "level": "error", "logger": "IndexerDefinitionUpdateService", "message": "Definition update failed: no way out"}}, f.logs...)
		}
		in["id"], in["status"] = len(f.commands)+1, "started"
		f.commands = append(f.commands, in)
		say(in)
		return
	case p == pCommand:
		l := []obj{}
		for _, c := range append(slices.Clone(f.commands), f.ownUpdate) {
			if c != nil {
				l = append(l, obj{"id": c["id"], "name": c["name"], "status": c["status"]})
			}
		}
		say(l)
		if c := f.ownUpdate; c != nil && c["status"] == "started" { // Prowlarr's own try fails
			c["status"] = "completed"
			f.logs = append([]obj{{"id": len(f.logs) + 1, "level": "error", "logger": "IndexerDefinitionUpdateService", "message": "Definition update failed: no way out"}}, f.logs...)
		}
		return
	case strings.HasPrefix(p, pCommand+"/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(p, pCommand+"/"))
		c := f.commands[n-1]
		say(obj{"id": n, "status": c["status"]})
		if c["status"] == "started" { // it is done the next time
			c["status"] = "completed"
			if f.noUpdate {
				f.logs = append([]obj{{"id": len(f.logs) + 1, "level": "error", "logger": "IndexerDefinitionUpdateService", "message": "Definition update failed: no way out"}}, f.logs...)
			}
		}
		return
	case p == pLog:
		say(obj{"records": f.logs})
		return
	case p == pIndexer+"/test":
		f.tested = append(f.tested, in)
		if f.testSays != "" {
			no(f.testSays)
			return
		}
		say(obj{})
		return
	case strings.HasSuffix(p, "/schema"):
		say(f.schema)
		return
	case strings.HasSuffix(p, "/bulk"):
		path := strings.TrimSuffix(p, "/bulk")
		for _, id := range in.ints("ids") {
			o := f.get(path, id)
			for _, k := range append([]string{"enable"}, uses...) {
				if v, ok := in[k]; ok {
					o[k] = v
				}
			}
			tags := o.ints("tags")
			for _, t := range in.ints("tags") {
				tags = slices.DeleteFunc(tags, func(x int) bool { return x == t })
				if in.str("applyTags") == "add" {
					tags = append(tags, t)
				}
			}
			l := []any{}
			for _, t := range tags {
				l = append(l, t)
			}
			o["tags"] = l
		}
		if f.onWrite != nil {
			f.onWrite()
		}
		say([]obj{})
		return
	}
	path, id := p, 0
	if i := strings.LastIndex(p, "/"); i > 0 {
		if n, err := strconv.Atoi(p[i+1:]); err == nil {
			path, id = p[:i], n
		}
	}
	list, known := f.lists[path]
	if !known {
		w.WriteHeader(404)
		return
	}
	switch r.Method {
	case "GET":
		if id != 0 {
			say(mask(f.get(path, id)))
			return
		}
		out := []obj{}
		for _, o := range list {
			out = append(out, mask(o))
		}
		say(out)
		return
	case "POST", "PUT":
		if r.Method == "PUT" && f.failPut == path {
			no("broken https://tracker.example/rss?passkey=abcdefabcdefabcdefabcdef")
			return
		}
		on := in.flag("enable") || inUse(in)
		if f.siloDown && on {
			no("Unable to connect to qBittorrent")
			return
		}
		if strings.HasSuffix(path, "indexerproxy") && r.Method == "POST" && len(in.ints("tags")) > 0 {
			no("Unable to connect to proxy")
			return
		}
		old := f.get(path, id)
		for _, n := range []string{"password", "apiKey"} {
			if in.fieldStr(n) == "********" {
				in.setField(n, old.field(n))
			}
		}
		if r.Method == "POST" {
			max := 0
			for _, o := range list {
				if o.id() > max {
					max = o.id()
				}
			}
			if f.refuse != "" {
				no(f.refuse)
				return
			}
			in["id"] = max + 1
			if f.onCreate != nil {
				f.onCreate(in)
			}
			f.lists[path] = append(list, in)
			if f.dropCreate {
				f.dropCreate = false
				panic(http.ErrAbortHandler)
			}
			if f.createCode != 0 {
				w.WriteHeader(f.createCode)
				return
			}
		} else {
			for i := range list {
				if list[i].id() == id {
					list[i] = in
				}
			}
		}
		if f.onWrite != nil {
			f.onWrite()
		}
		say(mask(in))
	case "DELETE":
		f.lists[path] = slices.DeleteFunc(list, func(o obj) bool { return o.id() == id })
		say(obj{})
	}
}

type world struct {
	t    *testing.T
	p    *fakeApp
	apps map[string]*fakeApp
	cfg  Config
	s    []core.Silo
}

func silo(slug, domain string, indexers ...int) core.Silo {
	return core.Silo{Spec: spec.Silo{Slug: slug, Domains: []string{domain}}, ArrPass: "arr-pass-" + slug, ProxyPass: "proxy-pass-" + slug, Indexers: indexers}
}

// newWorld starts with two trackers in Prowlarr, synced to three apps, and
// nothing of TIM yet.
func newWorld(t *testing.T) *world {
	w := &world{t: t, p: &fakeApp{lists: map[string][]obj{}}, apps: map[string]*fakeApp{},
		s: []core.Silo{silo("alpha", "trka.test", 1), silo("beta", "trkb.test", 2)}}
	var ix, apps []obj
	loadJSON(t, "prowlarr-indexer.json", &ix)
	loadJSON(t, "prowlarr-applications.json", &apps)
	loadJSON(t, "prowlarr-config-host.json", &w.p.host)
	for k, v := range map[string]any{"proxyEnabled": false, "proxyHostname": "", "proxyUsername": "", "proxyPassword": ""} {
		w.p.host[k] = v
	}
	for _, o := range ix {
		o["tags"] = []any{}
		o.setField("apiKey", "PASSKEY-of-"+o.str("name"))
	}
	w.p.lists = map[string][]obj{pIndexer: ix, pApp: apps, pTag: {}, pProxy: {}, pClient: {}}
	start := func(f *fakeApp) string {
		s := httptest.NewServer(f)
		t.Cleanup(s.Close)
		return s.URL
	}
	w.cfg = Config{Prowlarr: Server{start(w.p), "the-key"}, GeneralPass: "general-pass"}
	for _, k := range []string{"sonarr", "radarr", "lidarr"} {
		f := &fakeApp{}
		var ix []obj
		loadJSON(t, k+"-indexer.json", &ix)
		loadJSON(t, k+"-downloadclient-schema.json", &f.schema)
		ix = slices.DeleteFunc(ix, func(o obj) bool { return strings.HasPrefix(o.str("name"), "C") })
		for _, o := range ix {
			o["downloadClientId"] = 0
		}
		f.lists = map[string][]obj{kinds[k].api + "/indexer": ix, kinds[k].api + "/downloadclient": {}}
		w.apps[k] = f
		w.cfg.Apps = append(w.cfg.Apps, AppConfig{k, k, k, start(f), "the-key"})
	}
	return w
}

func (w *world) sync() ([]string, []Finding) {
	w.t.Helper()
	c, f, err := Sync(context.Background(), w.s, w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	w.noSecrets(c, f, nil)
	return c, f
}

func (w *world) audit() []Finding {
	w.t.Helper()
	f, err := Audit(context.Background(), w.s, w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	w.noSecrets(nil, f, nil)
	return f
}

func (w *world) noSecrets(v ...any) {
	w.t.Helper()
	s := fmt.Sprint(v...)
	for _, x := range []string{"the-key", "arr-pass", "proxy-pass", "general-pass", "PASSKEY", "passkey=", "abcdefabcdef"} {
		if strings.Contains(s, x) {
			w.t.Errorf("secret %q shown in %s", x, s)
		}
	}
}

func has(f []Finding, level, where, text string) bool {
	return slices.ContainsFunc(f, func(x Finding) bool {
		return x.Level == level && strings.Contains(x.Where, where) && strings.Contains(x.Text, text)
	})
}

func alarms(f []Finding) (out []Finding) {
	for _, x := range f {
		if x.Level == "alarm" {
			out = append(out, x)
		}
	}
	return out
}

func (w *world) want(f []Finding, level, where, text string) {
	w.t.Helper()
	if !has(f, level, where, text) {
		w.t.Errorf("missing %s %q %q in %v", level, where, text, f)
	}
}

func TestSyncFromNothingThenIdempotent(t *testing.T) {
	w := newWorld(t)
	w.want(w.audit(), "alarm", "Prowlarr / Trk A2", "tag of its silo is missing")
	if _, f := w.sync(); len(alarms(f)) > 0 {
		t.Fatal(alarms(f))
	}
	for i, s := range []string{"alpha", "beta"} {
		px, ix := w.p.lists[pProxy][i], w.p.lists[pIndexer][i]
		if px.str("name") != "TIM "+s || px.fieldStr("username") != s || px.fieldStr("password") != "proxy-pass-"+s ||
			px.fieldStr("host") != "tim" || toInt(px.field("port")) != 8422 {
			t.Error(px)
		}
		if !slices.Equal(px.ints("tags"), ix.ints("tags")) || len(px.ints("tags")) != 1 || !ix.flag("enable") {
			t.Error(px, ix)
		}
		if ix.fieldStr("apiKey") != "PASSKEY-of-"+ix.str("name") {
			t.Error("passkey lost")
		}
	}
	if h := w.p.host; h["proxyEnabled"] != true || h.str("proxyUsername") != "general" || h.str("password") != "HASH-REMOVED" {
		t.Error(h)
	}
	for k, f := range w.apps {
		cl := f.lists[kinds[k].api+"/downloadclient"]
		if len(cl) != 2 || cl[0].fieldStr("urlBase") != "/alpha" || cl[0].fieldStr("password") != "arr-pass-alpha" ||
			cl[0].fieldStr(kinds[k].categoryField) != kinds[k].category || cl[0].flag("removeCompletedDownloads") {
			t.Error(k, cl)
		}
		for _, ix := range f.lists[kinds[k].api+"/indexer"] {
			n, _ := prowlarrID(ix, []string{"http://prowlarr:9696"})
			if c := (appState{clients: cl}).client(ix.num("downloadClientId")); c.fieldStr("urlBase") != map[int]string{1: "/alpha", 2: "/beta"}[n] {
				t.Error(k, ix)
			}
		}
	}
	if c, f := w.sync(); len(c) > 0 || len(alarms(f)) > 0 {
		t.Error("second run changed something:", c, alarms(f))
	}
}

// At no moment may an indexer be on without its tag and a working proxy.
func TestNeverOnUnsafe(t *testing.T) {
	w := newWorld(t)
	w.p.lists[pIndexer][1]["redirect"] = true
	first := true
	w.p.onWrite = func() {
		for _, ix := range w.p.lists[pIndexer] {
			if !ix.flag("enable") {
				continue
			}
			ok := false
			for _, p := range w.p.lists[pProxy] {
				ok = ok || len(ix.ints("tags")) == 1 && slices.Equal(p.ints("tags"), ix.ints("tags"))
				if len(p.ints("tags")) == 0 {
					t.Error("on while a proxy has no tags")
				}
			}
			if !ok || ix.flag("redirect") {
				t.Errorf("%s is on and unsafe", ix.str("name"))
			}
		}
		if first && w.p.lists[pIndexer][0].flag("enable") {
			t.Error("the first write did not turn it off")
		}
		first = false
	}
	w.sync()
	for _, ix := range w.p.lists[pIndexer] {
		if !ix.flag("enable") || ix.flag("redirect") {
			t.Error(ix)
		}
	}
}

func TestUnownedIsTurnedOff(t *testing.T) {
	w := newWorld(t)
	w.s[1].Indexers = nil
	w.want(w.audit(), "alarm", "Prowlarr / Trk B", "add it there")
	_, f := w.sync()
	if w.p.lists[pIndexer][1].flag("enable") || !w.p.lists[pIndexer][0].flag("enable") {
		t.Error("wrong indexer state")
	}
	w.want(f, "alarm", "Prowlarr / Trk B", "turned off")
	if n := len(w.p.lists[pIndexer][1].ints("tags")); n != 0 {
		t.Error("touched tags of an indexer TIM does not own")
	}
	// Its app indexers have no silo any more.
	w.want(f, "warn", "sonarr / Trk B", "off or gone in Prowlarr")
}

func TestAuditAlarms(t *testing.T) {
	for name, c := range map[string]struct {
		break_             func(w *world)
		level, where, text string
		fixed              bool // the next Sync clears it
	}{
		"two silos":         {func(w *world) { w.s[1].Indexers = []int{1, 2} }, "alarm", "Trk A2", "more than one silo", false},
		"wrong silo":        {func(w *world) { w.s[0].Indexers, w.s[1].Indexers = []int{2}, []int{1} }, "alarm", "Trk A2", "belongs to silo alpha", false},
		"redirect":          {func(w *world) { w.p.lists[pIndexer][0]["redirect"] = true }, "alarm", "Trk A2", "Redirect is on", true},
		"stray tag":         {func(w *world) { w.p.lists[pIndexer][0]["tags"] = []any{1, 2} }, "alarm", "Trk A2", "another silo's tag", true},
		"proxy blank tags":  {func(w *world) { w.p.lists[pProxy][0]["tags"] = []any{} }, "alarm", "Trk A2", "exactly its own tag", true},
		"proxy wrong login": {func(w *world) { w.p.lists[pProxy][0].setField("username", "beta") }, "alarm", "Prowlarr", "wrong settings", true},
		"proxy gone":        {func(w *world) { w.p.lists[pProxy] = w.p.lists[pProxy][1:] }, "alarm", "Trk A2", "proxy is missing", true},
		"foreign proxy": {func(w *world) {
			w.p.lists[pProxy] = append(w.p.lists[pProxy], obj{"id": 9, "name": "flare", "implementation": "FlareSolverr", "tags": []any{1}})
		}, "alarm", "Trk A2", "shares a tag", false},
		"global proxy off": {func(w *world) { w.p.host["proxyEnabled"] = false }, "alarm", "Prowlarr", "general proxy is off", true},
		"bypass tracker":   {func(w *world) { w.p.host["proxyBypassFilter"] = "*.test" }, "alarm", "Prowlarr", "must never be on it", true},
		"certificates":     {func(w *world) { w.p.host["certificateValidation"] = "disabled" }, "warn", "Prowlarr", "Certificate", false},
		"prowlarr client": {func(w *world) {
			w.p.lists[pClient] = []obj{{"id": 1, "name": "q", "enable": true, "protocol": "torrent"}}
		}, "warn", "Prowlarr / q", "skip the silos", false},
		"jackett": {func(w *world) {
			w.apps["sonarr"].lists["/api/v3/indexer"][0].setField("baseUrl", "http://jackett:9117/api/v2.0/indexers/x/results/torznab/")
		}, "alarm", "sonarr / Trk A2", "does not go through Prowlarr", false},
		"no client":      {func(w *world) { w.apps["lidarr"].lists["/api/v1/indexer"][0]["downloadClientId"] = 0 }, "alarm", "lidarr / Trk A2", "no fixed client", true},
		"wrong client":   {func(w *world) { w.apps["radarr"].lists["/api/v3/indexer"][0]["downloadClientId"] = 2 }, "alarm", "radarr / Trk A2", "belongs to silo alpha", true},
		"dead client":    {func(w *world) { w.apps["radarr"].lists["/api/v3/indexer"][0]["downloadClientId"] = 77 }, "warn", "radarr / Trk A2", "no longer exists", true},
		"edited client":  {func(w *world) { w.apps["sonarr"].lists["/api/v3/downloadclient"][0].setField("urlBase", "/beta") }, "alarm", "sonarr / TIM alpha", "settings were changed", true},
		"missing client": {func(w *world) { w.apps["sonarr"].lists["/api/v3/downloadclient"] = nil }, "alarm", "sonarr", "client of silo alpha is missing", true},
		"other client": {func(w *world) {
			w.apps["sonarr"].lists["/api/v3/downloadclient"] = append(w.apps["sonarr"].lists["/api/v3/downloadclient"], obj{"id": 50, "name": "home", "enable": true, "protocol": "torrent"})
		}, "warn", "sonarr / home", "Another torrent client", false},
		"old silo's client": {func(w *world) {
			w.apps["sonarr"].lists["/api/v3/downloadclient"] = append(w.apps["sonarr"].lists["/api/v3/downloadclient"], obj{"id": 50, "name": "TIM gone", "enable": true, "protocol": "torrent"})
		}, "warn", "sonarr / TIM gone", "no longer exists", true},
		"wrong key":    {func(w *world) { w.cfg.Apps[0].Key = "nope" }, "alarm", "sonarr", "did not accept the API key", false},
		"other domain": {func(w *world) { w.s[0].Spec.Domains = []string{"elsewhere.org"} }, "warn", "Trk A2", "not on the domain list", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.sync()
			c := c
			if a := alarms(w.audit()); len(a) > 0 {
				t.Fatal("not clean at the start:", a)
			}
			c.break_(w)
			w.t = t
			w.want(w.audit(), c.level, c.where, c.text)
			_, f := w.sync()
			if got := has(w.audit(), c.level, c.where, c.text); c.fixed == got && c.fixed {
				t.Error("not repaired:", f)
			}
			if c.fixed && len(alarms(w.audit())) > 0 {
				t.Error("left:", alarms(w.audit()))
			}
			// Whatever is on must be safe.
			wk, _ := newWork(w.s, w.cfg)
			wk.ps, _ = wk.p.load(context.Background())
			for _, ix := range wk.ps.indexers {
				if ix.flag("enable") && (wk.unsafe(ix) != "" || ix.flag("redirect")) {
					t.Errorf("%s is on: %s", ix.str("name"), wk.unsafe(ix))
				}
			}
		})
	}
}

// A person's own things stay as they are.
func TestLeavesOthersAlone(t *testing.T) {
	w := newWorld(t)
	w.p.lists[pTag] = []obj{{"id": 7, "label": "mine"}}
	w.p.lists[pIndexer][0]["tags"] = []any{7}
	w.p.lists[pProxy] = []obj{{"id": 3, "name": "old", "implementation": "Socks5", "tags": []any{}}}
	w.p.host["proxyBypassFilter"] = "nas.home.lan,*.test,trka"
	home := obj{"id": 1, "name": "home", "enable": true, "protocol": "torrent", "implementation": "Transmission"}
	w.apps["sonarr"].lists["/api/v3/downloadclient"] = []obj{home}
	before := fmt.Sprint(w.p.lists[pProxy][0], home)
	w.sync()
	if fmt.Sprint(w.p.lists[pProxy][0], w.apps["sonarr"].lists["/api/v3/downloadclient"][0]) != before {
		t.Error("changed something that is not TIM's")
	}
	if !slices.Contains(w.p.lists[pIndexer][0].ints("tags"), 7) {
		t.Error("removed a person's tag")
	}
	if w.p.host.str("proxyBypassFilter") != "nas.home.lan" {
		t.Error(w.p.host["proxyBypassFilter"])
	}
	// The person's category survives.
	w.apps["sonarr"].lists["/api/v3/downloadclient"][1].setField("tvCategory", "shows")
	w.sync()
	if w.apps["sonarr"].lists["/api/v3/downloadclient"][1].fieldStr("tvCategory") != "shows" {
		t.Error("category overwritten")
	}
}

func TestAppsWithAnAddressSkipTheGeneralProxy(t *testing.T) {
	w := newWorld(t)
	w.p.lists[pApp][0].setField("baseUrl", "http://10.0.0.5:8989")
	w.sync()
	if w.p.host.str("proxyBypassFilter") != "10.0.0.5" {
		t.Error(w.p.host["proxyBypassFilter"])
	}
}

func TestSiloStopped(t *testing.T) {
	w := newWorld(t)
	for _, f := range w.apps {
		f.siloDown = true
	}
	if _, f := w.sync(); len(alarms(f)) > 0 {
		t.Error(alarms(f))
	}
	for k, f := range w.apps {
		for _, ix := range f.lists[kinds[k].api+"/indexer"] {
			if !inUse(ix) || ix.num("downloadClientId") == 0 {
				t.Error(k, ix.str("name"))
			}
		}
	}
}

func TestNewPassword(t *testing.T) {
	w := newWorld(t)
	w.sync()
	w.s[0].ProxyPass, w.s[0].ArrPass = "proxy-pass-2", "arr-pass-2"
	w.sync()
	if w.p.lists[pProxy][0].fieldStr("password") != "proxy-pass-2" ||
		w.apps["radarr"].lists["/api/v3/downloadclient"][0].fieldStr("password") != "arr-pass-2" {
		t.Error("old password kept")
	}
}

func TestFailsClosed(t *testing.T) {
	w := newWorld(t)
	w.p.failPut = pProxy
	c, f, err := Sync(context.Background(), w.s, w.cfg)
	if err == nil {
		t.Fatal("no error")
	}
	w.noSecrets(c, f, err)
	for _, ix := range w.p.lists[pIndexer] {
		if ix.flag("enable") {
			t.Error("still on")
		}
	}
	if len(w.p.lists[pProxy]) != 0 {
		t.Error("left a proxy without tags")
	}
	w.want(f, "alarm", "Trk A2", "turned off")

	w = newWorld(t)
	w.p.failHost = true
	_, f = w.sync()
	w.want(f, "alarm", "Prowlarr", "Allowed Hosts")

	w = newWorld(t)
	w.s[0].ArrPass = ""
	if _, _, err := Sync(context.Background(), w.s, w.cfg); err == nil {
		t.Error("ran without a password")
	}
	if _, err := Audit(context.Background(), nil, Config{}); err == nil {
		t.Error("ran without Prowlarr")
	}
}

func TestSafeIndexersComeBackAfterACancel(t *testing.T) {
	w := newWorld(t)
	w.sync()
	w.p.lists[pIndexer][0]["tags"] = []any{}
	w.p.lists[pProxy] = w.p.lists[pProxy][:1] // beta's is gone: everything is off for a moment
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	w.p.onWrite = func() {
		if n++; n == 2 {
			cancel()
		}
	}
	Sync(ctx, w.s, w.cfg)
	w.p.onWrite = nil
	wk, _ := newWork(w.s, w.cfg)
	wk.ps, _ = wk.p.load(context.Background())
	for _, ix := range wk.ps.indexers {
		if ix.flag("enable") != (wk.unsafe(ix) == "") {
			t.Error(ix.str("name"), ix.flag("enable"), wk.unsafe(ix))
		}
	}
}

func TestProwlarrID(t *testing.T) {
	bases := []string{"http://prowlarr:9696", "https://p.home/prowlarr/"}
	for raw, want := range map[string]int{
		"http://prowlarr:9696/1/": 1, "http://PROWLARR:9696/12": 12, "https://p.home/prowlarr/3/": 3,
		"http://prowlarr:9697/1/": 0, "http://prowlarr:9696.evil.org/1/": 0, "http://prowlarr:9696/": 0,
		"http://jackett:9117/1/": 0, "https://p.home/1/": 0, "http://prowlarr:9696/1/2/": 0, "": 0,
		"http://prowlarr:9696@evil.org/1/": 0,
	} {
		if n, ok := prowlarrID(obj{"fields": []any{map[string]any{"name": "baseUrl", "value": raw}}}, bases); n != want || ok != (want > 0) {
			t.Errorf("%s: %d %v", raw, n, ok)
		}
	}
}

func TestClean(t *testing.T) {
	c := newClient("X", "http://x", "my-secret-key", nil)
	got := c.clean("failed [GET] at [https://trk.org/rss?passkey=0123456789] key my-secret-key token abcdefghijklmnopqrstuvwxyz\nend")
	for _, bad := range []string{"trk.org", "passkey", "my-secret-key", "abcdefghij", "\n"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q in %q", bad, got)
		}
	}
}

func TestIndexersList(t *testing.T) {
	w := newWorld(t)
	l, err := NewProwlarr(w.cfg.Prowlarr.URL, "the-key", nil).Indexers(context.Background())
	if err != nil || len(l) != 2 || l[0] != (Indexer{1, "Trk A2", true, "trka.test"}) {
		t.Error(l, err)
	}
}

// A redirect would hand the API key to someone else.
func TestNoRedirect(t *testing.T) {
	got := ""
	evil := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Get("X-Api-Key") }))
	defer evil.Close()
	s := httptest.NewServer(http.RedirectHandler(evil.URL, 302))
	defer s.Close()
	if _, err := NewProwlarr(s.URL, "the-key", nil).Indexers(context.Background()); err == nil || got != "" {
		t.Error(err, got)
	}
}
