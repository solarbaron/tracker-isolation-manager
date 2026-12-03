package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const passkey = "PASSKEY-of-mine"

// trackerWorld is a Prowlarr that Sync has set up, with its list of trackers.
func trackerWorld(t *testing.T) *world {
	w := newWorld(t)
	loadJSON(t, "prowlarr-schema.json", &w.p.schema)
	w.p.lists["/api/v1/appprofile"] = []obj{{"id": 4, "name": "b"}, {"id": 2, "name": "a"}}
	w.p.host["authenticationMethod"] = "forms"
	w.cfg.DefinitionsDone = true
	w.sync()
	w.p.calls = nil
	return w
}

var newA = NewTracker{Definition: "timtesta", Name: " My tracker ", URL: "https://trka.test/",
	Fields: map[string]any{"cookie": " " + passkey + " ", "freeleech": true, "sort": "1", "baseSettings.queryLimit": "20", "username": ""}}

func (w *world) add(slug string, in NewTracker) (Tracker, error) {
	w.t.Helper()
	tr, err := AddTracker(context.Background(), w.s, w.cfg, slug, in)
	w.noSecrets(tr, err)
	return tr, err
}

func (w *world) indexers() []obj { return w.p.lists[pIndexer] }

// user: the error is one a person can fix, with this text in it.
func (w *world) user(err error, text string) {
	w.t.Helper()
	var ue *UserError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), text) {
		w.t.Errorf("want a UserError with %q, got %v", text, err)
	}
	w.noSecrets(err)
}

func TestDefinitions(t *testing.T) {
	w := trackerWorld(t)
	l, err := Definitions(context.Background(), w.cfg)
	if err != nil || len(l) != 2 || l[0].ID != "timtesta" || l[1].ID != "timtestb" || l[1].Privacy != "semiPrivate" {
		t.Fatal("public and Torznab trackers must not be offered:", l, err)
	}
	if want := []string{"https://trka.test/", "https://www.trka.test/", "http://trka.test/", "https://elsewhere.test/"}; !slices.Equal(l[0].URLs, want) ||
		l[0].Name != "Tim Test A" || l[0].Language != "en-US" || l[0].Description != "Tim Test A is a test" {
		t.Error(l[0])
	}
	l[0].URLs[0] = "changed"
	if l, _ := Definitions(context.Background(), w.cfg); l[0].URLs[0] != "https://trka.test/" {
		t.Error("the kept list can be changed from outside")
	}
	_, f, err := DefinitionFields(context.Background(), w.cfg, "timtesta")
	if err != nil {
		t.Fatal(err)
	}
	var first []string
	for _, x := range f {
		if x.Name == "baseUrl" || x.Name == "definitionFile" {
			t.Error("shows", x.Name)
		}
		if x.Secret && (x.Type != "password" || x.Value != nil) {
			t.Error(x)
		}
		if !x.Advanced {
			first = append(first, x.Name+" "+x.Type+" "+text(x.Value))
		}
		if x.Type == "select" && len(x.Options) == 0 || x.Options == nil {
			t.Error("no choices", x)
		}
	}
	if len(first) != 7 || !slices.Equal(first[:3], []string{"username text ", "password password null", "cookie password null"}) ||
		!strings.HasPrefix(first[3], "info_cookie info Login to this tracker") || !slices.Equal(first[4:], []string{"freeleech checkbox false", "sort select 0", "info_tpp info Set Torrents per page: to 100."}) {
		t.Errorf("%q", first)
	}
	if strings.Contains(first[3], "<") {
		t.Error("HTML left", first[3])
	}
	_, _, err = DefinitionFields(context.Background(), w.cfg, "timpublic")
	w.user(err, "does not know")
}

