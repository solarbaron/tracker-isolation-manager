package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"tim/internal/core"
	"tim/internal/gate"
	"tim/internal/helper"
	"tim/internal/spec"
)

// gateError is the gate's own answer, as opposed to not reaching the gate.
type gateError struct{ code int }

func (e *gateError) Error() string {
	if e.code == http.StatusBadGateway {
		return "the exit is down or refused the connection"
	}
	return fmt.Sprintf("the gate answered %d", e.code)
}

// answerError means the question reached the address site, but the answer was
// no use. The exit works, then.
type answerError struct{ text string }

func (e *answerError) Error() string { return e.text }

func (m *Manager) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if m.o.Dial != nil {
		return m.o.Dial(ctx, network, addr)
	}
	// Exits carry IPv4 only, so everything is compared as IPv4.
	return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp4", addr)
}

func echoURL(c *helper.PublicConfig) string {
	if c.TestMode {
		return "http://" + c.EchoHost + "/ip"
	}
	return "https://" + c.EchoHost + "/"
}

// askAddress asks the echo site which address it sees. proxy nil = directly.
// A new connection every time: an old one could still use an earlier address.
func (m *Manager) askAddress(ctx context.Context, proxy *url.URL) (string, error) {
	c, err := m.config(ctx)
	if err != nil {
		return "", err
	}
	tr := &http.Transport{DialContext: m.dial, DisableKeepAlives: true,
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, r *http.Response) error {
			if r.StatusCode != http.StatusOK {
				return &gateError{r.StatusCode}
			}
			return nil
		}}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	ctx, cancel := context.WithTimeout(ctx, m.o.HTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, echoURL(c), nil)
	if err != nil {
		return "", err
	}
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		var g *gateError
		if errors.As(err, &g) {
			return "", g
		}
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // the rest of the text is an address with a login in it
		}
		return "", errors.New(helper.Redact(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if req.URL.Scheme == "https" { // inside the tunnel, so not the gate's answer
			return "", &answerError{fmt.Sprintf("the address site answered %d", resp.StatusCode)}
		}
		return "", &gateError{resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 200))
	if err != nil {
		return "", &answerError{"the answer was cut off"}
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(b)))
	if err != nil {
		return "", &answerError{"the answer was not an address"}
	}
	ip = ip.Unmap().WithZone("")
	if !ip.Is4() {
		return "", &answerError{"the answer was not an IPv4 address"}
	}
	// A private address means the question never left this machine.
	if !c.TestMode && !gate.IsPublic(ip.AsSlice()) {
		return "", &answerError{"the answer was not a public address"}
	}
	return ip.String(), nil
}

func (m *Manager) torrentAddress(ctx context.Context, s *spec.Silo) (string, error) {
	return m.askAddress(ctx, gate.ProxyURL(s.GateName(), gate.PortVPN, s.GateKey))
}

func (m *Manager) webAddress(ctx context.Context, s *spec.Silo) (string, error) {
	return m.askAddress(ctx, &url.URL{Scheme: "http", Host: net.JoinHostPort(s.GateName(), gate.PortBrowse)})
}

// askTwice forgives the address site one bad answer. A gate that says the exit
// is down is believed at once, and so is any address.
func (m *Manager) askTwice(ctx context.Context, s *spec.Silo, ask func(context.Context, *spec.Silo) (string, error)) (string, error) {
	ip, err := ask(ctx, s)
	var bad *answerError
	if errors.As(err, &bad) && sleep(ctx, m.o.VPNPoll) {
		return ask(ctx, s)
	}
	return ip, err
}

// home keeps the home address.
type home struct {
	m   *Manager
	sem chan struct{} // one lookup at a time, and waiting for it can be cancelled

	mu  sync.Mutex
	ip  string
	at  time.Time // last success
	err error
}

func newHome(m *Manager) *home { return &home{m: m, sem: make(chan struct{}, 1)} }

func (h *home) known() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ip
}

func (h *home) cached(maxAge time.Duration) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ip, h.ip != "" && time.Since(h.at) < maxAge
}

// get returns the home address, looking it up if it is older than fresh. If the
// lookup fails, a value younger than HomeMaxAge still counts.
func (h *home) get(ctx context.Context, fresh time.Duration) (string, error) {
	if ip, ok := h.cached(fresh); ok {
		return ip, nil
	}
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if ip, ok := h.cached(fresh); ok { // someone else just did it
		return ip, nil
	}
	ip, err := h.look(ctx)
	if err != nil {
		if ip, ok := h.cached(h.m.o.HomeMaxAge); ok {
			return ip, nil
		}
		return "", err
	}
	h.mu.Lock()
	old := h.ip
	h.ip, h.at = ip, time.Now()
	h.mu.Unlock()
	if old != "" && old != ip {
		h.m.event("", "warn", "The home address changed. Checking every silo against it.")
		for _, a := range h.m.all() {
			a.send(cmdHome)
		}
	}
	return ip, nil
}

