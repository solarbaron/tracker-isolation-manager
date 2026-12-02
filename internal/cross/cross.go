package cross

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

// Deps is what the service needs from the other parts.
type Deps struct {
	Store  core.Store
	Helper core.Helper
	// These talk to one silo's own client. Add must add the torrent stopped, with
	// automatic management off, "Original" layout and without skipping the check.
	Torrents func(ctx context.Context, slug string) ([]Item, error)
	Add      func(ctx context.Context, slug string, torrent []byte, savePath, category string) error
	Recheck  func(ctx context.Context, slug, hash string) error
	Resume   func(ctx context.Context, slug, hash string) error
	// CheckTorrent is the torrent guard. Without it nothing is added.
	CheckTorrent func(data []byte, domains []string) error
	Prowlarr     func(ctx context.Context) (Prowlarr, error)
	Phase        func(slug string) core.Phase

	Now     func() time.Time                 // tests only
	Rand    func(n int64) int64              // tests only
	Shuffle func(n int, swap func(i, j int)) // tests only
	Poll    time.Duration                    // tests only
}

// Settings are kept under the key "cross".
type Settings struct {
	Auto          bool `json:"auto"`           // search by itself
	EveryHours    int  `json:"every_hours"`    // between two searches of one silo
	MaxDelayMins  int  `json:"max_delay_mins"` // random extra wait
	DailySearches int  `json:"daily_searches"` // per silo, in any 24 hours
}

var defaults = Settings{Auto: true, EveryHours: 24, MaxDelayMins: 180, DailySearches: 200}

const (
	settingsKey = "cross"
	stateKey    = "cross_state"
	maxResults  = 500
	// How long a torrent must stay stopped and incomplete before it counts as a
	// wrong match. Right after adding it looks like that too.
	badAfter = 5 * time.Minute
)

// Result is one match. Result is a short plain word or phrase.
type Result struct {
	At     time.Time `json:"at"`
	Slug   string    `json:"slug"`
	Name   string    `json:"name"`
	From   string    `json:"from,omitempty"` // the silo whose files it uses
	Result string    `json:"result"`
	Hash   string    `json:"hash,omitempty"` // first 8 characters
}

// What a person reads in Result.
const (
	textChecking = "checking"
	textSeeding  = "seeding"
	textWrong    = "wrong files, paused"
	textGuard    = "refused by the torrent guard"
	textFailed   = "failed"
	textCopied   = "refused, it became a full copy"
)

// Run is one search.
type Run struct {
	Slug     string     `json:"slug"`
	Start    time.Time  `json:"start"`
	End      *time.Time `json:"end"`
	Searched int        `json:"searched"`
	Found    int        `json:"found"`
	Error    string     `json:"error,omitempty"`
	Limit    int        `json:"limit"`
	Deadline time.Time  `json:"deadline"`
}

type stamp struct {
	At time.Time `json:"at"`
	N  int       `json:"n"`
}

type pending struct {
	Hash     string    `json:"hash"`
	Name     string    `json:"name"`
	BadSince time.Time `json:"bad_since,omitzero"`
}

type siloState struct {
	Next     time.Time `json:"next"`
	Last     *Run      `json:"last"`
	Searches []stamp   `json:"searches"`
	Pending  []pending `json:"pending"`
	// Adding is the run whose matches are not in the client yet.
	Adding *Run `json:"adding,omitempty"`
	// Halted stops automatic searches after a full copy.
	Halted string `json:"halted,omitempty"`
}

type saved struct {
	Silos   map[string]*siloState `json:"silos"`
	Active  *Run                  `json:"active"`
	Results []Result              `json:"results"` // newest first
}

// Service runs searches one at a time.
type Service struct {
	d      Deps
	mu     sync.Mutex // guards st and queue
	st     *saved
	queue  []string
	wake   chan struct{}
	settle time.Time
	view   atomic.Pointer[view]
}

func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Rand == nil {
		d.Rand = rand.Int64N
	}
	if d.Shuffle == nil {
		d.Shuffle = rand.Shuffle
	}
	if d.Poll == 0 {
		d.Poll = 10 * time.Second
	}
	return &Service{d: d, wake: make(chan struct{}, 1)}
}