// Two Prowlarrs never share a list, and a failed read is not kept.
func TestDefinitionsCache(t *testing.T) {
	w, w2 := trackerWorld(t), trackerWorld(t)
	w2.p.schema = w2.p.schema[1:2]
	ctx := context.Background()
	if l, _ := Definitions(ctx, w.cfg); len(l) != 2 {
		t.Error(len(l))
	}
	if l, _ := Definitions(ctx, w2.cfg); len(l) != 1 {
		t.Error("the list of another Prowlarr")
	}
	bad := w.cfg
	bad.Prowlarr.Key = "wrong"
	if l, err := Definitions(ctx, bad); err == nil || len(l) > 0 {
		t.Error("answered for a wrong key", err)
	}
	if l, err := Definitions(ctx, w.cfg); err != nil || len(l) != 2 {
		t.Error(len(l), err)
	}
	schemas.at = time.Now().Add(-schemaAge)
	w.p.schema = w.p.schema[1:]
	if l, _ := Definitions(ctx, w.cfg); len(l) != 1 {
		t.Error("kept too long")
	}
	// Waiting for someone else's read can be given up.
	schemas.turn <- struct{}{}
	defer func() { <-schemas.turn }()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Definitions(gone, w.cfg); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestSchemaFields(t *testing.T) {
	field := func(name, kind, more string) string {
		return fmt.Sprintf(`{"name":%q,"type":%q,"label":"L <b>x</b>"%s}`, name, kind, more)
	}
	raw := `{"implementation":"Own","protocol":"torrent","privacy":"private","name":"X","definitionName":"Odd name+/","indexerUrls":["https://a.test/"],"fields":[` + strings.Join([]string{
		field("apiKey", "textbox", `,"privacy":"apiKey","value":"old"`), field("mamId", "textbox", ""), field("2facode", "textbox", ""), field("email", "textbox", `,"privacy":"userName","value":"a"`),
		field("shown", "textbox", `,"hidden":"visible"`), field("gone", "textbox", `,"hidden":"hidden"`), field("kinds", "select", `,"value":[1],"selectOptions":[{"value":1,"name":"a"}]`),
		field("ask", "select", `,"selectOptionsProviderAction":"x"`), field("puzzle", "cardigannCaptcha", ""), field("n", "number", `,"value":3,"unit":"days","helpText":"How long"`),
		field("baseUrl", "textbox", ""), field("definitionFile", "textbox", ""), field("uid", "textbox", `,"privacy":"apiKey"`),
	}, ",") + `]}`
	l, err := parseSchemas([]json.RawMessage{json.RawMessage(raw), json.RawMessage(strings.Replace(raw, "Odd name+/", "odd name+/", 1))})
	if err != nil || len(l) != 2 || l[0].ID == l[1].ID || !idRe.MatchString(l[0].ID) || !idRe.MatchString(l[1].ID) || l[0].fixed {
		t.Fatal(l, err)
	}
	ix, _ := l[0].record()
	got := map[string]Field{}
	for _, f := range l[0].fields(ix) {
		got[f.Name] = f
	}
	for _, n := range []string{"apiKey", "mamId", "2facode", "uid"} {
		if f := got[n]; !f.Secret || f.Type != "password" || f.Value != nil {
			t.Error(n, f)
		}
	}
	if f := got["email"]; f.Secret || f.Value != "a" || f.Label != "L x" {
		t.Error(f)
	}
	if f := got["puzzle"]; f.Type != "info" || f.Value != captchaNote {
		t.Error(f)
	}
	if f := got["n"]; f.Help != "How long Unit: days." || text(f.Value) != "3" {
		t.Error(f)
	}
	// Two with the same id in Prowlarr.
	plainID := strings.Replace(raw, "Odd name+/", "same", 1)
	l, err = parseSchemas([]json.RawMessage{json.RawMessage(plainID), json.RawMessage(strings.Replace(plainID, `"name":"X"`, `"name":"Y"`, 1))})
	if err != nil || len(l) != 2 || l[0].ID == l[1].ID || !strings.HasPrefix(l[0].ID, "same-") {
		t.Error(l, err)
	}
	if len(got) != 8 {
		t.Error("hidden ones, several choices and unknown choices must stay out", got)
	}
}

func TestAddTracker(t *testing.T) {
	w := trackerWorld(t)
	made := obj(nil)
	w.p.onCreate = func(o obj) { made = mask(o) }
	tr, err := w.add("alpha", newA)
	if err != nil {
		t.Fatal(err)
	}
	if tr != (Tracker{ID: 3, Name: "My tracker", Slug: "alpha", Definition: "timtesta", URL: "https://trka.test/"}) {
		t.Errorf("%+v", tr)
	}
	// It is off and has its tag from its first moment.
	tag := w.p.lists[pTag][0].id()
	if made.flag("enable") || made.flag("redirect") || !slices.Equal(made.ints("tags"), []int{tag}) || made.num("appProfileId") != 2 {
		t.Error(made)
	}
	if made.fieldStr("baseUrl") != "https://trka.test/" || made.fieldStr("definitionFile") != "timtesta" || made.fieldStr("cookie") != passkey ||
		made.field("freeleech") != true || toInt(made.field("sort")) != 1 || toInt(made.field("baseSettings.queryLimit")) != 20 || made.field("username") != nil {
		t.Error(made["fields"])
	}
	// Nothing but the new record was written, and nobody was tested.
	if !slices.Equal(w.p.calls, []string{"POST " + pIndexer}) {
		t.Error(w.p.calls)
	}
	_, err = w.add("alpha", NewTracker{"timtesta", "MY TRACKER", "https://trka.test/", nil})
	w.user(err, "already has a tracker named")
}

// A silo that Prowlarr does not know yet gets its tag and proxy first.
func TestAddTrackerPreparesTheSilo(t *testing.T) {
	w := trackerWorld(t)
	w.s = append(w.s, silo("gamma", "elsewhere.test"))
	on := false
	w.p.onCreate = func(o obj) {
		wk, _ := newWork(w.s, w.cfg)
		wk.ps = &prowlState{tags: map[string]int{}, proxies: w.p.lists[pProxy]}
		for _, x := range w.p.lists[pTag] {
			wk.ps.tags[x.str("label")] = x.id()
		}
		on = o["name"] == "Tim Test A" && wk.proxyWrong(&w.s[2]) == ""
	}
	tr, err := w.add("gamma", NewTracker{"timtesta", "", "https://elsewhere.test/", nil})
	if err != nil || tr.Slug != "gamma" || !on {
		t.Fatal(tr, err, on)
	}
	for _, ix := range w.indexers()[:2] {
		if !ix.flag("enable") {
			t.Error(ix.str("name"), "was left off")
		}
	}
	// And if that fails, nothing is added.
	w = trackerWorld(t)
	w.s = append(w.s, silo("gamma", "elsewhere.test"))
	w.p.failPut = pProxy
	if _, err := w.add("gamma", NewTracker{"timtesta", "", "https://elsewhere.test/", nil}); err == nil || len(w.indexers()) != 2 {
		t.Error(err, len(w.indexers()))
	}
}

func TestAddTrackerRefuses(t *testing.T) {
	const ok = "https://trka.test/"
	for name, c := range map[string]struct {
		slug string
		in   NewTracker
		text string
	}{
		"unknown silo":       {"nobody", NewTracker{"timtesta", "X", ok, nil}, "no silo"},
		"unknown definition": {"alpha", NewTracker{"nothing", "X", ok, nil}, "does not know"},
		"public":             {"alpha", NewTracker{"timpublic", "X", "https://pub.test/", nil}, "does not know"},
		"Torznab":            {"alpha", NewTracker{"Torznab", "X", ok, nil}, "does not know"},
		"another site":       {"alpha", NewTracker{"timtesta", "X", "https://elsewhere.test/", nil}, "not one of the domains"},
		"another silo":       {"alpha", NewTracker{"timtestb", "X", "https://trkb.test/", nil}, "not one of the domains"},
		"looks alike":        {"alpha", NewTracker{"timtesta", "X", "https://eviltrka.test/", nil}, "not one of the domains"},
		"http":               {"alpha", NewTracker{"timtesta", "X", "http://trka.test/", nil}, "https"},
		"no address":         {"alpha", NewTracker{"timtesta", "X", "", nil}, "must look like"},
		"login in it":        {"alpha", NewTracker{"timtesta", "X", "https://u:p@trka.test/", nil}, "must look like"},
		"unknown address":    {"alpha", NewTracker{"timtesta", "X", "https://new.trka.test/", nil}, "Choose one of the addresses"},
		"name":               {"alpha", NewTracker{"timtesta", "a\nb", ok, nil}, "name"},
		"long name":          {"alpha", NewTracker{"timtesta", strings.Repeat("x", 101), ok, nil}, "name"},
		"address as a field": {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"baseUrl": "https://elsewhere.test/"}}, "no setting called"},
		"file as a field":    {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"definitionFile": "timtestb"}}, "no setting called"},
		"second address":     {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"username": " HTTPS://elsewhere.test/api"}}, "not one of the domains"},
		"not a choice":       {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"sort": 7}}, "not possible"},
		"not a number":       {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"baseSettings.queryLimit": "many"}}, "must be a number"},
		"not yes or no":      {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"freeleech": "yes"}}, "not possible"},
		"odd text":           {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"cookie": "a\r\nb"}}, "odd characters"},
		"long text":          {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"cookie": strings.Repeat("x", valueMax+1)}}, "too long"},
		"not a text":         {"alpha", NewTracker{"timtesta", "X", ok, map[string]any{"cookie": []any{"x"}}}, "odd characters"},
	} {
		t.Run(name, func(t *testing.T) {
			w := trackerWorld(t)
			_, err := w.add(c.slug, c.in)
			w.user(err, c.text)
			if len(w.p.calls) > 0 {
				t.Error("changed something", w.p.calls)
			}
		})
	}
	// Plain http only where a test silo allows it.
	w := trackerWorld(t)
	w.s[0].Spec.AllowHTTP = true
	if _, err := w.add("alpha", NewTracker{"timtesta", "X", "http://trka.test/", nil}); err != nil {
		t.Error(err)
	}
	w.s[0].ProxyPass = ""
	if _, err := w.add("alpha", newA); err == nil {
		t.Error("added without a proxy password")
	}
}

