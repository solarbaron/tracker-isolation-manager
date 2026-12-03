package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tim/internal/core"
	"tim/internal/netname"
)

// browserPath splits /silo/<slug>/browser/<rest>.
func browserPath(p string) (slug, rest string, found bool) {
	t, found := strings.CutPrefix(p, "/silo/")
	if !found {
		return "", "", false
	}
	slug, t, found = strings.Cut(t, "/")
	if !found || t != "browser" && !strings.HasPrefix(t, "browser/") {
		return "", "", false
	}
	return slug, strings.TrimPrefix(t, "browser"), true
}

// Only these headers pass. The browser's container learns nothing about the
// person's own computer, and it cannot set cookies or loosen our rules.
var (
	toBrowser = []string{"Accept", "Accept-Encoding", "Range", "If-None-Match", "If-Modified-Since", "If-Range",
		"Connection", "Upgrade", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Protocol", "Sec-Websocket-Extensions"}
	fromBrowser = []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Range", "Accept-Ranges", "Etag", "Last-Modified", "Location",
		"Connection", "Upgrade", "Sec-Websocket-Accept", "Sec-Websocket-Protocol", "Sec-Websocket-Extensions"}
)

func keep(h http.Header, names []string) http.Header {
	out := http.Header{}
	for _, n := range names {
		if v, found := h[n]; found {
			out[n] = v
		}
	}
	return out
}

// The page inside a silo's browser view is made by that silo's container, so it
// is treated as hostile: "sandbox" gives it an origin of its own, without our
// cookies and without any way to call our API. That also means its requests
// carry no cookie, so a ticket in the address stands in for the login. A ticket
// opens one silo's browser and nothing else.

const (
	ticketIdle = 10 * time.Minute
	ticketLife = 12 * time.Hour
	maxTickets = 200
)

// In a sandbox, merely asking for service workers is an error, and the page stops
// there. Without the property it skips that step.
const noWorker = "<script>delete Navigator.prototype.serviceWorker</script>"

const maxPage = 2 << 20

func fixPage(resp *http.Response) error {
	if resp.StatusCode != 200 || resp.Request.Method != http.MethodGet || resp.Header.Get("Content-Encoding") != "" ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	resp.Body.Close()
	if err != nil || len(b) > maxPage {
		return errors.New("the page is too big or broke off")
	}
	if i := bytes.Index(b, []byte("<head>")); i >= 0 {
		i += len("<head>")
		b = slices.Concat(b[:i], []byte(noWorker), b[i:])
	}
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	resp.Header.Del("Etag")
	resp.Header.Del("Last-Modified")
	resp.Header.Del("Accept-Ranges")
	return nil
}

// POST /api/silos/{slug}/browser-ticket
func (s *Server) browserTicket(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	raw := s.views.issue(x.Spec.Slug, token(r), s.d.Now())
	return ok(w, map[string]string{"path": "/silo/" + x.Spec.Slug + "/browser/" + raw + "/"})
}

