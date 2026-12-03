package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

var (
	// qBittorrent also accepts "all" and lists. One click must mean one torrent.
	hashRe     = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
	categoryRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,63}$`)
)

const torrentTime = 90 * time.Second

func (s *Server) torrents(r *http.Request) (*core.Silo, Torrents, error) {
	x, err := s.silo(r)
	if err != nil {
		return nil, nil, err
	}
	if s.d.Torrents == nil {
		return nil, nil, errNotYet
	}
	// Asking a client that is not there would send the silo's name to the home
	// network's DNS.
	if !s.up(x.Spec.Slug) {
		return nil, nil, fail(409, "The silo is not running.")
	}
	return x, s.d.Torrents, nil
}

// up: the silo's containers are there. It may be checked again at the moment.
func (s *Server) up(slug string) bool {
	st, found := s.d.Manager.State(slug)
	return found && (st.Phase == core.Running || st.Phase == core.Checking)
}

func clientError(what string, err error, x *core.Silo) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, core.ErrNotFound) {
		return fail(404, "This torrent does not exist.")
	}
	if errors.Is(err, ErrExists) {
		return fail(409, "This silo already has this torrent.")
	}
	return fail(502, "%s: %s", what, scrub(helper.Redact(err.Error()), x))
}

func (s *Server) listTorrents(w http.ResponseWriter, r *http.Request) error {
	x, tc, err := s.torrents(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), torrentTime)
	defer cancel()
	l, err := tc.List(ctx, x)
	if err != nil {
		return clientError("The torrent list could not be read", err, x)
	}
	for i := range l {
		l[i].OwesSeed = owesSeed(&l[i], &x.Rules)
	}
	return ok(w, map[string]any{"torrents": orEmpty(l)})
}

// owesSeed is strict: if the rules name a time and a ratio, both must be met.
// Being too careful costs one click on "force"; the other way costs an account.
func owesSeed(t *core.Torrent, r *core.Rules) bool {
	if r.MinSeedHours == 0 && r.MinRatio == 0 {
		return false
	}
	if t.Progress <= 0 {
		return false // nothing was downloaded yet
	}
	return t.SeedTime < int64(r.MinSeedHours)*3600 || t.Ratio < r.MinRatio
}

func (s *Server) addTorrent(w http.ResponseWriter, r *http.Request) error {
	x, tc, err := s.torrents(r)
	if err != nil {
		return err
	}
	limitBody(w, r, maxTorrent+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		return fail(400, "Send the torrent file as a form.")
	}
	var file []byte
	category, seen := "", false
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bodyError(err)
		}
		switch p.FormName() {
		case "file":
			if seen {
				return fail(400, "Send one torrent file at a time.")
			}
			seen = true
			if file, err = io.ReadAll(io.LimitReader(p, maxTorrent+1)); err != nil {
				return bodyError(err)
			}
			if len(file) > maxTorrent {
				return fail(http.StatusRequestEntityTooLarge, "This is too big.")
			}
		case "category":
			b, err := io.ReadAll(io.LimitReader(p, 256))
			if err != nil {
				return bodyError(err)
			}
			category = strings.TrimSpace(string(b))
		}
	}
	if len(file) == 0 {
		return fail(400, "Choose a torrent file.")
	}
	if category != "" && !categoryRe.MatchString(category) {
		return fail(400, "The category may only contain letters, digits, spaces, dots and dashes.")
	}
	if s.d.CheckTorrent == nil {
		return errNotYet
	}
	if !s.running(x.Spec.Slug) {
		return fail(409, "The silo is not running, so no torrent can be added now.")
	}
	// What is added is what the guard gives back, never the upload itself.
	clean, err := s.d.CheckTorrent(bytes.Clone(file), x.Spec.Domains)
	if err != nil {
		why := scrub(helper.Redact(err.Error()), x)
		s.event(r.Context(), x.Spec.Slug, "warn", "A torrent from the web page was not added: "+why)
		return fail(422, "The torrent was not added: %s", why)
	}
	ctx, cancel := work(r, torrentTime)
	defer cancel()
	if err := tc.Add(ctx, x, clean, category); err != nil {
		return clientError("The torrent was not added", err, x)
	}
	return ok(w, empty{})
}

func (s *Server) torrentAction(w http.ResponseWriter, r *http.Request) error {
	x, tc, err := s.torrents(r)
	if err != nil {
		return err
	}
	hash := strings.ToLower(r.PathValue("hash"))
	if !hashRe.MatchString(hash) {
		return fail(404, "This torrent does not exist.")
	}
	ctx, cancel := work(r, torrentTime)
	defer cancel()
	switch r.PathValue("action") {
	case "pause":
		err = tc.Pause(ctx, x, hash)
	case "resume":
		err = tc.Resume(ctx, x, hash)
	case "recheck":
		err = tc.Recheck(ctx, x, hash)
	case "delete":
		return s.deleteTorrent(ctx, w, r, x, tc, hash)
	default:
		return fail(404, "There is no such action.")
	}
	if err != nil {
		return clientError("The torrent client did not do it", err, x)
	}
	return ok(w, empty{})
}

func (s *Server) deleteTorrent(ctx context.Context, w http.ResponseWriter, r *http.Request, x *core.Silo, tc Torrents, hash string) error {
	var in struct {
		Files bool `json:"files"`
		Force bool `json:"force"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	// If the list cannot be read, nothing is deleted.
	l, err := tc.List(ctx, x)
	if err != nil {
		return clientError("The torrent was not deleted", err, x)
	}
	var t *core.Torrent
	for i := range l {
		if strings.EqualFold(l[i].Hash, hash) {
			t = &l[i]
		}
	}
	if t == nil {
		return fail(404, "This torrent does not exist.")
	}
	if owesSeed(t, &x.Rules) && !in.Force {
		return fail(409, "This torrent still has to seed. Deleting it now could count as a hit-and-run.")
	}
	if err := tc.Delete(ctx, x, hash, in.Files); err != nil {
		return clientError("The torrent was not deleted", err, x)
	}
	text := "A torrent was deleted by hand, its files were kept: "
	if in.Files {
		text = "A torrent was deleted by hand together with its files: "
	}
	s.event(ctx, x.Spec.Slug, "info", text+scrub(t.Name, x))
	return ok(w, empty{})
}
