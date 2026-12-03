package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"tim/internal/core"
	"tim/internal/spec"
)

// Tracker is one tracker that was added to Prowlarr.
type Tracker struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Slug       string `json:"slug"` // "" = in no silo
	Definition string `json:"definition"`
	URL        string `json:"url"`
	Enabled    bool   `json:"enabled"`
	Problem    string `json:"problem"` // what is not safe about it, "" = nothing
	Waiting    bool   `json:"waiting"` // it is turned on when its silo runs. Set by internal/api
}

// NewTracker is what a person filled in.
type NewTracker struct {
	Definition string         `json:"definition"`
	Name       string         `json:"name"`
	URL        string         `json:"url"`
	Fields     map[string]any `json:"fields"`
}

// Trackers lists everything in Prowlarr, with its silo and what is unsafe.
func Trackers(ctx context.Context, silos []core.Silo, cfg Config) ([]Tracker, error) {
	w, err := newWork(silos, cfg)
	if err != nil {
		return nil, err
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, err
	}
	out := []Tracker{}
	for _, ix := range w.ps.indexers {
		out = append(out, w.tracker(ix))
	}
	return out, nil
}

func (w *work) tracker(ix obj) Tracker {
	t := Tracker{ID: ix.id(), Name: ix.name(), Definition: clip(ix.str("definitionName"), maxText), Enabled: ix.flag("enable"), URL: clip(site(ix), maxText)}
	if s := w.owner(ix.id()); s != nil {
		t.Slug = s.Spec.Slug
	}
	if p := w.problem(ix); p != "" {
		t.Problem = p + "."
	}
	return t
}

// baseURL is the address Prowlarr uses for an indexer.
func baseURL(ix obj) string {
	raw := ix.fieldStr("baseUrl")
	if l, _ := ix["indexerUrls"].([]any); raw == "" && len(l) > 0 {
		raw, _ = l[0].(string)
	}
	return strings.TrimSpace(raw)
}

// site is that address without its path, which could hold a passkey.
func site(ix obj) string {
	u, err := url.Parse(baseURL(ix))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/"
}

// problem says why a tracker must not be on, "" if it may.
func (w *work) problem(ix obj) string {
	if t := w.unsafe(ix); t != "" {
		return t
	}
	if ix.flag("redirect") {
		return "Redirect is on, so Sonarr, Radarr and Lidarr would contact the tracker themselves"
	}
	if err := checkSite(baseURL(ix), w.owner(ix.id())); err != nil {
		return strings.TrimSuffix(err.Error(), ".")
	}
	return ""
}

// checkSite refuses an address that the silo's proxy would refuse too.
func checkSite(raw string, s *core.Silo) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return userErr("The address must look like https://name.")
	}
	if u.Scheme != "https" && !s.Spec.AllowHTTP {
		return userErr("The address must start with https://.")
	}
	if h := hostOf(raw); !spec.HostAllowed(h, s.Spec.Domains) {
		return userErr("The site %s is not one of the domains of silo %s.", short(h), s.Spec.Slug)
	}
	return nil
}

func short(s string) string {
	return ctrlRe.ReplaceAllString(clip(s, 100), " ")
}

// forSilo is newWork for a call about one silo.
func forSilo(silos []core.Silo, cfg Config, slug string) (*work, *core.Silo, error) {
	w, err := newWork(slices.Clone(silos), cfg)
	if err != nil {
		return nil, nil, err
	}
	for i := range w.silos {
		if w.silos[i].Spec.Slug == slug {
			return w, &w.silos[i], nil
		}
	}
	return nil, nil, userErr("There is no silo %q.", short(slug))
}