// What Prowlarr really has counts. A record that is not right is removed again.
func TestAddTrackerReadsBack(t *testing.T) {
	for name, change := range map[string]func(w *world, o obj){
		"on":         func(_ *world, o obj) { o["enable"] = true },
		"no tag":     func(_ *world, o obj) { o["tags"] = []any{} },
		"two tags":   func(_ *world, o obj) { o["tags"] = []any{1, 2} },
		"redirect":   func(_ *world, o obj) { o["redirect"] = true },
		"address":    func(_ *world, o obj) { o.setField("baseUrl", "https://www.trka.test/") },
		"other site": func(_ *world, o obj) { o.setField("baseUrl", "https://elsewhere.test/") },
		"kind":       func(_ *world, o obj) { o["implementation"] = "Torznab" },
		"proxy gone": func(w *world, _ obj) { w.p.lists[pProxy] = w.p.lists[pProxy][1:] },
		"foreign proxy": func(w *world, _ obj) {
			w.p.lists[pProxy] = append(w.p.lists[pProxy], obj{"id": 9, "name": "flare", "implementation": "FlareSolverr", "tags": []any{1}})
		},
	} {
		w := trackerWorld(t)
		w.p.onCreate = func(o obj) { change(w, o) }
		_, err := w.add("alpha", newA)
		if err == nil || len(w.indexers()) != 2 || w.p.calls[len(w.p.calls)-1] != "DELETE "+pIndexer+"/3" {
			t.Error(name, err, w.p.calls)
		}
	}
}

