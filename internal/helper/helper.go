// Package helper is the only code that talks to Docker. It exposes a short,
// fixed list of actions on a unix socket. It picks images, mounts and
// privileges itself; callers can only name a silo and its exits.
package helper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tim/internal/dockerapi"
	"tim/internal/probe"
	"tim/internal/spec"
)

type Helper struct {
	cfg Config
	d   *dockerapi.Client
	mu  sync.Mutex
	st  map[string]*siloState
}

type siloState struct {
	sync.Mutex              // one change at a time per silo
	stops      atomic.Int64 // counts stop requests, so a stop beats a start in flight
}

func (h *Helper) silo(slug string) *siloState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st[slug] == nil {
		h.st[slug] = &siloState{}
	}
	return h.st[slug]
}

type Request struct {
	Silo  spec.Silo   `json:"silo"`
	Slug  string      `json:"slug,omitempty"`
	Part  string      `json:"part,omitempty"`
	Cross *CrossSetup `json:"cross,omitempty"`
}

type PartState struct {
	State  string    `json:"state"` // running, exited, missing, ...
	Since  time.Time `json:"since,omitzero"`
	Broken bool      `json:"broken,omitempty"` // torrent client attached to a dead network
}

type Response struct {
	Error     string               `json:"error,omitempty"`
	Parts     map[string]PartState `json:"parts,omitempty"`
	Logs      string               `json:"logs,omitempty"`
	Probe     *probe.Result        `json:"probe,omitempty"`
	Config    *PublicConfig        `json:"config,omitempty"`
	Cross     *CrossLinked         `json:"cross,omitempty"`
	Downloads []Download           `json:"downloads,omitempty"`
}

// PublicConfig is what the controller needs to know about the helper.
type PublicConfig struct {
	Storage  map[string]string `json:"storage"`
	EchoHost string            `json:"echo_host"`
	TestMode bool              `json:"test_mode"`
	HomeSilo string            `json:"home_silo"`
}

func Run(cfg Config) error {
	h := &Helper{cfg: cfg, d: dockerapi.New(cfg.DockerSock), st: map[string]*siloState{}}
	// Isolated networks came with Docker 28.
	if maj, min, err := h.d.APIVersion(context.Background()); err != nil {
		return fmt.Errorf("cannot talk to Docker: %w", err)
	} else if maj == 1 && min < 48 {
		return errors.New("Docker 28 or newer is needed")
	}
	os.Remove(cfg.Listen)
	if err := os.MkdirAll(filepath.Dir(cfg.Listen), 0o755); err != nil {
		return err
	}
	l, err := net.Listen("unix", cfg.Listen)
	if err != nil {
		return err
	}
	// Only the controller's user may connect.
	if err := os.Chown(cfg.Listen, cfg.UID, cfg.GID); err != nil {
		return err
	}
	if err := os.Chmod(cfg.Listen, 0o600); err != nil {
		return err
	}
	for _, i := range h.cfg.Images {
		if !h.d.HasImage(context.Background(), i) {
			go func() {
				log.Printf("helper: downloading %s", i)
				if err := h.d.Pull(context.Background(), i); err != nil {
					log.Printf("helper: %v", err)
				}
			}()
		}
	}
	mux := http.NewServeMux()
	act := func(name string, validate bool, f func(context.Context, *Request, *Response) error) {
		mux.HandleFunc("POST /"+name, func(w http.ResponseWriter, r *http.Request) {
			var in Request
			out := &Response{}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
			dec.DisallowUnknownFields()
			err := dec.Decode(&in)
			if err == nil && validate {
				err = h.validate(&in.Silo)
			}
			if err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
				defer cancel()
				err = f(ctx, &in, out)
			}
			if err != nil {
				out.Error = err.Error()
			}
			json.NewEncoder(w).Encode(out)
		})
	}
	act("config", false, func(_ context.Context, _ *Request, o *Response) error {
		o.Config = &PublicConfig{cfg.Storage, cfg.EchoHost, cfg.TestMode, cfg.HomeSilo}
		return nil
	})
	act("network", true, func(c context.Context, r *Request, _ *Response) error { return h.network(c, &r.Silo) })
	act("torrent-start", true, func(c context.Context, r *Request, _ *Response) error { return h.torrentStart(c, &r.Silo) })
	act("torrent-stop", true, func(c context.Context, r *Request, _ *Response) error { return h.torrentStop(c, &r.Silo) })
	act("browser-start", true, func(c context.Context, r *Request, _ *Response) error { return h.browserStart(c, &r.Silo) })
	act("browser-stop", true, func(c context.Context, r *Request, _ *Response) error {
		return h.remove(c, &r.Silo, r.Silo.BrowserName())
	})
	act("down", true, func(c context.Context, r *Request, _ *Response) error { return h.down(c, &r.Silo, false) })
	act("remove", true, func(c context.Context, r *Request, _ *Response) error { return h.down(c, &r.Silo, true) })
	act("status", true, h.status)
	act("logs", true, h.logs)
	act("probe", true, h.probe)
	act("cross-start", true, func(c context.Context, r *Request, _ *Response) error { return h.crossStart(c, &r.Silo, r.Cross) })
	act("cross-stop", true, func(c context.Context, r *Request, _ *Response) error {
		return h.remove(c, &r.Silo, crossName(&r.Silo))
	})
	// .torrent files saved in the silo's browser; they are removed once read.
	act("take-downloads", true, func(_ context.Context, r *Request, o *Response) (err error) {
		o.Downloads, err = h.takeDownloads(r.Silo.Slug)
		return
	})
	act("cross-link", true, func(c context.Context, r *Request, o *Response) (err error) {
		o.Cross, err = h.crossLink(c, &r.Silo, r.Cross)
		return
	})
	log.Printf("helper: listening on %s", cfg.Listen)
	return http.Serve(l, mux)
}

