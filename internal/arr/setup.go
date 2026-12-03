package arr

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"tim/internal/core"
)

// UserError is something a person can put right. Its text is a plain sentence.
type UserError struct{ Text string }

func (e *UserError) Error() string { return e.Text }

func userErr(f string, a ...any) error { return &UserError{fmt.Sprintf(f, a...)} }

// Login is a user name and password for Prowlarr's own page.
type Login struct{ User, Pass string }

// SetupState is what Setup found in Prowlarr.
type SetupState struct {
	LoginSet        bool // Prowlarr's page is behind a login, or a person decided how
	OwnLogin        bool // it is the login TIM made
	DefinitionsDone bool
}

const maxConfig = 256 << 10

var keyRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ReadKey reads the API key from config.xml in Prowlarr's folder. Prowlarr may
// put anything there, so only a small plain file is read, and nothing of it
// ends up in an error text.
func ReadKey(dir string) (string, error) {
	unreadable := errors.New("Prowlarr's settings file cannot be read")
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errors.New("Prowlarr's folder cannot be opened")
	}
	defer root.Close()
	const name = "config.xml"
	// A link is not followed, and opening a pipe does not wait for a writer.
	before, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("Prowlarr has not made its settings file yet")
	}
	if err != nil || !before.Mode().IsRegular() {
		return "", unreadable
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", unreadable
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return "", unreadable
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil || len(b) > maxConfig {
		return "", unreadable
	}
	var c struct {
		XMLName xml.Name `xml:"Config"`
		Keys    []string `xml:"ApiKey"`
	}
	if xml.Unmarshal(b, &c) != nil {
		return "", unreadable
	}
	if len(c.Keys) != 1 || !keyRe.MatchString(strings.TrimSpace(c.Keys[0])) {
		return "", errors.New("Prowlarr's settings file holds no valid API key")
	}
	return strings.TrimSpace(c.Keys[0]), nil
}

const (
	pCommand = "/api/v1/command"
	pLog     = "/api/v1/log"
)

var (
	definitionsTime = 3 * time.Minute // Prowlarr's own limit is 100 seconds
	pollEvery       = time.Second
)

// Setup brings Prowlarr's own settings in order. want is the login to use if
// Prowlarr has none. It does not touch indexers and contacts no tracker.
func Setup(ctx context.Context, silos []core.Silo, cfg Config, want Login, definitionsDone bool) (changes []string, st SetupState, err error) {
	st.DefinitionsDone = definitionsDone
	w, err := newWork(silos, cfg)
	if err != nil {
		return nil, st, err
	}
	if w.cfg.GeneralPass == "" {
		return nil, st, errNoGeneralPass
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, st, err
	}
	if err = w.setHost(ctx, true); err == nil {
		err = w.setLogin(ctx, want)
	}
	w.login(ctx, want, &st)
	if err != nil || definitionsDone {
		return w.changes, st, err
	}
	// From here on Prowlarr has every definition on disk. Without this it asks
	// its own site for each tracker by name, at the moment it is added.
	if err = w.updateDefinitions(ctx); err == nil {
		st.DefinitionsDone = true
		w.changed("Prowlarr: downloaded its list of trackers")
	}
	return w.changes, st, err
}

var errNoDefinitions = userErr("Prowlarr has not downloaded its list of trackers yet. Try again in a few minutes.")

// FetchDefinitions does the last step of Setup, for a Prowlarr where that has not
// worked yet, and for a person's own Prowlarr, which Setup never touches.
func FetchDefinitions(ctx context.Context, silos []core.Silo, cfg Config) error {
	w, err := newWork(silos, cfg)
	if err != nil {
		return err
	}
	if w.cfg.GeneralPass == "" {
		return errNoGeneralPass
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return err
	}
	if err = w.setHost(ctx, false); err != nil {
		return err
	}
	err = w.updateDefinitions(ctx)
	if away := (*unreachable)(nil); err == nil || errors.As(err, &away) {
		return err
	}
	return errNoDefinitions
}

// setHost sets the general proxy. quiet also turns the crash reports off.
func (w *work) setHost(ctx context.Context, quiet bool) error {
	proxy, reports := w.hostWrong() != "", quiet && w.ps.host.flag("analyticsEnabled")
	if !proxy && !reports {
		return nil
	}
	h := w.ps.host
	if proxy {
		for k, v := range map[string]any{"proxyEnabled": true, "proxyType": "http", "proxyHostname": w.cfg.Host,
			"proxyPort": w.cfg.MuxPort, "proxyUsername": generalUser, "proxyPassword": w.cfg.GeneralPass,
			"proxyBypassLocalAddresses": true, "proxyBypassFilter": w.bypass()} {
			h[k] = v
		}
	}
	if reports {
		h["analyticsEnabled"] = false
	}
	if err := w.saveHost(ctx, h); err != nil {
		return err
	}
	if reports {
		w.changed("Prowlarr: turned its usage and crash reports off")
	}
	if proxy {
		w.changed("Prowlarr: set the general proxy")
	}
	return nil
}

func (w *work) saveHost(ctx context.Context, h obj) error {
	return w.p.call(ctx, "PUT", fmt.Sprintf("%s/%d", pHost, h.id()), h, nil)
}