func (h *home) look(ctx context.Context) (string, error) {
	switch {
	case h.m.o.HomeIP != "":
		return h.m.o.HomeIP, nil
	case h.m.o.HomeLookup != nil:
		return h.m.o.HomeLookup(ctx)
	}
	return h.m.askAddress(ctx, nil)
}

// book remembers which silo was last seen on which address. One lock covers
// "is it free?" and "it is mine now", so two silos starting at the same moment
// with the same exit cannot both pass: the first one gets it, the second is
// blocked.
//
// Addresses of stopped silos count too. A tracker's log is permanent, so using
// an address today that another account used last week links the two. An
// address stays reserved for AddressMemory (30 days) after the silo was last
// seen on it, across controller restarts, or until that silo is deleted. A
// silo's pinned web address is always reserved.
type book struct {
	m      *Manager
	mu     sync.Mutex
	loaded bool
	owner  map[string]owner // by address
}

type owner struct {
	Slug string    `json:"slug"`
	At   time.Time `json:"at"`
}

const bookKey = "manager.addresses"

func (b *book) load(ctx context.Context) error {
	if b.loaded {
		return nil
	}
	o := map[string]owner{}
	if _, err := b.m.store.GetSetting(ctx, bookKey, &o); err != nil {
		return err
	}
	if o == nil {
		o = map[string]owner{}
	}
	ss, err := b.m.store.ListSilos(ctx)
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, s := range ss {
		exists[s.Spec.Slug] = true
	}
	for ip, e := range o {
		if !exists[e.Slug] || time.Since(e.At) > b.m.o.AddressMemory {
			delete(o, ip)
		}
	}
	b.owner, b.loaded = o, true
	return nil
}

// claim takes those of mine that are free, and names the other silo for every
// address, of mine and of compare, that is not. An error means nothing is
// certain and the check has failed.
func (b *book) claim(ctx context.Context, slug string, mine, compare []string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b.mu.Lock()
	defer b.mu.Unlock()
	taken, err := b.conflicts(ctx, slug, slices.Concat(mine, compare))
	if err != nil {
		return nil, err
	}
	now, dirty, undo := time.Now(), false, map[string]owner{}
	for _, ip := range mine {
		if taken[ip] != "" {
			continue
		}
		old, had := b.owner[ip]
		if !had || old.Slug != slug || now.Sub(old.At) > time.Hour {
			dirty = true
		}
		if _, seen := undo[ip]; !seen {
			undo[ip] = old
		}
		b.owner[ip] = owner{slug, now}
	}
	if !dirty {
		return taken, nil
	}
	// Unsaved knowledge would be lost at a restart, and with it the protection.
	if err := b.m.store.PutSetting(ctx, bookKey, b.owner); err != nil {
		for ip, o := range undo {
			if o.Slug == "" {
				delete(b.owner, ip)
			} else {
				b.owner[ip] = o
			}
		}
		return nil, err
	}
	return taken, nil
}

// conflicts must be called with the lock held.
func (b *book) conflicts(ctx context.Context, slug string, ips []string) (map[string]string, error) {
	if err := b.load(ctx); err != nil {
		return nil, err
	}
	ss, err := b.m.store.ListSilos(ctx)
	if err != nil {
		return nil, err
	}
	taken := map[string]string{}
	for _, ip := range ips {
		if ip == "" {
			continue
		}
		if o, ok := b.owner[ip]; ok && o.Slug != slug && time.Since(o.At) < b.m.o.AddressMemory {
			taken[ip] = o.Slug
		}
		for _, s := range ss {
			if s.Spec.Slug != slug && s.PinnedWebIP == ip {
				taken[ip] = s.Spec.Slug
			}
		}
	}
	return taken, nil
}

// check only compares; nothing is taken.
func (b *book) check(ctx context.Context, slug string, ips ...string) (map[string]string, error) {
	return b.claim(ctx, slug, nil, ips)
}

// forget frees all addresses of a deleted silo.
func (b *book) forget(ctx context.Context, slug string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return err
	}
	for ip, o := range b.owner {
		if o.Slug == slug {
			delete(b.owner, ip)
		}
	}
	return b.m.store.PutSetting(ctx, bookKey, b.owner)
}

// verdict is the outcome of one round of address checks.
type verdict struct {
	checks       []core.Check
	torrent, web string
	home         string
	pin          bool   // nothing is pinned yet and web should be
	changed      string // set if the pinned address changed: what to tell the person
	torrentBad   bool   // the torrent address is known and wrong
	webBad       bool   // the web address is known and wrong
	webOK        bool
}