// A number that another silo lists from an earlier Prowlarr is dead: this Prowlarr
// did not have it a moment ago. It must not get in the way.
func TestAddTrackerOldNumber(t *testing.T) {
	w := trackerWorld(t)
	w.s[1].Indexers = []int{2, 3}
	tr, err := w.add("alpha", newA)
	if err != nil || tr.ID != 3 || tr.Slug != "alpha" || tr.Problem != "" {
		t.Error(tr, err)
	}
	if len(w.indexers()) != 3 || !slices.Equal(w.s[1].Indexers, []int{2, 3}) {
		t.Error("the caller's silos changed, or it was removed", w.s[1].Indexers)
	}
	// A number that Prowlarr had before is never taken for the new one.
	for _, silo := range []int{0, 1} {
		w := trackerWorld(t)
		w.p.lists[pIndexer] = append(w.p.lists[pIndexer], obj{"id": 7, "name": "old", "implementation": "Cardigann", "tags": []any{1}})
		w.s[silo].Indexers = append(w.s[silo].Indexers, 7)
		w.p.onCreate = func(o obj) { o["id"] = 7 }
		_, err := w.add("alpha", newA)
		if err == nil || slices.ContainsFunc(w.p.calls, func(c string) bool { return strings.HasPrefix(c, "DELETE") }) {
			t.Error(err, w.p.calls)
		}
	}
	w = trackerWorld(t)
	w.p.onCreate = func(o obj) { o["id"] = -5 }
	if _, err := w.add("alpha", newA); err == nil {
		t.Error("took a number that cannot be")
	}
}