// browser shows a silo's browser. It only ever connects to that silo's own
// container.
func (s *Server) browser(w http.ResponseWriter, r *http.Request, slug, rest string) {
	h := w.Header()
	h.Set("Content-Security-Policy", browserCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), clipboard-read=*, clipboard-write=*, fullscreen=*")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	// The page's own files come from what is now another origin to it.
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Access-Control-Allow-Origin", "null")
	h.Del("Cross-Origin-Opener-Policy")
	say := func(status int, text string) {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		say(http.StatusMethodNotAllowed, "This is not allowed here.")
		return
	}
	origin := r.Header.Values("Origin")
	upgrade := r.Header.Get("Upgrade") != ""
	// Only the sandboxed page has the origin "null", and web browsers always
	// send Origin with a websocket.
	badOrigin := len(origin) > 1 || len(origin) == 1 && origin[0] != "null" && !s.originOK(r)
	if upgrade {
		badOrigin = len(origin) != 1 || origin[0] != "null" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	}
	if badOrigin {
		say(403, "This request came from another website.")
		return
	}
	// A background script would stay in the person's own web browser.
	if r.Header.Get("Service-Worker") != "" || r.Header.Get("Sec-Fetch-Dest") == "serviceworker" {
		say(403, "This is not allowed here.")
		return
	}
	if strings.Contains(rest, "..") || strings.Contains(rest, "//") || strings.ContainsAny(rest, "\\\x00") {
		say(404, "There is nothing at this address.")
		return
	}
	raw, rest, slash := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	hold := s.views.begin(slug, raw, s.d.Now(), cancel)
	if hold != nil {
		defer func() { s.views.end(hold, s.d.Now()) }()
	}
	if hold == nil || !s.d.Auth.Valid(r.Context(), hold.t.session) {
		say(403, "This browser view has ended. Open it again from the silo's page.")
		return
	}
	prefix := "/silo/" + slug + "/browser/" + raw
	if !slash {
		// Without the slash the page's own addresses would point to the wrong place.
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	const missing = "The silo's browser cannot be reached. Start it, or wait a moment."
	// Asking for a browser that is not there would send the silo's name to the
	// home network's DNS.
	if st, found := s.d.Manager.State(slug); !found || st.Parts["browser"].State != "running" {
		say(502, missing)
		return
	}
	target := s.d.BrowserURL(slug)
	rp := &httputil.ReverseProxy{
		Transport:     browserTransport,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0), // addresses hold the ticket
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/" + rest, RawQuery: p.In.URL.RawQuery}
			p.Out.Host = target.Host
			out := keep(p.Out.Header, toBrowser)
			if rest == "" || strings.HasSuffix(rest, ".html") {
				for _, k := range []string{"Accept-Encoding", "Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
					out.Del(k) // the page is changed below
				}
			}
			if upgrade {
				out.Set("Origin", target.Scheme+"://"+target.Host)
			}
			out["User-Agent"] = nil // none at all, not Go's own
			p.Out.Header = out
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header = keep(resp.Header, fromBrowser)
			resp.Trailer = nil
			if err := fixPage(resp); err != nil {
				return err
			}
			if loc := resp.Header.Get("Location"); loc != "" {
				u, err := url.Parse(loc)
				switch {
				case err != nil || u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" || u.Host != "" && u.Host != target.Host || u.User != nil:
					resp.Header.Del("Location")
				case u.Host != "" || strings.HasPrefix(u.Path, "/"):
					u.Scheme, u.Host, u.Path, u.RawPath = "", "", prefix+"/"+strings.TrimPrefix(u.Path, "/"), ""
					resp.Header.Set("Location", u.String())
				}
			}
			return nil
		},
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) {
			if ctx.Err() == nil {
				say(502, missing)
			}
		},
	}
	rp.ServeHTTP(w, r.WithContext(ctx))
}

var browserTransport = &http.Transport{
	Proxy: nil, // never through a proxy from our own environment
	// A stopped browser can never become another machine on the home network.
	DialContext:         netname.Dial(&net.Dialer{Timeout: 10 * time.Second}),
	MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute, ResponseHeaderTimeout: 30 * time.Second, DisableCompression: true,
}

// views holds the tickets and remembers when each silo's browser was last
// looked at.
type views struct {
	mu      sync.Mutex
	start   time.Time
	last    map[string]time.Time
	open    map[string]int
	tickets map[[32]byte]*ticket
}

type ticket struct {
	key           [32]byte // hash of the ticket
	slug, session string
	made, used    time.Time
	open          map[*hold]bool
}

func (t *ticket) over(now time.Time) bool {
	return now.Sub(t.made) >= ticketLife || len(t.open) == 0 && now.Sub(t.used) >= ticketIdle
}

func (v *views) init(now time.Time) {
	v.start, v.last, v.open, v.tickets = now, map[string]time.Time{}, map[string]int{}, map[[32]byte]*ticket{}
}

func (v *views) issue(slug, session string, now time.Time) string {
	raw := randomKey(43) // 256 bits
	v.revoke(func(t *ticket) bool { return t.over(now) })
	v.mu.Lock()
	defer v.mu.Unlock()
	for len(v.tickets) >= maxTickets {
		var oldest *ticket
		for _, t := range v.tickets {
			if oldest == nil || t.used.Before(oldest.used) {
				oldest = t
			}
		}
		v.kill(oldest)
	}
	key := sha256.Sum256([]byte(raw))
	v.tickets[key] = &ticket{key: key, slug: slug, session: session, made: now, used: now, open: map[*hold]bool{}}
	v.last[slug] = now
	return raw
}