func (v *verdict) ok() bool { return len(v.checks) > 0 && v.reason() == "" }

func (v *verdict) reason() string { return failures(v.checks) }

func failures(cs []core.Check) string {
	var out []string
	for _, c := range cs {
		if !c.OK {
			out = append(out, c.Detail)
		}
	}
	return strings.Join(out, " ")
}

// checkAddresses reads both addresses and the home address and judges them.
// tries > 1 is only for silos whose torrents are stopped: an exit that just
// came up may need a moment.
func (m *Manager) checkAddresses(ctx context.Context, s *spec.Silo, pinned string, tries int) verdict {
	var v verdict
	var tErr, wErr, hErr error
	for i := range tries {
		if i > 0 && !sleep(ctx, m.o.VPNPoll) {
			break
		}
		var wg sync.WaitGroup
		wg.Go(func() { v.torrent, tErr = m.askTwice(ctx, s, m.torrentAddress) })
		wg.Go(func() { v.web, wErr = m.askTwice(ctx, s, m.webAddress) })
		wg.Go(func() { v.home, hErr = m.home.get(ctx, m.o.HomeFresh) })
		wg.Wait()
		if tErr == nil && wErr == nil && hErr == nil {
			break
		}
	}
	now := time.Now()
	add := func(name string, ok bool, detail string) {
		v.checks = append(v.checks, core.Check{Name: name, OK: ok, Detail: detail, At: now})
	}
	tOK, wOK := tErr == nil, wErr == nil

	if tOK {
		add("torrent_ip", true, "The torrent address is "+v.torrent+".")
	} else {
		add("torrent_ip", false, "The torrent address could not be read: "+tErr.Error()+".")
	}
	if wOK {
		add("web_ip", true, "The web address is "+v.web+".")
	} else {
		add("web_ip", false, "The web address could not be read: "+wErr.Error()+".")
	}

	mayBeHome := s.Web.Kind == spec.WebHome
	tFree, wFree := tOK && hErr == nil, wOK && hErr == nil // not home, so far as we know
	switch {
	case hErr != nil:
		add("not_home", false, "The home address is not known, so nothing can be compared with it.")
	case tOK && v.torrent == v.home:
		tFree, v.torrentBad = false, true
		add("not_home", false, "Torrents would use your home address.")
	case wOK && v.web == v.home && !mayBeHome:
		add("not_home", false, "The website would see your home address.")
	case !tOK || !wOK:
		add("not_home", false, "An address is missing, so it could not be compared with the home address.")
	default:
		add("not_home", true, "Your home address is not used where it should not be.")
	}
	if hErr == nil && wOK && v.web == v.home && !mayBeHome {
		wFree, v.webBad = false, true
	}

	pinOK := false
	switch {
	case !wOK:
		add("pinned_ip", false, "The web address is missing, so it could not be compared with the accepted one.")
	case pinned == "":
		pinOK, v.pin = true, true
		add("pinned_ip", true, "No web address was accepted yet.")
	case pinned == v.web:
		pinOK = true
		add("pinned_ip", true, "The web address is the accepted one.")
	default:
		v.webBad = true
		v.changed = fmt.Sprintf("The web address changed from %s to %s.", pinned, v.web)
		add("pinned_ip", false, v.changed)
	}
	wFree = wFree && pinOK

	// Only addresses that are fine so far are taken. A wrong one must not be
	// reserved for this silo.
	var ips []string
	if tFree {
		ips = append(ips, v.torrent)
	}
	if wFree {
		ips = append(ips, v.web)
	}
	// An address that failed for another reason is still compared.
	others, err := m.book.claim(ctx, s.Slug, ips, []string{v.torrent, v.web})
	switch {
	case err != nil:
		wFree = false
		add("unique_ip", false, "The addresses of the other silos could not be compared.")
	case len(others) > 0:
		d := ""
		if o := others[v.torrent]; tOK && o != "" {
			v.torrentBad = true
			d = fmt.Sprintf("The torrent address %s belongs to silo %s.", v.torrent, o)
		}
		if o := others[v.web]; wOK && o != "" {
			v.webBad, wFree = true, false
			d = strings.TrimSpace(d + fmt.Sprintf(" The web address %s belongs to silo %s.", v.web, o))
		}
		add("unique_ip", false, d)
	case !tOK || !wOK:
		add("unique_ip", false, "An address is missing, so it could not be compared with the other silos.")
	default:
		add("unique_ip", true, "No other silo uses these addresses.")
	}
	v.webOK = wFree
	return v
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
