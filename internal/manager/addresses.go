package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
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
	"tim/internal/netname"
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
	return netname.Dial(&m.dialer)(ctx, "tcp4", addr)
}

const defaultHomeEcho = "checkip.amazonaws.com"

func echoURL(c *helper.PublicConfig) string {
	if c.TestMode {
		return "http://" + c.EchoHost + "/ip"
	}
	return "https://" + c.EchoHost + "/"
}

// homeURL is a site of its own, so that no site sees both the home address and
// the silos' exits.
func (m *Manager) homeURL(c *helper.PublicConfig) string {
	switch h := strings.TrimSpace(m.o.HomeEcho); {
	case h != "" && c.TestMode:
		return "http://" + h + "/ip"
	case h != "":
		return "https://" + h + "/"
	case c.TestMode:
		return echoURL(c)
	}
	return "https://" + defaultHomeEcho + "/"
}

// oneSite is an error if the home address would be asked at the silos' site. That
// site would then see the home address and all exits.
func (m *Manager) oneSite(c *helper.PublicConfig) error {
	if c.TestMode || m.o.HomeIP != "" {
		return nil
	}
	a, b := hostOf(m.homeURL(c)), hostOf(echoURL(c))
	if a != b {
		return nil
	}
	return fmt.Errorf("the home address and the addresses of the silos would be asked at the same site (%s), and no site may see both; set TIM_HOME_ECHO_HOST or TIM_ECHO_HOST in .env to another site", b)
}