// hold is one request or websocket that is going on.
type hold struct {
	t      *ticket
	cancel context.CancelFunc
}

// begin returns nil if the ticket does not open this silo's browser. From here
// on, revoking the ticket also ends the request.
func (v *views) begin(slug, raw string, now time.Time, cancel context.CancelFunc) *hold {
	v.mu.Lock()
	defer v.mu.Unlock()
	t := v.tickets[sha256.Sum256([]byte(raw))]
	if t == nil || t.slug != slug {
		return nil
	}
	if t.over(now) {
		v.kill(t)
		return nil
	}
	h := &hold{t, cancel}
	t.used, v.last[slug] = now, now
	t.open[h] = true
	v.open[slug]++
	return h
}

func (v *views) end(h *hold, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(h.t.open, h)
	h.t.used, v.last[h.t.slug] = now, now
	if v.open[h.t.slug]--; v.open[h.t.slug] <= 0 {
		delete(v.open, h.t.slug)
	}
}

// kill needs the lock.
func (v *views) kill(t *ticket) {
	delete(v.tickets, t.key)
	for h := range t.open {
		h.cancel()
	}
}

func (v *views) revoke(match func(*ticket) bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, t := range v.tickets {
		if match(t) {
			v.kill(t)
		}
	}
}

func (v *views) revokeSilo(slug string) {
	v.revoke(func(t *ticket) bool { return t.slug == slug })
}

// recheck ends the views of sessions that are over, and views that got too old.
func (v *views) recheck(ctx context.Context, auth core.Auth, now time.Time) {
	v.mu.Lock()
	valid := map[string]bool{}
	for _, t := range v.tickets {
		valid[t.session] = false
	}
	v.mu.Unlock()
	for s := range valid {
		valid[s] = auth.Valid(ctx, s)
	}
	v.revoke(func(t *ticket) bool {
		alive, asked := valid[t.session]
		return asked && !alive || t.over(now)
	})
}

// touch counts as looking at the browser.
func (v *views) touch(slug string, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.last[slug] = now
}

func (v *views) forget(slug string) {
	v.revokeSilo(slug)
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.last, slug)
}

// idle reports whether nobody looked since the limit. since is when the
// browser was started.
func (v *views) idle(slug string, since, now time.Time, limit time.Duration) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.open[slug] > 0 {
		return false
	}
	last := v.start // after a restart of TIM we cannot know, so count from there
	for _, t := range []time.Time{v.last[slug], since} {
		if t.After(last) {
			last = t
		}
	}
	return now.Sub(last) >= limit
}

// Run does the regular work until ctx is done: it collects downloads, stops idle
// browsers, ends views after a logout, and looks after Prowlarr.
func (s *Server) Run(ctx context.Context) {
	quick, slow := time.NewTicker(downloadEvery), time.NewTicker(30*time.Second)
	defer quick.Stop()
	defer slow.Stop()
	defer s.loads.finish(s)
	var loop sync.WaitGroup
	loop.Go(func() { s.prowlarrLoop(ctx) })
	defer loop.Wait()
	defer s.views.revoke(func(*ticket) bool { return true })
	for {
		select {
		case <-ctx.Done():
			return
		case <-quick.C:
			s.collect(ctx)
		case <-slow.C:
			s.views.recheck(ctx, s.d.Auth, s.d.Now())
			s.stopIdle(ctx)
		}
	}
}

func (s *Server) stopIdle(ctx context.Context) {
	set := defaultSettings()
	if _, err := s.d.Store.GetSetting(ctx, SettingsKey, &set); err != nil || set.BrowserIdleMinutes <= 0 {
		return
	}
	for _, st := range s.d.Manager.States() {
		p := st.Parts["browser"]
		if p.State != "running" || !s.views.idle(st.Slug, p.Since, s.d.Now(), time.Duration(set.BrowserIdleMinutes)*time.Minute) {
			continue
		}
		c, cancel := context.WithTimeout(ctx, actionTime)
		s.views.revokeSilo(st.Slug)
		err := s.d.Manager.BrowserStop(c, st.Slug)
		cancel()
		if err != nil {
			log.Printf("api: an idle browser could not be stopped: %s", st.Slug)
			continue
		}
		s.event(ctx, st.Slug, "info", "The browser was stopped because nobody used it.")
	}
}