func (h *Helper) validate(s *spec.Silo) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.AllowHTTP && !h.cfg.TestMode {
		return errors.New("plain http is only for tests")
	}
	if !h.cfg.TestMode {
		if err := s.PrivateTargets(); err != nil {
			return err
		}
	}
	if s.Web.Kind == spec.WebHome && s.Slug != h.cfg.HomeSilo {
		return errors.New("the home address is not allowed for this silo (set TIM_HOME_SILO on the server to allow one)")
	}
	for _, n := range s.Storage {
		if h.cfg.Storage[n] == "" {
			return fmt.Errorf("storage %q is not set up", n)
		}
	}
	return nil
}

// mine makes sure a container belongs to the silo before it is stopped or removed.
func (h *Helper) mine(ctx context.Context, s *spec.Silo, name string) (bool, error) {
	c, err := h.d.Inspect(ctx, name)
	if dockerapi.NotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if c.Config.Labels["tim.silo"] != s.Slug {
		return false, fmt.Errorf("%s does not belong to this silo", name)
	}
	return true, nil
}

func (h *Helper) stop(ctx context.Context, s *spec.Silo, name string, secs int) error {
	if ok, err := h.mine(ctx, s, name); !ok {
		return err
	}
	return h.d.Stop(ctx, name, secs)
}

func (h *Helper) remove(ctx context.Context, s *spec.Silo, name string) error {
	if ok, err := h.mine(ctx, s, name); !ok {
		return err
	}
	return h.d.Remove(ctx, name)
}

// torrentStop takes no lock: it must work while anything else is stuck.
func (h *Helper) torrentStop(ctx context.Context, s *spec.Silo) error {
	h.silo(s.Slug).stops.Add(1)
	return h.stop(ctx, s, s.QbitName(), 60)
}

type m = map[string]any

// ensure creates or replaces a container when its settings changed, and reports
// whether it did.
func (h *Helper) ensure(ctx context.Context, name string, cfg m) (bool, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:8])
	cur, err := h.d.Inspect(ctx, name)
	if err == nil && cur.Config.Labels["tim.hash"] == hash {
		return false, nil
	}
	if err != nil && !dockerapi.NotFound(err) {
		return false, err
	}
	if err == nil {
		if cur.Config.Labels["tim.silo"] != cfg["Labels"].(m)["tim.silo"] {
			return false, fmt.Errorf("%s exists but does not belong to this silo", name)
		}
		if cur.State.Running {
			h.d.Stop(ctx, name, 45)
		}
		if err := h.d.Remove(ctx, name); err != nil {
			return false, err
		}
	}
	img := cfg["Image"].(string)
	if !h.d.HasImage(ctx, img) {
		if err := h.d.Pull(ctx, img); err != nil {
			return false, err
		}
	}
	labels := m{"tim.silo": cfg["Labels"].(m)["tim.silo"], "tim.hash": hash}
	cfg["Labels"] = labels
	return true, h.d.Create(ctx, name, cfg)
}

