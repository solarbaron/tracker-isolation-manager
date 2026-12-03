package arr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"tim/internal/core"
	"tim/internal/spec"
)

type Finding struct {
	Level string `json:"level"` // info, warn, alarm
	Where string `json:"where"`
	Text  string `json:"text"`
	Fix   bool   `json:"fix"` // Sync repairs it
}

type Server struct{ URL, Key string }

type AppConfig struct{ ID, Kind, Name, URL, Key string }

type Config struct {
	Prowlarr    Server
	Apps        []AppConfig
	Host        string // the controller's name on tim-core, "" means tim
	GuardPort   int    // 0 means 8421
	MuxPort     int    // 0 means 8422
	GeneralPass string // password of the mux user "general"
	HTTP        *http.Client
	// ProwlarrHTTP is for Prowlarr alone. nil means HTTP.
	ProwlarrHTTP *http.Client
	// DefinitionsDone: Prowlarr has every definition on its disk. See AddTracker.
	DefinitionsDone bool
}

const generalUser = "general"

func (c Config) prowlarr() *Prowlarr {
	return NewProwlarr(c.Prowlarr.URL, c.Prowlarr.Key, cmp.Or(c.ProwlarrHTTP, c.HTTP))
}

func (c Config) defaults() Config {
	if c.Host == "" {
		c.Host = "tim"
	}
	if c.GuardPort == 0 {
		c.GuardPort = 8421
	}
	if c.MuxPort == 0 {
		c.MuxPort = 8422
	}
	return c
}

func tagName(slug string) string { return "tim-" + slug }
func timName(slug string) string { return "TIM " + slug }
func where(app, n string) string { return app + " / " + n }
func isTIM(name string) bool     { return strings.HasPrefix(strings.ToUpper(name), "TIM ") }
func sameName(a, b string) bool  { return strings.EqualFold(a, b) }

var (
	errNoProwlarr    = errors.New("add Prowlarr in the settings first")
	errNoGeneralPass = errors.New("the general proxy login has no password yet")
)

// work holds one run's view of the world.
type work struct {
	cfg      Config
	silos    []core.Silo
	p        *Prowlarr
	ps       *prowlState
	findings []Finding
	changes  []string
}

// maxLines is how much one run tells. A normal one tells a few dozen things.
const maxLines = 500

func (w *work) find(level, where, text string, fix bool) {
	f := Finding{level, clip(where, maxText), clip(text, 2*maxText), fix}
	switch n := len(w.findings); {
	case n == maxLines:
		f = Finding{"alarm", "TIM", "There is more than TIM can list. Put this right first, then check again.", false}
	case n > maxLines:
		return
	}
	w.findings = append(w.findings, f)
}

func (w *work) changed(f string, a ...any) {
	if len(w.changes) < maxLines {
		w.changes = append(w.changes, clip(fmt.Sprintf(f, a...), 2*maxText))
	}
}

func newWork(silos []core.Silo, cfg Config) (*work, error) {
	cfg = cfg.defaults()
	if cfg.Prowlarr.URL == "" {
		return nil, errNoProwlarr
	}
	return &work{cfg: cfg, silos: silos, p: cfg.prowlarr()}, nil
}

// Audit only reads.
func Audit(ctx context.Context, silos []core.Silo, cfg Config) ([]Finding, error) {
	w, err := newWork(silos, cfg)
	if err != nil {
		return nil, err
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, err
	}
	w.audit(ctx)
	return w.findings, ctx.Err()
}

func (w *work) audit(ctx context.Context) {
	w.auditProwlarr()
	for _, ac := range w.cfg.Apps {
		a := NewApp(ac.Kind, ac.Name, ac.URL, ac.Key, w.cfg.HTTP)
		if a == nil {
			continue
		}
		s, err := a.load(ctx)
		if err != nil {
			w.find("alarm", a.name, "It could not be checked. "+err.Error()+".", false)
			continue
		}
		w.auditApp(a, s)
	}
}

// --- Prowlarr ---

func (w *work) owners(indexer int) []*core.Silo {
	var out []*core.Silo
	for i := range w.silos {
		if slices.Contains(w.silos[i].Indexers, indexer) {
			out = append(out, &w.silos[i])
		}
	}
	return out
}

