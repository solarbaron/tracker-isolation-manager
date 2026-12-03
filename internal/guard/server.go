package guard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"tim/internal/core"
	"tim/internal/netname"
	"tim/internal/qbit"
)

// Options of a server. The zero value works.
type Options struct {
	// Up reports whether a silo is running. If it is not, its torrent client is
	// not even dialed: the name of a container that is not there would be looked
	// up in the home network. nil = always try.
	Up func(slug string) bool
	// HTTP reaches the torrent clients. nil = an own client, which looks up
	// container names without the home network's search domain.
	HTTP *http.Client
}

// Server looks like qBittorrent to Sonarr, Radarr, Lidarr and cross-seed.
// Nothing that comes in is passed on as it is: each request is read, checked and
// written again, and only the calls in the list "calls" exist at all.
type Server struct {
	store  core.Store
	target func(slug string) (baseURL, user, pass string)
	o      Options
	dialer net.Dialer // used if Options.HTTP is nil

	sess  *sessions
	fails *failures
	evs   *eventLimit
	adds  chan struct{} // uploads hold whole files in memory

	mu      sync.Mutex
	clients map[string]*qbit.Client
}

func NewServer(store core.Store, target func(slug string) (baseURL, user, pass string), o Options) http.Handler {
	return newServer(store, target, o, time.Now)
}

func newServer(store core.Store, target func(slug string) (baseURL, user, pass string), o Options, now func() time.Time) *Server {
	s := &Server{store: store, target: target, o: o, dialer: net.Dialer{Timeout: 10 * time.Second},
		sess:  &sessions{m: map[[32]byte]*session{}, now: now},
		fails: &failures{m: map[string]*counter{}, now: now},
		evs:   &eventLimit{m: map[string]*eventSeen{}, now: now},
		adds:  make(chan struct{}, 2), clients: map[string]*qbit.Client{}}
	if o.HTTP == nil {
		// The default transport reads HTTP_PROXY. Never use a proxy here.
		s.o.HTTP = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second,
			ResponseHeaderTimeout: 45 * time.Second, DialContext: netname.Dial(&s.dialer)}}
	}
	return s
}

const cookieName = "SID"

// Only plain letters: no percent codes, no dots, no double slashes.
var pathRe = regexp.MustCompile(`^/([a-z][a-z0-9-]{1,29})/api/v2/([A-Za-z_]{1,32}/[A-Za-z_]{1,32})$`)

func answer(w http.ResponseWriter, code int, ctype string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	w.Write(body)
}