func labels(s *spec.Silo) m { return m{"tim.silo": s.Slug} }

var logLimit = m{"Type": "json-file", "Config": m{"max-size": "5m", "max-file": "2"}}

func (h *Helper) dir(s *spec.Silo, part string) (string, error) {
	d := filepath.Join(h.cfg.State, s.Slug, part)
	return d, mkdirOwned(d, h.cfg.UID, h.cfg.GID)
}

// vpnAlias ends in .invalid, so that a lookup while the VPN is down can never
// mean a machine on the home network.
const vpnAlias = "vpn.tim.invalid"

// controlRoles limits the control key to what TIM needs. The default role would
// also allow changing the VPN's settings, and with them the kill switch.
func controlRoles(key string) string {
	return `[[roles]]
name = "tim"
routes = ["GET /v1/vpn/status", "PUT /v1/vpn/status", "GET /v1/portforward", "GET /v1/openvpn/portforwarded"]
auth = "apikey"
apikey = "` + key + `"
`
}

// firewallRules are added to gluetun's own. eth0 is the way to the VPN server,
// eth1 leads to the gate only.
func firewallRules(egress string) string {
	r := []string{
		// Docker's resolver would ask from the host, outside the tunnel.
		"iptables -I OUTPUT 1 -d 127.0.0.11/32 -j DROP",
		// The torrent client has no business with the host's own address.
		"iptables -I OUTPUT 1 -o eth0 -d " + egress + " -m conntrack --ctstate NEW -j DROP",
		"iptables -I OUTPUT 1 -o eth1 -m conntrack --ctstate NEW -j DROP",
	}
	for _, p := range []string{"8000", "8080", "8888"} {
		r = append(r, "iptables -I INPUT 1 -i eth1 -p tcp --dport "+p+" -j ACCEPT", "iptables -I INPUT 1 -i eth0 -p tcp --dport "+p+" -j DROP")
	}
	return strings.Join(r, "\n") + "\n"
}

// vpnEnv is gluetun's environment. Only names from spec.GluetunEnv can be added
// by a silo.
func vpnEnv(s *spec.Silo, egress string) []string {
	env := []string{
		"HTTPPROXY=on", "HTTPPROXY_LISTENING_ADDRESS=:8888", "HTTPPROXY_USER=tim", "HTTPPROXY_PASSWORD=" + s.GateKey,
		"HTTPPROXY_STEALTH=on", "HTTPPROXY_LOG=off", "SHADOWSOCKS=off", "VERSION_INFORMATION=off",
		// gluetun would tell four address sites about this exit. TIM asks one itself.
		"PUBLICIP_ENABLED=off",
		// Block lists come from GitHub at every start, from every exit. Answers with
		// a private address are still refused without them.
		"BLOCK_MALICIOUS=off", "BLOCK_SURVEILLANCE=off", "BLOCK_ADS=off", "DNS_UPDATE_PERIOD=0",
		// A change in these files must lead to a new container.
		"TIM_FILES=" + shortHash(controlRoles(s.CtrlKey)+firewallRules(egress)),
	}
	for _, k := range sortedKeys(s.VPN) {
		env = append(env, k+"="+s.VPN[k])
	}
	if s.Timezone != "" {
		env = append(env, "TZ="+s.Timezone)
	}
	return env
}

func endpoint(ifname string, aliases ...string) m {
	return m{"Aliases": aliases, "DriverOpts": m{"com.docker.network.endpoint.ifname": ifname}}
}

// noSearch keeps the home network's own domain away from a silo. Otherwise every
// name that is not found is asked again with it, through the VPN.
var noSearch = []string{"."}

func (h *Helper) vpnConfig(s *spec.Silo, egress, dir, auth, rules string) m {
	return m{
		"Image": h.cfg.Images["gluetun"], "Env": vpnEnv(s, egress), "Labels": labels(s), "Hostname": "vpn",
		"HostConfig": m{
			"CapAdd": []string{"NET_ADMIN"}, "Devices": []m{{"PathOnHost": "/dev/net/tun", "PathInContainer": "/dev/net/tun", "CgroupPermissions": "rwm"}},
			"Binds":       []string{dir + ":/gluetun", auth + ":/gluetun/auth/config.toml:ro", rules + ":/iptables/post-rules.txt:ro"},
			"NetworkMode": s.EgressNet(), "RestartPolicy": m{"Name": "unless-stopped"}, "Dns": []string{"127.0.0.1"}, "DnsSearch": noSearch,
			"Sysctls": m{"net.ipv6.conf.all.disable_ipv6": "1"}, "LogConfig": logLimit, "Memory": 512 << 20, "PidsLimit": 200,
			"SecurityOpt": []string{"no-new-privileges"},
		},
		"NetworkingConfig": m{"EndpointsConfig": m{s.EgressNet(): endpoint("eth0"), s.MidNet(): endpoint("eth1", vpnAlias)}},
	}
}