func (w *work) owner(indexer int) *core.Silo {
	if o := w.owners(indexer); len(o) == 1 {
		return o[0]
	}
	return nil
}

func (w *work) siloOfHost(host string) *core.Silo {
	for i := range w.silos {
		if host != "" && spec.HostAllowed(host, w.silos[i].Spec.Domains) {
			return &w.silos[i]
		}
	}
	return nil
}

// proxyWrong says what is wrong with a silo's proxy in Prowlarr, "" if nothing.
// Its password cannot be checked: Prowlarr does not show it.
func (w *work) proxyWrong(s *core.Silo) string {
	var mine []obj
	for _, p := range w.ps.proxies {
		if sameName(p.str("name"), timName(s.Spec.Slug)) {
			mine = append(mine, p)
		}
	}
	switch {
	case len(mine) == 0:
		return "its proxy is missing"
	case len(mine) > 1:
		return "it has more than one proxy"
	}
	p, tag := mine[0], w.ps.tags[tagName(s.Spec.Slug)]
	if t := p.ints("tags"); tag == 0 || len(t) != 1 || t[0] != tag {
		return "its proxy does not have exactly its own tag"
	}
	if p.str("implementation") != "Http" || !strings.EqualFold(p.fieldStr("host"), w.cfg.Host) ||
		toInt(p.field("port")) != w.cfg.MuxPort || p.fieldStr("username") != s.Spec.Slug {
		return "its proxy has wrong settings"
	}
	return ""
}

// unsafe says why an indexer must not be on, "" if it may.
func (w *work) unsafe(ix obj) string {
	own := w.owners(ix.id())
	if len(own) == 0 {
		t := "It belongs to no silo, so it has no proxy of its own"
		if s := w.siloOfHost(indexerHost(ix)); s != nil {
			t += fmt.Sprintf(". Its address belongs to silo %s: add it there", s.Spec.Slug)
		}
		return t
	}
	if len(own) > 1 {
		return "It is in more than one silo"
	}
	s, tags := own[0], ix.ints("tags")
	if o := w.siloOfHost(indexerHost(ix)); o != nil && o != s {
		return fmt.Sprintf("It is in silo %s, but its address belongs to silo %s", s.Spec.Slug, o.Spec.Slug)
	}
	if t := w.ps.tags[tagName(s.Spec.Slug)]; t == 0 || !slices.Contains(tags, t) {
		return "The tag of its silo is missing, so Prowlarr would not use the silo's proxy"
	}
	if len(w.strayTags(ix, s)) > 0 {
		return "It also has another silo's tag"
	}
	if t := w.proxyWrong(s); t != "" {
		return fmt.Sprintf("Silo %s is not ready in Prowlarr: %s", s.Spec.Slug, t)
	}
	for _, p := range w.ps.proxies {
		if sameName(p.str("name"), timName(s.Spec.Slug)) {
			continue
		}
		for _, t := range p.ints("tags") {
			if slices.Contains(tags, t) {
				return fmt.Sprintf("The proxy %q shares a tag with it, so Prowlarr may pick that one", short(p.str("name")))
			}
		}
	}
	return ""
}

// strayTags are TIM tags on an indexer that are not its silo's. Tags that a
// person made are left alone.
func (w *work) strayTags(ix obj, s *core.Silo) []int {
	var out []int
	for l, id := range w.ps.tags {
		if strings.HasPrefix(l, "tim-") && (s == nil || l != tagName(s.Spec.Slug)) && slices.Contains(ix.ints("tags"), id) {
			out = append(out, id)
		}
	}
	return out
}

// hostWrong says what is wrong with Prowlarr's general proxy.
func (w *work) hostWrong() string {
	h := w.ps.host
	switch {
	case !h.flag("proxyEnabled"):
		return "The general proxy is off. An indexer without a tag would contact its tracker directly."
	case !strings.EqualFold(h.str("proxyType"), "http") || !strings.EqualFold(h.str("proxyHostname"), w.cfg.Host) ||
		h.num("proxyPort") != w.cfg.MuxPort || h.str("proxyUsername") != generalUser ||
		h.str("proxyPassword") != w.cfg.GeneralPass && !masked(h.str("proxyPassword")):
		return "The general proxy is not the one of this app."
	case !h.flag("proxyBypassLocalAddresses"):
		return "\"Bypass proxy for local addresses\" is off, so Prowlarr cannot reach Sonarr, Radarr or Lidarr."
	case h.str("proxyBypassFilter") != w.bypass():
		return "The list of addresses that skip the general proxy is wrong. A tracker must never be on it, and the apps must be."
	}
	return ""
}

