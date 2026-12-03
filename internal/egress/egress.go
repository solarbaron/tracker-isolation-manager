// Package egress is the proxy Prowlarr must use to reach anything outside. Each
// silo has its own login, and a login only ever leads to that silo's own gate.
// There is no second choice: if the gate is down, the request fails.
package egress

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tim/internal/core"
	"tim/internal/gate"
	"tim/internal/netname"
	"tim/internal/spec"
)

const (
	Port = "8422"
	// GeneralUser is the login for Prowlarr's own housekeeping. A silo with
	// this name could never log in here.
	GeneralUser = "general"
	// GeneralPassKey is the setting that holds that login's password.
	GeneralPassKey = "general_proxy_pass"
)

// generalHosts is all that Prowlarr itself needs. From its source, commit 7f0f5c6:
//   - prowlarr.servarr.com: NzbDrone.Common/Cloud/ProwlarrCloudRequestBuilder.cs
//     ("Services"): update check, change list, notices, clock check and /ping.
//   - indexers.prowlarr.com: NzbDrone.Core/IndexerVersions/
//     IndexerDefinitionUpdateService.cs: the tracker definitions.
//
// Left out on purpose: releases.servarr.com (declared there, used nowhere),
// sentry.servarr.com (crash reports, NzbDroneLogger.cs) and GitHub. Update
// downloads are off in Docker (InstallUpdateService.cs), so nothing needs it.
var generalHosts = map[string]bool{"prowlarr.servarr.com": true, "indexers.prowlarr.com": true}

const (
	maxURL      = 8 << 10
	maxHeaders  = 64 << 10
	maxLogin    = 1 << 10
	maxBody     = 16 << 20
	maxRequests = 256 // at the same time

	gateTimeout  = 5 * time.Second // the gate is on this machine
	plainTimeout = 10 * time.Minute
	idleTimeout  = 5 * time.Minute
	longestPause = 6 * time.Second
)

type Options struct {
	// Gate says where a silo's tracker-only proxy is. nil: tim-<slug>-gate:3129.
	Gate func(slug string) (host, port string)
	// Ready may refuse a silo that has to stay quiet, for example because its
	// web address changed. nil: every silo is ready.
	Ready func(slug string) error
	// Pause is the longest a new connection waits before it goes out. 0: 6
	// seconds. Negative: no pause, for tests.
	Pause time.Duration
}

type mux struct {
	store   core.Store
	gate    func(slug string) (host, port string)
	ready   func(slug string) error
	direct  gate.DialFunc
	general map[string]bool
	logins  limiter
	alarms  throttle // apart from notes, so a flood of notes can't hide an alarm
	notes   throttle
	slots   chan struct{}
	idle    time.Duration
	pause   time.Duration
}

// NewMux is the handler for port 8422.
func NewMux(store core.Store, opts Options) http.Handler {
	m := &mux{store: store, gate: opts.Gate, ready: opts.Ready, direct: directDial(nil), general: generalHosts,
		slots: make(chan struct{}, maxRequests), idle: idleTimeout, pause: opts.Pause}
	if m.pause == 0 {
		m.pause = longestPause
	}
	if m.gate == nil {
		m.gate = func(slug string) (string, string) {
			return netname.Full((&spec.Silo{Slug: slug}).GateName()), gate.PortTracker
		}
	}
	return m
}

// NewServer wraps the handler with the limits only a server can enforce. There
// is no overall timeout because tunnels live long; they have an idle limit.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		ErrorLog: log.New(io.Discard, "", 0)} // request lines can hold passkeys
}

type target struct {
	host, port string
	plain      bool
}

func (m *mux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(r.RequestURI) > maxURL {
		http.Error(w, "TIM: the address is too long", http.StatusRequestURITooLong)
		return
	}
	if headerSize(r.Header) > maxHeaders {
		http.Error(w, "TIM: too many headers", http.StatusRequestHeaderFieldsTooLarge)
		return
	}
	t, ok := parseTarget(r)
	if !ok {
		http.Error(w, "TIM: this is a proxy", http.StatusBadRequest)
		return
	}
	silo, ok := m.login(w, r)
	if !ok {
		return
	}
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	default:
		http.Error(w, "TIM: too many requests at once", http.StatusServiceUnavailable)
		return
	}
	if silo == nil {
		m.serveGeneral(w, r, t)
	} else {
		m.serveSilo(w, r, t, silo)
	}
}

