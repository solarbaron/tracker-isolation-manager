package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tim/internal/arr"
	"tim/internal/core"
)

const (
	wantedKey   = "trackers.wanted" // setting: savedWishes
	wantedRetry = time.Minute
	maxIndexers = 50 // per silo
)

// trackers keeps the changes to the trackers in Prowlarr apart.
type trackers struct {
	one  sync.Mutex // one change at a time
	mu   sync.Mutex // reading, changing and saving the wishes is one step
	next time.Time  // when the wishes are tried again after a failure
	told map[string]string
}

// wishes are the trackers to turn on once their silo runs: slug -> Prowlarr's ids.
type wishes map[string][]int

// savedWishes belong to the Prowlarr with this key. A newly installed one counts its
// trackers from 1 again, so there the same number is another tracker.
type savedWishes struct {
	// These names cannot be a silo's, so wishes saved without a key are not read wrong.
	KeyHash string `json:"key_hash"` // "" = no key
	BySilo  wishes `json:"by_silo"`
}

// loadWanted: what was saved, and as the second one what still counts.
func (s *Server) loadWanted(ctx context.Context) (saved, now savedWishes, err error) {
	if _, err = s.d.Store.GetSetting(ctx, wantedKey, &saved); err != nil {
		return saved, now, err
	}
	now = savedWishes{BySilo: wishes{}}
	if s.d.Arr == nil {
		return saved, now, nil
	}
	a, err := s.d.Arr.Load(ctx)
	if err != nil {
		return saved, now, err
	}
	if a.Prowlarr.Key != "" {
		now.KeyHash = keyHash(a.Prowlarr.Key)
	}
	if saved.KeyHash == now.KeyHash {
		for slug, l := range saved.BySilo {
			now.BySilo[slug] = slices.Clone(l)
		}
	}
	return saved, now, nil
}

// dropOldWanted forgets the wishes for an earlier Prowlarr. Without a key nothing is
// known about Prowlarr, so they stay.
func (s *Server) dropOldWanted(ctx context.Context) {
	saved, now, err := s.loadWanted(ctx)
	if err == nil && len(saved.BySilo) > 0 && saved.KeyHash != now.KeyHash && now.KeyHash != "" {
		s.changeWanted(ctx, func(wishes) {})
	}
}

// markWaiting says which trackers wait for their silo.
func (s *Server) markWaiting(ctx context.Context, l []arr.Tracker) error {
	_, w, err := s.loadWanted(ctx)
	for i := range l {
		l[i].Waiting = !l[i].Enabled && slices.Contains(w.BySilo[l[i].Slug], l[i].ID)
	}
	return err
}

// setWanted remembers or forgets that a tracker should be turned on.
func (s *Server) setWanted(ctx context.Context, slug string, id int, on bool) error {
	return s.changeWanted(ctx, func(w wishes) {
		w[slug] = slices.DeleteFunc(w[slug], func(x int) bool { return x == id })
		if on {
			w[slug] = append(w[slug], id)
		}
	})
}

func (s *Server) changeWanted(ctx context.Context, f func(wishes)) error {
	s.trk.mu.Lock()
	defer s.trk.mu.Unlock()
	saved, w, err := s.loadWanted(ctx)
	if err != nil {
		return err
	}
	f(w.BySilo)
	for k, l := range w.BySilo {
		if len(l) == 0 {
			delete(w.BySilo, k)
		}
	}
	if len(saved.BySilo)+len(w.BySilo) == 0 || fmt.Sprint(w) == fmt.Sprint(saved) {
		return nil
	}
	return s.d.Store.PutSetting(ctx, wantedKey, w)
}

