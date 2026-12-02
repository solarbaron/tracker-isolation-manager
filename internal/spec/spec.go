// Package spec defines the one data structure the web server may hand to the
// privileged helper. It is deliberately narrow: no images, no host paths, no
// capabilities, no free-form environment.
package spec

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	slugRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,29}$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	tzRe     = regexp.MustCompile(`^[A-Za-z0-9_+\-]+(/[A-Za-z0-9_+\-]+){0,2}$`)
	langRe   = regexp.MustCompile(`^[a-z]{2}(_[A-Z]{2})?(\.UTF-8)?$`)
	// Newlines would let one value smuggle in a second env var or config line.
	valueRe = regexp.MustCompile(`^[^\x00-\x1f\x7f]{0,512}$`)
)

// GluetunEnv lists the only gluetun settings a silo may control. Anything that
// weakens the kill switch (FIREWALL, FIREWALL_OUTBOUND_SUBNETS, DNS_*, ...) is
// absent on purpose.
var GluetunEnv = map[string]bool{
	"VPN_SERVICE_PROVIDER": true, "VPN_TYPE": true,
	"WIREGUARD_PRIVATE_KEY": true, "WIREGUARD_ADDRESSES": true,
	"WIREGUARD_PRESHARED_KEY": true, "WIREGUARD_PUBLIC_KEY": true,
	"WIREGUARD_ENDPOINT_IP": true, "WIREGUARD_ENDPOINT_PORT": true,
	"WIREGUARD_MTU": true,
	"OPENVPN_USER":  true, "OPENVPN_PASSWORD": true,
	"SERVER_COUNTRIES": true, "SERVER_REGIONS": true, "SERVER_CITIES": true,
	"SERVER_HOSTNAMES": true, "SERVER_NAMES": true,
	"PORT_FORWARD_ONLY": true, "VPN_PORT_FORWARDING": true,
	"VPN_PORT_FORWARDING_PROVIDER": true,
	"VPN_PORT_FORWARDING_USERNAME": true, "VPN_PORT_FORWARDING_PASSWORD": true,
	"FIREWALL_VPN_INPUT_PORTS": true,
}

type WebExitKind string

const (
	WebVPN   WebExitKind = "vpn"   // same exit as the torrents
	WebProxy WebExitKind = "proxy" // fixed upstream proxy
	WebHome  WebExitKind = "home"  // home address, one silo at most
)

type WebExit struct {
	Kind     WebExitKind `json:"kind"`
	ProxyURL string      `json:"proxy_url,omitempty"` // socks5:// or http://
	ViaVPN   bool        `json:"via_vpn,omitempty"`   // reach the proxy through the VPN
}

type Silo struct {
	Slug     string            `json:"slug"`
	Domains  []string          `json:"domains"`
	VPN      map[string]string `json:"vpn"`
	Web      WebExit           `json:"web"`
	GateKey  string            `json:"gate_key"`
	CtrlKey  string            `json:"ctrl_key"`
	QbitUser string            `json:"qbit_user"`
	QbitPass string            `json:"qbit_pass"`
	Timezone string            `json:"timezone"`
	Lang     string            `json:"lang"`
	Storage  []string          `json:"storage"` // names of storage roots known to the helper
	// AllowHTTP permits plain http to the tracker. Off unless a test needs it.
	AllowHTTP bool `json:"allow_http,omitempty"`
}

// reserved names have a meaning of their own elsewhere in TIM.
var reserved = map[string]bool{"general": true, "core": true, "controller": true, "helper": true, "probe": true}

func ValidSlug(s string) bool {
	return slugRe.MatchString(s) && !strings.HasSuffix(s, "-") && !reserved[s]
}
func ValidDomain(d string) bool { return len(d) <= 253 && domainRe.MatchString(d) }

var keyRe = regexp.MustCompile(`^[A-Za-z0-9]{24,64}$`)