// Until every definition is there, Prowlarr would ask its makers for the tracker by
// name, from the home address.
func TestAddTrackerNeedsDefinitions(t *testing.T) {
	w := trackerWorld(t)
	w.cfg.DefinitionsDone = false
	_, err := w.add("alpha", newA)
	w.user(err, "has not downloaded its list of trackers yet")
	if len(w.p.calls) > 0 {
		t.Error("changed something", w.p.calls)
	}
	w.p.noUpdate = true
	err = FetchDefinitions(context.Background(), w.s, w.cfg)
	w.user(err, "has not downloaded its list of trackers yet")
	w.p.noUpdate, w.p.calls = false, nil
	if err := FetchDefinitions(context.Background(), w.s, w.cfg); err != nil || !slices.Equal(w.p.calls, []string{"POST " + pCommand}) {
		t.Error(err, w.p.calls)
	}
	// It is only fetched through the general proxy.
	w.p.host["proxyEnabled"], w.p.calls = false, nil
	if err := FetchDefinitions(context.Background(), w.s, w.cfg); err != nil || !slices.Equal(w.p.calls, []string{"PUT " + pHost + "/1", "POST " + pCommand}) || !w.p.host.flag("proxyEnabled") {
		t.Error(err, w.p.calls)
	}
	w.p.host["proxyEnabled"], w.p.calls, w.p.failHost = false, nil, true
	if err := FetchDefinitions(context.Background(), w.s, w.cfg); err == nil || slices.Contains(w.p.calls, "POST "+pCommand) {
		t.Error(err, w.p.calls)
	}
	w.cfg.GeneralPass = ""
	if err := FetchDefinitions(context.Background(), w.s, w.cfg); err == nil {
		t.Error("ran without a password")
	}
}

// If the answer gets lost, the record is found and removed. Nothing else is.
func TestAddTrackerLostAnswer(t *testing.T) {
	w := trackerWorld(t)
	w.p.dropCreate = true
	if _, err := w.add("alpha", newA); err == nil || len(w.indexers()) != 2 {
		t.Error(err, len(w.indexers()))
	}
	// The same if it was saved, but the answer is an error, perhaps from a web server in
	// between. After that it can be added again.
	for _, code := range []int{302, 307, 405, 409, 413, 429, 500, 502, 503, 504} {
		w = trackerWorld(t)
		w.p.createCode = code
		if _, err := w.add("alpha", newA); err == nil || len(w.indexers()) != 2 || w.p.calls[len(w.p.calls)-1] != "DELETE "+pIndexer+"/3" {
			t.Error(code, err, w.p.calls)
		}
		w.p.createCode = 0
		if tr, err := w.add("alpha", newA); err != nil || tr.Enabled || len(w.indexers()) != 3 {
			t.Error(code, err)
		}
	}
	// After a clear "no" nothing is looked for.
	for _, code := range []int{400, 401, 403, 404} {
		w = trackerWorld(t)
		w.p.createCode = code
		if _, err := w.add("alpha", newA); err == nil || !slices.Equal(w.p.calls, []string{"POST " + pIndexer}) {
			t.Error(code, err, w.p.calls)
		}
	}
	// A plain "no" leaves nothing behind, so nothing is removed. Prowlarr's own
	// words are shown without what the person typed in.
	w = trackerWorld(t)
	w.p.refuse = "The cookie " + passkey + " or the address https://trka.test/?passkey=1 is wrong"
	_, err := w.add("alpha", newA)
	w.user(err, "Prowlarr did not accept it: The cookie (hidden)")
	if strings.Contains(err.Error(), "trka") || !slices.Equal(w.p.calls, []string{"POST " + pIndexer}) {
		t.Error(err, w.p.calls)
	}
}