func masked(s string) bool { return s != "" && strings.Trim(s, "*") == "" }

const maxBypass = 4 << 10

// bypass is the wanted list of addresses that skip the general proxy. Prowlarr
// needs the apps on it unless it knows them by a plain name. Entries are
// patterns, so one that merely resembles a tracker is left out.
func (w *work) bypass() string {
	var hosts []string
	for i := range w.silos {
		hosts = append(hosts, w.silos[i].Spec.Domains...)
	}
	for _, ix := range w.ps.indexers {
		hosts = append(hosts, indexerHost(ix))
	}
	for i := range hosts {
		hosts[i] = strings.ToLower(hosts[i])
	}
	risky := func(e string) bool {
		e = strings.ToLower(e)
		if strings.ContainsAny(e, `*?+()[]{}|\^$/`) || len(e) < 4 {
			return true
		}
		for _, h := range hosts {
			if h != "" && (strings.Contains(h, e) || strings.Contains(e, h)) {
				return true
			}
		}
		return false
	}
	var out []string
	tried, left := map[string]bool{}, 2*maxBypass // a lying Prowlarr must not keep TIM busy
	add := func(e string) {
		if e = strings.TrimSpace(e); e == "" || tried[e] || len(e) > left {
			return
		}
		tried[e] = true
		left -= len(e)
		if !risky(e) {
			out = append(out, e)
		}
	}
	// A real list is short. One that is not is thrown away as a whole.
	if l := w.ps.host.str("proxyBypassFilter"); len(l) <= maxBypass {
		for _, e := range strings.Split(l, ",") {
			add(e)
		}
	}
	for _, a := range w.ps.apps {
		if h := hostOf(a.fieldStr("baseUrl")); strings.Contains(h, ".") {
			add(h)
		}
	}
	return strings.Join(out, ",")
}

func (w *work) auditProwlarr() {
	const P = "Prowlarr"
	if t := w.hostWrong(); t != "" {
		w.find("alarm", P, t, true)
	}
	if v := w.ps.host.str("certificateValidation"); v != "" && v != "enabled" {
		w.find("warn", P, "Certificate checks are not fully on. Turn them on under Settings > General.", false)
	}
	for i := range w.silos {
		s := &w.silos[i]
		if t := w.proxyWrong(s); t != "" {
			w.find(pick(len(s.Indexers) > 0, "alarm", "warn"), P, fmt.Sprintf("Silo %s is not ready: %s.", s.Spec.Slug, t), true)
		}
		for _, id := range s.Indexers {
			if !slices.ContainsFunc(w.ps.indexers, func(o obj) bool { return o.id() == id }) {
				w.find("warn", P, fmt.Sprintf("Silo %s lists indexer number %d, which Prowlarr no longer has.", s.Spec.Slug, id), false)
			}
		}
	}
	for _, ix := range w.ps.indexers {
		at, s := where(P, ix.str("name")), w.owner(ix.id())
		if !ix.flag("enable") {
			if s != nil {
				w.find("info", at, "It is off. You can turn it on on the silo's page.", false)
			}
			continue
		}
		if t := w.unsafe(ix); t != "" {
			w.find("alarm", at, t+".", true)
		} else if h := indexerHost(ix); h != "" && w.siloOfHost(h) == nil {
			w.find("warn", at, fmt.Sprintf("Its site %s is not on the domain list of silo %s, so the silo refuses it.", h, s.Spec.Slug), false)
		}
		if ix.flag("redirect") {
			w.find("alarm", at, "Redirect is on, so Sonarr, Radarr and Lidarr would contact the tracker themselves.", s != nil)
		}
	}
	for _, p := range w.ps.proxies {
		if len(p.ints("tags")) == 0 && !isTIM(p.str("name")) {
			w.find("info", where(P, p.str("name")), "This proxy has no tags, so Prowlarr uses it for nothing.", false)
		}
	}
	for _, c := range w.ps.clients {
		if c.flag("enable") && c.torrent() {
			w.find("warn", where(P, c.str("name")), "Prowlarr has a torrent client of its own. A download started inside Prowlarr would skip the silos. Turn it off.", false)
		}
	}
	for _, a := range w.ps.apps {
		if l := a.str("syncLevel"); l == "addOnly" || l == "fullSync" {
			w.find("info", where(P, a.str("name")), "Prowlarr keeps the chosen client when it updates an indexer, but it adds new indexers without one. Run this sync after adding a tracker.", false)
		}
	}
}

