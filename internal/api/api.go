// Package api is the controller's web server: the JSON API, the web page and
// the view of each silo's browser. See docs/CONTRACT.md.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
)

const (
	maxJSON    = 256 << 10
	maxTorrent = 10 << 20
	// Long enough for a torrent client to save its state and stop.
	actionTime   = 6 * time.Minute
	plugTestTime = 15 * time.Minute
)

// Deps is everything the web server needs. A nil Torrents, Arr or Cross makes
// its calls answer 503.
type Deps struct {
	Store    core.Store
	Auth     core.Auth
	Manager  core.Manager
	Torrents Torrents
	Arr      Arr
	Cross    Cross
	// CheckTorrent is the torrent guard. It returns the torrent to add.
	CheckTorrent func(data []byte, domains []string) ([]byte, error)
	// TakeDownloads reads and removes the .torrent files saved in a silo's browser.
	TakeDownloads func(ctx context.Context, s *core.Silo) ([]helper.Download, error)
	// HelperConfig asks the helper which storage exists.
	HelperConfig func(ctx context.Context) (*helper.PublicConfig, error)
	// HomeIP returns "" while the home address is unknown. nil: nobody knows it,
	// so there is no warning either.
	HomeIP func() string
	// Warnings adds warnings about the server itself.
	Warnings func() []string
	// Update reads, changes and saves a silo in one step (manager.Update). Without
	// it, a web address pinned by the manager at that moment could be lost.
	Update func(ctx context.Context, slug string, f func(*core.Silo) error) error
	// WithSession tells Auth which session is asking (store.WithSession).
	WithSession func(ctx context.Context, token string) context.Context
	// ProwlarrURL and ProwlarrKey are set if TIM runs its own Prowlarr and may set
	// it up by itself. ProwlarrKey reads the API key from Prowlarr's folder.
	ProwlarrURL string
	ProwlarrKey func() (string, error)
	// PlainErrors may be shown to the person as they are.
	PlainErrors []error

	Web            fs.FS // the built web page
	Version        string
	CoreHost       string // the controller's name on tim-core
	AllowedHosts   []string
	TrustedProxies []netip.Prefix
	SecureCookie   bool

	BrowserURL func(slug string) *url.URL // tests only
	Now        func() time.Time           // tests only
}

// Torrents talks to one silo's torrent client.
type Torrents interface {
	List(ctx context.Context, s *core.Silo) ([]core.Torrent, error)
	Add(ctx context.Context, s *core.Silo, torrent []byte, category string) error
	Pause(ctx context.Context, s *core.Silo, hash string) error
	Resume(ctx context.Context, s *core.Silo, hash string) error
	Recheck(ctx context.Context, s *core.Silo, hash string) error
	Delete(ctx context.Context, s *core.Silo, hash string, files bool) error
}

type Server struct {
	d      Deps
	api    *http.ServeMux
	routes []route
	save   sync.Mutex // one save at a time, so the rules between silos hold
	views  views
	loads  downloads
	prow   prowlarr
	trk    trackers
	hosts  map[string]bool
}

type handler func(w http.ResponseWriter, r *http.Request) error

type route struct {
	method, pattern string
	public          bool // works without logging in
	h               handler
}

