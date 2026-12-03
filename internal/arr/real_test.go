package arr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
)

// realWorld is e2e/run.sh: a real Prowlarr on a network without a way out, where
// every name leads to a trap, and a proxy that plays the trackers.
type realWorld struct {
	t         *testing.T
	trap, mux string
	cfg       Config
	silos     []core.Silo
	p         *Prowlarr
}

func (w *realWorld) http(method, url string) string {
	w.t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func (w *realWorld) mode(user, m string) {
	w.http("POST", w.mux+"/mode?"+url.Values{"user": {user}, "mode": {m}}.Encode())
}

func (w *realWorld) clear() {
	w.http("POST", w.trap+"/clear")
	w.http("POST", w.mux+"/clear")
}

// visits fails if a tracker was looked up or contacted past its silo's proxy,
// and counts how often the silo's proxy was asked for it. Then it starts anew.
func (w *realWorld) visits(what, tracker, user string) int {
	w.t.Helper()
	time.Sleep(3 * time.Second) // things Prowlarr does in the background
	for _, l := range strings.Split(w.http("GET", w.trap+"/log"), "\n") {
		if strings.Contains(l, ".test") || strings.Contains(l, "home.lan") {
			w.t.Errorf("%s: leak: %s", what, l)
		}
	}
	n := 0
	for _, l := range strings.Split(w.http("GET", w.mux+"/log"), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || f[0] == "SITE" && !strings.HasSuffix(f[2], ".test") {
			if len(f) > 3 && f[2] == "indexers.prowlarr.com" && strings.Contains(f[3], "timtest") {
				w.t.Errorf("%s: Prowlarr asked its own site for one tracker by name: %s", what, l)
			}
			continue
		}
		host := f[3]
		if f[0] == "SITE" {
			host = f[2]
		}
		if !strings.HasSuffix(host, ".test") {
			continue
		}
		if f[1] != user || !strings.HasSuffix(host, tracker) {
			w.t.Errorf("%s: wrong proxy login: %s", what, l)
		}
		n++
		w.t.Log("  ", l)
	}
	w.t.Logf("%s: the silo's proxy was asked for the tracker %d times", what, n)
	w.clear()
	return n
}

func (w *realWorld) never(what string) {
	w.t.Helper()
	if n := w.visits(what, "trka.test", "alpha"); n > 0 {
		w.t.Errorf("%s: contacted the tracker %d times", what, n)
	}
}

func (w *realWorld) setup(want Login, done bool) ([]string, SetupState) {
	w.t.Helper()
	start := time.Now()
	c, st, err := Setup(context.Background(), w.silos, w.cfg, want, done)
	w.t.Logf("Setup: %q %+v %v (%s)", c, st, err, time.Since(start).Round(time.Millisecond))
	if err != nil {
		w.t.Fatal(err)
	}
	return c, st
}

func TestRealProwlarr(t *testing.T) {
	base, dir := os.Getenv("TIM_ARR_PROWLARR"), os.Getenv("TIM_ARR_DIR")
	if base == "" || dir == "" {
		t.Skip("run e2e/run.sh")
	}
	settle = 4 * time.Second
	defer func() { settle = 0 }()
	ctx := context.Background()
	key, err := ReadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &realWorld{t: t, trap: os.Getenv("TIM_ARR_TRAP"), mux: os.Getenv("TIM_ARR_MUX"), cfg: Config{Prowlarr: Server{base, key}, GeneralPass: "general-pass"},
		silos: []core.Silo{silo("alpha", "trka.test"), silo("beta", "trkb.test")}}
	w.p = NewProwlarr(base, key, nil)
	time.Sleep(5 * time.Second)
	t.Logf("while Prowlarr started, before Setup:\n%s", w.http("GET", w.trap+"/log"))
	w.clear()

	// --- Setup ---
	want := Login{"tim", "a-password-of-tim-1234"}
	w.mode("general", "403")
	_, st, err := Setup(ctx, w.silos, w.cfg, want, false)
	t.Logf("Setup without a way out: %+v %v", st, err)
	if err == nil || st.DefinitionsDone || !st.LoginSet || !st.OwnLogin {
		t.Error("a failed download of the definitions was not noticed, or the login was not made")
	}
	w.mode("general", "")
	c, st := w.setup(want, false)
	if st != (SetupState{true, true, true}) || len(c) != 1 {
		t.Error(c, st)
	}
	if c, st := w.setup(want, true); st != (SetupState{true, true, true}) || len(c) != 0 {
		t.Error("the second run changed something", c, st)
	}
	var h obj
	if err := w.p.call(ctx, "GET", pHost, nil, &h); err != nil || h.flag("analyticsEnabled") || !h.flag("proxyEnabled") ||
		h.str("authenticationMethod") != "forms" || h.str("authenticationRequired") != "enabled" || h.str("username") != "tim" {
		t.Error(h.str("authenticationMethod"), h.str("authenticationRequired"), h.str("username"), err)
	}
	if k, err := ReadKey(dir); err != nil || k != key {
		t.Error("the API key changed", err)
	}
	// Someone else's login stays.
	for k, v := range map[string]any{"username": "someone", "password": "their-own-password", "passwordConfirmation": "their-own-password"} {
		h[k] = v
	}
	if err := w.p.call(ctx, "PUT", pHost+"/1", h, nil); err != nil {
		t.Fatal(err)
	}
	if c, st := w.setup(want, true); st != (SetupState{true, false, true}) || len(c) != 0 {
		t.Error("another login:", c, st)
	}
	// The same user name with another password is not TIM's login either.
	for k, v := range map[string]any{"username": "tim", "password": "their-own-password", "passwordConfirmation": "their-own-password"} {
		h[k] = v
	}
	if err := w.p.call(ctx, "PUT", pHost+"/1", h, nil); err != nil {
		t.Fatal(err)
	}
	if c, st := w.setup(want, true); st != (SetupState{true, false, true}) || len(c) != 0 {
		t.Error("another password:", c, st)
	}
	w.never("Setup")

	// --- no tracker before the definitions are there ---
	card := NewTracker{Definition: "timtesta", Name: "Card", URL: "https://trka.test/", Fields: map[string]any{"cookie": "good-cookie", "sort": "1", "freeleech": true}}
	var ue *UserError
	if _, err := AddTracker(ctx, w.silos, w.cfg, "alpha", card); !errors.As(err, &ue) {
		t.Error("added without the definitions:", err)
	}
	w.mode("general", "403")
	if err := FetchDefinitions(ctx, w.silos, w.cfg); !errors.As(err, &ue) {
		t.Error("a failed download was not noticed:", err)
	}
	w.mode("general", "")
	if err := FetchDefinitions(ctx, w.silos, w.cfg); err != nil {
		t.Error(err)
	}
	w.cfg.DefinitionsDone = true
	w.never("the definitions")

	// --- what Prowlarr offers ---
	start := time.Now()
	defs, err := Definitions(ctx, w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d definitions in %s", len(defs), time.Since(start).Round(time.Millisecond))
	if b, err := w.p.send(ctx, "GET", pIndexer+"/schema", nil, maxSchema); err == nil {
		raw, err := w.p.records(b)
		most, long := 0, 0
		for _, r := range raw {
			most, long = max(most, values(r)), max(long, len(r))
		}
		t.Logf("the list: %d bytes, %d definitions, the largest has %d bytes, the most values in one are %d (%v)", len(b), len(raw), long, most, err)
	}
	seen := map[string]bool{}
	for _, d := range defs {
		if seen[d.ID] || !idRe.MatchString(d.ID) || d.Privacy == "public" {
			t.Error("bad definition", d.Privacy)
		}
		seen[d.ID] = true
		if _, f, err := DefinitionFields(ctx, w.cfg, d.ID); err != nil || len(f) == 0 {
			t.Error(d.ID, err)
		}
	}
	if !seen["timtesta"] || !seen["timtestb"] || seen["timpublic"] {
		t.Fatal("the test definitions are missing")
	}
	for _, d := range defs {
		if strings.Contains(d.Name, "Torznab") {
			t.Error("Torznab is offered")
		}
	}
	_, fields, _ := DefinitionFields(ctx, w.cfg, "timtesta")
	for _, f := range fields {
		if !f.Advanced {
			t.Logf("  field %+v", f)
		}
	}
	w.never("the list of trackers")

	// --- one silo, with its proxy working and broken in every way ---
	sonarr := os.Getenv("TIM_ARR_SONARR")
	for i, m := range []string{"", "slow", "403", "502", "drop", "+app", "slow+app", "403+app"} {
		what, app := fmt.Sprintf("proxy %q", m), strings.HasSuffix(m, "+app")
		if m = strings.TrimSuffix(m, "+app"); app && sonarr == "" {
			continue
		}
		works := m == "" || m == "slow"
		if app && len(w.cfg.Apps) == 0 {
			skey := os.Getenv("TIM_ARR_KEY")
			w.cfg.Apps = []AppConfig{{"s", "sonarr", "sonarr", sonarr, skey}}
			if err := w.p.call(ctx, "POST", pApp+"?forceSave=true", obj{"name": "Sonarr", "syncLevel": "fullSync", "enable": true, "implementation": "Sonarr",
				"configContract": "SonarrSettings", "tags": []int{}, "fields": []obj{{"name": "prowlarrUrl", "value": "http://prowlarr:9696"},
					{"name": "baseUrl", "value": "http://sonarr:8989"}, {"name": "apiKey", "value": skey}, {"name": "syncCategories", "value": []int{5000, 5040}}}}, nil); err != nil {
				t.Fatal(err)
			}
		}
		inSonarr := func() []obj {
			a := NewApp("sonarr", "sonarr", sonarr, os.Getenv("TIM_ARR_KEY"), nil)
			l, err := a.list(ctx, a.indexerPath())
			if err != nil {
				t.Error(err)
			}
			return l
		}
		w.mode("alpha", m)
		tr, err := AddTracker(ctx, w.silos, w.cfg, "alpha", card)
		if err != nil {
			t.Fatal(what, err)
		}
		if tr.Enabled || tr.Problem != "" || tr.Slug != "alpha" || tr.URL != "https://trka.test/" {
			t.Errorf("%s: %+v", what, tr)
		}
		o, err := w.p.get(ctx, pIndexer, tr.ID)
		if err != nil || o.flag("enable") || len(o.ints("tags")) != 1 || o.field("cookie") != "good-cookie" || toInt(o.field("sort")) != 1 || o.field("freeleech") != true {
			t.Error(what, err, o.flag("enable"), o.ints("tags"), o.field("sort"), o.field("freeleech"))
		}
		w.never("adding, " + what)
		if i == 0 {
			if _, err := AddTracker(ctx, w.silos, w.cfg, "alpha", card); !errors.As(err, &ue) {
				t.Error("the same name twice:", err)
			}
			if err := TestTracker(ctx, w.silos, w.cfg, "alpha", tr.ID); !errors.As(err, &ue) {
				t.Error("tested one that is not in the silo:", err)
			}
			if _, err := EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, true); !errors.As(err, &ue) {
				t.Error("enabled one that is not in the silo:", err)
			}
			w.silos[0].Indexers = []int{tr.ID}
			if _, err := RemoveTracker(ctx, w.silos, w.cfg, "beta", tr.ID); !errors.As(err, &ue) {
				t.Error("removed another silo's:", err)
			}
			w.never("refusing")
		}
		w.silos[0].Indexers = []int{tr.ID}
		if _, f, err := Sync(ctx, w.silos, w.cfg); err != nil || len(alarms(f)) > 0 {
			t.Error(what, err, alarms(f))
		}
		w.never("Sync, " + what)
		if app {
			t.Logf("  in Sonarr while it is off: %d", len(inSonarr()))
		}
		on, err := EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, true)
		if err != nil || !on.Enabled || on.Problem != "" {
			t.Errorf("%s: %+v %v", what, on, err)
		}
		if app {
			l := inSonarr()
			t.Logf("  in Sonarr after turning it on: %d", len(l))
			for _, x := range l {
				if x.num("downloadClientId") == 0 {
					t.Error(what, "it has no fixed client in Sonarr")
				}
			}
			if works && len(l) != 1 {
				t.Error(what, "it is not in Sonarr")
			}
			w.visits("enabling, "+what, "trka.test", "alpha") // Sonarr tries a new indexer
		} else {
			w.never("enabling, " + what)
		}
		// Nothing is left for Sync to do.
		if ch, f, err := Sync(ctx, w.silos, w.cfg); err != nil || len(ch) > 0 || len(alarms(f)) > 0 {
			t.Error(what, "Sync after it:", ch, alarms(f), err)
		}
		w.visits("Sync after it", "trka.test", "alpha")
		start := time.Now()
		err = TestTracker(ctx, w.silos, w.cfg, "alpha", tr.ID)
		t.Logf("%s: test: %v (%s)", what, err, time.Since(start).Round(time.Millisecond))
		if n := w.visits("testing, "+what, "trka.test", "alpha"); works != (err == nil) || works && n == 0 || err != nil && !errors.As(err, &ue) {
			t.Error(what, err, n)
		}
		if _, err := EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, false); err != nil {
			t.Error(what, err)
		}
		w.visits("turning off, "+what, "trka.test", "alpha")
		if removed, err := RemoveTracker(ctx, w.silos, w.cfg, "alpha", tr.ID); err != nil || !removed {
			t.Error(what, removed, err)
		}
		if removed, err := RemoveTracker(ctx, w.silos, w.cfg, "alpha", tr.ID); err != nil || removed {
			t.Error("removing twice:", removed, err)
		}
		w.silos[0].Indexers = nil
		if l, err := Trackers(ctx, w.silos, w.cfg); err != nil || len(l) != 0 {
			t.Error(what, l, err)
		}
		w.never("removing, " + what)
	}
	w.mode("alpha", "")

	// --- what AddTracker refuses ---
	for name, in := range map[string]NewTracker{
		"another site":    {"timtesta", "X", "https://elsewhere.test/", nil},
		"another silo":    {"timtestb", "X", "https://trkb.test/", nil},
		"http":            {"timtesta", "X", "http://trka.test/", nil},
		"unknown address": {"timtesta", "X", "https://new.trka.test/", nil},
		"public":          {"timpublic", "X", "https://pub.test/", nil},
		"Torznab":         {"Torznab", "X", "https://trka.test/", nil},
		"second address":  {"timtesta", "X", "https://trka.test/", map[string]any{"username": "https://elsewhere.test/api"}},
		"another field":   {"timtesta", "X", "https://trka.test/", map[string]any{"baseUrl": "https://elsewhere.test/"}},
	} {
		tr, err := AddTracker(ctx, w.silos, w.cfg, "alpha", in)
		t.Logf("%s: %v", name, err)
		if !errors.As(err, &ue) {
			t.Error(name, tr, err)
		}
	}
	w.never("refusing")

	// --- a tracker that became unsafe ---
	tr, err := AddTracker(ctx, w.silos, w.cfg, "alpha", card)
	if err != nil {
		t.Fatal(err)
	}
	w.silos[0].Indexers = []int{tr.ID}
	for name, change := range map[string]func(o obj){
		"no tag":   func(o obj) { o["tags"] = []int{} },
		"redirect": func(o obj) { o["redirect"] = true },
		"address":  func(o obj) { o.setField("baseUrl", "https://elsewhere.test/") },
	} {
		o, _ := w.p.get(ctx, pIndexer, tr.ID)
		good, _ := w.p.get(ctx, pIndexer, tr.ID)
		change(o)
		if err := w.p.put(ctx, pIndexer, o); err != nil {
			t.Log(name, err)
		}
		_, e1 := EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, true)
		e2 := TestTracker(ctx, w.silos, w.cfg, "alpha", tr.ID)
		t.Logf("%s: %v / %v", name, e1, e2)
		if e1 == nil || e2 == nil {
			t.Error(name, "was not noticed")
		}
		if o, _ := w.p.get(ctx, pIndexer, tr.ID); o.flag("enable") {
			t.Error(name, "it is on")
		}
		w.never(name)
		if err := w.p.put(ctx, pIndexer, good); err != nil {
			t.Error(err)
		}
	}
	// One that is on and loses its tag is turned off by the next "enable".
	if _, err := EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, true); err != nil {
		t.Error(err)
	}
	w.visits("enabling", "trka.test", "alpha")
	if err := w.p.bulk(ctx, pIndexer, []int{tr.ID}, obj{"tags": []int{}, "applyTags": "replace"}); err != nil {
		t.Fatal(err)
	}
	if l, _ := Trackers(ctx, w.silos, w.cfg); len(l) != 1 || !strings.Contains(l[0].Problem, "tag") {
		t.Error(l)
	}
	_, err = EnableTracker(ctx, w.silos, w.cfg, "alpha", tr.ID, true)
	if o, _ := w.p.get(ctx, pIndexer, tr.ID); err == nil || o.flag("enable") {
		t.Error("still on", err)
	}
	w.never("the tag is gone")
	if _, err := RemoveTracker(ctx, w.silos, w.cfg, "alpha", tr.ID); err != nil {
		t.Error(err)
	}
	if l, _ := w.p.Indexers(ctx); slices.ContainsFunc(l, func(Indexer) bool { return true }) {
		t.Error("something is left", l)
	}
}