func headerSize(h http.Header) (n int) {
	for k, vs := range h {
		for _, v := range vs {
			n += len(k) + len(v)
		}
	}
	return n
}

func parseTarget(r *http.Request) (t target, ok bool) {
	u := r.URL
	if u.Host == "" || u.User != nil {
		return t, false
	}
	if r.Method == http.MethodConnect {
		if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return t, false
		}
		var err error
		if t.host, t.port, err = net.SplitHostPort(u.Host); err != nil {
			return t, false
		}
	} else {
		if u.Scheme != "http" {
			return t, false
		}
		t.plain, t.host, t.port = true, u.Hostname(), u.Port()
		if t.port == "" {
			t.port = "80"
		}
	}
	n, err := strconv.ParseUint(t.port, 10, 16)
	if err != nil || n == 0 {
		return t, false
	}
	t.port = strconv.FormatUint(n, 10)
	return t, true
}

// cleanHost gives every name exactly one spelling, so that what is checked here
// is what gets dialed, and lets nothing odd into a header or an event.
func cleanHost(h string) (string, bool) {
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 || h[0] == '.' || h[len(h)-1] == '.' || strings.Contains(h, "..") {
		return "", false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return "", false
		}
	}
	h = strings.ToLower(h)
	return h, gate.SafeHost(h)
}

func challenge(w http.ResponseWriter) {
	// .NET only sends its login after it has seen this header.
	w.Header().Set("Proxy-Authenticate", `Basic realm="tim"`)
	// Not every Go version hangs up by itself after refusing a CONNECT.
	w.Header().Set("Connection", "close")
	http.Error(w, "TIM: login required", http.StatusProxyAuthRequired)
}

// login answers the request itself when it returns false. A nil silo is the
// general login.
func (m *mux) login(w http.ResponseWriter, r *http.Request) (*core.Silo, bool) {
	sent := r.Header.Values("Proxy-Authorization")
	if len(sent) == 0 {
		challenge(w) // a first request without a login is normal and not counted
		return nil, false
	}
	var user, pass string
	if len(sent) == 1 && len(sent[0]) <= maxLogin {
		user, pass, _ = (&http.Request{Header: http.Header{"Authorization": sent}}).BasicAuth()
	}
	var want string
	var silo *core.Silo
	known := false
	var err error
	switch {
	case user == GeneralUser:
		known = true
		_, err = m.store.GetSetting(r.Context(), GeneralPassKey, &want)
	case spec.ValidSlug(user):
		silo, err = m.store.GetSilo(r.Context(), user)
		if errors.Is(err, core.ErrNotFound) {
			silo, err = nil, nil
		} else if err == nil {
			known, want = true, silo.ProxyPass
		}
	}
	if err != nil {
		http.Error(w, "TIM: internal error", http.StatusServiceUnavailable)
		return nil, false
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	// Per address and login: a stale password for one silo must not lock
	// Prowlarr out of the others.
	key, name, slug := ip+"|", "an unknown login", ""
	if known {
		key, name = ip+"|"+user, "login "+strconv.Quote(user)
		if silo != nil {
			slug = user
		}
	}
	switch m.logins.try(key, func() bool { return samePass(pass, want) && known }) {
	case loginOK:
		return silo, true
	case loginLocked:
		m.note(r.Context(), &m.notes, slug, "warn", "locked|"+key,
			fmt.Sprintf("Too many wrong passwords for %s at the Prowlarr proxy, from %s. It has to wait a few minutes.", name, ip))
		w.Header().Set("Retry-After", strconv.Itoa(int(lockFor.Seconds())))
		http.Error(w, "TIM: too many wrong passwords, wait a few minutes", http.StatusTooManyRequests)
	default:
		challenge(w)
	}
	return nil, false
}

// samePass hashes first so that not even the length shows in the timing.
func samePass(got, want string) bool {
	g, w := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(g[:], w[:]) == 1 && want != ""
}

func blocked(w http.ResponseWriter, why string) {
	http.Error(w, "TIM blocked this: "+why, http.StatusForbidden)
}

// note writes an event, at most once an hour per key.
func (m *mux) note(ctx context.Context, t *throttle, slug, level, key, text string) {
	switch t.first(key) {
	case seen:
		return
	case full:
		slug, key, text = "", moreKey, "Many more addresses were refused at the Prowlarr proxy. They are not all listed."
		if t.first(key) == seen {
			return
		}
	}
	// Not tied to the request: hanging up must not hide an alarm.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := m.store.AddEvent(ctx, slug, level, text); err != nil {
		t.forget(key)
		log.Printf("egress: could not save an event: %v", err)
	}
}

