package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"tim/internal/arr"
)

// ArrServer is Prowlarr, or the address part of an app.
type ArrServer struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

type ArrApp struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // sonarr, radarr, lidarr
	Name string `json:"name"`
	URL  string `json:"url"`
	Key  string `json:"key"`
}

type ArrSettings struct {
	Prowlarr ArrServer `json:"prowlarr"`
	Apps     []ArrApp  `json:"apps"`
}

type Indexer struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
}

type Finding struct {
	Level string `json:"level"`
	Where string `json:"where"`
	Text  string `json:"text"`
	Fix   bool   `json:"fix"`
}

// Arr stores the Prowlarr and Sonarr/Radarr/Lidarr logins and works with them.
type Arr interface {
	Load(ctx context.Context) (ArrSettings, error)
	Save(ctx context.Context, s ArrSettings) error
	Indexers(ctx context.Context) ([]Indexer, error)
	Audit(ctx context.Context) ([]Finding, error)
	Sync(ctx context.Context) (changes []string, findings []Finding, err error)

	// See the functions of the same name in internal/arr. AddTracker also calls
	// save with the new tracker. If that fails, the tracker is removed again.
	Setup(ctx context.Context, want arr.Login, definitionsDone bool) (changes []string, st arr.SetupState, err error)
	Definitions(ctx context.Context) ([]arr.Definition, error)
	DefinitionFields(ctx context.Context, id string) (arr.Definition, []arr.Field, error)
	Trackers(ctx context.Context) ([]arr.Tracker, error)
	AddTracker(ctx context.Context, slug string, in arr.NewTracker, save func(arr.Tracker) error) (arr.Tracker, error)
	EnableTracker(ctx context.Context, slug string, id int, on bool) (arr.Tracker, error)
	TestTracker(ctx context.Context, slug string, id int) error
	RemoveTracker(ctx context.Context, slug string, id int) (removed bool, err error)
}

const arrTime = 3 * time.Minute

var (
	arrKeyRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)
	arrIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
)

type arrView struct {
	Prowlarr struct {
		URL    string `json:"url"`
		Key    string `json:"key"` // always ""
		HasKey bool   `json:"has_key"`
		Auto   bool   `json:"auto"` // TIM finds and sets it up by itself
		// CanAuto: it would, if the address were empty.
		CanAuto bool `json:"can_auto"`
	} `json:"prowlarr"`
	Apps []arrAppView `json:"apps"`
}

type arrAppView struct {
	ArrApp
	HasKey bool `json:"has_key"`
}

func (s *Server) viewArr(a ArrSettings) arrView {
	v := arrView{Apps: []arrAppView{}}
	v.Prowlarr.URL, v.Prowlarr.HasKey = a.Prowlarr.URL, a.Prowlarr.Key != ""
	v.Prowlarr.Auto, v.Prowlarr.CanAuto = s.auto(a), s.canAuto()
	for _, x := range a.Apps {
		has := x.Key != ""
		x.Key = ""
		v.Apps = append(v.Apps, arrAppView{x, has})
	}
	return v
}

// appID accepts a text or a number, since the page may keep either.
type appID string

func (a *appID) UnmarshalJSON(b []byte) error {
	var t string
	if json.Unmarshal(b, &t) != nil {
		t = strings.Trim(string(b), `"`)
		if t == "null" {
			t = ""
		}
	}
	*a = appID(t)
	return nil
}

func (s *Server) getArr(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	a, err := s.d.Arr.Load(r.Context())
	if err != nil {
		return err
	}
	return ok(w, s.viewArr(a))
}