// enableWanted turns on the trackers that only waited for their silo to run.
func (s *Server) enableWanted(ctx context.Context) {
	s.dropOldWanted(ctx)
	due := func() map[int]string {
		_, w, err := s.loadWanted(ctx)
		out := map[int]string{}
		if err != nil {
			return out
		}
		for slug, l := range w.BySilo {
			for _, id := range l {
				if s.running(slug) {
					out[id] = slug
				}
			}
		}
		return out
	}
	if time.Now().Before(s.trk.next) || len(due()) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, arrTime)
	defer cancel()
	s.trk.one.Lock()
	defer s.trk.one.Unlock()
	s.trk.next = time.Now().Add(wantedRetry)
	list, err := s.d.Arr.Trackers(ctx)
	if err != nil {
		return
	}
	failed := false
	// Read the wishes again: while waiting, a person may have turned one off.
	for id, slug := range due() {
		x, err := s.d.Store.GetSilo(ctx, slug)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			failed = true
			continue
		}
		i := slices.IndexFunc(list, func(t arr.Tracker) bool { return t.ID == id })
		if err != nil || i < 0 || !slices.Contains(x.Indexers, id) || list[i].Enabled {
			s.setWanted(ctx, slug, id, false) // gone, moved, or on already
			continue
		}
		t, err := s.d.Arr.EnableTracker(ctx, slug, id, true)
		if err != nil {
			failed = true
			why, _ := s.plain(ctx, err, x)
			why = sentence(why)
			if k := slug + "/" + strconv.Itoa(id); s.trk.told[k] != why {
				s.trk.told[k] = why
				s.event(ctx, slug, "warn", "The tracker "+list[i].Name+" could not be turned on yet. "+why)
			}
			continue
		}
		s.setWanted(ctx, slug, id, false)
		s.event(ctx, slug, "info", "The tracker "+t.Name+" was turned on, because the silo runs now.")
	}
	if !failed {
		s.trk.next = time.Time{}
	}
}

// trackerError: what a person can fix is said as it is, with the given status.
// secrets are what the person typed in, in case Prowlarr repeats it.
func (s *Server) trackerError(ctx context.Context, status int, err error, x *core.Silo, secrets ...string) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	text, fixable := s.plain(ctx, err, x, secrets...)
	switch {
	case fixable:
		return fail(status, "%s", text)
	case errors.Is(err, context.DeadlineExceeded):
		return fail(504, "Prowlarr: it took too long.")
	case strings.HasPrefix(text, "Prowlarr"):
		return fail(502, "%s", sentence(text))
	}
	return fail(502, "Prowlarr: %s", text)
}

// maxFromProwlarr is the longest answer about Prowlarr that is sent to the page.
const maxFromProwlarr = 4 << 20