// noLogin reports whether Prowlarr's page is open because nobody has chosen yet.
// "external" means another program asks for the login. That is a person's
// choice, unless Prowlarr is brand new.
func (w *work) noLogin() bool {
	switch strings.ToLower(w.ps.host.str("authenticationMethod")) {
	case "none", "":
		return true
	case "external":
		return w.ps.host.str("username") == "" && len(w.ps.indexers) == 0 && len(w.ps.apps) == 0
	}
	return false
}

func (w *work) setLogin(ctx context.Context, want Login) error {
	if !w.noLogin() || want.User == "" || want.Pass == "" {
		return nil
	}
	h := obj{}
	for k, v := range w.ps.host {
		h[k] = v
	}
	// "enabled": also for local addresses. All visitors come from a local address.
	for k, v := range map[string]any{"authenticationMethod": "forms", "authenticationRequired": "enabled",
		"username": want.User, "password": want.Pass, "passwordConfirmation": want.Pass} {
		h[k] = v
	}
	if err := w.saveHost(ctx, h); err != nil {
		return err
	}
	var back obj
	if err := w.p.call(ctx, "GET", pHost, nil, &back); err != nil {
		return err
	}
	if w.ps.host = back; w.noLogin() {
		return errors.New("Prowlarr did not keep the login for its page")
	}
	w.changed("Prowlarr: made a login for its page")
	return nil
}

// login finds out whose login Prowlarr has. It shows only a hash of the
// password, so the only way to know is to log in.
func (w *work) login(ctx context.Context, want Login, st *SetupState) {
	st.LoginSet = !w.noLogin()
	h := w.ps.host
	if !st.LoginSet || want.Pass == "" || !strings.EqualFold(h.str("authenticationMethod"), "forms") || h.str("username") != want.User {
		return
	}
	req, err := http.NewRequestWithContext(ctx, "POST", w.p.base+"/login", strings.NewReader(
		url.Values{"username": {want.User}, "password": {want.Pass}}.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := w.p.hc.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
	st.OwnLogin = resp.StatusCode == http.StatusFound && len(resp.Cookies()) > 0 &&
		!strings.Contains(resp.Header.Get("Location"), "loginFailed")
}

// updateDefinitions has Prowlarr download all definitions at once and waits.
func (w *work) updateDefinitions(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, definitionsTime)
	defer cancel()
	// Prowlarr also tries by itself at its start, before it has a way out. Its
	// failure must not be taken for ours, so that one has to end first.
	if err := w.definitionsIdle(ctx); err != nil {
		return err
	}
	last, _, err := w.definitionErrors(ctx, 0)
	if err != nil {
		return err
	}
	var c obj
	if err := w.p.call(ctx, "POST", pCommand, obj{"name": "IndexerDefinitionUpdate"}, &c); err != nil {
		return err
	}
	for id := c.id(); ; {
		if c, err = w.p.get(ctx, pCommand, id); err != nil {
			return err
		}
		switch c.str("status") {
		case "queued", "started":
		case "completed":
			return w.definitionsArrived(ctx, last)
		default:
			return errors.New("Prowlarr could not download its list of trackers")
		}
		select {
		case <-time.After(pollEvery):
		case <-ctx.Done():
			return errors.New("Prowlarr is still downloading its list of trackers")
		}
	}
}

// definitionsIdle waits until no update runs, and for its last log line.
func (w *work) definitionsIdle(ctx context.Context) error {
	for waited := false; ; waited = true {
		l, err := w.p.list(ctx, pCommand)
		if err != nil {
			return err
		}
		busy := false
		for _, c := range l {
			st := c.str("status")
			busy = busy || c.str("name") == "IndexerDefinitionUpdate" && (st == "queued" || st == "started")
		}
		if !busy && !waited {
			return nil
		}
		pause := pollEvery
		if !busy {
			pause = settle
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return errors.New("Prowlarr is still downloading its list of trackers")
		}
		if !busy {
			return nil
		}
	}
}

// definitionsArrived looks for a failure in Prowlarr's log, the only place that
// tells: the command is "completed" either way.
func (w *work) definitionsArrived(ctx context.Context, last int) error {
	defer schemas.forget() // the list may be longer now
	select {
	case <-time.After(settle): // the log is written a moment later
	case <-ctx.Done():
		return ctx.Err()
	}
	_, failed, err := w.definitionErrors(ctx, last)
	if err == nil && failed {
		err = errors.New("Prowlarr could not download its list of trackers. TIM tries again later")
	}
	return err
}

// definitionErrors gives the number of the newest line in Prowlarr's log, and
// whether a line after number since says that an update failed.
func (w *work) definitionErrors(ctx context.Context, since int) (last int, failed bool, err error) {
	var page struct {
		Records []obj `json:"records"`
	}
	err = w.p.call(ctx, "GET", pLog+"?page=1&pageSize=100&sortKey=time&sortDirection=descending", nil, &page)
	for _, r := range page.Records {
		last = max(last, r.id())
		failed = failed || r.id() > since && strings.EqualFold(r.str("level"), "error") &&
			r.str("logger") == "IndexerDefinitionUpdateService" && strings.Contains(r.str("message"), "update failed")
	}
	return last, failed, err
}
