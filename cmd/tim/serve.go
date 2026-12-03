package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"tim/internal/api"
	"tim/internal/arr"
	"tim/internal/core"
	"tim/internal/cross"
	"tim/internal/egress"
	"tim/internal/gate"
	"tim/internal/guard"
	"tim/internal/helper"
	"tim/internal/helperclient"
	"tim/internal/manager"
	"tim/internal/netname"
	"tim/internal/qbit"
	"tim/internal/spec"
	"tim/internal/store"
	"tim/web"
)

func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	trusted, err := prefixes(os.Getenv("TIM_TRUSTED_PROXY"))
	if err != nil {
		return err
	}
	if _, err := homeEcho(os.Getenv); err != nil {
		return err
	}
	db, err := store.Open(envOr("TIM_DATA", "/data"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := generalPass(ctx, db); err != nil {
		return err
	}

	hc := helperclient.New(envOr("TIM_HELPER_SOCK", "/run/tim/helper.sock"))
	clients := &qbitPool{m: map[string]*qbit.Client{}}
	mgr := manager.New(db, hc, managerOptions(os.Getenv, clients))

	alias := envOr("TIM_CORE_ALIAS", "tim")
	inside := &coreNet{alias: alias, found: make(chan struct{})}
	deps := api.Deps{
		Store: db, Auth: db, Manager: mgr, Update: mgr.Update,
		Torrents: apiTorrents{clients},
		CheckTorrent: func(b []byte, domains []string) ([]byte, error) {
			clean, _, err := guard.CleanTorrent(b, domains)
			return clean, err
		},
		TakeDownloads: func(ctx context.Context, s *core.Silo) ([]helper.Download, error) {
			r, err := hc.Call(ctx, "take-downloads", helper.Request{Silo: s.Spec})
			if err != nil {
				return nil, err
			}
			return r.Downloads, nil
		},
		HelperConfig: func(ctx context.Context) (*helper.PublicConfig, error) {
			r, err := hc.Call(ctx, "config", helper.Request{})
			if err != nil {
				return nil, err
			}
			return r.Config, nil
		},
		HomeIP:      homeIP(mgr),
		Warnings:    inside.warnings,
		WithSession: store.WithSession,
		PlainErrors: []error{store.ErrPasswordLength, store.ErrAlreadySetUp, store.ErrNotSetUp, store.ErrTOTPOn, store.ErrTOTPOff, store.ErrTOTPNotStarted},
		Web:         web.Dist(), Version: version, CoreHost: alias,
		AllowedHosts:   strings.Split(os.Getenv("TIM_ALLOWED_HOSTS"), ","),
		TrustedProxies: trusted,
		SecureCookie:   os.Getenv("TIM_SECURE_COOKIE") == "1",
	}

	if dir := os.Getenv("TIM_PROWLARR_DIR"); dir != "" {
		deps.ProwlarrURL = strings.TrimRight(envOr("TIM_PROWLARR_URL", "http://prowlarr:9696"), "/")
		deps.ProwlarrKey = func() (string, error) { return arr.ReadKey(dir) }
	}
	apps := newArrApps(db, alias, deps.ProwlarrURL, inside.subnet)
	deps.Arr = apps
	seeder := cross.New(crossDeps(db, hc, mgr, clients, apps))
	deps.Cross = seeder.API()

	page := api.New(deps)
	pageSrv := server(page)
	guardSrv := server(guard.NewServer(db, func(slug string) (string, string, string) {
		s, err := db.GetSilo(ctx, slug)
		if err != nil {
			return "", "", ""
		}
		return qbitURL(slug), s.Spec.QbitUser, s.Spec.QbitPass
	}, guard.Options{Up: mgr.Running, HTTP: siloHTTP}))
	guardSrv.ReadTimeout, guardSrv.WriteTimeout = 2*time.Minute, 3*time.Minute
	muxSrv := egress.NewServer(egress.NewMux(db, muxOptions(os.Getenv, ready(mgr))))

	l, err := listenPage(envOr("TIM_LISTEN", ":8420"), os.Getenv("TIM_LISTEN_ALIAS"))
	if err != nil {
		return err
	}
	failed := make(chan error, 2)
	go func() { failed <- pageSrv.Serve(l) }()
	managed := make(chan struct{})
	go func() {
		defer close(managed)
		if err := mgr.Run(ctx); err != nil && ctx.Err() == nil {
			// Without it nothing checks the silos, so do not go on.
			failed <- fmt.Errorf("manager: %w", err)
		}
	}()
	var work sync.WaitGroup
	work.Go(func() { page.Run(ctx) })
	work.Go(func() { seeder.Run(ctx) })
	work.Go(func() {
		inside.run(ctx, map[string]*http.Server{"8421": guardSrv, "8422": muxSrv})
	})
	log.Printf("serve: version %s, web page on %s", version, l.Addr())

	select {
	case <-ctx.Done():
		log.Print("serve: shutting down")
	case err = <-failed:
		log.Printf("serve: shutting down: %v", err)
	}
	stop()
	off, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var closing sync.WaitGroup
	for _, s := range []*http.Server{pageSrv, guardSrv, muxSrv} {
		closing.Go(func() {
			if s.Shutdown(off) != nil {
				s.Close()
			}
		})
	}
	closing.Wait()
	// The manager stops all torrents first, then the database is closed.
	<-managed
	work.Wait()
	return err
}

// testMode turns the random pauses off. Only the tests set this. They use pretend
// sites, so nobody can see that silos belong together, and waiting would only make
// them slow.
func testMode(env func(string) string) bool {
	return env("TIM_TEST_MODE") == "i-understand-this-is-unsafe"
}

func muxOptions(env func(string) string, ready func(slug string) error) egress.Options {
	o := egress.Options{Ready: ready}
	if testMode(env) {
		o.Pause = -1
	}
	return o
}

// homeEcho is the site asked for the home address, "" for the usual one. Without
// this check a typing mistake would only show as silos that are all blocked.
func homeEcho(env func(string) string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(env("TIM_HOME_ECHO_HOST")))
	if h != "" && !spec.ValidDomain(h) {
		return "", errors.New("TIM_HOME_ECHO_HOST must be a plain name like checkip.amazonaws.com")
	}
	return h, nil
}