func (h *Helper) gateConfig(s *spec.Silo) m {
	web, _ := json.Marshal(s.Web)
	genv := []string{"TIM_GATE_WEB=" + string(web), "TIM_GATE_DOMAINS=" + strings.Join(s.Domains, ","), "TIM_GATE_KEY=" + s.GateKey,
		"TIM_GATE_VPN=" + vpnAlias, "TIM_GATE_ALIAS=gate", "TIM_ECHO_HOST=" + h.cfg.EchoHost}
	if s.AllowHTTP || h.cfg.TestMode {
		genv = append(genv, "TIM_GATE_ALLOW_HTTP=1")
	}
	// Behind the VPN the gate has no route to the internet at all, so even a
	// bug in it cannot use the home address.
	first, eps := s.MidNet(), m{s.MidNet(): endpoint("mid0"), s.LinkNet(): endpoint("link0", "gate", s.GateName())}
	if s.WebDirect() {
		first = s.WebNet()
		eps[s.WebNet()] = endpoint("web0")
	}
	return m{
		"Image": h.cfg.SelfImage, "Cmd": []string{"gate"}, "Env": genv, "Labels": labels(s), "User": "65534:65534",
		"HostConfig": m{"CapDrop": []string{"ALL"}, "ReadonlyRootfs": true, "SecurityOpt": []string{"no-new-privileges"}, "DnsSearch": noSearch,
			"NetworkMode": first, "RestartPolicy": m{"Name": "unless-stopped"}, "LogConfig": logLimit, "Memory": 256 << 20, "PidsLimit": 400},
		"NetworkingConfig": m{"EndpointsConfig": eps},
	}
}

// network brings up the silo's networks, VPN and gate. Nothing that could talk
// to a tracker is started here.
func (h *Helper) network(ctx context.Context, s *spec.Silo) error {
	st := h.silo(s.Slug)
	st.Lock()
	defer st.Unlock()
	lb := map[string]string{"tim.silo": s.Slug}
	for _, n := range []string{s.LinkNet(), s.MidNet()} {
		if err := h.d.EnsureNetwork(ctx, n, true, lb); err != nil {
			return err
		}
	}
	if err := h.d.EnsureNetwork(ctx, s.EgressNet(), false, lb); err != nil {
		return err
	}
	egress, err := h.d.Subnet(ctx, s.EgressNet())
	if err != nil {
		return err
	}
	gl, err := h.dir(s, "vpn")
	if err != nil {
		return err
	}
	auth := filepath.Join(h.cfg.State, s.Slug, "gluetun-auth.toml")
	rules := filepath.Join(h.cfg.State, s.Slug, "gluetun-rules.txt")
	if err := writeOwned(auth, controlRoles(s.CtrlKey), 0o600, 0, 0); err != nil {
		return err
	}
	if err := writeOwned(rules, firewallRules(egress), 0o644, 0, 0); err != nil {
		return err
	}
	changed, err := h.ensure(ctx, s.VPNName(), h.vpnConfig(s, egress, gl, auth, rules))
	if err != nil {
		return err
	}
	if changed {
		// Anything using the old network would now be attached to nothing.
		if err := h.remove(ctx, s, s.QbitName()); err != nil {
			return err
		}
	}
	if err := h.d.Start(ctx, s.VPNName()); err != nil {
		return err
	}
	if s.WebDirect() {
		if err := h.d.EnsureNetwork(ctx, s.WebNet(), false, lb); err != nil {
			return err
		}
	}
	if _, err := h.ensure(ctx, s.GateName(), h.gateConfig(s)); err != nil {
		return err
	}
	if err := h.d.Start(ctx, s.GateName()); err != nil {
		return err
	}
	if h.cfg.Controller != "" {
		return h.d.Connect(ctx, s.LinkNet(), h.cfg.Controller)
	}
	return nil
}

func shortHash(x string) string {
	sum := sha256.Sum256([]byte(x))
	return hex.EncodeToString(sum[:8])
}