// Run works until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.d.Poll)
	defer t.Stop()
	for {
		if err := s.tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("cross-seed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
	}
}

// load must be called with mu held.
func (s *Service) load(ctx context.Context) error {
	if s.st != nil {
		return nil
	}
	st := &saved{}
	if _, err := s.d.Store.GetSetting(ctx, stateKey, st); err != nil {
		return err
	}
	if st.Silos == nil {
		st.Silos = map[string]*siloState{}
	}
	s.st = st
	s.publish()
	return nil
}

// save must be called with mu held.
func (s *Service) save(ctx context.Context) error {
	s.publish()
	return s.d.Store.PutSetting(ctx, stateKey, s.st)
}

// publish copies the state for Status, which must not wait for the helper.
func (s *Service) publish() {
	b, err := json.Marshal(s.st)
	if err != nil {
		return
	}
	v := &view{queue: slices.Clone(s.queue)}
	if json.Unmarshal(b, &v.st) == nil {
		s.view.Store(v)
	}
}

type view struct {
	st    saved
	queue []string
}

func (s *Service) silo(slug string) *siloState {
	x := s.st.Silos[slug]
	if x == nil {
		x = &siloState{}
		s.st.Silos[slug] = x
	}
	return x
}

// Settings returns the stored settings, or the defaults.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	c := defaults
	_, err := s.d.Store.GetSetting(ctx, settingsKey, &c)
	return c, err
}

func (s *Service) SetSettings(ctx context.Context, c Settings) error {
	if c.EveryHours < 6 || c.EveryHours > 24*30 || c.MaxDelayMins < 0 || c.MaxDelayMins > 24*60 || c.DailySearches < 1 || c.DailySearches > 1000 {
		return errors.New("the cross-seed limits are out of range")
	}
	return s.d.Store.PutSetting(ctx, settingsKey, c)
}