func managerOptions(env func(string) string, clients *qbitPool) manager.Options {
	echo, _ := homeEcho(env) // serve has checked it
	o := manager.Options{
		Qbit:        func(s core.Silo) manager.QbitClient { return managerQbit{clients.get(&s)} },
		HomeIP:      env("TIM_HOME_IP"),
		HomeEcho:    echo,
		ForcedPrefs: qbit.ForcedPrefs,
	}
	if testMode(env) {
		o.HomeGap, o.AskGap, o.StartSpread, o.RecheckSpread = -1, -1, -1, -1
	}
	return o
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func server(h http.Handler) *http.Server {
	// No time limit for whole requests: the browser view stays open for hours.
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ErrorLog: log.New(io.Discard, "", 0)} // request lines can hold secrets
}

// generalPass makes the password of the "general" exit on first start.
func generalPass(ctx context.Context, db core.Store) error {
	var old string
	found, err := db.GetSetting(ctx, egress.GeneralPassKey, &old)
	if err != nil || found && old != "" {
		return err
	}
	return db.PutSetting(ctx, egress.GeneralPassKey, api.RandomKey())
}

// homeIP is nil if this version of the manager does not tell the address.
func homeIP(m any) func() string {
	if h, ok := m.(interface{ HomeIP() string }); ok {
		return h.HomeIP
	}
	return nil
}

// ready lets Prowlarr use a silo's website exit only while the silo is running,
// or is being checked again with a web address that is known to be safe.
func ready(m *manager.Manager) func(slug string) error {
	return func(slug string) error {
		st, found := m.State(slug)
		if found && (st.Phase == core.Running || st.Phase == core.Checking) && m.WebAllowed(slug) {
			return nil
		}
		return errors.New("the silo is not running, or its checks have not passed")
	}
}