func (s *Silo) Validate() error {
	if !ValidSlug(s.Slug) {
		return errors.New("name must be 2-30 lowercase letters, digits or dashes")
	}
	if len(s.Domains) == 0 || len(s.Domains) > 20 {
		return errors.New("add between 1 and 20 tracker domains")
	}
	for _, d := range s.Domains {
		if !ValidDomain(d) {
			return fmt.Errorf("%q is not a valid domain", d)
		}
	}
	if len(s.VPN) == 0 {
		return errors.New("the torrent exit needs VPN settings")
	}
	for k, v := range s.VPN {
		if !GluetunEnv[k] {
			return fmt.Errorf("VPN setting %q is not allowed", k)
		}
		if !valueRe.MatchString(v) {
			return fmt.Errorf("VPN setting %s has an invalid value", k)
		}
		if k == "FIREWALL_VPN_INPUT_PORTS" {
			if err := validPorts(v); err != nil {
				return err
			}
		}
	}
	switch s.VPN["VPN_TYPE"] {
	case "wireguard", "openvpn":
	default:
		return errors.New("VPN_TYPE must be wireguard or openvpn")
	}
	if s.VPN["VPN_SERVICE_PROVIDER"] == "" {
		return errors.New("VPN_SERVICE_PROVIDER is required")
	}
	switch s.Web.Kind {
	case WebVPN, WebHome:
		if s.Web.ProxyURL != "" {
			return errors.New("a proxy address is only valid with a proxy web exit")
		}
	case WebProxy:
		if _, err := ParseProxy(s.Web.ProxyURL); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown web exit %q", s.Web.Kind)
	}
	for n, k := range map[string]string{"gate key": s.GateKey, "control key": s.CtrlKey, "qBittorrent password": s.QbitPass} {
		if !keyRe.MatchString(k) {
			return fmt.Errorf("bad %s", n)
		}
	}
	if !slugRe.MatchString(s.QbitUser) {
		return errors.New("bad qBittorrent user")
	}
	if s.Timezone != "" && !tzRe.MatchString(s.Timezone) {
		return errors.New("invalid time zone")
	}
	if s.Lang != "" && !langRe.MatchString(s.Lang) {
		return errors.New("invalid language, use for example en_US.UTF-8")
	}
	if len(s.Storage) == 0 || len(s.Storage) > 8 {
		return errors.New("pick a storage location")
	}
	for _, n := range s.Storage {
		if !ValidSlug(n) {
			return errors.New("invalid storage location")
		}
	}
	return nil
}

// validPorts keeps qBittorrent's and gluetun's own ports closed on the VPN side.
func validPorts(v string) error {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	if len(parts) > 10 {
		return errors.New("too many forwarded ports")
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1024 || n > 65535 {
			return errors.New("forwarded ports must be numbers from 1024 to 65535")
		}
		switch n {
		case 6060, 8000, 8080, 8388, 8888, 9999:
			return fmt.Errorf("port %d is used inside the silo, pick another", n)
		}
	}
	return nil
}

// PrivateTargets names settings that point into a private network. The helper
// refuses them outside of tests: an exit must be out on the internet.
func (s *Silo) PrivateTargets() error {
	private := func(h string) bool {
		ip := net.ParseIP(h)
		return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast())
	}
	if e := s.VPN["WIREGUARD_ENDPOINT_IP"]; e != "" && (net.ParseIP(e) == nil || private(e)) {
		return errors.New("the VPN server must be a public IP address")
	}
	if s.Web.Kind == WebProxy {
		u, err := ParseProxy(s.Web.ProxyURL)
		if err != nil {
			return err
		}
		if private(u.Hostname()) {
			return errors.New("the proxy must be a public address")
		}
	}
	return nil
}

func ParseProxy(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Port() == "" || !valueRe.MatchString(raw) {
		return nil, errors.New("proxy must look like socks5://user:pass@host:port or http://user:pass@host:port")
	}
	if u.Scheme != "socks5" && u.Scheme != "http" {
		return nil, errors.New("proxy must be socks5:// or http://")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		return nil, errors.New("proxy must not contain a path")
	}
	if u.Hostname() == "localhost" {
		return nil, errors.New("proxy must not be on this machine")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && (ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast()) {
		return nil, errors.New("proxy must not be on this machine")
	}
	return u, nil
}

// HostAllowed reports whether host is one of domains or a subdomain of one.
func HostAllowed(host string, domains []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, d := range domains {
		d = strings.ToLower(d)
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// DomainsOverlap reports whether any host could belong to both lists. Two silos
// must never be able to reach the same tracker.
func DomainsOverlap(a, b []string) (string, bool) {
	for _, x := range a {
		if HostAllowed(x, b) {
			return x, true
		}
	}
	for _, y := range b {
		if HostAllowed(y, a) {
			return y, true
		}
	}
	return "", false
}

// Names of the docker objects belonging to a silo.
func (s *Silo) LinkNet() string   { return "tim-" + s.Slug + "-link" }
func (s *Silo) EgressNet() string { return "tim-" + s.Slug + "-egress" }

// MidNet joins the gate to the VPN and has no internet of its own.
func (s *Silo) MidNet() string { return "tim-" + s.Slug + "-mid" }

// WebNet exists only for a web exit that is not behind the VPN.
func (s *Silo) WebNet() string { return "tim-" + s.Slug + "-web" }

// WebDirect reports whether the gate itself has to reach the internet.
func (s *Silo) WebDirect() bool {
	return s.Web.Kind == WebHome || s.Web.Kind == WebProxy && !s.Web.ViaVPN
}
func (s *Silo) VPNName() string     { return "tim-" + s.Slug + "-vpn" }
func (s *Silo) GateName() string    { return "tim-" + s.Slug + "-gate" }
func (s *Silo) QbitName() string    { return "tim-" + s.Slug + "-qbit" }
func (s *Silo) BrowserName() string { return "tim-" + s.Slug + "-browser" }