func TestTrackers(t *testing.T) {
	w := trackerWorld(t)
	w.s[1].Indexers = nil
	w.indexers()[0].setField("baseUrl", "https://trka.test/abcdefabcdefabcdefabcdef/?passkey=1")
	l, err := Trackers(context.Background(), w.s, w.cfg)
	w.noSecrets(l)
	if err != nil || len(l) != 2 || l[0] != (Tracker{ID: 1, Name: "Trk A2", Slug: "alpha", Definition: l[0].Definition, URL: "https://trka.test/", Enabled: true}) {
		t.Errorf("%+v %v", l, err)
	}
	if l[1].Slug != "" || !strings.Contains(l[1].Problem, "belongs to no silo") || !l[1].Enabled {
		t.Errorf("%+v", l[1])
	}
	for name, change := range map[string]func(o obj){
		"Redirect": func(o obj) { o["redirect"] = true }, "tag": func(o obj) { o["tags"] = []any{} },
		"domains": func(o obj) { o.setField("baseUrl", "https://elsewhere.test/") }, "https": func(o obj) { o.setField("baseUrl", "http://trka.test/") },
	} {
		w := trackerWorld(t)
		change(w.indexers()[0])
		if l, err := Trackers(context.Background(), w.s, w.cfg); err != nil || !strings.Contains(l[0].Problem, name) || !strings.HasSuffix(l[0].Problem, ".") {
			t.Error(name, l, err)
		}
	}
	if len(w.p.calls) > 0 {
		t.Error("changed something", w.p.calls)
	}
}

func (w *world) enable(slug string, id int, on bool) (Tracker, error) {
	w.t.Helper()
	tr, err := EnableTracker(context.Background(), w.s, w.cfg, slug, id, on)
	w.noSecrets(tr, err)
	return tr, err
}

func TestEnableTracker(t *testing.T) {
	w := trackerWorld(t)
	tr, err := w.enable("alpha", 1, false)
	if err != nil || tr.Enabled || w.indexers()[0].flag("enable") || !w.indexers()[1].flag("enable") {
		t.Fatal(tr, err)
	}
	// The apps got it meanwhile, without a client.
	w.apps["sonarr"].lists["/api/v3/indexer"][0]["downloadClientId"] = 0
	tr, err = w.enable("alpha", 1, true)
	if err != nil || !tr.Enabled || tr.Problem != "" || !w.indexers()[0].flag("enable") {
		t.Fatal(tr, err)
	}
	if w.apps["sonarr"].lists["/api/v3/indexer"][0].num("downloadClientId") == 0 {
		t.Error("it has no fixed client in Sonarr")
	}
	// Only ever by bulk edit: a full save makes Prowlarr contact the tracker.
	for _, c := range w.p.calls {
		if c != "PUT "+pIndexer+"/bulk" {
			t.Error(c)
		}
	}
	w.p.calls = nil
	if tr, err := w.enable("alpha", 1, true); err != nil || !tr.Enabled || len(w.p.calls) > 0 {
		t.Error("turning on twice", tr, err, w.p.calls)
	}
	for slug, id := range map[string]int{"alpha": 2, "beta": 1, "nobody": 1} {
		_, err := w.enable(slug, id, false)
		w.user(err, pick(slug == "nobody", "no silo", "does not belong"))
	}
	w.s[0].Indexers = []int{1, 77}
	_, err = w.enable("alpha", 77, true)
	w.user(err, "does not have this tracker any more")
	w.s[1].Indexers = []int{1, 2}
	_, err = w.enable("alpha", 1, true)
	w.user(err, "more than one silo")
	w.user(TestTracker(context.Background(), w.s, w.cfg, "alpha", 1), "more than one silo")
	if len(w.p.calls) > 0 {
		t.Error("changed something", w.p.calls)
	}
	// Off is possible from each of the two, and only there.
	for _, slug := range []string{"alpha", "beta"} {
		w.indexers()[0]["enable"] = true
		if tr, err := w.enable(slug, 1, false); err != nil || tr.Enabled || w.indexers()[0].flag("enable") {
			t.Error(slug, tr, err)
		}
	}
	w.s = append(w.s, silo("gamma", "c.test"))
	_, err = w.enable("gamma", 1, false)
	w.user(err, "does not belong")
}

