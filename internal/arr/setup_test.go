package arr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func init() { pollEvery = time.Millisecond }

const goodKey = "0123456789abcdef0123456789abcdef"

func TestReadKey(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.xml")
	if _, err := ReadKey(dir); err == nil || !strings.Contains(err.Error(), "not made its settings file yet") {
		t.Error(err)
	}
	if _, err := ReadKey(filepath.Join(dir, "none")); err == nil {
		t.Error("no folder")
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{
		"<Config>\n  <Port>9696</Port>\n  <ApiKey>" + goodKey + "</ApiKey>\n</Config>",
		"\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<Config><ApiKey> " + goodKey + " </ApiKey></Config>",
	} {
		write(s)
		if k, err := ReadKey(dir); err != nil || k != goodKey {
			t.Errorf("%q: %q %v", s, k, err)
		}
	}
	for name, s := range map[string]string{
		"empty":     "",
		"cut off":   "<Config><ApiKey>" + goodKey,
		"no key":    "<Config></Config>",
		"short":     "<Config><ApiKey>0123</ApiKey></Config>",
		"capitals":  "<Config><ApiKey>" + strings.ToUpper(goodKey) + "</ApiKey></Config>",
		"two lines": "<Config><ApiKey>" + goodKey + "\n" + goodKey + "</ApiKey></Config>",
		"two keys":  "<Config><ApiKey>" + goodKey + "</ApiKey><ApiKey>" + goodKey + "</ApiKey></Config>",
		"elsewhere": "<Other><ApiKey>" + goodKey + "</ApiKey></Other>",
		"entity":    `<!DOCTYPE c [<!ENTITY e SYSTEM "/etc/passwd">]><Config><ApiKey>&e;</ApiKey></Config>`,
		"too big":   "<Config><ApiKey>" + goodKey + "</ApiKey><!--" + strings.Repeat("x", maxConfig) + "--></Config>",
		"long tail": "<Config><ApiKey>" + goodKey + "</ApiKey></Config>" + strings.Repeat(" ", maxConfig),
		"deep":      strings.Repeat("<a>", 60_000),
	} {
		write(s)
		k, err := ReadKey(dir)
		if err == nil || k != "" {
			t.Errorf("%s gave %q", name, k)
			continue
		}
		if strings.Contains(err.Error(), "0123") || strings.Contains(err.Error(), "passwd") {
			t.Errorf("%s: the error repeats the file: %v", name, err)
		}
	}
}

// Prowlarr's folder may hold anything.
func TestReadKeyOddFiles(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "other.xml")
	if err := os.WriteFile(secret, []byte("<Config><ApiKey>"+goodKey+"</ApiKey></Config>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, create := range map[string]func(dir, file string) error{
		"link outside": func(_, f string) error { return os.Symlink(secret, f) },
		"link inside": func(dir, f string) error {
			os.WriteFile(filepath.Join(dir, "real.xml"), []byte("<Config><ApiKey>"+goodKey+"</ApiKey></Config>"), 0o600)
			return os.Symlink("real.xml", f)
		},
		"pipe":   func(_, f string) error { return syscall.Mkfifo(f, 0o600) },
		"folder": func(_, f string) error { return os.Mkdir(f, 0o700) },
		"device": func(_, f string) error { return os.Symlink("/dev/zero", f) },
	} {
		dir := t.TempDir()
		if err := create(dir, filepath.Join(dir, "config.xml")); err != nil {
			t.Fatal(name, err)
		}
		done := make(chan struct{})
		go func() {
			k, err := ReadKey(dir)
			if err == nil || k != "" {
				t.Errorf("%s was read", name)
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal(name, "reading never ends")
		}
	}
}

var wantLogin = Login{"tim", "page-pass-123456"}

func (w *world) setup(done bool) ([]string, SetupState, error) {
	w.t.Helper()
	c, st, err := Setup(context.Background(), w.s, w.cfg, wantLogin, done)
	w.noSecrets(c, st, err)
	if strings.Contains(fmt.Sprint(c, st, err), wantLogin.Pass) {
		w.t.Error("the password is shown")
	}
	return c, st, err
}

// freshProwlarr is what Prowlarr 3.1.0 has after its first start.
func freshProwlarr(t *testing.T) *world {
	w := newWorld(t)
	for k, v := range map[string]any{"authenticationMethod": "none", "authenticationRequired": "disabledForLocalAddresses", "username": "", "password": "",
		"passwordConfirmation": "", "analyticsEnabled": true} {
		w.p.host[k] = v
	}
	w.p.lists[pIndexer], w.p.lists[pApp] = []obj{}, []obj{}
	return w
}

func TestSetupFresh(t *testing.T) {
	w := freshProwlarr(t)
	c, st, err := w.setup(false)
	if err != nil || st != (SetupState{true, true, true}) || len(c) != 4 {
		t.Fatal(c, st, err)
	}
	h := w.p.host
	if h.flag("analyticsEnabled") || !h.flag("proxyEnabled") || h.str("proxyUsername") != "general" || h.str("proxyPassword") != "general-pass" ||
		h.str("authenticationMethod") != "forms" || h.str("authenticationRequired") != "enabled" || w.p.login != wantLogin {
		t.Error(h, w.p.login)
	}
	// In this order, and nothing else is touched.
	want := []string{"PUT /api/v1/config/host/1", "PUT /api/v1/config/host/1", "LOGIN", "POST /api/v1/command"}
	if !slices.Equal(w.p.calls, want) || w.p.commands[0].str("name") != "IndexerDefinitionUpdate" {
		t.Error(w.p.calls)
	}
	w.p.calls = nil
	c, st, err = w.setup(true)
	if err != nil || st != (SetupState{true, true, true}) || len(c) != 0 || !slices.Equal(w.p.calls, []string{"LOGIN"}) {
		t.Error(c, st, err, w.p.calls)
	}
}

// A login a person chose is never changed, and TIM does not call it its own.
func TestSetupKeepsOtherLogins(t *testing.T) {
	for name, c := range map[string]struct {
		change   func(w *world)
		own, set bool
		made     bool
	}{
		"another user":   {func(w *world) { w.p.host["username"], w.p.login = "someone", Login{"someone", "theirs"} }, false, true, false},
		"same user":      {func(w *world) { w.p.login = Login{"tim", "theirs"} }, false, true, false},
		"tim's":          {func(w *world) { w.p.login = wantLogin }, true, true, false},
		"basic":          {func(w *world) { w.p.host["authenticationMethod"] = "basic" }, false, true, false},
		"external":       {func(w *world) { w.p.host["authenticationMethod"] = "external" }, false, true, false},
		"external, apps": {func(w *world) { w.p.host["authenticationMethod"], w.p.host["username"] = "external", "" }, false, true, false},
		"external, user": {func(w *world) {
			w.p.host["authenticationMethod"], w.p.lists[pIndexer], w.p.lists[pApp] = "external", []obj{}, []obj{}
		}, false, true, false},
		"external, new": {func(w *world) {
			w.p.host["authenticationMethod"], w.p.host["username"], w.p.lists[pIndexer], w.p.lists[pApp] = "external", "", []obj{}, []obj{}
		}, true, true, true},
		"turned off": {func(w *world) { w.p.host["authenticationMethod"] = "none" }, true, true, true},
	} {
		w := newWorld(t)
		for k, v := range map[string]any{"authenticationMethod": "forms", "username": "tim", "password": "HASH"} {
			w.p.host[k] = v
		}
		w.p.login = Login{"x", "y"}
		c.change(w)
		before := w.p.login
		_, st, err := w.setup(true)
		if err != nil || st.OwnLogin != c.own || st.LoginSet != c.set {
			t.Error(name, st, err)
		}
		if made := w.p.login != before; made != c.made || made && w.p.login != wantLogin {
			t.Error(name, "login", w.p.login)
		}
		// TIM tries its password only where it may be the right one.
		if tried := slices.Contains(w.p.calls, "LOGIN"); tried != (c.own || name == "same user") {
			t.Error(name, "tried to log in:", tried)
		}
	}
}

// Without a login to use, the page stays as it is and Setup says so.
func TestSetupWithoutLogin(t *testing.T) {
	w := freshProwlarr(t)
	_, st, err := Setup(context.Background(), w.s, w.cfg, Login{}, true)
	if err != nil || st.LoginSet || st.OwnLogin || w.p.host.str("authenticationMethod") != "none" || slices.Contains(w.p.calls, "LOGIN") {
		t.Error(st, err, w.p.calls)
	}
}

func TestSetupDefinitions(t *testing.T) {
	// The command is "completed" even when it failed. Only the log tells.
	w := freshProwlarr(t)
	w.p.noUpdate = true
	c, st, err := w.setup(false)
	if err == nil || st.DefinitionsDone || !st.OwnLogin || len(c) != 3 {
		t.Error(c, st, err)
	}
	// An old failure in the log does not count.
	w.p.noUpdate = false
	if c, st, err := w.setup(false); err != nil || !st.DefinitionsDone || len(c) != 1 {
		t.Error(c, st, err)
	}
	// Prowlarr's own try, from before it had a way out, is not ours.
	w = freshProwlarr(t)
	w.p.ownUpdate = obj{"id": 900, "name": "IndexerDefinitionUpdate", "status": "started"}
	if c, st, err := w.setup(false); err != nil || !st.DefinitionsDone {
		t.Error(c, st, err)
	}
	// A failure of the general proxy stops it: the list would be fetched another way.
	w = freshProwlarr(t)
	w.p.failHost = true
	if _, st, err := w.setup(false); err == nil || st.DefinitionsDone || len(w.p.commands) != 0 {
		t.Error(st, err, w.p.commands)
	}
	// It gives up after a while.
	w = freshProwlarr(t)
	defer func(d, p time.Duration) { definitionsTime, pollEvery = d, p }(definitionsTime, pollEvery)
	definitionsTime, pollEvery = 50*time.Millisecond, time.Hour
	if _, st, err := w.setup(false); err == nil || st.DefinitionsDone {
		t.Error(st, err)
	}
}

func TestSetupNeedsItsParts(t *testing.T) {
	w := freshProwlarr(t)
	w.cfg.GeneralPass = ""
	if _, _, err := w.setup(false); err == nil || len(w.p.calls) > 0 {
		t.Error(err, w.p.calls)
	}
	if _, _, err := Setup(context.Background(), nil, Config{GeneralPass: "x"}, wantLogin, false); err == nil {
		t.Error("ran without Prowlarr")
	}
	w = freshProwlarr(t)
	w.cfg.Prowlarr.Key = "wrong"
	if _, _, err := w.setup(false); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Error(err)
	}
}

// After new definitions the list is read again.
func TestSetupForgetsTheOldList(t *testing.T) {
	w := trackerWorld(t)
	if l, err := Definitions(context.Background(), w.cfg); err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
	w.p.schema = w.p.schema[1:]
	if l, _ := Definitions(context.Background(), w.cfg); len(l) != 2 {
		t.Error("the list is not kept")
	}
	if _, _, err := w.setup(false); err != nil {
		t.Fatal(err)
	}
	if l, _ := Definitions(context.Background(), w.cfg); len(l) != 1 {
		t.Error("the old list is still there", len(l))
	}
}

// Very long lists from a lying Prowlarr must not keep TIM busy for minutes.
func TestBypassOfLyingProwlarr(t *testing.T) {
	w := &work{ps: &prowlState{host: obj{}}}
	for i := range 1990 {
		long := strings.Repeat("x", 1700)
		w.ps.apps = append(w.ps.apps, obj{"fields": []any{map[string]any{"name": "baseUrl", "value": fmt.Sprintf("http://a%d.%s.test", i, long)}}})
		w.ps.indexers = append(w.ps.indexers, obj{"id": i + 1, "fields": []any{map[string]any{"name": "baseUrl", "value": fmt.Sprintf("https://b%d.%s.test/", i, long)}}})
	}
	start := time.Now()
	if got := w.bypass(); len(got) > 2*maxBypass {
		t.Error("too long:", len(got))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Error("took", d)
	}
}
