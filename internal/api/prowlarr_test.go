package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"tim/internal/arr"
	"tim/internal/core"
)

const ownURL = "http://prowlarr:9696"

// autoWorld has a Prowlarr of TIM's own. *key is what its folder holds.
func autoWorld(t *testing.T) (w *world, key *string) {
	k := strings.Repeat("a", 32)
	w = newWorld(t, func(d *Deps) {
		d.ProwlarrURL = ownURL + "/"
		d.ProwlarrKey = func() (string, error) {
			if k == "" {
				return "", errors.New("config.xml is missing")
			}
			return k, nil
		}
	})
	w.arr.state = arr.SetupState{LoginSet: true, OwnLogin: true, DefinitionsDone: true}
	return w, &k
}

func TestSetupByItself(t *testing.T) {
	w, _ := autoWorld(t)
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["auto"] != true || out["ready"] != false || out["page_pass"] != "" || out["own_login"] != false {
		t.Error(out)
	}
	w.arr.changes = []string{"Prowlarr: one thing"}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	var out map[string]any
	for range 100 { // nobody asks for it
		if out = w.want(200, "GET", "/api/prowlarr", nil); out["ready"] == true {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	a, _ := w.arr.Load(ctx)
	if out["ready"] != true || out["problem"] != "" || a.Prowlarr != (ArrServer{ownURL, strings.Repeat("a", 32)}) {
		t.Fatal(out, a)
	}
	w.arr.mu.Lock()
	want, first := w.arr.wants[0], w.arr.done[0]
	w.arr.mu.Unlock()
	if want.User != "tim" || len(want.Pass) < 20 || first {
		t.Error(want, first)
	}
	if out["page_user"] != "tim" || out["page_pass"] != want.Pass || out["own_login"] != true {
		t.Error(out)
	}
	if v := w.want(200, "GET", "/api/arr", nil)["prowlarr"].(dict); v["auto"] != true || v["has_key"] != true || v["key"] != "" {
		t.Error(v)
	}
	text := ""
	for _, e := range w.st.events {
		text += e.Text
	}
	if !strings.Contains(text, "one thing") || strings.Contains(text, want.Pass) {
		t.Error(text)
	}
	// It runs again right after silos or settings change.
	for name, f := range map[string]func(){
		"new silo":     func() { w.want(200, "POST", "/api/silos", input("alpha", "a.example.org")) },
		"changed silo": func() { w.want(200, "PUT", "/api/silos/alpha", dict{"name": "Other"}) },
		"removed silo": func() { w.want(200, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"}) },
		"apps":         func() { w.want(200, "PUT", "/api/arr", dict{}) },
		"settings":     func() { w.want(200, "PUT", "/api/settings", dict{}) },
	} {
		if name != "new silo" && name != "apps" && name != "settings" {
			w.do("POST", "/api/silos", input("alpha", "a.example.org"))
			time.Sleep(100 * time.Millisecond)
		}
		before := strings.Count(w.arr.log(), "setup")
		f()
		for i := 0; strings.Count(w.arr.log(), "setup") == before; i++ {
			if i > 100 {
				t.Fatal("no setup after:", name)
			}
			time.Sleep(20 * time.Millisecond)
		}
		w.do("DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
		time.Sleep(100 * time.Millisecond)
	}
}

func TestSetupKeepsLoginAndDefinitions(t *testing.T) {
	w, key := autoWorld(t)
	run := func() arr.Login {
		t.Helper()
		out := w.want(200, "POST", "/api/prowlarr/setup", nil)
		if out["problem"] != "" || out["changes"] == nil {
			t.Error(out)
		}
		return w.arr.wants[len(w.arr.wants)-1]
	}
	first := run()
	if again := run(); again != first {
		t.Error("the password changed")
	}
	// A new Prowlarr has no definitions yet. Its login stays the known one.
	*key = strings.Repeat("b", 32)
	if third := run(); third != first {
		t.Error("the password changed")
	}
	run()
	if fmt.Sprint(w.arr.done) != "[false true false true]" {
		t.Error(w.arr.done)
	}
	// An update that did not finish is done again.
	*key = strings.Repeat("c", 32)
	w.arr.state.DefinitionsDone = false
	run()
	run()
	if fmt.Sprint(w.arr.done[4:]) != "[false false]" {
		t.Error(w.arr.done)
	}
	if b := fmt.Sprint(w.st.set[definitionsKey]); strings.Contains(string(w.st.set[definitionsKey]), *key) {
		t.Error("the key itself was stored", b)
	}
}

// Prowlarr's password is only shown if it is the one TIM made.
func TestPagePassIsOnlyShownIfItIsOurs(t *testing.T) {
	w, _ := autoWorld(t)
	show := func(own bool, name string) {
		t.Helper()
		out := w.want(200, "GET", "/api/prowlarr", nil)
		if own != (out["page_pass"] != "") || own != (out["page_user"] != "") || own != out["own_login"] {
			t.Error(name, out)
		}
	}
	set := func(st arr.SetupState, err error) {
		w.arr.state, w.arr.setupErr = st, err
		w.setUpProwlarr(t.Context())
	}
	show(false, "before the first setup")
	set(arr.SetupState{LoginSet: true}, nil)
	show(false, "a person has chosen a login")
	set(arr.SetupState{}, errors.New("not reachable"))
	show(false, "unknown")
	set(arr.SetupState{LoginSet: true, OwnLogin: true}, errors.New("the definitions failed"))
	show(true, "made, but something failed later")
	set(arr.SetupState{}, errors.New("not reachable"))
	show(true, "not reachable just now")
	set(arr.SetupState{LoginSet: true}, errors.New("failed"))
	show(false, "a person changed it, and something failed later")
	set(arr.SetupState{LoginSet: true, OwnLogin: true}, nil)
	show(true, "made")
	set(arr.SetupState{}, nil)
	show(false, "there is no login any more")
	set(arr.SetupState{LoginSet: true, OwnLogin: true}, nil)
	w.arr.set.Prowlarr.URL = "http://other:9696"
	show(false, "another Prowlarr")
}

func TestOtherProwlarrIsLeftAlone(t *testing.T) {
	w, key := autoWorld(t)
	other := ArrServer{"http://192.168.1.9:9696", "otherkey1234"}
	w.arr.set.Prowlarr = other
	if changes, problem, err := w.setUpProwlarr(t.Context()); changes != nil || problem != "" || err != nil {
		t.Error(changes, problem, err)
	}
	w.want(409, "POST", "/api/prowlarr/setup", nil)
	if w.arr.set.Prowlarr != other || w.arr.log() != "" {
		t.Error(w.arr.set, w.arr.log())
	}
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["auto"] != false || out["ready"] != false {
		t.Error(out)
	}
	// Removing it brings back TIM's own.
	w.want(200, "PUT", "/api/arr", dict{"prowlarr": dict{"url": ""}})
	w.setUpProwlarr(t.Context())
	if w.arr.set.Prowlarr != (ArrServer{ownURL, *key}) {
		t.Error(w.arr.set)
	}
	// The key TIM found must not go to the next address a person types in.
	w.arr.set.Prowlarr = other
	w.want(400, "PUT", "/api/arr", dict{"prowlarr": dict{"url": "http://192.168.1.66:9696"}})
	if w.arr.set.Prowlarr != other {
		t.Error("a stored key went to another address")
	}
	w.arr.set.Prowlarr = ArrServer{}
	w.want(200, "PUT", "/api/arr", dict{"prowlarr": dict{"url": "http://192.168.1.9:9696"}})
	if w.arr.set.Prowlarr.Key != "" {
		t.Error("the key went along")
	}
	w.setUpProwlarr(t.Context())
	if w.arr.set.Prowlarr.URL != "http://192.168.1.9:9696" {
		t.Error("overwritten")
	}

	// An install without the folder works as before.
	w = newWorld(t)
	w.want(409, "POST", "/api/prowlarr/setup", nil)
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["auto"] != false {
		t.Error(out)
	}
	if v := w.want(200, "GET", "/api/arr", nil)["prowlarr"].(dict); v["auto"] != false {
		t.Error(v)
	}
	w.prowlarrOnce(t)
	if w.arr.log() != "" {
		t.Error(w.arr.log())
	}
}

// prowlarrOnce runs the loop for a moment.
func (w *world) prowlarrOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	w.prowlarrLoop(ctx)
}

// The page must know whether emptying the address brings TIM's own Prowlarr.
func TestCanAuto(t *testing.T) {
	w, _ := autoWorld(t)
	old := newWorld(t) // with the compose.yml of an older version
	for _, url := range []string{"", ownURL, "http://other:9696"} {
		for x, can := range map[*world]bool{w: true, old: false} {
			x.arr.set.Prowlarr = ArrServer{URL: url, Key: "otherkey1234"}
			v := x.want(200, "GET", "/api/arr", nil)["prowlarr"].(dict)
			if v["can_auto"] != can || v["auto"] != (can && url != "http://other:9696") {
				t.Error(url, can, v)
			}
		}
	}
	half := newWorld(t, func(d *Deps) { d.ProwlarrURL = ownURL })
	if v := half.want(200, "GET", "/api/arr", nil)["prowlarr"].(dict); v["can_auto"] != false {
		t.Error(v)
	}
}

func TestStoppedProwlarrIsSaidPlainly(t *testing.T) {
	w, _ := autoWorld(t)
	w.arr.setupErr = errors.New("Prowlarr is not running")
	if out := w.want(200, "POST", "/api/prowlarr/setup", nil); out["problem"] != "Prowlarr is not running." {
		t.Error(out)
	}
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["problem"] != "Prowlarr is not running." || out["ready"] != false {
		t.Error(out)
	}
}

// Nobody would check the silos any more if an odd answer ended the program.
func TestLoopOutlivesACrash(t *testing.T) {
	w, _ := autoWorld(t)
	w.setUpOnce(t) // the key is known
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	w.want(200, "POST", "/api/silos/alpha/trackers", newOne)
	w.man.phase("alpha", core.Running)
	w.arr.crash, w.arr.calls = true, nil
	w.prowlarrOnce(t)
	if !strings.Contains(w.arr.log(), "setup") {
		t.Error(w.arr.log())
	}
	w.arr.crash = false
	w.trk.next = time.Time{}
	w.prowlarrOnce(t)
	if !w.arr.trackers[0].Enabled || w.setUpOnce(t) != "" {
		t.Error("it does not work any more", w.arr.log())
	}
}

func (w *world) setUpOnce(t *testing.T) string {
	_, problem, _ := w.setUpProwlarr(t.Context())
	return problem
}

func TestKeyCannotBeRead(t *testing.T) {
	w, key := autoWorld(t)
	good := *key
	*key = ""
	out := w.want(200, "POST", "/api/prowlarr/setup", nil)
	if !strings.Contains(out["problem"].(string), "config.xml is missing") || w.arr.log() != "" {
		t.Error(out, w.arr.log())
	}
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["ready"] != false || out["problem"] == "" || out["auto"] != true {
		t.Error(out)
	}
	*key = good
	w.want(200, "POST", "/api/prowlarr/setup", nil)
	*key = ""
	out = w.want(200, "POST", "/api/prowlarr/setup", nil)
	// The stored key stays in use, and the problem is shown.
	if w.arr.set.Prowlarr != (ArrServer{ownURL, good}) || !strings.Contains(out["problem"].(string), "could not be read") || strings.Count(w.arr.log(), "setup") != 2 {
		t.Error(w.arr.set, out, w.arr.log())
	}
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["ready"] != true || out["problem"] == "" {
		t.Error(out)
	}
	// A changed key is taken over.
	*key = strings.Repeat("d", 32)
	w.want(200, "POST", "/api/prowlarr/setup", nil)
	if w.arr.set.Prowlarr.Key != *key {
		t.Error(w.arr.set)
	}
}

func TestSetupProblemIsPlain(t *testing.T) {
	w, key := autoWorld(t)
	w.want(200, "POST", "/api/prowlarr/setup", nil)
	pass := w.arr.wants[0].Pass
	w.arr.changes = []string{"set the password " + pass, "used " + *key}
	w.arr.setupErr = errors.New("refused " + *key + " and " + pass)
	rec := w.do("POST", "/api/prowlarr/setup", nil)
	all := rec.Body.String() + fmt.Sprint(w.want(200, "GET", "/api/prowlarr", nil)["problem"], w.st.events)
	if !strings.Contains(all, "Refused") || strings.Contains(all, *key) || strings.Contains(all, pass) {
		t.Error(all)
	}
	if out := w.want(200, "GET", "/api/prowlarr", nil); out["ready"] != false {
		t.Error(out)
	}
}
