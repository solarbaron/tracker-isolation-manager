package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

type webView struct {
	Kind     spec.WebExitKind `json:"kind"`
	ProxyURL string           `json:"proxy_url"` // always "" in answers
	ViaVPN   bool             `json:"via_vpn"`
}

// siloView is a silo without its secrets. It is built field by field, so a new
// secret in core.Silo cannot end up in an answer by accident.
type siloView struct {
	Slug        string            `json:"slug"`
	Name        string            `json:"name"`
	Enabled     bool              `json:"enabled"`
	Domains     []string          `json:"domains"`
	VPN         map[string]string `json:"vpn"`
	HasVPN      map[string]bool   `json:"has_vpn"`
	Web         webView           `json:"web"`
	HasProxyURL bool              `json:"has_proxy_url"`
	Timezone    string            `json:"timezone"`
	Lang        string            `json:"lang"`
	Storage     []string          `json:"storage"`
	Rules       core.Rules        `json:"rules"`
	Indexers    []int             `json:"indexers"`
	Limits      core.Limits       `json:"limits"`
	Cross       crossView         `json:"cross"`
	CreatedAt   time.Time         `json:"created_at"`
	PinnedWebIP string            `json:"pinned_web_ip"`
}

type crossView struct {
	core.Cross
	HasAPIKey bool `json:"has_api_key"`
}

func viewCross(c core.Cross) crossView {
	v := crossView{Cross: c, HasAPIKey: c.APIKey != ""}
	v.APIKey = ""
	if v.Library == nil {
		v.Library = map[string][]string{}
	}
	return v
}

func secretVPN(key string) bool {
	k := strings.ToUpper(key)
	return strings.Contains(k, "KEY") || strings.Contains(k, "PASSWORD") || strings.Contains(k, "USER")
}

func viewSilo(s *core.Silo) siloView {
	v := siloView{
		Slug: s.Spec.Slug, Name: s.Name, Enabled: s.Enabled, Domains: orEmpty(s.Spec.Domains),
		VPN: map[string]string{}, HasVPN: map[string]bool{},
		Web:         webView{Kind: s.Spec.Web.Kind, ViaVPN: s.Spec.Web.ViaVPN},
		HasProxyURL: s.Spec.Web.ProxyURL != "",
		Timezone:    s.Spec.Timezone, Lang: s.Spec.Lang, Storage: orEmpty(s.Spec.Storage),
		Rules: s.Rules, Indexers: orEmpty(s.Indexers), Limits: s.Limits, Cross: viewCross(s.Cross),
		CreatedAt: s.CreatedAt, PinnedWebIP: s.PinnedWebIP,
	}
	for k, x := range s.Spec.VPN {
		if !secretVPN(k) {
			v.VPN[k] = x
			continue
		}
		v.VPN[k] = ""
		if x != "" {
			v.HasVPN[k] = true
		}
	}
	return v
}

func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func (s *Server) state(slug string) core.State {
	st, found := s.d.Manager.State(slug)
	if !found {
		st = core.State{Phase: core.Stopped}
	}
	st.Slug = slug
	st.Checks = orEmpty(st.Checks)
	if st.Parts == nil {
		st.Parts = map[string]helper.PartState{}
	}
	if st.FreeSpace == nil {
		st.FreeSpace = map[string]int64{}
	}
	if st.PlugTest != nil && st.PlugTest.Details == nil {
		p := *st.PlugTest
		p.Details = []core.Check{}
		st.PlugTest = &p
	}
	return st
}

type entry struct {
	Silo  siloView   `json:"silo"`
	State core.State `json:"state"`
}

func (s *Server) entry(x *core.Silo) entry {
	e := entry{viewSilo(x), s.state(x.Spec.Slug)}
	e.State.Reason = scrub(e.State.Reason, x)
	e.State.Checks = slices.Clone(e.State.Checks)
	for i := range e.State.Checks {
		e.State.Checks[i].Detail = scrub(e.State.Checks[i].Detail, x)
	}
	return e
}