func (h *Helper) savePath(s *spec.Silo) string {
	return SiloDir(h.cfg.Storage[s.Storage[0]], s.Slug)
}

func (h *Helper) torrentStart(ctx context.Context, s *spec.Silo) error {
	st := h.silo(s.Slug)
	stops := st.stops.Load()
	st.Lock()
	defer st.Unlock()
	v, err := h.d.Inspect(ctx, s.VPNName())
	if err != nil || !v.State.Running {
		return errors.New("the VPN is not running")
	}
	conf, err := h.dir(s, "qbit")
	if err != nil {
		return err
	}
	binds := []string{conf + ":/config"}
	for _, n := range s.Storage {
		d := SiloDir(h.cfg.Storage[n], s.Slug)
		if err := mkdirOwned(d, h.cfg.UID, h.cfg.GID); err != nil {
			return err
		}
		// Cross-seed links share their data with the source: the client may
		// seed them, but not change them.
		x := filepath.Join(d, "cross")
		if err := mkdirOwned(x, h.cfg.UID, h.cfg.GID); err != nil {
			return err
		}
		binds = append(binds, d+":"+d, x+":"+x+":ro")
	}
	cfg := m{
		"Image": h.cfg.Images["qbit"], "Labels": m{"tim.silo": s.Slug},
		"Env": []string{fmt.Sprintf("PUID=%d", h.cfg.UID), fmt.Sprintf("PGID=%d", h.cfg.GID), "UMASK=002", "WEBUI_PORT=8080", "TZ=" + orUTC(s.Timezone), "TIM_VPN=" + v.ID},
		"HostConfig": m{"NetworkMode": "container:" + v.ID, "Binds": binds, "RestartPolicy": m{"Name": "no"}, "LogConfig": logLimit,
			"CapDrop": []string{"ALL"}, "CapAdd": []string{"CHOWN", "SETUID", "SETGID", "DAC_OVERRIDE", "FOWNER", "KILL"},
			"SecurityOpt": []string{"no-new-privileges"}, "PidsLimit": 1000, "Memory": 8 << 30},
	}
	cur, err := h.d.Inspect(ctx, s.QbitName())
	if err == nil && cur.State.Running && !cur.State.StartedAt.Before(v.State.StartedAt) {
		if changed, err := h.ensure(ctx, s.QbitName(), cfg); err != nil || !changed {
			return err
		}
	} else if err == nil && cur.State.Running {
		// The VPN restarted underneath it: its network is gone.
		if err := h.d.Stop(ctx, s.QbitName(), 60); err != nil {
			return err
		}
	}
	if err := writeQbitConf(conf, h.cfg.UID, h.cfg.GID, s.QbitUser, s.QbitPass, h.savePath(s)); err != nil {
		return err
	}
	if _, err := h.ensure(ctx, s.QbitName(), cfg); err != nil {
		return err
	}
	if st.stops.Load() != stops {
		return errors.New("stopped while starting")
	}
	if err := h.d.Start(ctx, s.QbitName()); err != nil {
		return err
	}
	if st.stops.Load() != stops {
		return errors.Join(errors.New("stopped while starting"), h.stop(context.WithoutCancel(ctx), s, s.QbitName(), 60))
	}
	return nil
}

func orUTC(tz string) string {
	if tz == "" {
		return "Etc/UTC"
	}
	return tz
}

func (h *Helper) down(ctx context.Context, s *spec.Silo, remove bool) error {
	// The torrent client goes first, so it can never outlive its checks, and
	// it does not wait for the lock.
	errs := []error{h.torrentStop(ctx, s)}
	st := h.silo(s.Slug)
	st.Lock()
	defer st.Unlock()
	errs = append(errs, h.stop(ctx, s, s.QbitName(), 60), h.remove(ctx, s, s.BrowserName()), h.remove(ctx, s, crossName(s)))
	for _, n := range []string{s.GateName(), s.VPNName()} {
		errs = append(errs, h.stop(ctx, s, n, 10))
	}
	if remove {
		for _, n := range []string{s.QbitName(), s.GateName(), s.VPNName()} {
			errs = append(errs, h.remove(ctx, s, n))
		}
		if h.cfg.Controller != "" {
			errs = append(errs, h.d.Disconnect(ctx, s.LinkNet(), h.cfg.Controller))
		}
		for _, n := range []string{s.LinkNet(), s.MidNet(), s.EgressNet(), s.WebNet()} {
			errs = append(errs, h.d.RemoveNetwork(ctx, n))
		}
	}
	return errors.Join(errs...)
}

