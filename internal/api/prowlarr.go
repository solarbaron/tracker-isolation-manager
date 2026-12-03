package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"tim/internal/arr"
	"tim/internal/core"
	"tim/internal/helper"
)

const (
	loginKey       = "prowlarr.login"       // setting: pageLogin
	definitionsKey = "prowlarr.definitions" // setting: whose definitions were updated, see keyHash

	loopEvery  = 10 * time.Second
	setupEvery = 5 * time.Minute
	setupRetry = 15 * time.Second // after a failure, twice as long each time
	setupTime  = 10 * time.Minute // the first update of the definitions is slow
)

// prowlarr is what TIM knows about the Prowlarr it sets up by itself.
type prowlarr struct {
	run  sync.Mutex    // one setup at a time
	wake chan struct{} // asks for a setup now

	mu      sync.Mutex
	ready   bool
	problem string
}

func (p *prowlarr) set(ready bool, problem string) {
	p.mu.Lock()
	old := p.problem
	p.ready, p.problem = ready, problem
	p.mu.Unlock()
	if problem != "" && problem != old {
		log.Print("api: Prowlarr: " + problem)
	}
}

// pageLogin is the login TIM makes for Prowlarr's own page.
type pageLogin struct {
	User string `json:"user"`
	Pass string `json:"pass"`
	// Own is true while Prowlarr really uses it. A person may have chosen another.
	Own bool `json:"own"`
}

// canAuto: TIM has a Prowlarr of its own.
func (s *Server) canAuto() bool { return s.d.ProwlarrURL != "" && s.d.ProwlarrKey != nil }

// auto: TIM looks after its own Prowlarr, never after another one that a person
// entered.
func (s *Server) auto(a ArrSettings) bool {
	return s.canAuto() && (a.Prowlarr.URL == "" || a.Prowlarr.URL == s.d.ProwlarrURL)
}

// wakeProwlarr asks for a setup soon. It never waits.
func (s *Server) wakeProwlarr() {
	select {
	case s.prow.wake <- struct{}{}:
	default:
	}
}

// prowlarrLoop sets Prowlarr up without anyone asking, and turns on trackers
// that were waiting for their silo.
func (s *Server) prowlarrLoop(ctx context.Context) {
	if s.d.Arr == nil {
		return
	}
	t := time.NewTicker(loopEvery)
	defer t.Stop()
	due, retry := time.Now(), setupRetry
	for {
		if !time.Now().Before(due) {
			err := errCrashed
			alone("setting Prowlarr up", func() {
				c, cancel := context.WithTimeout(ctx, setupTime)
				defer cancel()
				_, _, err = s.setUpProwlarr(c)
			})
			if err == nil {
				due, retry = time.Now().Add(setupEvery), setupRetry
			} else {
				due, retry = time.Now().Add(retry), min(2*retry, setupEvery)
			}
		}
		alone("turning trackers on", func() { s.enableWanted(ctx) })
		select {
		case <-ctx.Done():
			return
		case <-s.prow.wake:
			due, retry = time.Now(), setupRetry
		case <-t.C:
		}
	}
}

var errCrashed = errors.New("it crashed")

// alone keeps a crash to itself. Prowlarr's odd answers must not end the program:
// then nobody would check the silos.
func alone(what string, f func()) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("api: crash while %s: %T", what, p)
		}
	}()
	f()
}

var errNotAuto = fail(409, "You use another Prowlarr, so TIM does not set it up by itself.")

// findProwlarr reads the API key from Prowlarr's own folder and stores it. If it
// cannot be read, the stored key stays and keyErr says why.
func (s *Server) findProwlarr(ctx context.Context) (a ArrSettings, auto bool, keyErr, err error) {
	s.save.Lock() // a person may be choosing another Prowlarr at this moment
	defer s.save.Unlock()
	if a, err = s.d.Arr.Load(ctx); err != nil || !s.auto(a) {
		return a, false, nil, err
	}
	key, keyErr := s.d.ProwlarrKey()
	if keyErr != nil {
		return a, true, keyErr, nil
	}
	if want := (ArrServer{URL: s.d.ProwlarrURL, Key: key}); a.Prowlarr != want {
		a.Prowlarr = want
		err = s.d.Arr.Save(ctx, a)
	}
	return a, true, nil, err
}

// setUpProwlarr brings TIM's own Prowlarr in order. The problem is plain text. It
// does nothing, and reports no error, if the person uses another Prowlarr.
func (s *Server) setUpProwlarr(ctx context.Context) (changes []string, problem string, err error) {
	s.prow.run.Lock()
	defer s.prow.run.Unlock()
	a, auto, keyErr, err := s.findProwlarr(ctx)
	if err != nil {
		problem = "TIM's own database could not be read or written."
		log.Printf("api: prowlarr settings: %s", helper.Redact(err.Error()))
		s.prow.set(false, problem)
		return nil, problem, err
	}
	if !auto {
		s.prow.set(false, "")
		return nil, "", nil
	}
	if keyErr != nil {
		problem = "Prowlarr's API key could not be read: " + strings.TrimSuffix(s.hide(ctx, keyErr.Error()), ".") + "."
	}
	if a.Prowlarr.URL == "" || a.Prowlarr.Key == "" {
		if problem == "" {
			problem = "Prowlarr's API key is not known."
		}
		s.prow.set(false, problem)
		return nil, problem, errors.New(problem)
	}
	changes, err = s.setupWith(ctx, a.Prowlarr.Key)
	for i := range changes {
		changes[i] = s.hide(ctx, changes[i])
	}
	if len(changes) > 0 {
		did := strings.ReplaceAll(strings.Join(changes, ", "), "Prowlarr: ", "")
		s.event(ctx, "", "info", "TIM set Prowlarr up by itself: "+did+".")
	}
	if err != nil {
		problem, _ = s.plain(ctx, err, nil)
		problem = sentence(problem)
	}
	s.prow.set(err == nil, problem)
	if err == nil {
		err = keyErr
	}
	return changes, problem, err
}