// owner finds the silo a host belongs to, other than except.
func owner(silos []core.Silo, host, except string) string {
	for i := range silos {
		if s := &silos[i].Spec; s.Slug != except && spec.HostAllowed(host, s.Domains) {
			return s.Slug
		}
	}
	return ""
}

func (m *mux) serveSilo(w http.ResponseWriter, r *http.Request, t target, s *core.Silo) {
	ctx, slug := r.Context(), s.Spec.Slug
	host, ok := cleanHost(t.host)
	if !ok {
		blocked(w, "this address is not allowed")
		return
	}
	t.host = host
	silos, err := m.store.ListSilos(ctx)
	if err != nil {
		http.Error(w, "TIM: internal error", http.StatusServiceUnavailable)
		return
	}
	mine := spec.HostAllowed(host, s.Spec.Domains)
	key := slug + "|" + host
	if other := owner(silos, host, slug); other != "" {
		text := fmt.Sprintf("Prowlarr asked for %s, which belongs to silo %q, with the login of silo %q. It was refused. Check the tags in Prowlarr.", host, other, slug)
		if mine {
			text = fmt.Sprintf("%s belongs to both silo %q and silo %q, so it was refused. Remove it from one of them.", host, slug, other)
		}
		m.note(ctx, &m.alarms, slug, "alarm", key, text)
		blocked(w, "this site belongs to another silo")
		return
	}
	if !mine {
		m.note(ctx, &m.notes, slug, "info", key, fmt.Sprintf("Prowlarr asked for %s, which is not one of this silo's domains. It was refused.", host))
		blocked(w, "this site does not belong to the silo")
		return
	}
	if t.plain && !s.Spec.AllowHTTP {
		m.note(ctx, &m.notes, slug, "warn", key+"|http", fmt.Sprintf("Prowlarr asked for %s without https. It was refused. Use the https address in Prowlarr.", host))
		blocked(w, "plain http is not allowed")
		return
	}
	if s.Spec.GateKey == "" {
		http.Error(w, "TIM: this silo has no gate key", http.StatusBadGateway)
		return
	}
	// Before the pause so that a stopped silo is refused at once, and after it
	// because the silo may have been blocked meanwhile.
	if !m.siloReady(w, slug) {
		return
	}
	if !m.wait(ctx) {
		return // the client hung up
	}
	if !m.siloReady(w, slug) {
		return
	}
	gh, gp := m.gate(slug)
	if t.plain {
		m.forward(w, r, t, gate.ProxyURL(gh, gp, s.Spec.GateKey))
		return
	}
	m.tunnel(w, r, t, viaGate(net.JoinHostPort(gh, gp), s.Spec.GateKey))
}