// New builds the handler for port 8420. Call Run as well.
func New(d Deps) *Server {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.WithSession == nil {
		d.WithSession = func(ctx context.Context, _ string) context.Context { return ctx }
	}
	if d.BrowserURL == nil {
		d.BrowserURL = func(slug string) *url.URL {
			return &url.URL{Scheme: "http", Host: "tim-" + slug + "-browser:5800"}
		}
	}
	if d.Update == nil {
		d.Update = func(ctx context.Context, slug string, f func(*core.Silo) error) error {
			x, err := d.Store.GetSilo(ctx, slug)
			if err != nil {
				return err
			}
			if err := f(x); err != nil {
				return err
			}
			return d.Store.PutSilo(ctx, x)
		}
	}
	if d.CoreHost == "" {
		d.CoreHost = "tim"
	}
	s := &Server{d: d, api: http.NewServeMux(), hosts: map[string]bool{}}
	for _, h := range d.AllowedHosts {
		if h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), "."); h != "" {
			s.hosts[h] = true
		}
	}
	s.d.ProwlarrURL = strings.TrimRight(d.ProwlarrURL, "/")
	s.views.init(d.Now())
	s.loads.init()
	s.prow.wake = make(chan struct{}, 1)
	s.trk.told = map[string]string{}
	s.routes = []route{
		{"GET", "/api/session", true, s.session},
		{"POST", "/api/setup", true, s.setup},
		{"POST", "/api/login", true, s.login},
		{"POST", "/api/logout", false, s.logout},
		{"POST", "/api/password", false, s.password},
		{"POST", "/api/totp/start", false, s.totpStart},
		{"POST", "/api/totp/confirm", false, s.totpConfirm},
		{"POST", "/api/totp/disable", false, s.totpDisable},

		{"GET", "/api/overview", false, s.overview},
		{"GET", "/api/events", false, s.events},
		{"POST", "/api/stop-all", false, s.stopAll},
		{"GET", "/api/settings", false, s.getSettings},
		{"PUT", "/api/settings", false, s.putSettings},

		{"POST", "/api/silos", false, s.createSilo},
		{"GET", "/api/silos/{slug}", false, s.getSilo},
		{"PUT", "/api/silos/{slug}", false, s.updateSilo},
		{"DELETE", "/api/silos/{slug}", false, s.deleteSilo},
		{"POST", "/api/silos/{slug}/{action}", false, s.siloAction},
		{"POST", "/api/silos/{slug}/browser-ticket", false, s.browserTicket},
		{"GET", "/api/silos/{slug}/logs", false, s.logs},
		{"GET", "/api/silos/{slug}/connect", false, s.connect},
		{"GET", "/api/silos/{slug}/torrents", false, s.listTorrents},
		{"POST", "/api/silos/{slug}/torrents", false, s.addTorrent},
		{"POST", "/api/silos/{slug}/torrents/{hash}/{action}", false, s.torrentAction},

		{"GET", "/api/arr", false, s.getArr},
		{"PUT", "/api/arr", false, s.putArr},
		{"GET", "/api/arr/indexers", false, s.arrIndexers},
		{"POST", "/api/arr/audit", false, s.arrAudit},
		{"POST", "/api/arr/sync", false, s.arrSync},

		{"GET", "/api/prowlarr", false, s.getProwlarr},
		{"POST", "/api/prowlarr/setup", false, s.postProwlarrSetup},
		{"GET", "/api/trackers", false, s.listTrackers},
		{"GET", "/api/trackers/definitions", false, s.listDefinitions},
		{"GET", "/api/trackers/definitions/{id}", false, s.getDefinition},
		{"POST", "/api/silos/{slug}/trackers", false, s.addTracker},
		{"POST", "/api/silos/{slug}/trackers/{id}/{action}", false, s.trackerAction},
		{"DELETE", "/api/silos/{slug}/trackers/{id}", false, s.removeTracker},

		{"GET", "/api/cross", false, s.getCross},
		{"PUT", "/api/cross/{slug}", false, s.putCross},
		{"POST", "/api/cross/{slug}/run", false, s.runCross},
	}
	for _, rt := range s.routes {
		s.api.HandleFunc(rt.method+" "+rt.pattern, s.wrap(rt))
	}
	s.api.HandleFunc("/", s.wrap(route{h: func(http.ResponseWriter, *http.Request) error {
		return fail(404, "There is nothing at this address.")
	}}))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			// Not the request itself: it can hold secrets.
			log.Printf("api: crash while answering: %T", p)
			writeError(w, fail(500, "Something went wrong inside TIM."))
		}
	}()
	s.headers(w)
	if !s.hostOK(r.Host) {
		writeError(w, fail(http.StatusMisdirectedRequest, "TIM does not answer under this name. Add it to TIM_ALLOWED_HOSTS, or use the server's IP address."))
		return
	}
	slug, rest, isBrowser := browserPath(r.URL.Path)
	isAPI := r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/")
	if isBrowser {
		s.browser(w, r, slug, rest) // has rules of its own
		return
	}
	if err := s.csrf(r, isAPI); err != nil {
		writeError(w, err)
		return
	}
	switch {
	case isAPI:
		w.Header().Set("Cache-Control", "no-store")
		s.api.ServeHTTP(w, r)
	default:
		s.page(w, r)
	}
}