func hostOf(site string) string {
	u, err := url.Parse(site)
	if err != nil {
		return site // no such site can be asked anyway
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// askAddress asks a site which address it sees. proxy nil = directly, which is
// only for the home address. c names the site; nil = what the helper says now.
// A new connection every time: an old one could still use an earlier address.
func (m *Manager) askAddress(ctx context.Context, c *helper.PublicConfig, proxy *url.URL) (string, error) {
	if c == nil {
		var err error
		if c, err = m.config(ctx); err != nil {
			return "", err
		}
	}
	site := echoURL(c)
	if proxy == nil {
		site = m.homeURL(c)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, site, nil)
	if err != nil {
		return "", errors.New("the name of the address site is not valid")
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
		if req.URL.Scheme == "https" || proxy == nil { // not the gate's answer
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

// asker asks for one of the two addresses of a silo.
type asker func(context.Context, *helper.PublicConfig, *spec.Silo) (string, error)

func (m *Manager) torrentAddress(ctx context.Context, c *helper.PublicConfig, s *spec.Silo) (string, error) {
	return m.askAddress(ctx, c, gate.ProxyURL(s.GateName(), gate.PortVPN, s.GateKey))
}

func (m *Manager) webAddress(ctx context.Context, c *helper.PublicConfig, s *spec.Silo) (string, error) {
	return m.askAddress(ctx, c, &url.URL{Scheme: "http", Host: net.JoinHostPort(s.GateName(), gate.PortBrowse)})
}

// askTwice forgives the address site one bad answer. A gate that says the exit
// is down is believed at once, and so is any address.
func (m *Manager) askTwice(ctx context.Context, c *helper.PublicConfig, s *spec.Silo, ask asker) (string, error) {
	ip, err := ask(ctx, c, s)
	var bad *answerError
	if errors.As(err, &bad) && sleep(ctx, m.o.VPNPoll) {
		return ask(ctx, c, s)
	}
	return ip, err
}

// home keeps the home address.
type home struct {
	m   *Manager
	sem chan struct{} // one lookup at a time, and waiting for it can be cancelled

	mu    sync.Mutex
	ip    string
	at    time.Time // when the lookup that found it began
	asked time.Time // last time the site was asked, or has answered

	// The last lookup that failed.
	failErr            error
	failBegin, failEnd time.Time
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

// after returns the home address if the lookup began at t or later.
func (h *home) after(t time.Time) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ip, h.ip != "" && !h.at.Before(t)
}

// failed returns the error of a lookup that began at t or later and ended after
// the caller came.
func (h *home) failed(t, came time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failBegin.Before(t) || h.failEnd.Before(came) {
		return nil
	}
	return h.failErr
}

// get returns the home address, looking it up if it is older than maxAge.
func (h *home) get(ctx context.Context, maxAge time.Duration) (string, error) {
	return h.since(ctx, time.Now().Add(-maxAge))
}

// since returns a home address that was looked up at t or later. An older one
// never counts, also not if the lookup fails.
func (h *home) since(ctx context.Context, t time.Time) (string, error) {
	if err := h.allowed(ctx); err != nil {
		return "", err
	}
	came := time.Now()
	if ip, ok := h.after(t); ok {
		return ip, nil
	}
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if ip, ok := h.after(t); ok { // someone else just did it
		return ip, nil
	}
	// Or tried to. If everyone who waited tried again, one after the other, the
	// last silo's torrents would run on for minutes.
	if err := h.failed(t, came); err != nil {
		return "", err
	}
	h.mark()
	begin := time.Now()
	ip, err := h.look(ctx)
	h.mark()
	if err != nil {
		if ctx.Err() == nil { // else this caller left, which says nothing about the site
			h.mu.Lock()
			h.failErr, h.failBegin, h.failEnd = err, begin, time.Now()
			h.mu.Unlock()
		}
		return "", err
	}
	h.mu.Lock()
	old := h.ip
	h.ip, h.at = ip, begin
	h.mu.Unlock()
	if old != "" && old != ip {
		h.m.event("", "warn", "The home address changed. Checking every silo against it.")
		for _, a := range h.m.all() {
			a.send(cmdHome)
			if a.usesAddress(ip) {
				a.interrupt() // whatever it is doing can wait
			}
		}
	}
	return ip, nil
}

func (h *home) mark() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = time.Now()
}

// gap waits until the last home lookup is a few seconds ago.
func (h *home) gap(ctx context.Context) {
	h.mu.Lock()
	ago := time.Since(h.asked)
	h.mu.Unlock()
	if d := h.m.homeGap() - ago; d > 0 {
		sleep(ctx, d)
	}
}

func (m *Manager) homeGap() time.Duration {
	if m.o.HomeIP != "" {
		return 0 // nobody is ever asked
	}
	return m.o.HomeGap/2 + random(m.o.HomeGap)
}

// allowed must pass even if the address is known: with one site for both, the
// stored address has to count as unknown too.
func (h *home) allowed(ctx context.Context) error {
	if h.m.o.HomeIP != "" || h.m.o.HomeLookup != nil {
		return nil // no site is asked
	}
	c, err := h.m.config(ctx)
	if err != nil {
		return err
	}
	return h.m.oneSite(c)
}

func (h *home) look(ctx context.Context) (string, error) {
	switch {
	case h.m.o.HomeIP != "":
		return h.m.o.HomeIP, nil
	case h.m.o.HomeLookup != nil:
		return h.m.o.HomeLookup(ctx)
	}
	return h.m.askAddress(ctx, nil, nil)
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
//
// Being in the book does not make an address a known exit. For that it must have
// been compared with a home address that was looked up after the address was
// read, and differ from it. See surely.
type book struct {
	m      *Manager
	mu     sync.Mutex
	loaded bool
	owner  map[string]owner // by address
}

type owner struct {
	Slug string    `json:"slug"`
	At   time.Time `json:"at"`
	// It was compared with the home address, and it is not the home address. Not
	// set by versions up to 0.1.1, so what they took stays reserved but is not
	// trusted as an exit.
	Compared bool `json:"compared,omitempty"`
	// Torrents used it while the home address was not known. It is an exit or the
	// home address, so it is dropped if it turns out to be the home address.
	Unsure bool `json:"unsure,omitempty"`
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

// claim takes those of mine and of used that are free, and names the other silo
// for every address, of those and of compare, that is not. mine were compared
// with home. used were not: they are only reserved. home is "" if it is not known.
// An error means nothing is certain and the check has failed.
func (b *book) claim(ctx context.Context, slug, home string, mine, used, compare []string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return nil, err
	}
	before, dirty := maps.Clone(b.owner), false
	if b.owner[home].Unsure {
		delete(b.owner, home)
		dirty = true
	}
	// It is the home address now, so it can no longer be anyone's known exit.
	if o := b.owner[home]; o.Compared {
		o.Compared = false
		b.owner[home], dirty = o, true
	}
	taken, err := b.conflicts(ctx, slug, slices.Concat(mine, used, compare))
	if err != nil {
		b.owner = before
		return nil, err
	}
	now := time.Now()
	take := func(ip string, o owner) {
		old := b.owner[ip]
		dirty = dirty || old.Slug != o.Slug || old.Compared != o.Compared || old.Unsure != o.Unsure || now.Sub(old.At) > time.Hour
		b.owner[ip] = o
	}
	for _, ip := range mine {
		if taken[ip] == "" {
			take(ip, owner{Slug: slug, At: now, Compared: ip != home})
		}
	}
	for _, ip := range used {
		if taken[ip] != "" {
			continue
		}
		o := b.owner[ip]
		if o.Slug != slug || now.Sub(o.At) > b.m.o.AddressMemory {
			o = owner{Slug: slug, Unsure: true}
		}
		o.At = now
		take(ip, o)
	}
	if !dirty {
		return taken, nil
	}
	// Unsaved knowledge would be lost at a restart, and with it the protection.
	if err := b.m.store.PutSetting(ctx, bookKey, b.owner); err != nil {
		b.owner = before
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

// knows reports whether an address is a proven exit of this silo, so that it
// cannot be a new home address.
func (b *book) knows(ctx context.Context, slug, ip string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.load(ctx) != nil {
		return false
	}
	o := b.owner[ip]
	return o.Slug == slug && o.Compared && time.Since(o.At) < b.m.o.AddressMemory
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

// checkAddresses reads both addresses and judges them by the home address. c
// names the site to ask: the one that the silo's gate lets through.
// tries > 1 is only for silos whose torrents are stopped: an exit that just
// came up may need a moment. stop is nil if torrents do not run. It is called as
// soon as it is clear that they must stop, because the remaining questions can
// take long. cut means that their address is a wrong one, so the VPN must be cut
// as well.
//
// The home address is normally known already. If not, it is asked first, and
// then a few seconds pass: the site that sees the home address and the site that
// sees the exits should not be asked at the same moment. The two questions of a
// silo are not asked at the same moment either.
func (m *Manager) checkAddresses(ctx context.Context, c *helper.PublicConfig, s *spec.Silo, pinned string, tries int, stop func(cut bool, why string)) verdict {
	var v verdict
	var tErr, wErr, hErr error
	// What made torrents stop early. The check fails then, whatever comes later.
	var leak bool
	var first string // the other silo that has the torrent address
	bad := func(err error) {
		if err != nil && stop != nil && ctx.Err() == nil {
			stop(false, "an address could not be read")
		}
	}
	for i := range tries {
		if i > 0 && !sleep(ctx, m.o.VPNPoll) {
			break
		}
		m.alive(s.Slug) // a slow try is not a stuck one
		v.home, hErr = m.home.get(ctx, m.o.HomeMaxAge)
		bad(hErr)
		m.home.gap(ctx)
		v.torrent, tErr = m.askTwice(ctx, c, s, m.torrentAddress)
		tRead := time.Now()
		bad(tErr)
		if tErr == nil && hErr == nil && stop != nil {
			// Only a look. If it fails, the one below will tell.
			o, _ := m.book.claim(ctx, s.Slug, "", nil, nil, []string{v.torrent})
			if first = o[v.torrent]; first != "" {
				stop(true, "torrents use the address of another silo")
			}
		}
		if tErr == nil && hErr == nil {
			v.home, hErr = m.surely(ctx, s, v.torrent, v.home, tRead)
			bad(hErr)
		}
		leak = tErr == nil && hErr == nil && v.torrent == v.home
		if leak && stop != nil {
			stop(true, "torrents use the home address")
		}
		if stop != nil && (leak || first != "") && !s.WebDirect() {
			// The website uses the same tunnel, which is cut now.
			wErr, v.webBad = errors.New("the VPN was cut"), true
			break
		}
		if tErr == nil && hErr == nil && !leak && first == "" {
			sleep(ctx, random(m.o.AskGap))
		}
		m.home.gap(ctx)
		v.web, wErr = m.askTwice(ctx, c, s, m.webAddress)
		wRead := time.Now()
		if tErr == nil && v.web == v.torrent {
			wRead = tRead // compared already
		}
		if wErr == nil && hErr == nil {
			v.home, hErr = m.surely(ctx, s, v.web, v.home, wRead)
			bad(hErr)
		}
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
	tFree, wFree := tOK && hErr == nil && first == "", wOK && hErr == nil // not home, so far as we know
	switch {
	case leak || tOK && hErr == nil && v.torrent == v.home:
		tFree, v.torrentBad = false, true
		add("not_home", false, "Torrents would use your home address.")
	case hErr != nil:
		add("not_home", false, "The home address is not known, so nothing can be compared with it: "+helper.Redact(hErr.Error())+".")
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
	// reserved for this silo, except one that running torrents used: that cannot
	// be undone.
	var mine, used []string
	if tFree {
		mine = append(mine, v.torrent)
	} else if tOK && hErr != nil && stop != nil && !leak {
		used = append(used, v.torrent)
	}
	if wFree {
		mine = append(mine, v.web)
	}
	home := ""
	if hErr == nil {
		home = v.home
	}
	// An address that failed for another reason is still compared.
	others, err := m.book.claim(ctx, s.Slug, home, mine, used, []string{v.torrent, v.web})
	if err == nil && first != "" {
		others[v.torrent] = first
	}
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

// surely returns the home address that an address of a silo must be compared
// with. home will do for a known exit. A new address could be a new home address
// that shines through, and what we know about home can be minutes old. So home
// is looked up again, and if that fails the check fails.
func (m *Manager) surely(ctx context.Context, s *spec.Silo, ip, home string, read time.Time) (string, error) {
	if ip == home || m.book.knows(ctx, s.Slug, ip) {
		return home, nil
	}
	if _, ok := m.home.after(read); !ok {
		sleep(ctx, m.homeGap())
	}
	home, err := m.home.since(ctx, read)
	if err != nil {
		return "", fmt.Errorf("an address is new, so the home address had to be looked up again, and that failed (%w)", err)
	}
	return home, nil
}

// random is a length from 0 up to max.
func random(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return rand.N(max)
}

// around is d, give or take a fifth.
func around(d time.Duration) time.Duration {
	return d*4/5 + random(d*2/5)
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