func (m *mux) siloReady(w http.ResponseWriter, slug string) bool {
	if m.ready == nil {
		return true
	}
	if err := m.ready(slug); err != nil {
		http.Error(w, "TIM: this silo is not running", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// wait holds a new connection for a random moment. One search asks all trackers
// at once, and trackers that compare notes could see that from the second. The
// request keeps its place in slots, so waiting ones cannot pile up.
func (m *mux) wait(ctx context.Context) bool {
	if m.pause <= 0 {
		return true
	}
	t := time.NewTimer(rand.N(m.pause))
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

var errPrivate = errors.New("private address refused")

func (m *mux) serveGeneral(w http.ResponseWriter, r *http.Request, t target) {
	ctx := r.Context()
	host, ok := cleanHost(t.host)
	if !ok {
		m.note(ctx, &m.notes, "", "warn", "general|", "Prowlarr's general login asked for an address that is not allowed. It was refused.")
		blocked(w, "this address is not allowed")
		return
	}
	t.host = host
	// Without this list we can't tell trackers apart, so nothing gets out.
	silos, err := m.store.ListSilos(ctx)
	if err != nil {
		http.Error(w, "TIM: internal error", http.StatusServiceUnavailable)
		return
	}
	key := "general|" + host
	if s := owner(silos, host, ""); s != "" {
		m.note(ctx, &m.alarms, s, "alarm", key,
			fmt.Sprintf("Prowlarr asked for %s, which belongs to silo %q, with the general login. It was refused. The indexer has no tag or the wrong one.", host, s))
		blocked(w, "this site belongs to a silo")
		return
	}
	if t.plain || t.port != "443" || !m.general[host] {
		m.note(ctx, &m.notes, "", "warn", key, fmt.Sprintf("Prowlarr's general login asked for %s. It was refused.", host))
		blocked(w, "the general login can't reach this site")
		return
	}
	m.tunnel(w, r, t, func(ctx context.Context, n, a string) (net.Conn, error) {
		c, err := m.direct(ctx, n, a)
		if errors.Is(err, errPrivate) {
			m.note(ctx, &m.notes, "", "warn", key, fmt.Sprintf("%s led to an address inside the home network. It was refused.", host))
		}
		return c, err
	})
}

// directDial is the general login's way out. The address is checked after the
// name is looked up, right before connecting, so a name can't lead inside.
func directDial(res *net.Resolver) gate.DialFunc {
	d := &net.Dialer{Timeout: 15 * time.Second, Resolver: res, Control: func(_, address string, _ syscall.RawConn) error {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip == nil || !gate.IsPublic(ip) || port != "443" {
			return errPrivate
		}
		return nil
	}}
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		// IPv4 only: some IPv6 ranges hide a private IPv4 address inside.
		return d.DialContext(ctx, "tcp4", addr)
	}
}

// gateDialer reaches gates, which are always on a private docker network. A
// public answer means the gate is gone and some other DNS server replied.
var gateDialer = &net.Dialer{Timeout: gateTimeout, Control: func(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || gate.IsPublic(ip) {
		return errors.New("a gate can't have a public address")
	}
	return nil
}}

// dialGate looks a gate up by its full name: the home network is never asked.
var dialGate = netname.Dial(gateDialer)

// viaGate opens a tunnel through a silo's gate.
func viaGate(gateAddr, key string) gate.DialFunc {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		c, err := dialGate(ctx, "tcp", gateAddr)
		if err != nil {
			return nil, err
		}
		dl := time.Now().Add(30 * time.Second)
		if d, ok := ctx.Deadline(); ok && d.Before(dl) {
			dl = d
		}
		c.SetDeadline(dl)
		_, err = io.WriteString(c, "CONNECT "+addr+" HTTP/1.1\r\nHost: "+addr+"\r\nProxy-Authorization: Basic "+
			base64.StdEncoding.EncodeToString([]byte("tim:"+key))+"\r\n\r\n")
		if err != nil {
			c.Close()
			return nil, err
		}
		lim := &io.LimitedReader{R: c, N: maxHeaders}
		br := bufio.NewReader(lim)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err == nil && resp.StatusCode != http.StatusOK {
			err = errors.New("the gate refused")
		}
		if err != nil {
			c.Close()
			return nil, err
		}
		lim.N = math.MaxInt64
		c.SetDeadline(time.Time{})
		return &bufConn{Conn: c, r: br}, nil
	}
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *bufConn) CloseWrite() error          { return closeWrite(b.Conn) }

func closeWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

// idleConn ends a tunnel in which nothing moves. Traffic in either direction
// counts, so the far side's clock is reset by reads and writes alike. The near
// side only needs a limit for a client that stops reading.
type idleConn struct {
	net.Conn
	idle time.Duration
	near bool
}

func (c *idleConn) Read(p []byte) (int, error) {
	if !c.near {
		c.SetDeadline(time.Now().Add(c.idle))
	}
	return c.Conn.Read(p)
}

func (c *idleConn) Write(p []byte) (int, error) {
	if c.near {
		c.SetWriteDeadline(time.Now().Add(c.idle))
	} else {
		c.SetDeadline(time.Now().Add(c.idle))
	}
	return c.Conn.Write(p)
}

func (c *idleConn) CloseWrite() error { return closeWrite(c.Conn) }

type hijacker struct {
	http.ResponseWriter
	idle time.Duration
}

func (h hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(h.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &idleConn{Conn: c, idle: h.idle, near: true}, rw, nil
}

// tunnel reuses the gate's own code, which also checks the port.
func (m *mux) tunnel(w http.ResponseWriter, r *http.Request, t target, dial gate.DialFunc) {
	out := r.Clone(r.Context())
	out.Host = net.JoinHostPort(t.host, t.port)
	h := gate.Handler{
		Allow: func(h string) bool { return h == t.host },
		Dial: func(ctx context.Context, n, a string) (net.Conn, error) {
			c, err := dial(ctx, n, a)
			if err != nil {
				return nil, err
			}
			return &idleConn{Conn: c, idle: m.idle}, nil
		},
	}
	h.ServeHTTP(hijacker{w, m.idle}, out)
}

// hopByHop removes headers that are only about one connection.
func hopByHop(h http.Header) {
	for _, k := range []string{"Connection", "Proxy-Connection"} {
		for _, line := range h.Values(k) {
			for _, name := range strings.Split(line, ",") {
				h.Del(strings.TrimSpace(name))
			}
		}
	}
	for k := range h {
		if strings.HasPrefix(k, "Proxy-") {
			delete(h, k)
		}
	}
	for _, k := range []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Http2-Settings"} {
		h.Del(k)
	}
}

// tellTale removes headers that say who is behind the proxy.
func tellTale(h http.Header) {
	for k := range h {
		if strings.HasPrefix(k, "X-Forwarded") {
			delete(h, k)
		}
	}
	for _, k := range []string{"Forwarded", "Via", "X-Real-Ip", "X-Client-Ip", "Client-Ip", "True-Client-Ip", "X-Originating-Ip"} {
		h.Del(k)
	}
}

// forward sends a plain http request on to the gate.
func (m *mux) forward(w http.ResponseWriter, r *http.Request, t target, via *url.URL) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		http.Error(w, "TIM: this method is not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength > maxBody {
		http.Error(w, "TIM: the request is too large", http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), plainTimeout)
	defer cancel()
	out := r.Clone(ctx)
	out.RequestURI = ""
	out.Close = false
	// The Host header must match the address we checked.
	out.URL.Host = t.host
	if t.port != "80" {
		out.URL.Host = net.JoinHostPort(t.host, t.port)
	}
	out.Host = out.URL.Host
	out.Trailer = nil
	if r.ContentLength == 0 {
		out.Body = nil
	} else {
		out.Body = http.MaxBytesReader(w, r.Body, maxBody)
	}
	hopByHop(out.Header)
	tellTale(out.Header)
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header.Set("User-Agent", "") // or Go would add its own
	}
	tr := &http.Transport{Proxy: http.ProxyURL(via), DialContext: dialGate, DisableKeepAlives: true,
		ResponseHeaderTimeout: 75 * time.Second, DisableCompression: true, MaxResponseHeaderBytes: maxHeaders}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		if big := (*http.MaxBytesError)(nil); errors.As(err, &big) {
			http.Error(w, "TIM: the request is too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "TIM: the silo's gate is down", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	// 407 would make Prowlarr offer its login to the wrong party. 101 would
	// turn this into a tunnel nobody checked.
	if resp.StatusCode == http.StatusProxyAuthRequired || resp.StatusCode == http.StatusSwitchingProtocols {
		http.Error(w, "TIM: the silo's gate refused", http.StatusBadGateway)
		return
	}
	hopByHop(resp.Header)
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	rc := http.NewResponseController(w)
	rc.SetWriteDeadline(time.Now().Add(plainTimeout))
	defer rc.SetWriteDeadline(time.Time{})
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		panic(http.ErrAbortHandler) // half an answer must not look complete
	}
}