// forTracker also reads Prowlarr and finds the tracker, which must be in that
// silo. It is nil if Prowlarr does not have it. alone: it must be in no other silo.
func forTracker(ctx context.Context, silos []core.Silo, cfg Config, slug string, id int, alone bool) (*work, *core.Silo, obj, error) {
	w, s, err := forSilo(silos, cfg, slug)
	if err != nil {
		return nil, nil, nil, err
	}
	switch own := w.owners(id); {
	case !slices.Contains(s.Indexers, id):
		return nil, nil, nil, notMine(slug)
	case alone && len(own) > 1:
		return nil, nil, nil, userErr("This tracker is in more than one silo. Remove it from one of them first.")
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, nil, nil, err
	}
	return w, s, w.ps.indexer(id), nil
}

func (s *prowlState) indexer(id int) obj {
	for _, ix := range s.indexers {
		if ix.id() == id {
			return ix
		}
	}
	return nil
}

func notMine(slug string) error { return userErr("This tracker does not belong to silo %s.", slug) }

func gone() error { return userErr("Prowlarr does not have this tracker any more.") }

// AddTracker puts a tracker into Prowlarr. It is off and has its silo's tag from
// its first moment, and the silo's proxy is there before it. Nothing here
// contacts the tracker.
//
// It refuses until cfg.DefinitionsDone: without the definitions on its disk,
// Prowlarr would ask its makers for this one by name, from the home address.
func AddTracker(ctx context.Context, silos []core.Silo, cfg Config, slug string, in NewTracker) (Tracker, error) {
	w, s, err := forSilo(silos, cfg, slug)
	if err != nil {
		return Tracker{}, err
	}
	if s.ProxyPass == "" || w.cfg.GeneralPass == "" {
		return Tracker{}, fmt.Errorf("silo %s has no passwords yet", slug)
	}
	if !w.cfg.DefinitionsDone {
		return Tracker{}, errNoDefinitions
	}
	d, err := definition(ctx, w.cfg, in.Definition)
	if err != nil {
		return Tracker{}, err
	}
	ix, err := d.fill(in, s)
	if err != nil {
		return Tracker{}, err
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return Tracker{}, err
	}
	for _, o := range w.ps.indexers {
		if sameName(o.str("name"), ix.str("name")) {
			return Tracker{}, userErr("Prowlarr already has a tracker named %q. Choose another name.", short(o.str("name")))
		}
	}
	if w.proxyWrong(s) != "" {
		// The same steps in the same order as Sync.
		if _, err := w.syncProwlarr(ctx); err != nil {
			return Tracker{}, err
		}
		if t := w.proxyWrong(s); t != "" {
			return Tracker{}, fmt.Errorf("silo %s is not ready in Prowlarr: %s", slug, t)
		}
	}
	tag := w.ps.tags[tagName(slug)]
	profile, err := w.p.profile(ctx)
	if err != nil {
		return Tracker{}, err
	}
	for k, v := range map[string]any{"enable": false, "redirect": false, "tags": []int{tag}, "appProfileId": profile} {
		ix[k] = v
	}
	before := ids(w.ps.indexers)
	// Once it is sent, it has to be finished or undone: giving up halfway would
	// leave a tracker nobody knows of.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var made obj
	err = w.p.call(ctx, "POST", pIndexer, ix, &made)
	id := made.id()
	if err == nil && (id < 1 || slices.Contains(before, id)) {
		id, err = 0, w.p.unreadable() // not a new tracker
	}
	if err == nil {
		made, err = w.added(ctx, s, id, ix)
	}
	if err == nil {
		return w.tracker(made), nil
	}
	// A clear "no" left nothing behind. After anything else, like 504 from a web
	// server in between, the tracker may be there.
	no := (*refused)(nil)
	if clear := errors.As(err, &no) && slices.Contains([]int{400, 401, 403, 404}, no.code); !clear || id > 0 {
		w.undo(ctx, id, ix.str("name"), before)
	}
	return Tracker{}, in.hide(person(err, "Prowlarr did not accept it"))
}