// wrap adds the login check and turns errors into answers.
func (s *Server) wrap(rt route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !rt.public && !s.loggedIn(r) {
			writeError(w, fail(401, "Please log in."))
			return
		}
		if err := rt.h(w, r); err != nil {
			writeError(w, s.explain(r, err))
		}
	}
}

// apiError is an answer meant for the person.
type apiError struct {
	status   int
	text     string
	needCode bool
}

func (e *apiError) Error() string { return e.text }

func fail(status int, f string, a ...any) *apiError {
	return &apiError{status: status, text: fmt.Sprintf(f, a...)}
}

var errNotYet = fail(503, "This part is not available yet.")

// ErrNotYet answers 503. For parts that are not connected yet.
var ErrNotYet error = errNotYet

// explain keeps technical errors out of answers.
func (s *Server) explain(r *http.Request, err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	for _, p := range s.d.PlainErrors {
		if errors.Is(err, p) {
			return fail(400, "%s", sentence(p.Error()))
		}
	}
	switch {
	case errors.Is(err, core.ErrNotFound):
		return fail(404, "This silo does not exist.")
	case errors.Is(err, core.ErrBadLogin):
		// Not 401: that would mean the session is over.
		return fail(403, "Wrong password or code.")
	case errors.Is(err, core.ErrTooMany):
		return fail(429, "Too many attempts. Wait a few minutes.")
	case errors.Is(err, core.ErrNeedCode):
		return &apiError{status: 403, text: "Enter the 6-digit code.", needCode: true}
	}
	log.Printf("api: %s %s: %s", r.Method, r.Pattern, helper.Redact(err.Error()))
	return fail(500, "Something went wrong inside TIM. The server log has details.")
}

func writeError(w http.ResponseWriter, e *apiError) {
	out := map[string]any{"error": e.text}
	if e.needCode {
		out["need_code"] = true
	}
	writeJSON(w, e.status, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, v any) error {
	writeJSON(w, 200, v)
	return nil
}

type empty = struct{}

// readJSON reads a small body. An empty body leaves v as it is.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	limitBody(w, r, maxJSON)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return bodyError(err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if json.Unmarshal(b, v) != nil {
		// json's own error can quote the value, which may be a secret.
		return fail(400, "The request could not be read.")
	}
	return nil
}

// limitBody also limits the time, so a slow sender cannot hold a connection.
func limitBody(w http.ResponseWriter, r *http.Request, n int64) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(time.Minute))
	r.Body = &body{http.MaxBytesReader(w, r.Body, n), rc}
}

// body lifts the time limit again at the end. Otherwise a long action would be
// cancelled by it.
type body struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

func bodyError(err error) error {
	var big *http.MaxBytesError
	if errors.As(err, &big) {
		return fail(http.StatusRequestEntityTooLarge, "This is too big.")
	}
	return fail(400, "The request could not be read.")
}

// work gives an action its own time limit. Closing the page must not leave a
// silo half stopped.
func work(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), d)
}

func (s *Server) event(ctx context.Context, slug, level, text string) {
	if err := s.d.Store.AddEvent(context.WithoutCancel(ctx), slug, level, text); err != nil {
		log.Printf("api: event not saved: %s", helper.Redact(err.Error()))
	}
}

// sentence makes an error text readable on the page.
func sentence(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return t
	}
	t = strings.ToUpper(t[:1]) + t[1:]
	if !strings.HasSuffix(t, ".") && !strings.HasSuffix(t, "!") && !strings.HasSuffix(t, "?") {
		t += "."
	}
	return t
}