// Start asks for a search now. It waits its turn if another silo is searching.
func (s *Service) Start(ctx context.Context, slug string) error {
	t, err := s.d.Store.GetSilo(ctx, slug)
	if err != nil {
		return err
	}
	if err := Allowed(t); err != nil {
		return err
	}
	if s.d.Phase(slug) != core.Running {
		return errors.New("the silo is not running")
	}
	set, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	if s.st.Active != nil && s.st.Active.Slug == slug || slices.Contains(s.queue, slug) {
		return errors.New("a search is already running or waiting")
	}
	if s.left(slug, set) < 1 {
		return errors.New("today's search limit is used up")
	}
	s.silo(slug).Halted = ""
	s.queue = append(s.queue, slug)
	s.publish()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// Stop ends a waiting or running search.
func (s *Service) Stop(ctx context.Context, slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	s.queue = slices.DeleteFunc(s.queue, func(x string) bool { return x == slug })
	if a := s.st.Active; a != nil && a.Slug == slug {
		t, err := s.d.Store.GetSilo(ctx, slug)
		if err != nil {
			return err
		}
		return s.finish(ctx, t, "stopped by hand")
	}
	return nil
}

// left is how many searches the silo may still do, with mu held.
func (s *Service) left(slug string, set Settings) int {
	n, from := set.DailySearches, s.d.Now().Add(-24*time.Hour)
	for _, x := range s.silo(slug).Searches {
		if x.At.After(from) {
			n -= x.N
		}
	}
	return n
}

// next picks when a silo searches again by itself. The random part keeps silos
// from searching at the same, recognizable moments.
func (s *Service) next(set Settings, first bool) time.Time {
	t := s.d.Now()
	if !first {
		t = t.Add(time.Duration(set.EveryHours) * time.Hour)
	}
	return t.Add(time.Duration(s.d.Rand(int64(set.MaxDelayMins)*60+1)) * time.Second)
}

func (s *Service) tick(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	var errs []error
	if s.st.Active != nil {
		errs = append(errs, s.watch(ctx))
	}
	if s.st.Active == nil {
		errs = append(errs, s.addAll(ctx))
		errs = append(errs, s.startNext(ctx))
	}
	if now := s.d.Now(); now.Sub(s.settle) >= min(time.Minute, s.d.Poll*6) {
		s.settle = now
		errs = append(errs, s.settleAll(ctx))
	}
	return errors.Join(errs...)
}

// watch looks after the running search, with mu held.
func (s *Service) watch(ctx context.Context) error {
	a := s.st.Active
	t, err := s.d.Store.GetSilo(ctx, a.Slug)
	if errors.Is(err, core.ErrNotFound) {
		s.st.Active = nil
		delete(s.st.Silos, a.Slug)
		return s.save(ctx)
	}
	if err != nil {
		return err
	}
	switch {
	case s.d.Phase(a.Slug) != core.Running:
		return s.finish(ctx, t, "stopped, because the silo is not running")
	case Allowed(t) != nil:
		return s.finish(ctx, t, "stopped, because the settings changed")
	case s.d.Now().After(a.Deadline):
		return s.finish(ctx, t, "stopped, it took too long")
	}
	r, err := s.d.Helper.Call(ctx, "status", helper.Request{Silo: t.Spec})
	if err != nil {
		return err
	}
	switch r.Parts["cross"].State {
	case "running", "created", "restarting", "paused":
		return nil
	}
	return s.finish(ctx, t, "")
}

// finish ends the running search, with mu held. why is "" if it ended by itself.
func (s *Service) finish(ctx context.Context, t *core.Silo, why string) error {
	a := s.st.Active
	if why != "" {
		if _, err := s.d.Helper.Call(ctx, "cross-stop", helper.Request{Silo: t.Spec}); err != nil {
			return err // try again: it must not go on searching
		}
	}
	got, err := s.found(ctx, t, "", false)
	if err != nil {
		return err
	}
	now := s.d.Now()
	a.End, a.Error, a.Searched, a.Found = &now, why, got.Searched, len(got.Found)
	if why == "" && got.Code != 0 {
		a.Error = "cross-seed failed"
	}
	if len(got.Problems) > 0 {
		if a.Error != "" {
			a.Error += ": "
		}
		a.Error += got.Problems[0]
	}
	st := s.silo(a.Slug)
	st.Last = a
	st.Searches = append(slices.DeleteFunc(st.Searches, func(x stamp) bool { return now.Sub(x.At) > 24*time.Hour }), stamp{now, a.Searched})
	if len(got.Found) > 0 {
		st.Adding = a
	}
	s.st.Active = nil
	s.event(ctx, a.Slug, "info", fmt.Sprintf("Cross-seed finished: %d searches, %d matches.", a.Searched, a.Found))
	if a.Error != "" {
		s.event(ctx, a.Slug, "warn", "Cross-seed: "+a.Error)
	}
	return s.save(ctx)
}

// found asks the helper for all matches, or for one, linked or not.
func (s *Service) found(ctx context.Context, t *core.Silo, hash string, link bool) (*helper.CrossLinked, error) {
	r, err := s.d.Helper.Call(ctx, "cross-link", helper.Request{Silo: t.Spec, Cross: &helper.CrossSetup{Take: hash, Link: link}})
	if err != nil {
		return nil, err
	}
	if r.Cross == nil {
		return nil, errors.New("the helper did not answer with matches")
	}
	return r.Cross, nil
}

// addAll puts the matches of finished searches into the clients, with mu held.
// It waits for the silo to run, and can be repeated after a restart.
func (s *Service) addAll(ctx context.Context) error {
	var errs []error
	for slug, st := range s.st.Silos {
		if st.Adding == nil || s.d.Phase(slug) != core.Running {
			continue
		}
		t, err := s.d.Store.GetSilo(ctx, slug)
		if errors.Is(err, core.ErrNotFound) {
			st.Adding = nil
			continue
		}
		if err == nil && Allowed(t) != nil {
			st.Adding = nil // switched off meanwhile
			continue
		}
		if err == nil {
			err = s.addSilo(ctx, t, st)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		st.Adding = nil
		errs = append(errs, s.save(ctx))
	}
	return errors.Join(errs...)
}

func (s *Service) addSilo(ctx context.Context, t *core.Silo, st *siloState) error {
	slug := t.Spec.Slug
	items, err := s.d.Torrents(ctx, slug)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, i := range items {
		have[strings.ToLower(i.Hash)] = true
	}
	all, err := s.found(ctx, t, "", false)
	if err != nil {
		return err
	}
	for _, f := range all.Found {
		if have[f.Hash] {
			continue
		}
		if s.d.Phase(slug) != core.Running {
			return errors.New("the silo stopped while matches were added")
		}
		// Written down first: after a crash it must still be looked after.
		if !slices.ContainsFunc(st.Pending, func(p pending) bool { return p.Hash == f.Hash }) {
			st.Pending = append(st.Pending, pending{Hash: f.Hash, Name: f.Name})
			if err := s.save(ctx); err != nil {
				return err
			}
		}
		text, err := s.addOne(ctx, t, f)
		if err != nil {
			return err
		}
		if text != textChecking {
			st.Pending = slices.DeleteFunc(st.Pending, func(p pending) bool { return p.Hash == f.Hash })
		}
		if text == textCopied {
			st.Halted = "a match became a full copy"
			s.event(ctx, slug, "alarm", "A cross-seed match became a full copy, so it was removed. Automatic searches are off for this silo until you start one by hand.")
		}
		if text == textGuard {
			s.event(ctx, slug, "warn", "The torrent guard refused a cross-seed match. "+f.Name)
		}
		s.result(Result{At: s.d.Now(), Slug: slug, Name: f.Name, From: f.Source, Result: text, Hash: f.Hash[:min(8, len(f.Hash))]})
		if err := s.save(ctx); err != nil {
			return err
		}
	}
	return nil
}

// addOne returns the result in words. An error means: try again later.
func (s *Service) addOne(ctx context.Context, t *core.Silo, f helper.CrossFound) (string, error) {
	slug := t.Spec.Slug
	if f.Error != "" {
		return textFailed + ": " + f.Error, nil
	}
	one := func(link bool) (*helper.CrossFound, error) {
		r, err := s.found(ctx, t, f.Hash, link)
		if err != nil {
			return nil, err
		}
		if len(r.Found) != 1 || r.Found[0].Hash != f.Hash {
			return &helper.CrossFound{Error: "the match is gone"}, nil
		}
		return &r.Found[0], nil
	}
	got, err := one(false)
	if err != nil {
		return "", err
	}
	if got.Error != "" {
		return textFailed + ": " + got.Error, nil
	}
	// The guard comes first, so a refused torrent leaves no files behind.
	if s.d.CheckTorrent == nil || s.d.CheckTorrent(got.Torrent, t.Spec.Domains) != nil {
		return textGuard, nil
	}
	linked, err := one(true)
	if err != nil {
		return "", err
	}
	if linked.Copied {
		return textCopied, nil
	}
	if linked.Error != "" || linked.SavePath == "" {
		return textFailed + ": " + linked.Error, nil
	}
	// The very bytes that were checked.
	if err := s.d.Add(ctx, slug, got.Torrent, linked.SavePath, helper.CrossCategory); err != nil {
		return textFailed + ": the torrent client did not take it", nil
	}
	// Adding can be slow to show up. Until it is checked it stays stopped.
	for i := 0; ; i++ {
		if err = s.d.Recheck(ctx, slug, f.Hash); err == nil || i == 4 {
			break
		}
		time.Sleep(s.d.Poll / 10)
	}
	return textChecking, nil
}

func (s *Service) event(ctx context.Context, slug, level, text string) {
	if err := s.d.Store.AddEvent(ctx, slug, level, text); err != nil {
		log.Printf("cross-seed: %v", err)
	}
}

func (s *Service) result(r Result) {
	s.st.Results = append([]Result{r}, s.st.Results...)
	if len(s.st.Results) > maxResults {
		s.st.Results = s.st.Results[:maxResults]
	}
}

// collect remembers what this run added. cross-seed exits before the checks of
// the last torrents are done, so starting them is up to us.
func (s *Service) collect(ctx context.Context, a *Run) {
	items, err := s.d.Torrents(ctx, a.Slug)
	if err != nil {
		log.Printf("cross-seed: the new torrents of %s could not be listed", a.Slug)
		return
	}
	st := s.silo(a.Slug)
	for _, i := range items {
		known := slices.ContainsFunc(st.Pending, func(p pending) bool { return p.Hash == i.Hash })
		if i.Category == helper.CrossCategory && i.AddedOn >= a.Start.Unix()-5 && !known {
			st.Pending = append(st.Pending, pending{Hash: i.Hash, Name: i.Name})
		}
	}
}

// settleAll starts torrents whose every byte was checked, with mu held.
// Anything else stays paused.
func (s *Service) settleAll(ctx context.Context) error {
	var errs []error
	changed := false
	for slug, st := range s.st.Silos {
		if len(st.Pending) == 0 || s.d.Phase(slug) != core.Running {
			continue
		}
		items, err := s.d.Torrents(ctx, slug)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		by := map[string]Item{}
		for _, i := range items {
			by[i.Hash] = i
		}
		var keep []pending
		for _, p := range st.Pending {
			i, ok := by[p.Hash]
			text := ""
			switch {
			case !ok:
				changed = true
				continue
			case i.State == "stoppedUP" || i.State == "pausedUP":
				if i.Progress < 1 {
					keep = append(keep, p)
					continue
				}
				if err := s.d.Resume(ctx, slug, p.Hash); err != nil {
					errs = append(errs, err)
					keep = append(keep, p)
					continue
				}
				text = textSeeding
			case i.finished():
				text = textSeeding
			case i.State == "stoppedDL" || i.State == "pausedDL":
				now := s.d.Now()
				if p.BadSince.IsZero() {
					p.BadSince, changed = now, true
				}
				if now.Sub(p.BadSince) < badAfter {
					keep = append(keep, p)
					continue
				}
				text = textWrong
				s.event(ctx, slug, "warn", "A cross-seed match had wrong contents and stays paused. Do not resume it: remove it without deleting files. "+p.Name)
			default:
				p.BadSince = time.Time{}
				keep = append(keep, p)
				continue
			}
			changed = true
			s.retitle(slug, p, text)
		}
		st.Pending = keep
	}
	if changed {
		errs = append(errs, s.save(ctx))
	}
	return errors.Join(errs...)
}

func (s *Service) retitle(slug string, p pending, text string) {
	for i := range s.st.Results {
		r := &s.st.Results[i]
		if r.Slug == slug && r.Hash != "" && strings.HasPrefix(strings.ToLower(p.Hash), r.Hash) {
			r.Result = text
			return
		}
	}
	s.result(Result{At: s.d.Now(), Slug: slug, Name: p.Name, Result: text, Hash: p.Hash[:min(8, len(p.Hash))]})
}

// startNext starts a waiting search, or one that is due, with mu held.
func (s *Service) startNext(ctx context.Context) error {
	set, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if len(s.queue) > 0 {
		slug := s.queue[0]
		if s.silo(slug).Adding != nil {
			return nil // a new search would throw the old matches away
		}
		s.queue = s.queue[1:]
		return s.launch(ctx, slug, set)
	}
	if !set.Auto {
		return nil
	}
	silos, err := s.d.Store.ListSilos(ctx)
	if err != nil {
		return err
	}
	now, changed, slug := s.d.Now(), false, ""
	var due time.Time
	for i := range silos {
		t := &silos[i]
		st := s.silo(t.Spec.Slug)
		if Allowed(t) != nil || st.Halted != "" || st.Adding != nil {
			continue
		}
		if st.Next.IsZero() {
			st.Next, changed = s.next(set, true), true
		}
		if s.d.Phase(t.Spec.Slug) == core.Running && !st.Next.After(now) && (slug == "" || st.Next.Before(due)) {
			slug, due = t.Spec.Slug, st.Next
		}
	}
	if slug != "" {
		return s.launch(ctx, slug, set)
	}
	if changed {
		return s.save(ctx)
	}
	return nil
}

// launch starts one search, with mu held. A silo that cannot search now waits
// for its next turn, so it never blocks the others.
func (s *Service) launch(ctx context.Context, slug string, set Settings) error {
	st := s.silo(slug)
	st.Next = s.next(set, false)
	now := s.d.Now()
	run := &Run{Slug: slug, Start: now}
	err := func() error {
		setup, t, err := s.setup(ctx, slug, s.left(slug, set))
		if err != nil {
			return err
		}
		run.Limit = setup.Limit
		run.Deadline = now.Add(time.Duration(setup.Limit)*time.Duration(setup.DelaySecs+60)*time.Second + time.Hour)
		_, err = s.d.Helper.Call(ctx, "cross-start", helper.Request{Silo: t.Spec, Cross: setup})
		return err
	}()
	if err != nil {
		run.End, run.Error = &now, helper.Redact(err.Error())
		st.Last = run
		s.event(ctx, slug, "warn", "Cross-seed did not start: "+run.Error)
	} else {
		s.st.Active = run
	}
	return s.save(ctx)
}

func (s *Service) setup(ctx context.Context, slug string, limit int) (*helper.CrossSetup, *core.Silo, error) {
	if limit < 1 {
		return nil, nil, errors.New("today's search limit is used up")
	}
	all, err := s.d.Store.ListSilos(ctx)
	if err != nil {
		return nil, nil, err
	}
	var t *core.Silo
	for i := range all {
		if all[i].Spec.Slug == slug {
			t = &all[i]
		}
	}
	if t == nil {
		return nil, nil, core.ErrNotFound
	}
	if err := Allowed(t); err != nil {
		return nil, nil, err
	}
	p, err := s.d.Prowlarr(ctx)
	if err != nil {
		return nil, nil, err
	}
	conf, err := s.d.Helper.Call(ctx, "config", helper.Request{})
	if err != nil {
		return nil, nil, err
	}
	if conf.Config == nil {
		return nil, nil, errors.New("the helper did not say where files are stored")
	}
	items := map[string][]Item{}
	if items[slug], err = s.d.Torrents(ctx, slug); err != nil {
		return nil, nil, err
	}
	for _, o := range Sources(t, all) {
		// A stopped silo cannot say which of its torrents are finished.
		if s.d.Phase(o.Spec.Slug) != core.Running {
			continue
		}
		if l, err := s.d.Torrents(ctx, o.Spec.Slug); err == nil {
			items[o.Spec.Slug] = l
		}
	}
	c, err := Build(t, all, items, conf.Config.Storage, p, limit, s.d.Shuffle)
	return c, t, err
}

// SiloStatus is one row of GET /api/cross.
type SiloStatus struct {
	Slug    string     `json:"slug"`
	Cross   core.Cross `json:"cross"`
	Running bool       `json:"running"` // searching, or adding matches
	Waiting bool       `json:"waiting"`
	LastRun *time.Time `json:"last_run"`
	Last    *Run       `json:"last"`
	Next    *time.Time `json:"next"`
	// Why says why this silo does not search. "" if it does.
	Why string `json:"why"`
}

// Status is the answer to GET /api/cross.
type Status struct {
	Silos   []SiloStatus `json:"silos"`
	Results []Result     `json:"results"` // newest first
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	out := Status{Silos: []SiloStatus{}, Results: []Result{}}
	silos, err := s.d.Store.ListSilos(ctx)
	if err != nil {
		return out, err
	}
	v := s.view.Load()
	if v == nil {
		s.mu.Lock()
		err := s.load(ctx)
		s.mu.Unlock()
		if err != nil {
			return out, err
		}
		v = s.view.Load()
	}
	for i := range silos {
		t := &silos[i]
		st := v.st.Silos[t.Spec.Slug]
		if st == nil {
			st = &siloState{}
		}
		r := SiloStatus{Slug: t.Spec.Slug, Cross: WithDefaults(t.Cross), Waiting: slices.Contains(v.queue, t.Spec.Slug), Last: st.Last, Why: st.Halted}
		r.Cross.APIKey = ""
		if a := v.st.Active; a != nil && a.Slug == t.Spec.Slug {
			r.Running, r.Last = true, a
		}
		r.Running = r.Running || st.Adding != nil
		if r.Last != nil {
			at := r.Last.Start
			r.LastRun = &at
		}
		if err := Allowed(t); err != nil {
			r.Why = err.Error()
		} else if !st.Next.IsZero() {
			n := st.Next
			r.Next = &n
		}
		out.Silos = append(out.Silos, r)
	}
	sort.Slice(out.Silos, func(i, j int) bool { return out.Silos[i].Slug < out.Silos[j].Slug })
	out.Results = append(out.Results, v.st.Results...)
	return out, nil
}
