package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
)

// answers serves fixed texts by path. Everything else is an empty list.
func answers(t *testing.T, by map[string]string) Config {
	t.Helper()
	body := map[string][]byte{} // made here, so that it does not count as TIM's memory
	for k, v := range by {
		body[k] = []byte(v)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, known := body[r.URL.Path]
		switch {
		case known:
			w.Write(b)
		case r.URL.Path == pHost:
			w.Write([]byte(`{"id":1}`))
		default:
			w.Write([]byte("[]"))
		}
	}))
	t.Cleanup(srv.Close)
	return Config{Prowlarr: Server{srv.URL, "the-key"}, GeneralPass: "general-pass"}
}

// repeat is a list of n times the same record.
func repeat(record string, n int) string {
	return "[" + strings.Repeat(record+",", n-1) + record + "]"
}

// memory is how much f allocates in MiB.
func memory(f func()) int {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return int((b.TotalAlloc - a.TotalAlloc) >> 20)
}

// A hacked Prowlarr must not fill TIM's memory. JSON takes many times its size as
// Go maps, so a limit on the bytes alone is not enough.
func TestHugeAnswers(t *testing.T) {
	nested := `[{"id":1,"fields":` + repeat(`{"a":{"a":0}}`, 7<<20/14) + `}]` // one record, below the limit on bytes
	for name, by := range map[string]map[string]string{
		"32 MiB":             {pIndexer: repeat("{}", 32<<20/3)},
		"many small records": {pIndexer: repeat("{}", 7<<20/3)},
		"one huge record":    {pIndexer: nested},
		"deep objects":       {pIndexer: repeat(strings.Repeat(`{"a":`, 5000)+"0"+strings.Repeat("}", 5000), 200)},
		"deep lists":         {pIndexer: repeat(`{"a":`+strings.Repeat("[", 5000)+strings.Repeat("]", 5000)+"}", 500)},
		"tags":               {pTag: nested},
		"general settings":   {pHost: nested[1 : len(nested)-1]},
		"too many records":   {pApp: repeat(`{"id":1}`, maxRecords+1)},
		"four lists together": {pIndexer: `[{"a":` + repeat("0", maxValues/3) + `}]`,
			pProxy: `[{"a":` + repeat("0", maxValues/3) + `}]`, pApp: `[{"a":` + repeat("0", maxValues/3) + `}]`},
		"bytes of four lists": {pIndexer: `[{"a":"` + strings.Repeat("x", maxAnswer/3) + `"}]`, pProxy: `[{"a":"` + strings.Repeat("x", maxAnswer/3) + `"}]`,
			pClient: `[{"a":"` + strings.Repeat("x", maxAnswer/3) + `"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, ctx := answers(t, by), context.Background()
			silos := newSilos()
			var err error
			used := memory(func() { _, _, err = Setup(ctx, silos, cfg, wantLogin, true) })
			if err == nil || err.Error() != "Prowlarr's answer is too large" {
				t.Error(err)
			}
			if used > 120 {
				t.Errorf("took %d MiB", used)
			}
			if _, err := Trackers(ctx, silos, cfg); err == nil {
				t.Error("Trackers took it")
			}
		})
	}
	// The list of Prowlarr's jobs and its log count as well.
	for path, body := range map[string]string{pCommand: nested, pLog: `{"records":` + nested + `}`} {
		cfg := answers(t, map[string]string{path: body})
		if _, _, err := Setup(context.Background(), nil, cfg, Login{}, false); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Error(path, err)
		}
	}
	// The apps have the same limits.
	cfg := answers(t, map[string]string{"/api/v3/indexer": nested})
	cfg.Apps = []AppConfig{{"s", "sonarr", "sonarr", cfg.Prowlarr.URL, "the-key"}}
	var f []Finding
	if used := memory(func() { f, _ = Audit(context.Background(), nil, cfg) }); used > 120 {
		t.Errorf("sonarr took %d MiB", used)
	}
	if !has(f, "alarm", "sonarr", "sonarr's answer is too large") {
		t.Error(f)
	}
	half := `[{"a":` + repeat("0", maxValues*2/3) + `}]`
	cfg = answers(t, map[string]string{"/api/v3/indexer": half, "/api/v3/downloadclient": half})
	a := NewApp("sonarr", "sonarr", cfg.Prowlarr.URL, "the-key", nil)
	if _, err := a.load(context.Background()); err == nil {
		t.Error("the two lists of an app are not counted together")
	}
}

// A long "no" does not end up in an error text, and is not taken apart.
func TestHugeRefusal(t *testing.T) {
	body := []byte(repeat(`{"errorMessage":"x"}`, 300_000)) // less than a normal answer may have
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		w.Write(body)
	}))
	defer srv.Close()
	var err error
	used := memory(func() { _, err = NewProwlarr(srv.URL, "k", nil).Indexers(context.Background()) })
	if err == nil || err.Error() != "Prowlarr answered with error 400" || used > 20 {
		t.Error(used, err)
	}
}

func newSilos() []core.Silo {
	return []core.Silo{silo("alpha", "trka.test", 1), silo("beta", "trkb.test", 2)}
}

// Many trackers are no problem, if they are real ones.
func TestManyTrackers(t *testing.T) {
	w := trackerWorld(t)
	one, all := w.indexers()[0], []obj{}
	var big []obj
	loadJSON(t, "prowlarr-schema.json", &big)
	for i := range 300 {
		o := obj{}
		for k, v := range big[0] { // a full record, as Prowlarr lists it
			o[k] = v
		}
		o["id"], o["tags"], o["enable"], o["name"] = i+3, []any{}, false, fmt.Sprint("Tracker ", i)
		all = append(all, o)
	}
	w.p.lists[pIndexer] = append(all, one)
	if l, err := Trackers(context.Background(), w.s, w.cfg); err != nil || len(l) != 301 {
		t.Error(len(l), err)
	}
	w.audit()
	w.sync()
}

// Odd answers are an error. TIM must not crash because of them.
func TestOddAnswers(t *testing.T) {
	for path, body := range map[string]string{pHost: "null", pIndexer: "[null]", pProxy: `[{"id":1},null]`, pTag: "[null]", pApp: `{}`, pClient: "7"} {
		cfg, ctx, silos := answers(t, map[string]string{path: body}), context.Background(), newSilos()
		_, _, e1 := Setup(ctx, silos, cfg, wantLogin, false)
		_, _, e2 := Sync(ctx, silos, cfg)
		_, e3 := Trackers(ctx, silos, cfg)
		if e1 == nil || e2 == nil || e3 == nil {
			t.Error(path, e1, e2, e3)
		}
	}
}

func TestHugeSchemas(t *testing.T) {
	ctx := context.Background()
	const path = pIndexer + "/schema"
	get := func(body string) (l []Definition, err error, used int) {
		cfg := answers(t, map[string]string{path: body})
		used = memory(func() { l, err = Definitions(ctx, cfg) })
		return l, err, used
	}
	def := func(name, more string) string {
		return fmt.Sprintf(`{"definitionName":%q,"name":%q,"implementation":"Cardigann","protocol":"torrent","privacy":"private","indexerUrls":["https://a.test/"]%s}`, name, name, more)
	}
	for name, body := range map[string]string{
		"too long":     repeat("{}", maxSchema/3+2),
		"too many":     repeat(def("x", ""), maxDefinitions+1),
		"tiny records": repeat("{}", 20<<20/3),
	} {
		if l, err, used := get(body); err == nil || err.Error() != "Prowlarr's answer is too large" || len(l) > 0 || used > 400 {
			t.Error(name, len(l), err, used)
		}
	}
	for _, body := range []string{"{}", "", `["x"]`, `[{"name":"a"}`, "[{]"} {
		if _, err, _ := get(body); err == nil {
			t.Errorf("took %q", body)
		}
	}
	// One that is far too large is left out, and the others can still be used.
	body := "[" + def("good", "") + "," + def("values", `,"fields":`+repeat("{}", maxDefinition/4)) + "," + def("bytes", `,"x":"`+strings.Repeat("x", maxDefinition)+`"`) + "]"
	if l, err, used := get(body); err != nil || len(l) != 1 || l[0].ID != "good" || used > 150 {
		t.Error(l, err, used)
	}
	// All of them together have a limit too. A real list is far below it.
	var all []string
	for i := range 800 {
		all = append(all, def(fmt.Sprint("d", i), `,"description":"`+strings.Repeat("x", 300)+`"`))
	}
	if l, err, _ := get("[" + strings.Join(all, ",") + "]"); err != nil || len(l) != 800 {
		t.Error(len(l), err)
	}
	for name, more := range map[string]string{
		"addresses":    `"indexerUrls":[` + strings.TrimSuffix(strings.Repeat(`"https://`+strings.Repeat("x", 300)+`.test/",`, maxURLs), ",") + `]`,
		"descriptions": `"description":"` + strings.Repeat("x", 5000) + `"`,
	} {
		n := min(maxDefinitions, 30<<20/(len(more)+200))
		all = nil
		for i := range n {
			all = append(all, fmt.Sprintf(`{"definitionName":"d%d","name":"D","implementation":"Cardigann","protocol":"torrent","privacy":"private",%s}`, i, more))
		}
		if l, err, _ := get("[" + strings.Join(all, ",") + "]"); err == nil || err.Error() != "Prowlarr's answer is too large" {
			t.Error(name, n, len(l), err)
		}
	}
	// Odd addresses are left out.
	b, _ := json.Marshal([]obj{{"definitionName": "a", "name": "A", "implementation": "Cardigann", "protocol": "torrent", "privacy": "private", "indexerUrls": []string{
		" https://a.test/ ", "HTTP://b.test:8080/x/~y_(z)?q=1#f", "http://[::1]/", "ftp://a.test/", "//a.test/", "a.test", "", "https://", "https://a.test/<", "https://a.test/>",
		"https://a.test/?a&b", "https://a.test/\u0001x", "https://a.test/\nx", "https://a.test/ x", `https://a.test/\"`, `https://a.test\x`, "https://a.test/\u2028x", "javascript:alert(1)//https://a.test/"}}})
	if l, err, _ := get(string(b)); err != nil || !slices.Equal(l[0].URLs, []string{"https://a.test/", "HTTP://b.test:8080/x/~y_(z)?q=1#f", "http://[::1]/"}) {
		t.Errorf("%q %v", l[0].URLs, err)
	}
	// Texts are cut, and so is the number of addresses.
	long := strings.Repeat("y", 100_000)
	b, _ = json.Marshal([]obj{{"definitionName": "a/" + long, "name": long, "implementation": "Cardigann", "protocol": "torrent", "privacy": "private", "language": long,
		"description": long, "indexerUrls": append(strings.Split(strings.Repeat("https://a.test/ ", 500), " "), "https://"+long)}})
	l, err, _ := get(string(b))
	if err != nil || len(l) != 1 {
		t.Fatal(len(l), err)
	}
	d := l[0]
	if len(d.ID) > 110 || !idRe.MatchString(d.ID) || len(d.Name) > maxText+3 || len(d.Language) > 50 || len(d.Description) > 1000 || len(d.URLs) != maxURLs {
		t.Error(len(d.ID), len(d.Name), len(d.Language), len(d.Description), len(d.URLs))
	}
}

// What goes to the page and into the events is short.
func TestTextsAreCut(t *testing.T) {
	long := strings.Repeat("é", 50_000)
	w := trackerWorld(t)
	ix := w.indexers()[0]
	ix["name"], ix["definitionName"] = long, long
	ix.setField("baseUrl", "https://"+strings.Repeat("y", 50_000)+".test/")
	w.p.lists[pProxy] = append(w.p.lists[pProxy], obj{"id": 9, "name": long, "implementation": "Http", "tags": []any{1}})
	w.p.lists[pClient] = []obj{{"id": 1, "name": long, "enable": true, "protocol": "torrent"}}
	ctx := context.Background()
	l, err := Trackers(ctx, w.s, w.cfg)
	b, _ := json.Marshal(l)
	if err != nil || len(b) > 5000 || len(l[0].Name) < 300 || l[0].Problem == "" {
		t.Error(len(b), err)
	}
	if l, err := Indexers(ctx, w.cfg); err != nil || len(l[0].Name) > 2*maxText || len(l[0].Host) > 2*maxText {
		t.Error(err)
	}
	if b, _ := json.Marshal(w.audit()); len(b) > 20_000 {
		t.Error("findings", len(b))
	}
	c, f := w.sync()
	if b, _ := json.Marshal([]any{c, f}); len(b) > 30_000 || !strings.Contains(string(b), "It was turned off") {
		t.Error("sync", len(b))
	}
	_, err = w.enable("alpha", 1, true)
	if err == nil || len(err.Error()) > 1000 {
		t.Error(err != nil)
	}

	// And there are not too many of them. The last one says so.
	wk := &work{}
	for range maxLines + 50 {
		wk.find("info", "x", "y", false)
		wk.changed("z")
	}
	if n := len(wk.findings); n != maxLines+1 || wk.findings[n-1].Level != "alarm" || len(wk.changes) != maxLines {
		t.Error(n, len(wk.changes))
	}
}

// A list of exceptions that never ends must not keep TIM busy.
func TestHugeBypassFilter(t *testing.T) {
	w := trackerWorld(t)
	var l []string
	for i := range 60_000 {
		l = append(l, fmt.Sprintf("host%d.example.org", i))
	}
	w.p.host["proxyBypassFilter"] = strings.Join(l, ",")
	start := time.Now()
	w.sync()
	if d := time.Since(start); d > 5*time.Second || w.p.host.str("proxyBypassFilter") != "" {
		t.Error(d, len(w.p.host.str("proxyBypassFilter")))
	}
}

// Prowlarr has its own way to be reached. Everything about it goes there, and
// nothing about the apps does.
func TestProwlarrHTTP(t *testing.T) {
	w := trackerWorld(t)
	var seen []string
	w.cfg.ProwlarrHTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.URL.Host)
		return nil, fmt.Errorf("no: %w", ErrNotRunning)
	})}
	ctx := context.Background()
	schemas.forget()
	for name, f := range map[string]func() error{
		"setup":       func() error { _, _, err := Setup(ctx, w.s, w.cfg, wantLogin, false); return err },
		"sync":        func() error { _, _, err := Sync(ctx, w.s, w.cfg); return err },
		"audit":       func() error { _, err := Audit(ctx, w.s, w.cfg); return err },
		"indexers":    func() error { _, err := Indexers(ctx, w.cfg); return err },
		"reachable":   func() error { return Reachable(ctx, w.cfg) },
		"trackers":    func() error { _, err := Trackers(ctx, w.s, w.cfg); return err },
		"definitions": func() error { _, err := Definitions(ctx, w.cfg); return err },
		"fields":      func() error { _, _, err := DefinitionFields(ctx, w.cfg, "timtesta"); return err },
		"fetch":       func() error { return FetchDefinitions(ctx, w.s, w.cfg) },
		"add":         func() error { _, err := AddTracker(ctx, w.s, w.cfg, "alpha", newA); return err },
		"enable":      func() error { _, err := EnableTracker(ctx, w.s, w.cfg, "alpha", 1, true); return err },
		"test":        func() error { return TestTracker(ctx, w.s, w.cfg, "alpha", 1) },
		"remove":      func() error { _, err := RemoveTracker(ctx, w.s, w.cfg, "alpha", 1); return err },
	} {
		seen = nil
		if err := f(); err == nil || err.Error() != "Prowlarr is not running" || len(seen) != 1 {
			t.Error(name, err, seen)
		}
	}
	if len(w.p.calls) > 0 {
		t.Error("asked another way", w.p.calls)
	}
	// The apps are not reached this way.
	w.cfg.ProwlarrHTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.URL.Host)
		return http.DefaultTransport.RoundTrip(r)
	})}
	seen = nil
	w.sync()
	if slices.ContainsFunc(seen, func(h string) bool { return !strings.HasSuffix(w.cfg.Prowlarr.URL, h) }) {
		t.Error("an app was reached through Prowlarr's client", seen)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