func text(w http.ResponseWriter, code int, s string) {
	answer(w, code, "text/plain; charset=UTF-8", []byte(s))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m := pathRe.FindStringSubmatch(r.URL.Path)
	if m == nil || r.URL.EscapedPath() != r.URL.Path {
		text(w, http.StatusNotFound, "Not Found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		text(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	slug, api := m[1], m[2]
	silo, err := s.store.GetSilo(r.Context(), slug)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		text(w, http.StatusInternalServerError, "The silo could not be read")
		return
	}
	if err != nil {
		silo = nil
	}
	if api == "auth/login" {
		s.login(w, r, slug, silo)
		return
	}
	// 403 is what makes the apps log in again. It is used for nothing else.
	if silo == nil || silo.ArrPass == "" || !s.hasSession(r, slug, silo.ArrPass) {
		text(w, http.StatusForbidden, "Forbidden")
		return
	}
	if api == "auth/logout" {
		if r.Method == http.MethodPost {
			for _, c := range r.CookiesNamed(cookieName) {
				s.sess.end(c.Value, slug)
			}
		}
		text(w, http.StatusOK, "")
		return
	}
	c, ok := calls[api]
	switch {
	case api == "torrents/add" && r.Method == http.MethodPost:
		s.add(w, r, silo)
	case api == "app/setPreferences":
		s.event(r.Context(), slug, "The torrent guard stopped an app from changing qBittorrent's settings")
		text(w, http.StatusConflict, "Settings of this silo cannot be changed here")
	case !ok:
		s.event(r.Context(), slug, "The torrent guard refused the call "+api)
		text(w, http.StatusNotFound, "The torrent guard does not offer this call")
	case c.change && r.Method != http.MethodPost:
		text(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	default:
		s.forward(w, r, slug, c)
	}
}

func (s *Server) hasSession(r *http.Request, slug, pass string) bool {
	for i, c := range r.CookiesNamed(cookieName) {
		if i > 3 {
			break
		}
		if s.sess.valid(c.Value, slug, pass) {
			return true
		}
	}
	return false
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, slug string, silo *core.Silo) {
	if r.Method != http.MethodPost {
		text(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	p, files, err := readForm(w, r, maxForm)
	if err != nil || len(files) > 0 {
		text(w, http.StatusBadRequest, "The login could not be read")
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	want, key := "", ip+" ?" // all unknown silos share one counter
	if silo != nil {
		want, key = silo.ArrPass, ip+" "+slug
	}
	if !s.fails.take(key) {
		text(w, http.StatusForbidden, "Too many wrong passwords, wait a few minutes")
		return
	}
	// Both are always compared, so the time taken tells nothing.
	userOK, passOK := sameSecret(p["username"], slug), sameSecret(p["password"], want)
	if !userOK || !passOK || want == "" {
		if silo != nil {
			s.event(r.Context(), slug, "Someone at "+ip+" used a wrong password at the torrent guard")
		}
		text(w, http.StatusUnauthorized, "Fails.")
		return
	}
	s.fails.clear(key)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.sess.start(slug, want), Path: "/" + slug, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	text(w, http.StatusOK, "Ok.")
}

// event records a refusal. Text must never hold an address beyond its host.
func (s *Server) event(ctx context.Context, slug, t string) {
	if !s.evs.allow(slug, t) {
		return
	}
	// The app hanging up must not hide what it tried.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	s.store.AddEvent(ctx, slug, "warn", t)
}

// client is nil for a silo that is not running.
func (s *Server) client(slug string) *qbit.Client {
	if s.o.Up != nil && !s.o.Up(slug) {
		return nil
	}
	base, user, pass := s.target(slug)
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.clients[slug]
	if c != nil && base != "" && c.Same(base, user, pass) {
		return c
	}
	if c != nil {
		c.Close()
		delete(s.clients, slug)
	}
	if base == "" {
		return nil
	}
	c = qbit.New(base, user, pass, s.o.HTTP)
	s.clients[slug] = c
	return c
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request, slug string, c call) {
	p, files, err := readForm(w, r, maxForm)
	if err != nil || len(files) > 0 {
		text(w, http.StatusBadRequest, "The request could not be read")
		return
	}
	form, err := c.build(p, slug)
	if err != nil {
		if errors.Is(err, ErrRefused) {
			s.event(r.Context(), slug, "The torrent guard refused a request: "+reason(err))
		}
		text(w, http.StatusBadRequest, reason(err))
		return
	}
	q := s.client(slug)
	if q == nil {
		text(w, http.StatusServiceUnavailable, "This silo is not running")
		return
	}
	method := http.MethodGet
	if c.change {
		method = http.MethodPost
	}
	resp, err := q.Call(r.Context(), method, c.api, form)
	s.reply(w, resp, err, c.filter)
}

// reply never passes on headers, and error texts only as our own words.
func (s *Server) reply(w http.ResponseWriter, resp *qbit.Response, err error, filter func([]byte) ([]byte, string, error)) {
	if err != nil {
		// Not 403: our own login to qBittorrent is not the app's problem.
		text(w, http.StatusBadGateway, "qBittorrent of this silo cannot be reached")
		return
	}
	if resp.Code < 200 || resp.Code > 299 {
		code := resp.Code
		if code < 400 || code > 499 || code == http.StatusForbidden {
			code = http.StatusBadGateway
		}
		text(w, code, "qBittorrent refused this request")
		return
	}
	body, ctype, err := filter(resp.Body)
	if err != nil {
		text(w, http.StatusBadGateway, "The answer from qBittorrent could not be read")
		return
	}
	answer(w, http.StatusOK, ctype, body)
}

func reason(err error) string { return strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ") }

var errForm = errors.New("bad form")

// one adds a value and refuses a name that comes twice: we and qBittorrent
// could pick different ones.
func one(p map[string]string, k, v string) error {
	if _, dup := p[k]; dup || k == "" || len(p) >= 64 {
		return errForm
	}
	p[k] = v
	return nil
}

func addValues(p map[string]string, raw string) error {
	v, err := url.ParseQuery(raw)
	if err != nil {
		return errForm
	}
	for k, l := range v {
		if len(l) != 1 || one(p, k, l[0]) != nil {
			return errForm
		}
	}
	return nil
}