func (s *Server) setupWith(ctx context.Context, key string) ([]string, error) {
	login, err := s.pageLogin(ctx)
	if err != nil {
		return nil, err
	}
	done, err := DefinitionsDone(ctx, s.d.Store, key)
	if err != nil {
		return nil, err
	}
	changes, st, err := s.d.Arr.Setup(ctx, arr.Login{User: login.User, Pass: login.Pass}, done)
	// What was found out counts even if something failed after that.
	own := login.Own
	switch {
	case st.OwnLogin:
		own = true
	case st.LoginSet || err == nil:
		own = false
	}
	if own != login.Own {
		login.Own = own
		err = errors.Join(err, s.d.Store.PutSetting(context.WithoutCancel(ctx), loginKey, login))
	}
	if st.DefinitionsDone && !done {
		err = errors.Join(err, SetDefinitionsDone(ctx, s.d.Store, key))
	}
	return changes, err
}

// pageLogin makes the login on first use. It is stored before Prowlarr gets it,
// so a crash in between cannot lock the person out.
func (s *Server) pageLogin(ctx context.Context) (pageLogin, error) {
	var l pageLogin
	_, err := s.d.Store.GetSetting(ctx, loginKey, &l)
	if err != nil || l.User != "" && l.Pass != "" {
		return l, err
	}
	l = pageLogin{User: "tim", Pass: randomKey(24)}
	return l, s.d.Store.PutSetting(ctx, loginKey, l)
}

// DefinitionsDone reports whether the Prowlarr with this key has downloaded every
// definition since TIM knows it.
func DefinitionsDone(ctx context.Context, st core.Store, key string) (bool, error) {
	var last string
	_, err := st.GetSetting(ctx, definitionsKey, &last)
	return err == nil && key != "" && last == keyHash(key), err
}

func SetDefinitionsDone(ctx context.Context, st core.Store, key string) error {
	return st.PutSetting(context.WithoutCancel(ctx), definitionsKey, keyHash(key))
}

// keyHash tells one Prowlarr from a newly installed one.
func keyHash(key string) string {
	h := sha256.Sum256([]byte("tim prowlarr\x00" + key))
	return hex.EncodeToString(h[:])
}

// GET /api/prowlarr
func (s *Server) getProwlarr(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	a, err := s.d.Arr.Load(r.Context())
	if err != nil {
		return err
	}
	out := struct {
		Auto     bool   `json:"auto"`
		Ready    bool   `json:"ready"`
		Problem  string `json:"problem"`
		PageUser string `json:"page_user"`
		PagePass string `json:"page_pass"`
		OwnLogin bool   `json:"own_login"`
	}{Auto: s.auto(a)}
	if !out.Auto {
		return ok(w, out)
	}
	s.prow.mu.Lock()
	out.Ready, out.Problem = s.prow.ready, s.prow.problem
	s.prow.mu.Unlock()
	var l pageLogin
	if _, err := s.d.Store.GetSetting(r.Context(), loginKey, &l); err != nil {
		return err
	}
	if l.Own {
		out.OwnLogin, out.PageUser, out.PagePass = true, l.User, l.Pass
	}
	return ok(w, out)
}

// POST /api/prowlarr/setup
func (s *Server) postProwlarrSetup(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	a, err := s.d.Arr.Load(r.Context())
	if err != nil {
		return err
	}
	if !s.auto(a) {
		return errNotAuto
	}
	ctx, cancel := work(r, setupTime)
	defer cancel()
	// The problem is part of the answer, so the changes are shown as well.
	changes, problem, _ := s.setUpProwlarr(ctx)
	return ok(w, map[string]any{"changes": orEmpty(changes), "problem": problem})
}

// harmless is an address that tells nothing, as in "must start with https://".
var harmless = regexp.MustCompile(`^https?://[a-z]{0,10}\.?$`)

// hide removes stored secrets, the extra ones, and web addresses from a text from
// outside.
func (s *Server) hide(ctx context.Context, t string, extra ...string) string {
	hide := slices.Clone(extra)
	if a, err := s.d.Arr.Load(ctx); err == nil {
		hide = append(hide, arrKeys(a)...)
	}
	var l pageLogin
	if _, err := s.d.Store.GetSetting(ctx, loginKey, &l); err == nil {
		hide = append(hide, l.Pass)
	}
	// Longest first, so that no half of a secret is left over.
	slices.SortFunc(hide, func(a, b string) int { return len(b) - len(a) })
	for _, h := range hide {
		if len(h) >= 6 { // shorter ones would tear normal words apart
			t = strings.ReplaceAll(t, h, "…")
		}
	}
	words := strings.Split(t, " ")
	for i, w := range words {
		if !harmless.MatchString(w) {
			words[i] = helper.Redact(w)
		}
	}
	return strings.Join(words, " ")
}

// plain is an error as a text to show, and whether a person can fix it.
func (s *Server) plain(ctx context.Context, err error, x *core.Silo, extra ...string) (text string, fixable bool) {
	text = scrub(s.hide(ctx, err.Error(), extra...), x)
	var ue *arr.UserError
	if errors.As(err, &ue) {
		return sentence(text), true
	}
	return text, false
}