func pick(b bool, x, y string) string {
	if b {
		return x
	}
	return y
}

// --- Sonarr, Radarr, Lidarr ---

// bases are the addresses under which the apps may know Prowlarr.
func (w *work) bases() []string {
	out := []string{w.cfg.Prowlarr.URL}
	for _, a := range w.ps.apps {
		if u := a.fieldStr("prowlarrUrl"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func (w *work) clientWrong(c obj, s *core.Silo) string {
	switch {
	case c.str("implementation") != "QBittorrent" || !strings.EqualFold(c.fieldStr("host"), w.cfg.Host) ||
		toInt(c.field("port")) != w.cfg.GuardPort || strings.Trim(c.fieldStr("urlBase"), "/") != s.Spec.Slug ||
		c.fieldStr("username") != s.Spec.Slug || c.field("useSsl") == true:
		return "settings"
	case !c.flag("enable"):
		return "off"
	}
	return ""
}

func (w *work) siloOfClient(c obj) *core.Silo {
	for i := range w.silos {
		if sameName(c.str("name"), timName(w.silos[i].Spec.Slug)) {
			return &w.silos[i]
		}
	}
	return nil
}

func (w *work) prowlarrOn(id int) bool {
	for _, ix := range w.ps.indexers {
		if ix.id() == id {
			return ix.flag("enable")
		}
	}
	return false
}

func (w *work) auditApp(a *App, s appState) {
	for i := range w.silos {
		si := &w.silos[i]
		c := s.named(timName(si.Spec.Slug))
		if c == nil {
			w.find("alarm", a.name, fmt.Sprintf("The client of silo %s is missing.", si.Spec.Slug), true)
			continue
		}
		switch w.clientWrong(c, si) {
		case "settings":
			w.find("alarm", where(a.name, c.str("name")), "This client's settings were changed, so it may not lead to its silo.", true)
		case "off":
			w.find("warn", where(a.name, c.str("name")), "This client is off. Downloads for its silo fail until it is on.", true)
		}
	}
	for _, c := range s.clients {
		if !c.flag("enable") || !c.torrent() || w.siloOfClient(c) != nil {
			continue
		}
		at := where(a.name, c.str("name"))
		if isTIM(c.str("name")) {
			w.find("warn", at, "This client belongs to a silo that no longer exists.", true)
			continue
		}
		w.find("warn", at, "Another torrent client is on. "+a.name+" uses it for any indexer that has no client of its own. Turn it off when you no longer need it.", false)
	}
	bases := w.bases()
	for _, ix := range s.indexers {
		if !inUse(ix) || !ix.torrent() {
			continue
		}
		at := where(a.name, ix.str("name"))
		id, ok := prowlarrID(ix, bases)
		if !ok {
			w.find("alarm", at, "It does not go through Prowlarr, so "+a.name+" may contact the tracker from your home address. Remove it.", false)
			continue
		}
		si := w.owner(id)
		if si == nil {
			if w.prowlarrOn(id) {
				w.find("alarm", at, "It belongs to no silo, so its downloads could go to any client.", true)
			} else {
				w.find("warn", at, "It is off or gone in Prowlarr, but still on here. It finds nothing. Remove it.", false)
			}
			continue
		}
		cid := ix.num("downloadClientId")
		c := s.client(cid)
		switch {
		case cid == 0:
			w.find("alarm", at, "It has no fixed client, so "+a.name+" would take turns between all clients and send torrents to the wrong silo.", true)
		case c == nil:
			w.find("warn", at, "Its client no longer exists, so downloads fail.", true)
		case w.siloOfClient(c) != si:
			w.find("alarm", at, fmt.Sprintf("It sends torrents to %q, but it belongs to silo %s.", c.str("name"), si.Spec.Slug), true)
		}
	}
}