// hide removes what the person typed in, in case Prowlarr repeats it.
func (in NewTracker) hide(err error) error {
	t := err.Error()
	for _, v := range in.Fields {
		if s, ok := v.(string); ok && len(strings.TrimSpace(s)) > 3 {
			t = strings.ReplaceAll(t, strings.TrimSpace(s), "(hidden)")
		}
	}
	if ue := (*UserError)(nil); errors.As(err, &ue) {
		return &UserError{t}
	}
	if t == err.Error() {
		return err
	}
	return errors.New(t)
}

// added reads the new tracker back: what counts is what Prowlarr really has.
func (w *work) added(ctx context.Context, s *core.Silo, id int, want obj) (obj, error) {
	w.give(s, id)
	var err error
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, err
	}
	ix := w.ps.indexer(id)
	switch {
	case ix == nil:
		return nil, errors.New("Prowlarr did not keep the tracker")
	case ix.flag("enable"):
		return nil, errors.New("Prowlarr turned the tracker on by itself, so it was removed again")
	case ix.str("implementation") != want.str("implementation") || baseURL(ix) != baseURL(want):
		return nil, errors.New("Prowlarr changed the tracker's address, so it was removed again")
	}
	if t := w.problem(ix); t != "" {
		return nil, userErr("%s. It was removed again.", t)
	}
	return ix, nil
}

// give puts a new number into a silo. Another silo that lists it has it from an
// earlier Prowlarr: this one did not have the number a moment ago.
func (w *work) give(s *core.Silo, id int) {
	for i := range w.silos {
		w.silos[i].Indexers = Without(w.silos[i].Indexers, id)
	}
	s.Indexers = append(s.Indexers, id)
}

// Without is the list without one number. The list itself stays as it is.
func Without(l []int, id int) []int {
	return slices.DeleteFunc(slices.Clone(l), func(x int) bool { return x == id })
}

// undo removes what a failed AddTracker left. Without a number it looks for a
// new tracker of that name.
func (w *work) undo(ctx context.Context, id int, name string, before []int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if id == 0 {
		l, _ := w.p.list(ctx, pIndexer)
		for _, o := range l {
			if o.str("name") == name && !slices.Contains(before, o.id()) {
				id = o.id()
			}
		}
	}
	if id > 0 {
		w.p.remove(ctx, id)
	}
}

func (p *Prowlarr) remove(ctx context.Context, id int) error {
	return p.call(ctx, "DELETE", pIndexer+"/"+strconv.Itoa(id), nil, nil)
}

// profile is the sync profile for a new tracker. Prowlarr needs one.
func (p *Prowlarr) profile(ctx context.Context) (int, error) {
	l, err := p.list(ctx, "/api/v1/appprofile")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range l {
		if n == 0 || o.id() < n {
			n = o.id()
		}
	}
	if n == 0 {
		return 0, errors.New("Prowlarr has no sync profile. Add one under Settings > Apps")
	}
	return n, nil
}

// person turns Prowlarr's "no" into something a person can act on.
func person(err error, what string) error {
	if no := (*refused)(nil); errors.As(err, &no) && no.code == 400 {
		if no.msg == "" {
			return userErr("%s.", what)
		}
		return userErr("%s: %s", what, no.msg)
	}
	return err
}