// silo loads the silo named in the address.
func (s *Server) silo(r *http.Request) (*core.Silo, error) {
	slug := r.PathValue("slug")
	if !spec.ValidSlug(slug) {
		return nil, core.ErrNotFound
	}
	return s.d.Store.GetSilo(r.Context(), slug)
}

func (s *Server) getSilo(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	return ok(w, s.entry(x))
}

// siloInput starts as the stored silo, so a field that is left out stays.
type siloInput struct {
	Slug    string   `json:"slug"`
	Name    string   `json:"name"`
	Domains []string `json:"domains"`
	// VPN replaces the stored settings, but secrets that are "" or left out
	// stay. null removes a secret.
	VPN      map[string]*string `json:"vpn"`
	Web      webView            `json:"web"`
	Timezone string             `json:"timezone"`
	Lang     string             `json:"lang"`
	Storage  []string           `json:"storage"`
	Rules    core.Rules         `json:"rules"`
	Indexers []int              `json:"indexers"`
	Limits   core.Limits        `json:"limits"`
}

func inputFrom(x *core.Silo) siloInput {
	in := siloInput{
		Slug: x.Spec.Slug, Name: x.Name, Domains: slices.Clone(x.Spec.Domains),
		Web:      webView{Kind: x.Spec.Web.Kind, ViaVPN: x.Spec.Web.ViaVPN},
		Timezone: x.Spec.Timezone, Lang: x.Spec.Lang, Storage: slices.Clone(x.Spec.Storage),
		Rules: x.Rules, Indexers: slices.Clone(x.Indexers), Limits: x.Limits,
	}
	// Decoding writes through these pointers.
	in.Rules.LastLogin, in.Rules.ProxyExpires = clone(x.Rules.LastLogin), clone(x.Rules.ProxyExpires)
	return in
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// apply puts the input into x, checks x alone and against the other silos.
func (in *siloInput) apply(x *core.Silo, others []core.Silo) error {
	x.Name = strings.TrimSpace(in.Name)
	if x.Name == "" {
		x.Name = x.Spec.Slug
	}
	if !plainText(x.Name, 60) {
		return fail(400, "The name is too long or contains odd characters.")
	}
	x.Spec.Domains = cleanList(in.Domains, func(d string) string {
		return strings.TrimSuffix(strings.ToLower(d), ".")
	})
	if in.VPN != nil {
		x.Spec.VPN = mergeVPN(x.Spec.VPN, in.VPN)
	}
	proxy := strings.TrimSpace(in.Web.ProxyURL)
	if proxy == "" {
		proxy = x.Spec.Web.ProxyURL
	}
	x.Spec.Web = spec.WebExit{Kind: in.Web.Kind}
	if in.Web.Kind == spec.WebProxy {
		x.Spec.Web.ProxyURL, x.Spec.Web.ViaVPN = proxy, in.Web.ViaVPN
	}
	x.Spec.Timezone, x.Spec.Lang = strings.TrimSpace(in.Timezone), strings.TrimSpace(in.Lang)
	x.Spec.Storage = cleanList(in.Storage, func(n string) string { return n })
	if err := x.Spec.Validate(); err != nil {
		return fail(400, "%s", sentence(err.Error()))
	}
	if err := checkRules(&in.Rules); err != nil {
		return err
	}
	x.Rules = in.Rules
	had := x.Indexers
	x.Indexers = nil
	for _, i := range in.Indexers {
		if i < 1 {
			return fail(400, "A Prowlarr search number is not valid.")
		}
		if !slices.Contains(x.Indexers, i) {
			x.Indexers = append(x.Indexers, i)
		}
	}
	if len(x.Indexers) > maxIndexers {
		return fail(400, "There are too many Prowlarr searches.")
	}
	for i := range others {
		for _, n := range x.Indexers {
			// One that two silos list already must not stop other changes.
			if !slices.Contains(had, n) && slices.Contains(others[i].Indexers, n) {
				return fail(409, "The silo %q already has number %d in Prowlarr. Remove it there first.", others[i].Name, n)
			}
		}
	}
	for _, n := range []int64{in.Limits.Down, in.Limits.Up} {
		if n < 0 || n > core.MaxLimit {
			return fail(400, "A speed limit must be 0 to %d KiB per second. 0 means no limit.", core.MaxLimit)
		}
	}
	x.Limits = in.Limits
	return conflicts(x, others)
}

func cleanList(in []string, f func(string) string) []string {
	out := []string{}
	for _, v := range in {
		if v = f(strings.TrimSpace(v)); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func plainText(t string, max int) bool {
	return len(t) <= max && utf8.ValidString(t) && !strings.ContainsFunc(t, func(r rune) bool { return r < 32 || r == 127 })
}

func checkRules(r *core.Rules) error {
	for _, p := range []*string{&r.VPNAllowed, &r.WebVPNAllowed, &r.CrossSeedAllowed} {
		switch *p {
		case "":
			*p = "unknown"
		case "yes", "no", "unknown":
		default:
			return fail(400, "A rule must be yes, no or unknown.")
		}
	}
	if r.MinSeedHours < 0 || r.MinSeedHours > 100_000 || !(r.MinRatio >= 0 && r.MinRatio <= 1000) || r.LoginEveryDays < 0 || r.LoginEveryDays > 3650 {
		return fail(400, "A number in the tracker rules is out of range.")
	}
	if !utf8.ValidString(r.Notes) || len(r.Notes) > 20_000 || !plainText(r.AllowedClients, 1000) {
		return fail(400, "The notes or the client list are too long.")
	}
	return nil
}

func mergeVPN(old map[string]string, in map[string]*string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if v != nil && strings.TrimSpace(*v) != "" {
			out[k] = strings.TrimSpace(*v)
		}
	}
	for k, v := range old {
		p, given := in[k]
		if secretVPN(k) && out[k] == "" && !(given && p == nil) {
			out[k] = v
		}
	}
	// Login details of the other VPN type would stay forever without anyone seeing them.
	drop := map[string]string{"wireguard": "OPENVPN_", "openvpn": "WIREGUARD_"}[out["VPN_TYPE"]]
	for k := range out {
		if drop != "" && strings.HasPrefix(k, drop) {
			delete(out, k)
		}
	}
	return out
}

func others(all []core.Silo, slug string) []core.Silo {
	return slices.DeleteFunc(slices.Clone(all), func(o core.Silo) bool { return o.Spec.Slug == slug })
}

func (s *Server) createSilo(w http.ResponseWriter, r *http.Request) error {
	in := siloInput{Web: webView{Kind: spec.WebVPN}}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	slug := strings.TrimSpace(in.Slug)
	if err := checkSlug(slug); err != nil {
		return err
	}
	s.save.Lock()
	defer s.save.Unlock()
	all, err := s.d.Store.ListSilos(r.Context())
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.Spec.Slug == slug {
			return fail(409, "A silo with this short name already exists.")
		}
	}
	x := newSilo(slug, s.d.Now())
	if in.VPN == nil {
		in.VPN = map[string]*string{}
	}
	if err := in.apply(x, all); err != nil {
		return err
	}
	if err := checkServerRules(s.conf(r.Context()), x); err != nil {
		return err
	}
	if err := s.d.Store.PutSilo(r.Context(), x); err != nil {
		return err
	}
	s.event(r.Context(), slug, "info", "The silo was created.")
	s.wakeProwlarr()
	return ok(w, s.entry(x))
}

func (s *Server) updateSilo(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.silo(r); err != nil {
		return err
	}
	var raw json.RawMessage
	if err := readJSON(w, r, &raw); err != nil {
		return err
	}
	s.save.Lock()
	defer s.save.Unlock()
	// Loaded under the lock: what is left out must stay as it is now, not as it
	// was when the request began.
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	in, given := inputFrom(x), map[string]json.RawMessage{}
	if len(raw) > 0 && (json.Unmarshal(raw, &in) != nil || json.Unmarshal(raw, &given) != nil) {
		return fail(400, "The request could not be read.")
	}
	slug := x.Spec.Slug
	if in.Slug != slug {
		return fail(400, "The short name of a silo cannot be changed.")
	}
	all, err := s.d.Store.ListSilos(r.Context())
	if err != nil {
		return err
	}
	conf := s.conf(r.Context())
	_, hasLimits := given["limits"]
	onlyLimits := false
	err = s.d.Update(r.Context(), slug, func(cur *core.Silo) error {
		before := deepCopy(cur)
		if err := in.apply(cur, others(all, slug)); err != nil {
			return err
		}
		x = deepCopy(cur)
		onlyLimits = len(given) == 1 && hasLimits || before.Limits != cur.Limits && sameButLimits(before, cur)
		return checkServerRules(conf, cur)
	})
	if err != nil {
		return err
	}
	if onlyLimits {
		// The manager saw the change in Update. Apply would check the silo again,
		// and that is not needed for a speed limit.
		s.event(r.Context(), slug, "info", "The silo's speed limits were changed.")
		return ok(w, s.entry(x))
	}
	s.event(r.Context(), slug, "info", "The silo's settings were changed.")
	s.wakeProwlarr()
	ctx, cancel := work(r, actionTime)
	defer cancel()
	if err := s.d.Manager.Apply(ctx, slug); err != nil {
		return s.managerError("The settings were saved, but could not be applied", err, x)
	}
	return ok(w, s.entry(x))
}

func sameButLimits(a, b *core.Silo) bool {
	x, y := deepCopy(a), deepCopy(b)
	x.Limits, y.Limits = core.Limits{}, core.Limits{}
	i, _ := json.Marshal(x)
	j, _ := json.Marshal(y)
	return bytes.Equal(i, j)
}

// conf returns nil while the helper cannot be reached.
func (s *Server) conf(ctx context.Context) *helper.PublicConfig {
	c, err := s.helperConfig(ctx)
	if err != nil {
		return nil
	}
	return c
}

// checkServerRules says early what the helper would refuse later. The helper
// has the last word, so nothing is lost if it cannot be asked right now.
func checkServerRules(c *helper.PublicConfig, x *core.Silo) error {
	if c == nil {
		return nil
	}
	for _, n := range x.Spec.Storage {
		if c.Storage[n] == "" {
			return fail(400, "The storage location %q is not set up on this server.", n)
		}
	}
	if !c.TestMode {
		if err := x.Spec.PrivateTargets(); err != nil {
			return fail(400, "%s", sentence(err.Error()))
		}
	}
	return nil
}

func (s *Server) deleteSilo(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	var in struct {
		Confirm string `json:"confirm"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	slug := x.Spec.Slug
	if in.Confirm != slug {
		return fail(400, "Type the silo's short name to confirm.")
	}
	ctx, cancel := work(r, actionTime)
	defer cancel()
	if err := s.d.Manager.Delete(ctx, slug); err != nil && !errors.Is(err, core.ErrNotFound) {
		return s.managerError("The silo could not be removed", err, x)
	}
	if err := s.d.Store.DeleteSilo(ctx, slug); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	s.views.forget(slug)
	// A later silo with this name must not inherit a wish.
	if err := s.changeWanted(ctx, func(w wishes) { delete(w, slug) }); err != nil {
		log.Printf("api: the list of waiting trackers could not be saved: %s", helper.Redact(err.Error()))
	}
	s.wakeProwlarr()
	s.event(ctx, "", "warn", "The silo "+slug+" was removed. Its torrent files were kept.")
	return ok(w, empty{})
}

func (s *Server) siloAction(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	slug, m, action := x.Spec.Slug, s.d.Manager, r.PathValue("action")
	limit := actionTime
	if action == "plugtest" {
		limit = plugTestTime
	}
	ctx, cancel := work(r, limit)
	defer cancel()
	var what string
	switch action {
	case "start":
		what, err = "The silo could not be started", m.Start(ctx, slug)
	case "stop":
		what, err = "The silo could not be stopped", m.Stop(ctx, slug)
		s.views.revokeSilo(slug)
	case "check":
		what, err = "The checks could not be run", m.CheckNow(ctx, slug)
	case "accept-address":
		what, err = "The new address could not be accepted", m.AcceptAddress(ctx, slug)
	case "browser-start":
		s.views.touch(slug, s.d.Now())
		what, err = "The browser could not be started", m.BrowserStart(ctx, slug)
	case "browser-stop":
		s.views.revokeSilo(slug)
		what, err = "The browser could not be stopped", m.BrowserStop(ctx, slug)
	case "plugtest":
		p, err := m.PlugTest(ctx, slug)
		if err != nil {
			return s.managerError("The plug test could not be run", err, x)
		}
		p.Details = slices.Clone(orEmpty(p.Details))
		for i := range p.Details {
			p.Details[i].Detail = scrub(p.Details[i].Detail, x)
		}
		return ok(w, map[string]any{"plug_test": p})
	default:
		return fail(404, "There is no such action.")
	}
	if err != nil {
		return s.managerError(what, err, x)
	}
	return ok(w, map[string]any{"state": s.entry(x).State})
}

func (s *Server) managerError(what string, err error, x *core.Silo) error {
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, context.Canceled) {
		return err
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fail(504, "%s: it took too long.", what)
	}
	// Joined errors come as lines.
	text := strings.ReplaceAll(err.Error(), "\n", "; ")
	return fail(502, "%s: %s", what, scrub(helper.Redact(text), x))
}

func (s *Server) stopAll(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := work(r, actionTime)
	defer cancel()
	// Nothing comes before this, not even the event.
	err := s.d.Manager.StopAll(ctx)
	s.views.revoke(func(*ticket) bool { return true })
	s.event(ctx, "", "warn", "Everything was stopped by hand.")
	if err != nil {
		return s.managerError("Not everything could be stopped", err, nil)
	}
	return ok(w, empty{})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	part := r.URL.Query().Get("part")
	if !slices.Contains([]string{"vpn", "gate", "qbit", "browser", "cross"}, part) {
		return fail(400, "This part does not exist.")
	}
	l, err := s.d.Manager.Logs(r.Context(), x.Spec.Slug, part)
	if err != nil {
		return s.managerError("The log could not be read", err, x)
	}
	// The helper removes long secrets. This also removes the short ones.
	return ok(w, map[string]string{"logs": scrub(helper.Redact(l), x)})
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) error {
	x, err := s.silo(r)
	if err != nil {
		return err
	}
	slug := x.Spec.Slug
	// The only answer with passwords: the person types them into other apps.
	return ok(w, map[string]any{
		"guard": map[string]any{"host": s.d.CoreHost, "port": 8421, "url_base": "/" + slug, "user": slug, "password": x.ArrPass},
		"proxy": map[string]any{"host": s.d.CoreHost, "port": 8422, "user": slug, "password": x.ProxyPass},
	})
}

// scrub removes a silo's own secrets from a text.
func scrub(t string, x *core.Silo) string {
	if x == nil || t == "" {
		return t
	}
	hide := []string{x.Spec.GateKey, x.Spec.CtrlKey, x.Spec.QbitPass, x.ArrPass, x.ProxyPass, x.Cross.APIKey, x.Spec.Web.ProxyURL}
	for k, v := range x.Spec.VPN {
		if secretVPN(k) {
			hide = append(hide, v)
		}
	}
	if u, err := spec.ParseProxy(x.Spec.Web.ProxyURL); err == nil && u.User != nil {
		p, _ := u.User.Password()
		hide = append(hide, p, u.User.Username(), u.User.String())
	}
	// Longest first, so that no half of a secret is left over.
	slices.SortFunc(hide, func(a, b string) int { return len(b) - len(a) })
	for _, h := range hide {
		// Very short values would tear normal words apart.
		if len(h) >= 4 {
			t = strings.ReplaceAll(t, h, "…")
		}
	}
	return t
}

// deepCopy keeps handlers from changing a silo that a store may still hold.
func deepCopy(x *core.Silo) *core.Silo {
	b, _ := json.Marshal(x)
	var c core.Silo
	_ = json.Unmarshal(b, &c)
	return &c
}