// okBounded is ok for what comes from Prowlarr, which may be hacked or broken.
func okBounded(w http.ResponseWriter, v any) error {
	large := fail(502, "Prowlarr's answer is too large.")
	if jsonSize(reflect.ValueOf(v), maxFromProwlarr) > maxFromProwlarr {
		return large
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxFromProwlarr {
		return large
	}
	return ok(w, json.RawMessage(b))
}

// jsonSize is about how long v is as JSON. It stops soon after max. Unlike
// json.Marshal it makes no copy: a text can take six times its size as JSON.
func jsonSize(v reflect.Value, max int) (n int) {
	add := func(x reflect.Value) bool {
		n += 1 + jsonSize(x, max-n)
		return n <= max
	}
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		for i := 0; i < len(s) && n <= max; i++ {
			switch c := s[i]; {
			case c < ' ' && c != '\n' && c != '\r' && c != '\t', c == '<', c == '>', c == '&':
				n += 6
			default:
				n++
			}
		}
	case reflect.Struct:
		for _, x := range v.Fields() {
			if !add(x) {
				break
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len() && add(v.Index(i)); i++ {
		}
	case reflect.Map:
		for k, x := range v.Seq2() {
			if !add(k) || !add(x) {
				break
			}
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			add(v.Elem())
		}
	}
	return n
}

// GET /api/trackers
func (s *Server) listTrackers(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := context.WithTimeout(r.Context(), arrTime)
	defer cancel()
	l, err := s.d.Arr.Trackers(ctx)
	if err != nil {
		return s.trackerError(ctx, 409, err, nil)
	}
	if err := s.markWaiting(ctx, l); err != nil {
		return err
	}
	return okBounded(w, map[string]any{"trackers": orEmpty(l)})
}

// GET /api/trackers/definitions
func (s *Server) listDefinitions(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := context.WithTimeout(r.Context(), arrTime)
	defer cancel()
	l, err := s.d.Arr.Definitions(ctx)
	if err != nil {
		return s.trackerError(ctx, 409, err, nil)
	}
	for i := range l {
		l[i].URLs = orEmpty(l[i].URLs)
	}
	return okBounded(w, map[string]any{"definitions": orEmpty(l)})
}

// GET /api/trackers/definitions/{id}
func (s *Server) getDefinition(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := context.WithTimeout(r.Context(), arrTime)
	defer cancel()
	id := r.PathValue("id")
	l, err := s.d.Arr.Definitions(ctx)
	if err != nil {
		return s.trackerError(ctx, 409, err, nil)
	}
	if !slices.ContainsFunc(l, func(d arr.Definition) bool { return d.ID == id }) {
		return fail(404, "Prowlarr does not know this tracker.")
	}
	d, fields, err := s.d.Arr.DefinitionFields(ctx, id)
	if err != nil {
		return s.trackerError(ctx, 409, err, nil)
	}
	d.URLs = orEmpty(d.URLs)
	fields = slices.Clone(orEmpty(fields))
	for i := range fields {
		f := &fields[i]
		f.Options = orEmpty(f.Options)
		if f.Secret || f.Type == "password" {
			f.Value = ""
		}
	}
	return okBounded(w, map[string]any{"definition": d, "fields": fields})
}

// tracker loads the silo and the number in the address. The number must belong
// to this silo.
func (s *Server) tracker(r *http.Request) (*core.Silo, int, error) {
	x, err := s.silo(r)
	if err != nil {
		return nil, 0, err
	}
	if s.d.Arr == nil {
		return nil, 0, errNotYet
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 || !slices.Contains(x.Indexers, id) {
		return nil, 0, fail(404, "This silo does not have this tracker.")
	}
	return x, id, nil
}

const (
	noteWaiting = "It is turned on when the silo runs."
	notRunning  = "The silo is not running. Start it first."
)

// saveError is trouble with TIM's own database, not with Prowlarr.
type saveError struct{ err error }

func (e saveError) Error() string { return e.err.Error() }

// POST /api/silos/{slug}/trackers
func (s *Server) addTracker(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	if s.d.Arr == nil {
		return errNotYet
	}
	var in arr.NewTracker
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	in.Definition, in.Name, in.URL = strings.TrimSpace(in.Definition), strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
	if in.Definition == "" || !plainText(in.Definition, 200) {
		return fail(400, "Choose a tracker.")
	}
	if !plainText(in.Name, 60) {
		return fail(400, "The name is too long or contains odd characters.")
	}
	if !plainText(in.URL, 300) {
		return fail(400, "The address is too long or contains odd characters.")
	}
	if len(in.Fields) > 200 {
		return fail(400, "There are too many fields.")
	}
	typed := []string{in.URL}
	for _, v := range in.Fields {
		if t, isText := v.(string); isText {
			typed = append(typed, t)
		}
	}
	ctx, cancel := work(r, arrTime)
	defer cancel()
	s.trk.one.Lock()
	defer s.trk.one.Unlock()
	slug := x.Spec.Slug
	if x, err = s.d.Store.GetSilo(ctx, slug); err != nil {
		return err
	}
	if len(x.Indexers) >= maxIndexers {
		return fail(409, "This silo has too many trackers in Prowlarr.")
	}
	t, err := s.d.Arr.AddTracker(ctx, slug, in, func(t arr.Tracker) error {
		if err := s.giveIndexer(ctx, slug, t.ID); err != nil {
			return saveError{err}
		}
		return nil
	})
	if se := (saveError{}); errors.As(err, &se) {
		return fmt.Errorf("the new tracker could not be saved: %w", se.err)
	}
	if err != nil {
		return s.trackerError(ctx, 400, err, x, typed...)
	}
	// From here on the tracker exists, and it is off.
	s.event(ctx, slug, "info", "The tracker "+t.Name+" was added to Prowlarr.")
	say := func(err error) string {
		return "It was added, but it is off. " + sentence(s.trackerError(ctx, 409, err, x, typed...).Error())
	}
	_, found, err := s.d.Arr.Sync(ctx)
	note := ""
	switch {
	case err != nil:
		note = say(err)
	case !s.running(slug):
		note = noteWaiting
		if t.Waiting = s.setWanted(ctx, slug, t.ID, true) == nil; !t.Waiting {
			note = "It is off. Turn it on by hand when the silo runs."
		}
	default:
		if on, err := s.d.Arr.EnableTracker(ctx, slug, t.ID, true); err != nil {
			note = say(err)
		} else {
			t = on
		}
	}
	return okBounded(w, map[string]any{"tracker": t, "findings": orEmpty(found), "enabled": t.Enabled, "note": note})
}

// giveIndexer saves the number of a new tracker. Another silo that lists it has it
// from an earlier Prowlarr, so it is taken away there. That comes first: a number
// is never in two silos.
func (s *Server) giveIndexer(ctx context.Context, slug string, id int) error {
	s.save.Lock()
	defer s.save.Unlock()
	all, err := s.d.Store.ListSilos(ctx)
	if err != nil {
		return err
	}
	for i := range all {
		other := all[i].Spec.Slug
		if other == slug || !slices.Contains(all[i].Indexers, id) {
			continue
		}
		if err := s.dropIndexer(ctx, other, id); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
		if err := s.setWanted(ctx, other, id, false); err != nil {
			return err
		}
		s.event(ctx, other, "info", fmt.Sprintf("This silo no longer lists number %d in Prowlarr. It was from an earlier Prowlarr, and now %s has a tracker with this number.", id, slug))
	}
	return s.d.Update(ctx, slug, func(x *core.Silo) error {
		x.Indexers = append(arr.Without(x.Indexers, id), id)
		return nil
	})
}

// dropIndexer takes one of Prowlarr's numbers away from a silo. s.save is held.
func (s *Server) dropIndexer(ctx context.Context, slug string, id int) error {
	return s.d.Update(ctx, slug, func(x *core.Silo) error {
		x.Indexers = arr.Without(x.Indexers, id)
		return nil
	})
}

// POST /api/silos/{slug}/trackers/{id}/{action}
func (s *Server) trackerAction(w http.ResponseWriter, r *http.Request) error {
	x, id, err := s.tracker(r)
	if err != nil {
		return err
	}
	slug, action := x.Spec.Slug, r.PathValue("action")
	if !slices.Contains([]string{"enable", "disable", "test"}, action) {
		return fail(404, "There is no such action.")
	}
	ctx, cancel := work(r, arrTime)
	defer cancel()
	s.trk.one.Lock()
	defer s.trk.one.Unlock()
	if action != "disable" && !s.running(slug) {
		return fail(409, notRunning)
	}
	var t arr.Tracker
	switch action {
	case "enable":
		t, err = s.d.Arr.EnableTracker(ctx, slug, id, true)
	case "disable":
		// First of all, so that it does not come back on by itself.
		if err := s.setWanted(ctx, slug, id, false); err != nil {
			return err
		}
		t, err = s.d.Arr.EnableTracker(ctx, slug, id, false)
	case "test":
		if err = s.d.Arr.TestTracker(ctx, slug, id); err == nil {
			t, err = s.findTracker(ctx, id)
		}
	}
	if err != nil {
		return s.trackerError(ctx, 409, err, x)
	}
	switch action {
	case "enable":
		s.setWanted(ctx, slug, id, false) // done
		s.event(ctx, slug, "info", "The tracker "+t.Name+" was turned on.")
	case "disable":
		s.event(ctx, slug, "info", "The tracker "+t.Name+" was turned off.")
	}
	return okBounded(w, map[string]any{"tracker": t})
}

var errGone = fail(404, "Prowlarr does not have this tracker any more.")

func (s *Server) findTracker(ctx context.Context, id int) (arr.Tracker, error) {
	l, err := s.d.Arr.Trackers(ctx)
	if err == nil {
		err = s.markWaiting(ctx, l)
	}
	if err != nil {
		return arr.Tracker{}, err
	}
	for _, t := range l {
		if t.ID == id {
			return t, nil
		}
	}
	return arr.Tracker{}, errGone
}

// DELETE /api/silos/{slug}/trackers/{id}
func (s *Server) removeTracker(w http.ResponseWriter, r *http.Request) error {
	x, id, err := s.tracker(r)
	if err != nil {
		return err
	}
	slug := x.Spec.Slug
	ctx, cancel := work(r, arrTime)
	defer cancel()
	s.trk.one.Lock()
	defer s.trk.one.Unlock()
	if err := s.setWanted(ctx, slug, id, false); err != nil {
		return err
	}
	t, err := s.findTracker(ctx, id)
	// One that was removed in Prowlarr by hand only has to be forgotten here.
	text := "was removed from Prowlarr."
	if errors.Is(err, errGone) {
		t.Name, err = strconv.Itoa(id), nil
	} else if err == nil {
		var removed bool
		if removed, err = s.d.Arr.RemoveTracker(ctx, slug, id); !removed {
			text = "is no longer listed here. It is still in Prowlarr, because it does not belong to this silo."
		}
	}
	if err != nil {
		return s.trackerError(ctx, 409, err, x)
	}
	s.save.Lock()
	defer s.save.Unlock()
	if err := s.dropIndexer(ctx, slug, id); err != nil {
		return err
	}
	s.event(ctx, slug, "info", "The tracker "+t.Name+" "+text)
	return ok(w, empty{})
}