// EnableTracker turns a tracker on or off. On only if everything read from
// Prowlarr just now is safe, and it goes off again if it is not safe afterwards.
// It also ties the tracker to its silo's client in the apps: Prowlarr hands it
// to them in the background, which may have been after the last Sync.
func EnableTracker(ctx context.Context, silos []core.Silo, cfg Config, slug string, id int, on bool) (Tracker, error) {
	w, s, ix, err := forTracker(ctx, silos, cfg, slug, id, on)
	if err != nil {
		return Tracker{}, err
	}
	if ix == nil {
		return Tracker{}, gone()
	}
	if !on {
		if ix.flag("enable") {
			if err := w.p.bulk(ctx, pIndexer, []int{id}, obj{"enable": false}); err != nil {
				return Tracker{}, err
			}
		}
		return w.readBack(ctx, id, false)
	}
	was := ix.flag("enable")
	why := w.problem(ix)
	if why != "" {
		why += "."
	} else if why = w.hostWrong(); why != "" {
		why += " Apply the settings first."
	}
	if why != "" {
		if !was {
			return Tracker{}, userErr("It stays off. %s", why)
		}
		if err := w.p.bulk(ctx, pIndexer, []int{id}, obj{"enable": false}); err != nil {
			return Tracker{}, errors.New("the tracker is on although it is not safe. " + err.Error())
		}
		return Tracker{}, userErr("It was turned off. %s", why)
	}
	// A bulk edit itself contacts nobody. An app that gets the tracker then tries
	// it, through Prowlarr and so through the silo's proxy.
	if !was {
		if err := w.p.bulk(ctx, pIndexer, []int{id}, obj{"enable": true}); err != nil {
			return Tracker{}, err
		}
	}
	t, err := w.readBack(context.WithoutCancel(ctx), id, true)
	if err != nil || t.Problem != "" || !t.Enabled {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		off := w.p.bulk(ctx, pIndexer, []int{id}, obj{"enable": false})
		switch {
		case off != nil:
			return Tracker{}, errors.New("the tracker may be on although it is not safe. " + off.Error())
		case err == nil:
			err = userErr("It was turned off again. %s", pick(t.Problem != "", t.Problem, "Prowlarr did not turn it on."))
		}
		return Tracker{}, err
	}
	if !was {
		w.tieApps(ctx, s)
	}
	return t, nil
}

func (w *work) readBack(ctx context.Context, id int, on bool) (Tracker, error) {
	var err error
	if w.ps, err = w.p.load(ctx); err != nil {
		return Tracker{}, err
	}
	ix := w.ps.indexer(id)
	if ix == nil {
		return Tracker{}, gone()
	}
	if ix.flag("enable") && !on {
		return Tracker{}, errors.New("Prowlarr did not turn the tracker off")
	}
	return w.tracker(ix), nil
}

// tieApps gives the tracker its silo's client in every app. Trouble here is not
// fatal: the guard refuses a torrent that reaches the wrong silo, and Audit and
// Sync find it.
func (w *work) tieApps(ctx context.Context, s *core.Silo) {
	if len(w.cfg.Apps) == 0 || s.ArrPass == "" {
		return
	}
	select {
	case <-time.After(settle): // Prowlarr passes it on in the background
	case <-ctx.Done():
		return
	}
	for _, ac := range w.cfg.Apps {
		a := NewApp(ac.Kind, ac.Name, ac.URL, ac.Key, w.cfg.HTTP)
		if a == nil {
			continue
		}
		if st, err := a.load(ctx); err == nil {
			w.tieIndexers(ctx, a, st)
		}
	}
}

// TestTracker has Prowlarr try the tracker, through its silo's proxy.
func TestTracker(ctx context.Context, silos []core.Silo, cfg Config, slug string, id int) error {
	w, _, ix, err := forTracker(ctx, silos, cfg, slug, id, true)
	if err != nil {
		return err
	}
	if ix == nil {
		return gone()
	}
	// Prowlarr picks the proxy by the tags it is sent.
	if t := w.problem(ix); t != "" {
		return userErr("It was not tested. %s.", t)
	}
	err = w.p.call(ctx, "POST", pIndexer+"/test", ix, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return userErr("The test took too long. The tracker or the silo's way out does not answer.")
	}
	// Prowlarr's own text is long and tells people to change their DNS.
	if no := (*refused)(nil); errors.As(err, &no) && strings.HasPrefix(no.msg, "Unable to connect to indexer") {
		return userErr("The test failed. The tracker could not be reached through its silo.")
	}
	return person(err, "The test failed")
}

