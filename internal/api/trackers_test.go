package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/arr"
	"tim/internal/core"
)

func trackerWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	w.want(200, "POST", "/api/silos", input("beta", "b.example.org"))
	return w
}

var newOne = dict{"definition": "seven", "name": "Seven", "url": "https://a.example.org/", "fields": dict{"user": "me"}}

func (w *world) wanted() string {
	w.t.Helper()
	_, l, err := w.loadWanted(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return fmt.Sprint(map[string][]int(l.BySilo))
}

func TestAddTrackerToRunningSilo(t *testing.T) {
	w := trackerWorld(t)
	w.man.phase("alpha", core.Running)
	out := w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	if w.arr.log() != "add alpha, sync, enable alpha 71 true" {
		t.Error(w.arr.log())
	}
	if out["enabled"] != true || out["note"] != "" || out["tracker"].(dict)["enabled"] != true || out["tracker"].(dict)["slug"] != "alpha" || len(out["findings"].([]any)) != 1 {
		t.Error(out)
	}
	if in := w.arr.added[0]; in.Definition != "seven" || in.URL != "https://a.example.org/" || in.Fields["user"] != "me" {
		t.Errorf("%+v", in)
	}
	if x := w.get("alpha"); !slices.Equal(x.Indexers, []int{71}) || len(w.get("beta").Indexers) != 0 {
		t.Error(x.Indexers)
	}
	if w.wanted() != "map[]" {
		t.Error(w.wanted())
	}
	if w.man.called("apply alpha") {
		t.Error("the silo was checked again because of a tracker")
	}
}

// The main promise: it stays off, it is remembered, also by a new TIM, and it is
// turned on once the silo runs.
func TestAddTrackerToStoppedSilo(t *testing.T) {
	w := trackerWorld(t)
	for _, p := range []core.Phase{core.Stopped, core.Starting, core.Checking, core.Blocked, core.Failed} {
		w.man.phase("alpha", p)
		out := w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
		if out["enabled"] != false || out["note"] != "It is turned on when the silo runs." {
			t.Error(p, out)
		}
	}
	w.man.phase("beta", core.Running)
	w.enableWanted(t.Context())
	if strings.Contains(w.arr.log(), "enable") {
		t.Fatal("turned on although the silo does not run:", w.arr.log())
	}
	if w.wanted() != "map[alpha:[71 72 73 74 75]]" {
		t.Error(w.wanted())
	}

	// TIM is restarted: only the database and Prowlarr are left.
	old := w
	w = newWorld(t, func(d *Deps) { d.Store, d.Arr = old.st, old.arr })
	w.st, w.arr = old.st, old.arr
	w.enableWanted(t.Context())
	if strings.Contains(w.arr.log(), "enable") {
		t.Fatal(w.arr.log())
	}
	w.man.phase("alpha", core.Running)
	w.enableWanted(t.Context())
	for _, x := range w.arr.trackers {
		if !x.Enabled {
			t.Errorf("%d is still off", x.ID)
		}
	}
	if w.wanted() != "map[]" {
		t.Error(w.wanted())
	}
	n := len(w.arr.calls)
	w.enableWanted(t.Context())
	if len(w.arr.calls) != n {
		t.Error("it was turned on again and again")
	}
}

func TestTrackerTurnedOffStaysOff(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	// Turned off by hand while it waits. This works without a running silo.
	w.want(200, "POST", "/api/silos/alpha/trackers/71/disable", nil)
	w.man.phase("alpha", core.Running)
	w.enableWanted(t.Context())
	if w.arr.trackers[0].Enabled || w.wanted() != "map[]" {
		t.Error(w.arr.log(), w.wanted())
	}
	// Turned off by hand while the loop waits for its turn.
	w.man.phase("alpha", core.Stopped)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.man.phase("alpha", core.Running)
	w.trk.one.Lock()
	done := make(chan struct{})
	go func() { w.enableWanted(context.Background()); close(done) }()
	time.Sleep(50 * time.Millisecond)
	w.setWanted(t.Context(), "alpha", 72, false) // what "disable" does first
	w.trk.one.Unlock()
	<-done
	if w.arr.trackers[1].Enabled {
		t.Error("the loop turned it on after a person turned it off")
	}
	// If Prowlarr cannot do it now, it still must not come back by itself.
	w.man.phase("alpha", core.Stopped)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.enableErr = errors.New("no answer")
	w.want(502, "POST", "/api/silos/alpha/trackers/73/disable", nil)
	if w.wanted() != "map[]" {
		t.Error(w.wanted())
	}
	// One that a person turned on does not wait any more.
	w.arr.enableErr = nil
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.man.phase("alpha", core.Running)
	if out := w.want(200, "POST", "/api/silos/alpha/trackers/74/enable", nil); out["tracker"].(dict)["enabled"] != true || w.wanted() != "map[]" {
		t.Error(out, w.wanted())
	}
}

func TestWishThatFails(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.man.phase("alpha", core.Running)
	w.arr.enableErr = &arr.UserError{Text: "the proxy is missing"}
	told := func() (n int) {
		for _, e := range w.st.events {
			if e.Level == "warn" && e.Slug == "alpha" && strings.Contains(e.Text, "The proxy is missing.") {
				n++
			}
		}
		return n
	}
	for range 3 {
		w.trk.next = time.Time{}
		w.enableWanted(t.Context())
	}
	if w.wanted() != "map[alpha:[71]]" || told() != 1 {
		t.Error(w.wanted(), told())
	}
	n := len(w.arr.calls)
	w.enableWanted(t.Context())
	if len(w.arr.calls) != n {
		t.Error("no pause after a failure")
	}
	w.arr.enableErr = nil
	w.trk.next = time.Time{}
	w.enableWanted(t.Context())
	if w.wanted() != "map[]" || !w.arr.trackers[0].Enabled {
		t.Error(w.wanted())
	}
	// Gone from Prowlarr, gone from the silo, or a new silo with the old name.
	for name, f := range map[string]func(w *world){
		"gone from Prowlarr": func(w *world) { w.arr.trackers = nil },
		"gone from the silo": func(w *world) {
			x := w.get("alpha")
			x.Indexers = nil
			w.st.PutSilo(context.Background(), x)
		},
		"silo removed": func(w *world) {
			w.want(200, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
			if w.wanted() != "map[]" {
				t.Error("the wish outlived its silo")
			}
			w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
		},
	} {
		w := trackerWorld(t)
		w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
		f(w)
		w.man.phase("alpha", core.Running)
		w.enableWanted(t.Context())
		if strings.Contains(w.arr.log(), "enable") || w.wanted() != "map[]" {
			t.Error(name, w.arr.log(), w.wanted())
		}
	}
}

func TestAddTrackerFails(t *testing.T) {
	const secret = "my-tracker-password"
	body := dict{"definition": "seven", "name": "Seven", "url": "https://a.example.org/", "fields": dict{"pass": secret, "n": 5}}
	for _, c := range []struct {
		name   string
		f      func(w *world)
		status int
		note   string // in the answer's note or error
		log    string
	}{
		{"a mistake", func(w *world) { w.arr.addErr = &arr.UserError{Text: "this address is not in the silo: " + secret} }, 400, "This address is not in the silo", "add alpha"},
		{"Prowlarr is down", func(w *world) { w.arr.addErr = errors.New("no answer " + secret) }, 502, "Prowlarr: no answer", "add alpha"},
		{"sync fails", func(w *world) { w.arr.syncErr = errors.New("broken " + secret) }, 200, "It was added, but it is off. Prowlarr: broken", "add alpha, sync"},
		{"turning on fails", func(w *world) { w.arr.enableErr = &arr.UserError{Text: "its tag is missing " + secret} }, 200, "It was added, but it is off. Its tag is missing", "add alpha, sync, enable alpha 71 true"},
		{"silo stops halfway", func(w *world) {
			w.d.Update = func(ctx context.Context, slug string, f func(*core.Silo) error) error {
				w.man.phase("alpha", core.Blocked)
				x := w.get(slug)
				f(x)
				return w.st.PutSilo(ctx, x)
			}
		}, 200, noteWaiting, "add alpha, sync"},
	} {
		w := trackerWorld(t)
		w.man.phase("alpha", core.Running)
		c.f(w)
		rec := w.do("POST", "/api/silos/alpha/trackers", body)
		var out dict
		json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != c.status || w.arr.log() != c.log || !strings.Contains(fmt.Sprint(out["note"], out["error"]), c.note) {
			t.Errorf("%s: %d %s, %s", c.name, rec.Code, rec.Body, w.arr.log())
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%s: shows what was typed in: %s", c.name, rec.Body)
		}
		if c.status == 200 && (out["enabled"] != false || len(w.get("alpha").Indexers) != 1) {
			t.Errorf("%s: %v", c.name, out)
		}
		if c.status != 200 && len(w.get("alpha").Indexers) != 0 {
			t.Errorf("%s: saved", c.name)
		}
		for _, e := range w.st.events {
			if strings.Contains(e.Text, secret) {
				t.Errorf("%s: event %s", c.name, e.Text)
			}
		}
	}
	// What was typed in is hidden, but a sentence about addresses stays whole.
	ww := trackerWorld(t)
	ww.arr.addErr = &arr.UserError{Text: "The address must start with https://."}
	if e := ww.want(400, "POST", "/api/silos/alpha/trackers", newOne); e["error"] != "The address must start with https://." {
		t.Error(e)
	}
	// The silo cannot be saved: that is not Prowlarr's fault.
	w := trackerWorld(t)
	w.d.Update = func(context.Context, string, func(*core.Silo) error) error { return errors.New("disk full") }
	w.want(500, "POST", "/api/silos/alpha/trackers", newOne)
	if w.arr.log() != "add alpha" {
		t.Error(w.arr.log())
	}
	w = trackerWorld(t)
	for _, bad := range []any{nil, "x", dict{"name": "x"}, dict{"definition": "a\nb"}, dict{"definition": "a", "name": strings.Repeat("x", 61)}, dict{"definition": "a", "name": "n", "url": strings.Repeat("x", 301)}} {
		w.want(400, "POST", "/api/silos/alpha/trackers", bad)
	}
	x := w.get("alpha")
	for i := range maxIndexers {
		x.Indexers = append(x.Indexers, i+1)
	}
	w.st.PutSilo(t.Context(), x)
	w.want(409, "POST", "/api/silos/alpha/trackers", newOne)
	if w.arr.log() != "" {
		t.Error(w.arr.log())
	}
}

func TestTrackerActions(t *testing.T) {
	w := trackerWorld(t)
	w.man.phase("alpha", core.Running)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.calls = nil
	if out := w.want(200, "POST", "/api/silos/alpha/trackers/71/test", nil); out["tracker"].(dict)["id"] != 71.0 || w.arr.log() != "test alpha 71" {
		t.Error(out, w.arr.log())
	}
	if out := w.want(200, "POST", "/api/silos/alpha/trackers/71/disable", nil); out["tracker"].(dict)["enabled"] != false {
		t.Error(out)
	}
	w.arr.testErr = &arr.UserError{Text: "the tracker said: wrong password"}
	if e := w.want(409, "POST", "/api/silos/alpha/trackers/71/test", nil); e["error"] != "The tracker said: wrong password." {
		t.Error(e)
	}
	w.arr.testErr = errors.New("cannot be reached")
	if e := w.want(502, "POST", "/api/silos/alpha/trackers/71/test", nil); e["error"] != "Prowlarr: cannot be reached" {
		t.Error(e)
	}
	// Nothing is asked of Prowlarr for what is not there, or while the silo is off.
	w.arr.calls = nil
	w.want(404, "POST", "/api/silos/alpha/trackers/71/nope", nil)
	for _, id := range []string{"72", "0", "-1", "x", "71x", "99999999999999999999"} {
		for _, a := range []string{"enable", "disable", "test"} {
			w.want(404, "POST", "/api/silos/alpha/trackers/"+id+"/"+a, nil)
		}
		w.want(404, "DELETE", "/api/silos/alpha/trackers/"+id, nil)
	}
	w.want(404, "POST", "/api/silos/beta/trackers/71/disable", nil) // another silo's
	w.want(404, "DELETE", "/api/silos/beta/trackers/71", nil)
	w.want(404, "POST", "/api/silos/nobody/trackers/71/disable", nil)
	w.want(404, "POST", "/api/silos/nobody/trackers", newOne)
	for _, p := range []core.Phase{core.Stopped, core.Starting, core.Checking, core.Blocked, core.Failed} {
		w.man.phase("alpha", p)
		w.want(409, "POST", "/api/silos/alpha/trackers/71/enable", nil)
		w.want(409, "POST", "/api/silos/alpha/trackers/71/test", nil)
	}
	if w.arr.log() != "" {
		t.Error(w.arr.log())
	}
}

func TestRemoveTracker(t *testing.T) {
	w := trackerWorld(t)
	for range 3 {
		w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	}
	w.want(200, "DELETE", "/api/silos/alpha/trackers/71", nil)
	if x := w.get("alpha"); !slices.Equal(x.Indexers, []int{72, 73}) || len(w.arr.trackers) != 2 || w.wanted() != "map[alpha:[72 73]]" {
		t.Error(x.Indexers, w.arr.trackers, w.wanted())
	}
	w.arr.removeErr = errors.New("no answer")
	w.want(502, "DELETE", "/api/silos/alpha/trackers/72", nil)
	if x := w.get("alpha"); !slices.Equal(x.Indexers, []int{72, 73}) {
		t.Error("forgotten although it is still in Prowlarr")
	}
	w.arr.removeErr = nil
	// Removed by hand in Prowlarr.
	w.arr.trackers = slices.DeleteFunc(w.arr.trackers, func(x arr.Tracker) bool { return x.ID == 72 })
	w.arr.calls = nil
	w.want(200, "DELETE", "/api/silos/alpha/trackers/72", nil)
	if x := w.get("alpha"); !slices.Equal(x.Indexers, []int{73}) || w.arr.log() != "" {
		t.Error(x.Indexers, w.arr.log())
	}
}

// A new Prowlarr counts from 1 again, so another silo may still list the number of
// a new tracker. It is never in two silos, not even for a moment.
func TestNewTrackerWithAnOldNumber(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos", input("gamma", "c.example.org"))
	for _, slug := range []string{"beta", "gamma"} {
		x := w.get(slug)
		x.Indexers = []int{5, 71, 6}
		w.st.PutSilo(t.Context(), x)
	}
	w.setWanted(t.Context(), "beta", 71, true)
	w.setWanted(t.Context(), "beta", 5, true)
	var order []string
	update := w.d.Update
	w.d.Update = func(ctx context.Context, slug string, f func(*core.Silo) error) error {
		err := update(ctx, slug, f)
		order = append(order, slug)
		all, _ := w.st.ListSilos(ctx)
		n := 0
		for _, x := range all {
			if slices.Contains(x.Indexers, 71) {
				n++
			}
		}
		if n > 1 && slices.Contains(w.get("alpha").Indexers, 71) {
			t.Error("the new number is in more than one silo")
		}
		return err
	}
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	if len(order) != 3 || order[2] != "alpha" {
		t.Error(order)
	}
	for slug, want := range map[string][]int{"alpha": {71}, "beta": {5, 6}, "gamma": {5, 6}} {
		if x := w.get(slug); !slices.Equal(x.Indexers, want) {
			t.Error(slug, x.Indexers)
		}
	}
	if w.wanted() != "map[alpha:[71] beta:[5]]" {
		t.Error(w.wanted())
	}
	told := 0
	for _, e := range w.st.events {
		if strings.Contains(e.Text, "from an earlier Prowlarr") && e.Slug != "alpha" {
			told++
		}
	}
	if told != 2 {
		t.Error("told", told)
	}
	// If the others cannot be changed, the new silo does not get it either.
	w = trackerWorld(t)
	x := w.get("beta")
	x.Indexers = []int{71}
	w.st.PutSilo(t.Context(), x)
	update = w.d.Update
	w.d.Update = func(ctx context.Context, slug string, f func(*core.Silo) error) error {
		if slug == "beta" {
			return errors.New("disk full")
		}
		return update(ctx, slug, f)
	}
	w.want(500, "POST", "/api/silos/alpha/trackers", newOne)
	if x := w.get("alpha"); len(x.Indexers) != 0 {
		t.Error(x.Indexers)
	}
}

// A wish belongs to one Prowlarr. A newly installed one, with a new key, counts from
// 1 again: the same number is another tracker there, and a person may have left it off.
func TestWishesOfAnEarlierProwlarr(t *testing.T) {
	const first, second = "11111111111111111111111111111111", "22222222222222222222222222222222"
	w := trackerWorld(t)
	ctx := t.Context()
	w.arr.set.Prowlarr.Key = first
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	if w.wanted() != "map[alpha:[71]]" || strings.Contains(string(w.st.set[wantedKey]), first) {
		t.Fatal(w.wanted(), string(w.st.set[wantedKey]))
	}
	// For a moment there may be no key at all.
	w.arr.set.Prowlarr.Key = ""
	w.man.phase("alpha", core.Running)
	w.enableWanted(ctx)
	if w.arr.trackers[0].Enabled {
		t.Error("turned on without a key")
	}
	w.man.phase("alpha", core.Stopped)
	w.arr.set.Prowlarr.Key = first
	if w.wanted() != "map[alpha:[71]]" {
		t.Error("forgotten too early", w.wanted())
	}
	// The new Prowlarr has a tracker with the same number.
	w.arr.set.Prowlarr.Key = second
	if l := w.want(200, "GET", "/api/trackers", nil)["trackers"].([]any); l[0].(dict)["waiting"] != false || w.wanted() != "map[]" {
		t.Error(l, w.wanted())
	}
	w.man.phase("alpha", core.Running)
	w.enableWanted(ctx)
	if w.arr.trackers[0].Enabled || strings.Contains(w.arr.log(), "enable") {
		t.Error("turned on a tracker of another Prowlarr:", w.arr.log())
	}
	w.arr.set.Prowlarr.Key = first
	if w.wanted() != "map[]" {
		t.Error("only hidden, not dropped", w.wanted())
	}
	// A new wish does not bring the old ones back.
	w = trackerWorld(t)
	w.arr.set.Prowlarr.Key = first
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.set.Prowlarr.Key = second
	w.want(200, "POST", "/api/silos/beta/trackers", newOne)
	if w.wanted() != "map[beta:[72]]" {
		t.Error(w.wanted())
	}
	// Wishes saved without a key are not used, and do no harm.
	for _, old := range []string{`{"alpha":[71]}`, `{"alpha":[71],"wanted":[2],"prowlarr":[3]}`, `null`} {
		w = trackerWorld(t)
		w.arr.set.Prowlarr.Key = first
		w.st.set[wantedKey] = []byte(old)
		if w.wanted() != "map[]" {
			t.Error(old, w.wanted())
		}
		w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
		w.want(200, "POST", "/api/silos/alpha/trackers/71/disable", nil)
		w.want(200, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
		if w.wanted() != "map[]" {
			t.Error(old, w.wanted())
		}
	}
}

// The page can tell which trackers come on by themselves, and can stop that.
func TestWaitingTrackers(t *testing.T) {
	w := trackerWorld(t)
	out := w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	if out["tracker"].(dict)["waiting"] != true {
		t.Error(out)
	}
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	waiting := func() string {
		w.t.Helper()
		s := ""
		for _, x := range w.want(200, "GET", "/api/trackers", nil)["trackers"].([]any) {
			s += fmt.Sprint(x.(dict)["id"], " ", x.(dict)["waiting"], ", ")
		}
		return s
	}
	if s := waiting(); s != "71 true, 72 true, " {
		t.Error(s)
	}
	// "Keep it off" works while the silo does not run.
	if out := w.want(200, "POST", "/api/silos/alpha/trackers/71/disable", nil); out["tracker"].(dict)["waiting"] != false {
		t.Error(out)
	}
	if s := waiting(); s != "71 false, 72 true, " {
		t.Error(s)
	}
	// One that could not be turned on yet still waits.
	w.man.phase("alpha", core.Running)
	if out := w.want(200, "POST", "/api/silos/alpha/trackers/72/test", nil); out["tracker"].(dict)["waiting"] != true {
		t.Error(out)
	}
	w.enableWanted(t.Context())
	if s := waiting(); s != "71 false, 72 false, " || w.arr.trackers[0].Enabled || !w.arr.trackers[1].Enabled {
		t.Error(s, w.arr.trackers)
	}
	// On by hand, so it does not wait, whatever is saved.
	w.setWanted(t.Context(), "alpha", 72, true)
	if s := waiting(); s != "71 false, 72 false, " {
		t.Error(s)
	}
}

// A number that leads to a tracker of another silo is only forgotten.
func TestRemoveLeavesOthers(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.keep = true
	w.want(200, "DELETE", "/api/silos/alpha/trackers/71", nil)
	if x := w.get("alpha"); len(x.Indexers) != 0 || len(w.arr.trackers) != 1 || w.wanted() != "map[]" {
		t.Error(x.Indexers, w.arr.trackers, w.wanted())
	}
	last := w.st.events[len(w.st.events)-1].Text
	if !strings.Contains(last, "is still in Prowlarr") || strings.Contains(last, "was removed") {
		t.Error(last)
	}
}

// A hacked Prowlarr cannot make the page load without end.
func TestAnswersToThePageAreBounded(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.defs = []arr.Definition{{ID: "seven", Name: "Seven"}}
	long := strings.Repeat("<", maxFromProwlarr/6+1) // each one is sent as six characters
	for name, c := range map[string]struct {
		f    func()
		path []string
	}{
		"definitions": {func() { w.arr.defs[0].Description = long }, []string{"/api/trackers/definitions", "/api/trackers/definitions/seven"}},
		"fields":      {func() { w.arr.defs[0].Description, w.arr.fields = "", []arr.Field{{Help: long}} }, []string{"/api/trackers/definitions/seven"}},
		"trackers":    {func() { w.arr.trackers[0].Problem = long }, []string{"/api/trackers"}},
		"indexers":    {func() { w.arr.more = long }, []string{"/api/arr/indexers"}},
	} {
		c.f()
		for _, p := range c.path {
			rec := w.do("GET", p, nil)
			if rec.Code != 502 || !strings.Contains(rec.Body.String(), "Prowlarr's answer is too large.") {
				t.Error(name, p, rec.Code, rec.Body.Len())
			}
		}
	}
	w.man.phase("alpha", core.Running)
	for _, a := range []string{"test", "disable"} {
		if rec := w.do("POST", "/api/silos/alpha/trackers/71/"+a, nil); rec.Code != 502 {
			t.Error(a, rec.Code, rec.Body.Len())
		}
	}
}

// realArr reads the definitions as the real program does.
type realArr struct {
	*fakeArr
	cfg arr.Config
}

func (r realArr) Definitions(ctx context.Context) ([]arr.Definition, error) {
	return arr.Definitions(ctx, r.cfg)
}

// memory is how much f allocates in MiB.
func memory(f func()) int {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return int((b.TotalAlloc - a.TotalAlloc) >> 20)
}

// "Add tracker" with a hacked Prowlarr. Its list is below the limit on bytes, but as
// JSON for the page it would have 180 MiB and more.
func TestDefinitionsMemory(t *testing.T) {
	list := func(address string, each, n int) []byte {
		urls := strings.TrimSuffix(strings.Repeat(`"`+address+`",`, each), ",")
		one := `{"definitionName":"d%d","name":"D","implementation":"Cardigann","protocol":"torrent","privacy":"private","indexerUrls":[` + urls + `]}`
		l := []string{}
		for i := range n {
			l = append(l, fmt.Sprintf(one, i))
		}
		return []byte("[" + strings.Join(l, ",") + "]")
	}
	const limit = 280 // MiB. Taking the answer apart needs 140, and 240 with -race
	for name, body := range map[string][]byte{
		"odd addresses":  list(strings.Repeat("<", 397), 46, 1600),
		"good addresses": list("https://"+strings.Repeat("x", 380)+".test/", 46, 1600),
		"odd ends":       list("https://"+strings.Repeat("&", 380), 46, 1600),
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
			defer srv.Close()
			w := newWorld(t, func(d *Deps) {
				d.Arr = realArr{&fakeArr{}, arr.Config{Prowlarr: arr.Server{URL: srv.URL, Key: "k"}}}
			})
			for range 2 { // the second time it may be kept
				var rec *httptest.ResponseRecorder
				used := memory(func() { rec = w.do("GET", "/api/trackers/definitions", nil) })
				if used > limit {
					t.Errorf("took %d MiB", used)
				}
				if rec.Code == 502 && !strings.Contains(rec.Body.String(), "Prowlarr's answer is too large.") || rec.Code != 502 && strings.Contains(rec.Body.String(), "<") {
					t.Error(rec.Code, rec.Body.Len())
				}
			}
		})
	}
}

// An answer that is too large is not built first.
func TestTooLargeIsNotBuilt(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.man.phase("alpha", core.Running)
	long := strings.Repeat("<", 30<<20)
	urls := make([]string, 80_000)
	for i := range urls {
		urls[i] = long[:397]
	}
	w.arr.defs = []arr.Definition{{ID: "seven", URLs: urls}}
	w.arr.fields = []arr.Field{{Value: map[string]any{"a": []any{long}}}}
	w.arr.trackers[0].Problem, w.arr.more = long, long
	for _, p := range []string{"GET /api/trackers/definitions", "GET /api/trackers/definitions/seven", "GET /api/trackers", "GET /api/arr/indexers",
		"POST /api/silos/alpha/trackers/71/test", "POST /api/silos/alpha/trackers/71/disable"} {
		method, path, _ := strings.Cut(p, " ")
		var rec *httptest.ResponseRecorder
		used := memory(func() { rec = w.do(method, path, nil) })
		if path == "/api/arr/indexers" {
			used -= 30 // the pretend Prowlarr makes a copy of the text
		}
		if rec.Code != 502 || used > 20 {
			t.Errorf("%s: %d, took %d MiB", p, rec.Code, used)
		}
	}
}

// jsonSize counts as json.Marshal does.
func TestJSONSize(t *testing.T) {
	for _, v := range []any{"abc", strings.Repeat("<>&\x01", 1000), []string{strings.Repeat("x", 5000)}, map[string]any{"a": []arr.Field{{Name: strings.Repeat("&", 999), Value: 7}}},
		&arr.Definition{Description: strings.Repeat("y", 9999)}, nil, true, 5, []any{nil, map[string]string{strings.Repeat("k", 4000): strings.Repeat("v", 4000)}}} {
		b, _ := json.Marshal(v)
		if n := jsonSize(reflect.ValueOf(v), 1<<30); n > len(b)+10 || n < len(b)-200 {
			t.Error(n, len(b))
		}
	}
	// It stops soon after the limit.
	l := slices.Repeat([]any{strings.Repeat("<", 1000)}, 1_000_000)
	if n := jsonSize(reflect.ValueOf(map[string]any{"l": l}), 100_000); n < 100_000 || n > 110_000 {
		t.Error(n)
	}
}

func TestProwlarrIsStopped(t *testing.T) {
	w := trackerWorld(t)
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.arr.err = errors.New("Prowlarr is not running")
	for _, p := range []string{"/api/trackers", "/api/trackers/definitions"} {
		if e := w.want(502, "GET", p, nil); e["error"] != "Prowlarr is not running." {
			t.Error(p, e)
		}
	}
	if e := w.want(502, "POST", "/api/silos/alpha/trackers", newOne); e["error"] != "Prowlarr is not running." {
		t.Error(e)
	}
}

func TestDefinitions(t *testing.T) {
	w := trackerWorld(t)
	w.arr.defs = []arr.Definition{{ID: "seven", Name: "Seven", Privacy: "private", URLs: []string{"https://a.example.org/"}}}
	w.arr.fields = []arr.Field{{Name: "user", Type: "text", Value: "x"}, {Name: "key", Type: "text", Secret: true, Value: "prefilled"}, {Name: "pw", Type: "password", Value: "prefilled"}}
	if l := w.want(200, "GET", "/api/trackers/definitions", nil)["definitions"].([]any); l[0].(dict)["id"] != "seven" {
		t.Error(l)
	}
	out := w.want(200, "GET", "/api/trackers/definitions/seven", nil)
	if f := out["fields"].([]any); out["definition"].(dict)["name"] != "Seven" || f[0].(dict)["value"] != "x" || f[1].(dict)["value"] != "" || f[2].(dict)["value"] != "" {
		t.Error(out)
	}
	w.want(404, "GET", "/api/trackers/definitions/eight", nil)
	w.arr.trackers = []arr.Tracker{{ID: 5, Name: "Five"}}
	if l := w.want(200, "GET", "/api/trackers", nil)["trackers"].([]any); l[0].(dict)["name"] != "Five" {
		t.Error(l)
	}
	w.arr.err = &arr.UserError{Text: "add Prowlarr in the settings first"}
	for _, p := range []string{"/api/trackers", "/api/trackers/definitions", "/api/trackers/definitions/seven"} {
		if e := w.want(409, "GET", p, nil); e["error"] != "Add Prowlarr in the settings first." {
			t.Error(p, e)
		}
	}
}