// prefixes reads a list of addresses and ranges like "10.0.0.5, 172.16.0.0/12".
func prefixes(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, t := range strings.Split(list, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		p, err := netip.ParsePrefix(t)
		if err != nil {
			a, err2 := netip.ParseAddr(t)
			if err2 != nil {
				return nil, fmt.Errorf("TIM_TRUSTED_PROXY: %q is not an address or a range", t)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// --- torrent clients ---

func qbitURL(slug string) string {
	return "http://" + (&spec.Silo{Slug: slug}).GateName() + ":" + gate.PortQbit
}

// siloHTTP reaches the gates.
var siloHTTP = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
	Proxy: nil, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 45 * time.Second,
	DialContext: netname.Dial(&net.Dialer{Timeout: 10 * time.Second}),
}}

// qbitPool keeps one logged-in client per silo.
type qbitPool struct {
	mu sync.Mutex
	m  map[string]*qbit.Client
}

func (p *qbitPool) get(s *core.Silo) *qbit.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	u, c := qbitURL(s.Spec.Slug), p.m[s.Spec.Slug]
	if c == nil || !c.Same(u, s.Spec.QbitUser, s.Spec.QbitPass) {
		c = qbit.New(u, s.Spec.QbitUser, s.Spec.QbitPass, siloHTTP)
		p.m[s.Spec.Slug] = c
	}
	return c
}

func listTorrents(ctx context.Context, c *qbit.Client) ([]core.Torrent, error) {
	l, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]core.Torrent, 0, len(l))
	for _, t := range l {
		out = append(out, core.Torrent{Hash: t.Hash, Name: t.Name, Size: t.Size, Progress: t.Progress, State: t.State, Ratio: t.Ratio,
			UpSpeed: t.UpSpeed, DownSpeed: t.DownSpeed, Category: t.Category, AddedOn: t.AddedOn, SeedTime: t.SeedingTime, SavePath: t.SavePath})
	}
	return out, nil
}

// managerQbit is the client as the manager wants it.
type managerQbit struct{ c *qbit.Client }

func (q managerQbit) List(ctx context.Context) ([]core.Torrent, error) { return listTorrents(ctx, q.c) }

func (q managerQbit) Trackers(ctx context.Context, hash string) ([]string, error) {
	l, err := q.c.Trackers(ctx, hash)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(l))
	for _, t := range l {
		out = append(out, t.URL)
	}
	return out, nil
}

func (q managerQbit) Prefs(ctx context.Context) (map[string]any, error) { return q.c.Prefs(ctx) }
func (q managerQbit) SetPrefs(ctx context.Context, p map[string]any) error {
	return q.c.SetPrefs(ctx, p)
}
func (q managerQbit) Pause(ctx context.Context, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	return q.c.Pause(ctx, hashes...)
}
func (q managerQbit) SetLimits(ctx context.Context, down, up int64) error {
	return q.c.SetLimits(ctx, down, up)
}
func (q managerQbit) SetPort(ctx context.Context, port int) error { return q.c.SetPort(ctx, port) }

func (q managerQbit) Transfer(ctx context.Context) (manager.Transfer, error) {
	now, err := q.c.Transfer(ctx)
	if err != nil {
		return manager.Transfer{}, err
	}
	all, err := q.c.Totals(ctx)
	if err != nil {
		return manager.Transfer{}, err
	}
	return manager.Transfer{DownSpeed: now.DownSpeed, UpSpeed: now.UpSpeed, Ratio: all.Ratio, FreeSpace: all.FreeSpace}, nil
}

// apiTorrents is the same client as the web page wants it.
type apiTorrents struct{ p *qbitPool }

func (a apiTorrents) List(ctx context.Context, s *core.Silo) ([]core.Torrent, error) {
	return listTorrents(ctx, a.p.get(s))
}
func (a apiTorrents) Add(ctx context.Context, s *core.Silo, torrent []byte, category string) error {
	return addTorrent(ctx, a.p.get(s), s, torrent, qbit.AddOptions{Category: category})
}

// addTorrent is the only way this program adds a torrent itself. It checks once
// more that the torrent belongs to this silo, and never adds to a client whose
// safety settings have drifted.
func addTorrent(ctx context.Context, c *qbit.Client, s *core.Silo, torrent []byte, o qbit.AddOptions) error {
	clean, _, err := guard.CleanTorrent(torrent, s.Spec.Domains)
	if err != nil {
		return err
	}
	drift, err := c.EnforcePrefs(ctx)
	if err != nil {
		return err
	}
	if len(drift) > 0 {
		log.Printf("serve: settings of %s's torrent client were put back: %s", s.Spec.Slug, strings.Join(drift, ", "))
	}
	if err := c.Add(ctx, clean, o); errors.Is(err, qbit.ErrConflict) {
		return api.ErrExists
	} else if err != nil {
		return err
	}
	return nil
}

func (a apiTorrents) Pause(ctx context.Context, s *core.Silo, hash string) error {
	return a.p.get(s).Pause(ctx, hash)
}
func (a apiTorrents) Resume(ctx context.Context, s *core.Silo, hash string) error {
	return a.p.get(s).Resume(ctx, hash)
}
func (a apiTorrents) Recheck(ctx context.Context, s *core.Silo, hash string) error {
	return a.p.get(s).Recheck(ctx, hash)
}
func (a apiTorrents) Delete(ctx context.Context, s *core.Silo, hash string, files bool) error {
	return a.p.get(s).Delete(ctx, hash, files)
}