func (h *Helper) parts(s *spec.Silo) map[string]string {
	return map[string]string{"vpn": s.VPNName(), "gate": s.GateName(), "qbit": s.QbitName(), "browser": s.BrowserName(), "cross": crossName(s)}
}

func (h *Helper) status(ctx context.Context, r *Request, o *Response) error {
	o.Parts = map[string]PartState{}
	var vpnStart time.Time
	if v, err := h.d.Inspect(ctx, r.Silo.VPNName()); err == nil {
		vpnStart = v.State.StartedAt
	}
	for p, n := range h.parts(&r.Silo) {
		c, err := h.d.Inspect(ctx, n)
		if dockerapi.NotFound(err) {
			o.Parts[p] = PartState{State: "missing"}
			continue
		}
		if err != nil {
			return err
		}
		ps := PartState{State: c.State.Status, Since: c.State.StartedAt}
		if p == "qbit" && c.State.Running && c.State.StartedAt.Before(vpnStart) {
			ps.Broken = true
		}
		o.Parts[p] = ps
	}
	return nil
}

var (
	longHex  = regexp.MustCompile(`[A-Za-z0-9]{24,}`)
	urlQuery = regexp.MustCompile(`(https?|udp|socks5)://[^\s"']+`)
)

// Redact removes anything that could be a passkey, key or login.
func Redact(t string) string {
	t = urlQuery.ReplaceAllStringFunc(t, func(u string) string {
		_, rest, _ := strings.Cut(u, "://")
		if i := strings.LastIndexByte(rest, '@'); i >= 0 {
			rest = rest[i+1:]
		}
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			rest = rest[:i]
		}
		return u[:strings.Index(u, "://")] + "://" + rest + "/…"
	})
	return longHex.ReplaceAllString(t, "…")
}

func (h *Helper) logs(ctx context.Context, r *Request, o *Response) error {
	n := h.parts(&r.Silo)[r.Part]
	if n == "" {
		return errors.New("unknown part")
	}
	l, err := h.d.Logs(ctx, n, 200, true)
	if dockerapi.NotFound(err) {
		return nil
	}
	o.Logs = Redact(l)
	return err
}

// probe runs the escape test inside the torrent or browser network.
func (h *Helper) probe(ctx context.Context, r *Request, o *Response) error {
	s := &r.Silo
	name := "timprobe-" + s.Slug + "-" + r.Part
	host := m{"CapDrop": []string{"ALL"}, "CapAdd": []string{"NET_RAW"}, "ReadonlyRootfs": true}
	cmd := []string{"probe"}
	switch r.Part {
	case "torrent", "torrent-tunnel-up":
		v, err := h.d.Inspect(ctx, s.VPNName())
		if err != nil {
			return err
		}
		host["NetworkMode"] = "container:" + v.ID
		if r.Part == "torrent-tunnel-up" {
			cmd = append(cmd, "tun0")
		}
	case "browser":
		host["NetworkMode"] = s.LinkNet()
		host["Dns"] = []string{"127.0.0.1"}
	default:
		return errors.New("unknown part")
	}
	if err := h.remove(ctx, s, name); err != nil {
		return err
	}
	if err := h.d.Create(ctx, name, m{"Image": h.cfg.SelfImage, "Cmd": cmd, "Labels": labels(s), "User": "0:0", "HostConfig": host}); err != nil {
		return err
	}
	defer h.d.Remove(context.WithoutCancel(ctx), name)
	if err := h.d.Start(ctx, name); err != nil {
		return err
	}
	if code, err := h.d.Wait(ctx, name); err != nil || code != 0 {
		return fmt.Errorf("the probe did not finish (%d, %v)", code, err)
	}
	l, err := h.d.Logs(ctx, name, 50, false)
	if err != nil {
		return err
	}
	o.Probe = &probe.Result{}
	return json.Unmarshal([]byte(l), o.Probe)
}

func sortedKeys(x map[string]string) []string {
	ks := make([]string, 0, len(x))
	for k := range x {
		ks = append(ks, k)
	}
	for i := range ks {
		for j := i + 1; j < len(ks); j++ {
			if ks[j] < ks[i] {
				ks[i], ks[j] = ks[j], ks[i]
			}
		}
	}
	return ks
}