// RemoveTracker takes a tracker out of Prowlarr. removed is false if the silo only
// has to forget the number: the tracker is gone, or it is not this silo's. A new
// Prowlarr counts from 1 again, so an old number can lead to another silo's tracker.
func RemoveTracker(ctx context.Context, silos []core.Silo, cfg Config, slug string, id int) (removed bool, err error) {
	w, s, err := forSilo(silos, cfg, slug)
	if err != nil {
		return false, err
	}
	if !slices.Contains(s.Indexers, id) {
		return false, notMine(slug)
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return false, err
	}
	ix := w.ps.indexer(id)
	if ix == nil {
		return false, nil
	}
	site, many := w.siloOfHost(indexerHost(ix)), len(w.owners(id)) > 1
	switch {
	case site != nil && site != s || site == nil && many:
		return false, nil
	case many:
		return false, userErr("Another silo lists this tracker too. Remove it there first. It stays in Prowlarr then.")
	}
	return true, w.p.remove(ctx, id)
}

var (
	nameMax  = 100
	valueMax = 8 << 10
	oddRe    = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

// fill makes the record to save from what a person filled in.
func (d *schema) fill(in NewTracker, s *core.Silo) (obj, error) {
	ix, err := d.record()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = d.Name
	}
	if oddRe.MatchString(name) || utf8.RuneCountInString(name) > nameMax {
		return nil, userErr("The name is too long or contains odd characters.")
	}
	address := strings.TrimSpace(in.URL)
	if err := checkSite(address, s); err != nil {
		return nil, err
	}
	// Prowlarr may swap a tracker's old address for a new one on another site,
	// so only the addresses it lists now will do.
	if d.fixed && !slices.Contains(d.URLs, address) {
		return nil, userErr("Choose one of the addresses that Prowlarr knows for this tracker.")
	}
	ix.setField("baseUrl", address)
	for _, f := range d.fields(ix) {
		v, given := in.Fields[f.Name]
		if !given || f.Type == "info" {
			continue
		}
		v, err := f.check(v, s)
		if err != nil {
			return nil, err
		}
		// Left empty is not the same as an empty text for every tracker.
		if v == "" && ix.field(f.Name) == nil {
			v = nil
		}
		ix.setField(f.Name, v)
	}
	known := d.fields(ix)
	for n := range in.Fields {
		if !slices.ContainsFunc(known, func(f Field) bool { return f.Name == n }) {
			return nil, userErr("This tracker has no setting called %q.", short(n))
		}
	}
	ix["name"] = name
	delete(ix, "id")
	delete(ix, "presets")
	return ix, nil
}

// text makes the number 1 and the text "1" the same: a web page may send either.
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// check makes sure a value fits its field.
func (f Field) check(v any, s *core.Silo) (any, error) {
	label := short(f.Label)
	switch f.Type {
	case "checkbox":
		if b, ok := v.(bool); ok {
			return b, nil
		}
	case "number":
		switch n := v.(type) {
		case nil:
			return nil, nil
		case float64:
			return n, nil
		case string:
			if strings.TrimSpace(n) == "" {
				return nil, nil
			}
			if x, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil && x >= 0 && x < 1e12 {
				return x, nil
			}
		}
		return nil, userErr("%s must be a number.", label)
	case "select":
		for _, o := range f.Options {
			if text(o.Value) == text(v) {
				return o.Value, nil
			}
		}
	default:
		t, ok := v.(string)
		if v == nil {
			return "", nil
		}
		t = strings.TrimSpace(t)
		if !ok || len(t) > valueMax || oddRe.MatchString(t) {
			return nil, userErr("%s is too long or contains odd characters.", label)
		}
		// Some trackers have a second address, for example for their API.
		if l := strings.ToLower(t); strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") {
			if err := checkSite(t, s); err != nil {
				return nil, userErr("%s: %s", label, err.Error())
			}
		}
		return t, nil
	}
	return nil, userErr("%s has a value that is not possible.", label)
}