// --- cross-seed ---

var errNotRunning = errors.New("the silo is not running")

func crossDeps(db core.Store, hc core.Helper, mgr *manager.Manager, pool *qbitPool, apps arrApps) cross.Deps {
	phase := func(slug string) core.Phase {
		if st, found := mgr.State(slug); found {
			return st.Phase
		}
		return core.Stopped
	}
	client := func(ctx context.Context, slug string) (*qbit.Client, *core.Silo, error) {
		// A silo that is not there must not be looked up in the home network's DNS.
		if p := phase(slug); p != core.Running && p != core.Checking {
			return nil, nil, errNotRunning
		}
		s, err := db.GetSilo(ctx, slug)
		if err != nil {
			return nil, nil, err
		}
		return pool.get(s), s, nil
	}
	return cross.Deps{
		Store: db, Helper: hc, Phase: phase,
		CheckTorrent: func(b []byte, domains []string) error {
			_, _, err := guard.CleanTorrent(b, domains)
			return err
		},
		Torrents: func(ctx context.Context, slug string) ([]cross.Item, error) {
			c, _, err := client(ctx, slug)
			if err != nil {
				return nil, err
			}
			l, err := c.List(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]cross.Item, 0, len(l))
			for _, t := range l {
				out = append(out, cross.Item{Hash: t.Hash, Name: t.Name, Path: t.ContentPath, Category: t.Category, Tags: t.Tags,
					State: t.State, Progress: t.Progress, AddedOn: t.AddedOn})
			}
			return out, nil
		},
		Add: func(ctx context.Context, slug string, torrent []byte, savePath, category string) error {
			c, s, err := client(ctx, slug)
			if err != nil {
				return err
			}
			if phase(slug) != core.Running {
				return errNotRunning
			}
			yes, no := true, false
			return addTorrent(ctx, c, s, torrent, qbit.AddOptions{SavePath: savePath, Category: category,
				Stopped: &yes, AutoTMM: &no, ContentLayout: "Original"})
		},
		Recheck: func(ctx context.Context, slug, hash string) error {
			c, _, err := client(ctx, slug)
			if err != nil {
				return err
			}
			return c.Recheck(ctx, hash)
		},
		Resume: func(ctx context.Context, slug, hash string) error {
			c, _, err := client(ctx, slug)
			if err != nil {
				return err
			}
			return c.Resume(ctx, hash)
		},
		Prowlarr: apps.forCross,
	}
}

// --- ports 8421 and 8422 ---

// coreNet opens ports on our address on tim-core and nowhere else.
type coreNet struct {
	alias string
	found chan struct{} // closed once addr is known
	mu    sync.Mutex
	text  string
	addr  netip.Addr
}

func (c *coreNet) set(addr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.addr.IsValid() {
		close(c.found)
	}
	c.addr = netip.MustParseAddr(addr).Unmap()
}

// subnet is the network tim-core: the one of the interface that has our address on
// it. At the start it waits a little for the address. An unknown one is an error.
func (c *coreNet) subnet(ctx context.Context) (netip.Prefix, error) {
	select {
	case <-c.found:
	case <-ctx.Done():
	case <-time.After(coreWait):
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, i := range interfaces() {
		for _, p := range i.nets {
			if c.addr.IsValid() && p.Addr() == c.addr {
				return p.Masked(), nil
			}
		}
	}
	return netip.Prefix{}, errors.New("TIM's own address on the network tim-core is not known")
}

var coreWait = 10 * time.Second

func (c *coreNet) warnings() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.text == "" {
		return nil
	}
	return []string{c.text}
}

func (c *coreNet) warn(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if text != "" && text != c.text {
		log.Print("serve: " + text)
	}
	c.text = text
}

