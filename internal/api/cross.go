package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

type CrossStatus struct {
	Running bool
	LastRun *time.Time
}

type CrossResult struct {
	At     time.Time `json:"at"`
	Slug   string    `json:"slug"`
	Name   string    `json:"name"`
	Result string    `json:"result"`
}

// Cross runs the silos' cross-seed programs. The settings live in core.Silo.
type Cross interface {
	Status(ctx context.Context, slug string) (CrossStatus, error)
	Results(ctx context.Context) ([]CrossResult, error) // newest first
	Run(ctx context.Context, slug string) error
}

// The same rule as in the helper, which has the last word.
var folderRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)

func (s *Server) getCross(w http.ResponseWriter, r *http.Request) error {
	all, err := s.d.Store.ListSilos(r.Context())
	if err != nil {
		return err
	}
	type row struct {
		Slug    string     `json:"slug"`
		Cross   crossView  `json:"cross"`
		Running bool       `json:"running"`
		LastRun *time.Time `json:"last_run"`
	}
	rows, results := []row{}, []CrossResult{}
	for i := range all {
		x := row{Slug: all[i].Spec.Slug, Cross: viewCross(all[i].Cross)}
		if s.d.Cross != nil {
			st, err := s.d.Cross.Status(r.Context(), x.Slug)
			if err != nil {
				return crossError("The state of cross-seed could not be read", err, &all[i])
			}
			x.Running, x.LastRun = st.Running, st.LastRun
		}
		rows = append(rows, x)
	}
	if s.d.Cross != nil {
		l, err := s.d.Cross.Results(r.Context())
		if err != nil {
			return crossError("The results of cross-seed could not be read", err, nil)
		}
		results = orEmpty(l)
	}
	return ok(w, map[string]any{"silos": rows, "results": results})
}

func crossError(what string, err error, x *core.Silo) error {
	return fail(502, "%s: %s", what, scrub(helper.Redact(err.Error()), x))
}

func (s *Server) putCross(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	c := deepCopy(x).Cross
	c.APIKey, c.Library = "", nil // a removed folder must not come back
	if err := readJSON(w, r, &c); err != nil {
		return err
	}
	s.save.Lock()
	defer s.save.Unlock()
	err = s.d.Update(r.Context(), x.Spec.Slug, func(cur *core.Silo) error {
		if c.Library == nil {
			c.Library = cur.Cross.Library
		}
		if c.APIKey = strings.TrimSpace(c.APIKey); c.APIKey == "" {
			c.APIKey = cur.Cross.APIKey
		}
		if c.APIKey == "" {
			c.APIKey = randomKey(40)
		}
		if err := checkCross(&c); err != nil {
			return err
		}
		cur.Cross = c
		return nil
	})
	if err != nil {
		return err
	}
	s.event(r.Context(), x.Spec.Slug, "info", "The cross-seed settings were changed.")
	return ok(w, map[string]any{"cross": viewCross(c)})
}

var crossKeyRe = regexp.MustCompile(`^[A-Za-z0-9]{24,64}$`)

func checkCross(c *core.Cross) error {
	if c.LinkType == "" {
		c.LinkType = "reflink"
	}
	if c.Match == "" {
		c.Match = "strict"
	}
	if c.LinkType != "hardlink" && c.LinkType != "reflink" {
		return fail(400, "The link type must be hardlink or reflink.")
	}
	if c.Match != "strict" && c.Match != "flexible" {
		return fail(400, "The match mode must be strict or flexible.")
	}
	if c.DelaySecs < 30 || c.DelaySecs > 3600 {
		return fail(400, "The wait between searches must be 30 to 3600 seconds.")
	}
	if c.Limit < 1 || c.Limit > 1000 {
		return fail(400, "The limit must be 1 to 1000 searches per run.")
	}
	if !crossKeyRe.MatchString(c.APIKey) {
		return fail(400, "The cross-seed API key must be 24 to 64 letters and digits.")
	}
	n := 0
	for k, l := range c.Library {
		if !spec.ValidSlug(k) {
			return fail(400, "A storage location is not valid.")
		}
		for _, f := range l {
			if !folderRe.MatchString(f) || len(f) > 300 || slices.Contains(strings.Split(f, "/"), "silos") {
				return fail(400, "A library folder is not valid. Use a path inside the storage location, for example films.")
			}
		}
		n += len(l)
	}
	if n > 50 {
		return fail(400, "There are too many library folders.")
	}
	return nil
}

func (s *Server) runCross(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	if s.d.Cross == nil {
		return errNotYet
	}
	if !x.Cross.Receive {
		return fail(409, "This silo is not allowed to receive matches.")
	}
	ctx, cancel := work(r, actionTime)
	defer cancel()
	if err := s.d.Cross.Run(ctx, x.Spec.Slug); err != nil {
		return s.managerError("The search could not be started", err, x)
	}
	return ok(w, empty{})
}