var unsafeChanges = map[string]func(w *world){
	"no tag":        func(w *world) { w.indexers()[0]["tags"] = []any{} },
	"another tag":   func(w *world) { w.indexers()[0]["tags"] = []any{1, 2} },
	"redirect":      func(w *world) { w.indexers()[0]["redirect"] = true },
	"another site":  func(w *world) { w.indexers()[0].setField("baseUrl", "https://elsewhere.test/") },
	"beta's site":   func(w *world) { w.indexers()[0].setField("baseUrl", "https://trkb.test/") },
	"http":          func(w *world) { w.indexers()[0].setField("baseUrl", "http://trka.test/") },
	"proxy gone":    func(w *world) { w.p.lists[pProxy] = w.p.lists[pProxy][1:] },
	"proxy no tag":  func(w *world) { w.p.lists[pProxy][0]["tags"] = []any{} },
	"proxy of beta": func(w *world) { w.p.lists[pProxy][0].setField("username", "beta") },
}

func TestEnableOnlyIfSafe(t *testing.T) {
	changes := map[string]func(w *world){"general proxy": func(w *world) { w.p.host["proxyEnabled"] = false }}
	for n, c := range unsafeChanges {
		changes[n] = c
	}
	for name, change := range changes {
		for _, was := range []bool{false, true} {
			w := trackerWorld(t)
			w.indexers()[0]["enable"] = was
			change(w)
			_, err := w.enable("alpha", 1, true)
			w.user(err, pick(was, "turned off", "stays off"))
			if w.indexers()[0].flag("enable") {
				t.Errorf("%s, was %v: it is on", name, was)
			}
			// Off is always possible.
			if tr, err := w.enable("alpha", 1, false); err != nil || tr.Enabled {
				t.Error(name, err)
			}
		}
	}
}

// It goes off again if it is not safe once it is on.
func TestEnableReadsBack(t *testing.T) {
	w := trackerWorld(t)
	w.indexers()[0]["enable"] = false
	w.p.onWrite = func() {
		if w.indexers()[0].flag("enable") {
			w.indexers()[0]["redirect"] = true
		}
	}
	_, err := w.enable("alpha", 1, true)
	w.user(err, "turned off again")
	if w.indexers()[0].flag("enable") {
		t.Error("still on")
	}
	// Prowlarr that breaks at that moment cannot be trusted with it on.
	w = trackerWorld(t)
	w.indexers()[0]["enable"] = false
	saved := w.p.lists[pTag]
	w.p.onWrite = func() { // the next read of the tags fails
		if w.indexers()[0].flag("enable") {
			delete(w.p.lists, pTag)
		}
	}
	if _, err := w.enable("alpha", 1, true); err == nil || w.indexers()[0].flag("enable") {
		t.Error("on although it could not be checked", err)
	}
	w.p.lists[pTag] = saved
}