func (c *coreNet) run(ctx context.Context, servers map[string]*http.Server) {
	bound := ""
	var open []net.Listener
	closeAll := func() {
		for _, l := range open {
			l.Close()
		}
		open, bound = nil, ""
	}
	defer closeAll()
	for ctx.Err() == nil {
		addr, err := egress.LookupCoreAddr(netname.Full(c.alias))
		if ctx.Err() != nil {
			return
		}
		if err == nil && !ownAddress(addr) {
			err = errors.New("it belongs to another machine")
		}
		if err == nil {
			c.set(addr)
		}
		switch {
		case err != nil:
			// Keep what is open: a hiccup in the name lookup changes nothing.
			if bound == "" {
				c.warn(fmt.Sprintf("TIM's address on the network tim-core was not found, so Sonarr, Radarr, Lidarr, Prowlarr and cross-seed cannot reach it: %v.", err))
			}
		case addr != bound:
			closeAll()
			for port, srv := range servers {
				l, err := net.Listen("tcp", net.JoinHostPort(addr, port))
				if err != nil {
					c.warn(fmt.Sprintf("Port %s could not be opened on the network tim-core: %v.", port, err))
					closeAll()
					break
				}
				open = append(open, l)
				go srv.Serve(l)
			}
			if len(open) == len(servers) {
				bound = addr
				c.warn("")
			}
		}
		pause := time.Minute
		if bound == "" {
			pause = 5 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

func ownAddress(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	for _, i := range interfaces() {
		for _, p := range i.nets {
			if p.Addr() == a.Unmap() {
				return true
			}
		}
	}
	return false
}

// --- port 8420 ---

// listenPage opens the web page's port. A silo's browser shares a network with
// us, so the page must not answer there.
func listenPage(addr, alias string) (net.Listener, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	if a, err := netip.ParseAddr(host); err == nil && !a.IsUnspecified() {
		return l, nil // one address was chosen on purpose
	}
	return &pageListener{Listener: l, alias: alias}, nil
}

type pageListener struct {
	net.Listener
	alias string // TIM_LISTEN_ALIAS, may be empty

	mu  sync.Mutex
	at  time.Time
	ok  []netip.Prefix // our addresses on the published network
	not []netip.Prefix // our addresses on all other networks
}

func (p *pageListener) Accept() (net.Conn, error) {
	for {
		c, err := p.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if p.allowed(addrOf(c.LocalAddr()), addrOf(c.RemoteAddr())) {
			return c, nil
		}
		c.Close()
	}
}

func addrOf(a net.Addr) netip.Addr {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.AddrPort().Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}

// allowed: we were called on our published address, by someone who is not on
// one of the inner networks. Loopback is for the container's health check.
func (p *pageListener) allowed(local, remote netip.Addr) bool {
	if !local.IsValid() || !remote.IsValid() {
		return false
	}
	if local.IsLoopback() {
		return remote.IsLoopback()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) > 5*time.Second {
		p.ok, p.not = split(interfaces(), p.published())
		if len(p.ok) == 0 && p.at.IsZero() {
			log.Print("serve: the published network was not found, so the web page only answers on this machine itself. Set TIM_LISTEN_ALIAS.")
		}
		p.at = time.Now()
	}
	mine := false
	for _, n := range p.ok {
		mine = mine || n.Addr() == local
	}
	for _, n := range p.not {
		if n.Contains(remote) {
			return false
		}
	}
	return mine
}

// published picks the network that the page is meant for: the one with the name
// in TIM_LISTEN_ALIAS, or else the one that leads to the internet. The inner
// networks never do.
func (p *pageListener) published() func(iface) bool {
	if p.alias != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if l, err := net.DefaultResolver.LookupNetIP(ctx, "ip", netname.Full(p.alias)); err == nil && len(l) > 0 {
			return func(i iface) bool {
				for _, n := range i.nets {
					for _, a := range l {
						if n.Addr() == a.Unmap() {
							return true
						}
					}
				}
				return false
			}
		}
	}
	out := map[string]bool{}
	if f, err := os.Open("/proc/net/route"); err == nil {
		defer f.Close()
		out = defaultRoutes(f)
	}
	return func(i iface) bool { return out[i.name] }
}

// defaultRoutes reads /proc/net/route.
func defaultRoutes(r io.Reader) map[string]bool {
	out := map[string]bool{}
	for s := bufio.NewScanner(r); s.Scan(); {
		f := strings.Fields(s.Text())
		if len(f) > 7 && f[1] == "00000000" && f[7] == "00000000" {
			out[f[0]] = true
		}
	}
	return out
}

type iface struct {
	name string
	nets []netip.Prefix // own address with the network's size
}

func interfaces() []iface {
	var out []iface
	l, _ := net.Interfaces()
	for _, i := range l {
		x := iface{name: i.Name}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok {
					bits, _ := n.Mask.Size()
					x.nets = append(x.nets, netip.PrefixFrom(ip.Unmap(), bits))
				}
			}
		}
		out = append(out, x)
	}
	return out
}

func split(all []iface, published func(iface) bool) (ok, not []netip.Prefix) {
	for _, i := range all {
		if published(i) {
			ok = append(ok, i.nets...)
		} else {
			not = append(not, i.nets...)
		}
	}
	return ok, not
}