func (s *Server) putArr(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	var in struct {
		Prowlarr *ArrServer `json:"prowlarr"` // left out: stays
		Apps     *[]struct {
			ArrApp
			ID appID `json:"id"`
		} `json:"apps"` // left out: stays
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	s.save.Lock()
	defer s.save.Unlock()
	old, err := s.d.Arr.Load(r.Context())
	if err != nil {
		return err
	}
	next := ArrSettings{Prowlarr: old.Prowlarr, Apps: []ArrApp{}}
	if in.Prowlarr != nil {
		if next.Prowlarr, err = checkServer("Prowlarr", *in.Prowlarr, old.Prowlarr); err != nil {
			return err
		}
		// The key TIM found by itself belongs to its own Prowlarr only.
		if s.auto(old) && !s.auto(next) && strings.TrimSpace(in.Prowlarr.Key) == "" {
			next.Prowlarr.Key = ""
		}
	}
	apps := []struct {
		ArrApp
		ID appID `json:"id"`
	}{}
	if in.Apps != nil {
		apps = *in.Apps
	} else {
		next.Apps = append(next.Apps, old.Apps...)
	}
	if len(apps) > 20 {
		return fail(400, "There are too many apps.")
	}
	known, seen := map[string]ArrServer{}, map[string]bool{}
	for _, a := range old.Apps {
		known[a.ID] = ArrServer{a.URL, a.Key}
	}
	for _, a := range apps {
		x := ArrApp{ID: string(a.ID), Kind: a.Kind, Name: strings.TrimSpace(a.Name)}
		if x.ID == "" || x.ID == "0" {
			x.ID = newID()
		}
		if !arrIDRe.MatchString(x.ID) || seen[x.ID] {
			return fail(400, "An app is listed twice or has a bad id.")
		}
		seen[x.ID] = true
		if x.Kind != "sonarr" && x.Kind != "radarr" && x.Kind != "lidarr" {
			return fail(400, "An app must be sonarr, radarr or lidarr.")
		}
		if x.Name == "" {
			x.Name = x.Kind
		}
		if !plainText(x.Name, 60) {
			return fail(400, "An app's name is too long or contains odd characters.")
		}
		srv, err := checkServer(x.Name, ArrServer{a.URL, a.Key}, known[x.ID])
		if err != nil {
			return err
		}
		if srv.URL == "" {
			return fail(400, "%s needs an address.", x.Name)
		}
		x.URL, x.Key = srv.URL, srv.Key
		next.Apps = append(next.Apps, x)
	}
	if err := s.d.Arr.Save(r.Context(), next); err != nil {
		return err
	}
	s.event(r.Context(), "", "info", "The Prowlarr and app settings were changed.")
	s.wakeProwlarr()
	return ok(w, s.viewArr(next))
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// checkServer keeps the stored key if none was sent. An empty address removes both.
func checkServer(name string, in, old ArrServer) (ArrServer, error) {
	raw := strings.TrimRight(strings.TrimSpace(in.URL), "/")
	key := strings.TrimSpace(in.Key)
	if raw == "" {
		return ArrServer{}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || !plainText(raw, 300) {
		return ArrServer{}, fail(400, "The address of %s must look like http://name:port", name)
	}
	// A stored key is never sent to another address than the one it was saved for.
	if key == "" && old.URL != "" && raw != old.URL && old.Key != "" {
		return ArrServer{}, fail(400, "The address of %s changed, so its API key is needed again.", name)
	}
	if key == "" {
		key = old.Key
	}
	if key != "" && !arrKeyRe.MatchString(key) {
		return ArrServer{}, fail(400, "The API key of %s is not valid.", name)
	}
	return ArrServer{URL: raw, Key: key}, nil
}

// arrError also removes stored secrets, in case an app repeats one.
func (s *Server) arrError(ctx context.Context, what string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	text, fixable := s.plain(ctx, err, nil)
	if fixable {
		return fail(409, "%s", text)
	}
	return fail(502, "%s: %s", what, text)
}

func arrKeys(a ArrSettings) []string {
	var out []string
	for _, k := range append([]ArrApp{{Key: a.Prowlarr.Key}}, a.Apps...) {
		if len(k.Key) >= 8 {
			out = append(out, k.Key)
		}
	}
	return out
}

func (s *Server) arrIndexers(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := context.WithTimeout(r.Context(), arrTime)
	defer cancel()
	l, err := s.d.Arr.Indexers(ctx)
	if err != nil {
		return s.arrError(ctx, "Prowlarr's list could not be read", err)
	}
	return okBounded(w, map[string]any{"indexers": orEmpty(l)})
}

func (s *Server) arrAudit(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := context.WithTimeout(r.Context(), arrTime)
	defer cancel()
	f, err := s.d.Arr.Audit(ctx)
	if err != nil {
		return s.arrError(ctx, "The check could not be finished", err)
	}
	return ok(w, map[string]any{"findings": orEmpty(f)})
}

func (s *Server) arrSync(w http.ResponseWriter, r *http.Request) error {
	if s.d.Arr == nil {
		return errNotYet
	}
	ctx, cancel := work(r, arrTime)
	defer cancel()
	c, f, err := s.d.Arr.Sync(ctx)
	if len(c) > 0 {
		s.event(ctx, "", "info", "Settings of Prowlarr and the apps were brought up to date.")
	}
	if err != nil {
		e := s.arrError(ctx, "The settings could not all be applied", err)
		if len(c) == 0 && len(f) == 0 {
			return e
		}
		// Show what was done before it failed: some indexers may still be off.
		f = append(f, Finding{Level: "alarm", Where: "Sync", Text: sentence(e.Error()) + " Please run it again."})
	}
	return ok(w, map[string]any{"changes": orEmpty(c), "findings": orEmpty(f)})
}