func TestTestTracker(t *testing.T) {
	w := trackerWorld(t)
	ctx := context.Background()
	if err := TestTracker(ctx, w.s, w.cfg, "alpha", 1); err != nil {
		t.Fatal(err)
	}
	// Prowlarr picks the proxy by the tags it is sent.
	if len(w.p.tested) != 1 || w.p.tested[0].id() != 1 || len(w.p.tested[0].ints("tags")) != 1 || !slices.Equal(w.p.calls, []string{"POST " + pIndexer + "/test"}) {
		t.Error(w.p.tested, w.p.calls)
	}
	w.p.testSays = "Bad key PASSKEYabcdefabcdefabcdef at https://trka.test/x?passkey=abc"
	err := TestTracker(ctx, w.s, w.cfg, "alpha", 1)
	w.user(err, "The test failed: Bad key (hidden) at (address hidden)")
	w.p.testSays = "Unable to connect to indexer. This is typically caused by DNS/SSL issues."
	w.user(TestTracker(ctx, w.s, w.cfg, "alpha", 1), "could not be reached through its silo.")
	w.user(TestTracker(ctx, w.s, w.cfg, "alpha", 2), "does not belong")
	for name, change := range unsafeChanges {
		w := trackerWorld(t)
		change(w)
		w.user(TestTracker(ctx, w.s, w.cfg, "alpha", 1), "It was not tested.")
		if len(w.p.tested) > 0 {
			t.Error(name, "it was tested")
		}
	}
	// A tracker that does not answer is not an error of Prowlarr.
	w = trackerWorld(t)
	slow := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/test") {
			time.Sleep(300 * time.Millisecond)
			return
		}
		w.p.ServeHTTP(rw, r)
	}))
	defer slow.Close()
	w.cfg.Prowlarr.URL, w.cfg.HTTP = slow.URL, &http.Client{Timeout: 100 * time.Millisecond}
	w.user(TestTracker(ctx, w.s, w.cfg, "alpha", 1), "too long")
}

func TestRemoveTracker(t *testing.T) {
	w := trackerWorld(t)
	ctx := context.Background()
	for slug, id := range map[string]int{"alpha": 2, "beta": 1} {
		_, err := RemoveTracker(ctx, w.s, w.cfg, slug, id)
		w.user(err, "does not belong")
	}
	if len(w.p.calls) > 0 {
		t.Error(w.p.calls)
	}
	for _, want := range []bool{true, false} { // the second time it is gone already
		if removed, err := RemoveTracker(ctx, w.s, w.cfg, "alpha", 1); err != nil || removed != want {
			t.Error(removed, err)
		}
	}
	if l := w.indexers(); len(l) != 1 || l[0].id() != 2 || !slices.Equal(w.p.calls, []string{"DELETE " + pIndexer + "/1"}) {
		t.Error(l, w.p.calls)
	}
}

// A new Prowlarr counts from 1 again, so an old number may lead to a tracker of
// another silo. That one must never be deleted.
func TestRemoveOnlyOwn(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		alpha, beta []int
		site        string // of number 1
		slug        string
		removed     bool
		text        string
	}{
		"own":                         {[]int{1}, nil, "https://trka.test/", "alpha", true, ""},
		"another silo's site":         {[]int{1}, nil, "https://trkb.test/", "alpha", false, ""},
		"another silo lists it too":   {[]int{1}, []int{1}, "https://trkb.test/", "alpha", false, ""},
		"own, but two list it":        {[]int{1}, []int{1}, "https://trka.test/", "alpha", false, "Remove it there first"},
		"nobody's site":               {[]int{1}, nil, "https://elsewhere.test/", "alpha", true, ""},
		"nobody's site, two list it":  {[]int{1}, []int{1}, "https://elsewhere.test/", "beta", false, ""},
		"no site at all, two list it": {[]int{1}, []int{1}, "", "beta", false, ""},
	} {
		w := trackerWorld(t)
		w.s[0].Indexers, w.s[1].Indexers = c.alpha, c.beta
		w.indexers()[0].setField("baseUrl", c.site)
		if c.site == "" {
			w.indexers()[0]["indexerUrls"] = []any{}
		}
		removed, err := RemoveTracker(ctx, w.s, w.cfg, c.slug, 1)
		if c.text != "" {
			w.user(err, c.text)
		} else if err != nil {
			t.Error(name, err)
		}
		if left := w.p.get(pIndexer, 1) != nil; removed != c.removed || left == c.removed {
			t.Errorf("%s: removed %v, still there %v", name, removed, left)
		}
	}
}

// None of the calls changes the silos it is given.
func TestSilosStayAsTheyAre(t *testing.T) {
	w := trackerWorld(t)
	before := fmt.Sprintf("%+v", w.s)
	if _, err := w.add("alpha", newA); err != nil {
		t.Fatal(err)
	}
	w.enable("alpha", 1, false)
	if after := fmt.Sprintf("%+v", w.s); after != before {
		t.Error(after)
	}
}
