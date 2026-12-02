package api

import (
	"crypto/rand"
	"strings"
	"time"

	"tim/internal/core"
	"tim/internal/spec"
)

// reserved names already mean something at the torrent guard or the proxy mux.
var reserved = map[string]bool{"general": true, "api": true, "tim": true, "core": true}

func checkSlug(slug string) error {
	if !spec.ValidSlug(slug) {
		return fail(400, "The short name must be 2 to 30 lowercase letters, digits or dashes, and start with a letter.")
	}
	// "x-probe" would share a container name with the escape test of silo "x".
	if reserved[slug] || strings.HasSuffix(slug, "-probe") {
		return fail(400, "This short name is reserved. Please pick another one.")
	}
	return nil
}

func newSilo(slug string, now time.Time) *core.Silo {
	return &core.Silo{
		Spec: spec.Silo{Slug: slug, GateKey: randomKey(40), CtrlKey: randomKey(40),
			QbitUser: "tim-" + strings.ToLower(randomKey(8)), QbitPass: randomKey(40)},
		ArrPass: randomKey(40), ProxyPass: randomKey(40),
		Cross:     core.Cross{LinkType: "reflink", Match: "strict", DelaySecs: 60, Limit: 50, Library: map[string][]string{}, APIKey: randomKey(40)},
		CreatedAt: now.UTC(),
	}
}

// RandomKey returns letters and digits from the system's secure source.
func RandomKey() string { return randomKey(40) }

func randomKey(n int) string {
	const set = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		rand.Read(buf) // never fails since Go 1.24
		for _, b := range buf {
			// 248 = 4 x 62. Larger values would make some letters more likely.
			if b < 248 && len(out) < n {
				out = append(out, set[b%62])
			}
		}
	}
	return string(out)
}

// conflicts enforces the rules between silos. Its texts never hold secrets.
func conflicts(x *core.Silo, others []core.Silo) error {
	for i := range others {
		o := &others[i]
		if d, hit := spec.DomainsOverlap(x.Spec.Domains, o.Spec.Domains); hit {
			return fail(409, "%s already belongs to the silo %q. A tracker may only be in one silo.", d, o.Name)
		}
		if x.Spec.Web.Kind == spec.WebHome && o.Spec.Web.Kind == spec.WebHome {
			return fail(409, "The silo %q already uses your home address. Only one silo may.", o.Name)
		}
		if a := proxyID(x); a != "" && a == proxyID(o) {
			return fail(409, "The silo %q already uses this proxy. Two silos must not share one.", o.Name)
		}
		if a := vpnID(x); a != "" && a == vpnID(o) {
			return fail(409, "The silo %q already uses this VPN key with the same server. Two silos must not share an exit.", o.Name)
		}
	}
	return nil
}

// proxyID is the same for two spellings of one proxy login. The password is
// part of it, because some sellers pick the address by password.
func proxyID(x *core.Silo) string {
	if x.Spec.Web.Kind != spec.WebProxy {
		return ""
	}
	u, err := spec.ParseProxy(x.Spec.Web.ProxyURL)
	if err != nil {
		return ""
	}
	pass, _ := u.User.Password()
	return strings.Join([]string{strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), u.Port(), u.User.Username(), pass}, "\x00")
}

// vpnID is the VPN login plus everything that picks the server.
func vpnID(x *core.Silo) string {
	v := x.Spec.VPN
	get := func(k string) string { return strings.ToLower(strings.Join(strings.Fields(v[k]), " ")) }
	id := []string{}
	switch v["VPN_TYPE"] {
	case "wireguard":
		if v["WIREGUARD_PRIVATE_KEY"] == "" {
			return ""
		}
		id = append(id, "wg", v["WIREGUARD_PRIVATE_KEY"], get("WIREGUARD_ENDPOINT_IP"), get("WIREGUARD_ENDPOINT_PORT"))
		// A fixed server address overrides the choices below.
		if v["WIREGUARD_ENDPOINT_IP"] != "" {
			return strings.Join(id, "\x00")
		}
	case "openvpn":
		if v["OPENVPN_USER"] == "" {
			return ""
		}
		id = append(id, "ovpn", v["OPENVPN_USER"])
	default:
		return ""
	}
	for _, k := range []string{"VPN_SERVICE_PROVIDER", "SERVER_COUNTRIES", "SERVER_REGIONS", "SERVER_CITIES", "SERVER_HOSTNAMES", "SERVER_NAMES"} {
		id = append(id, get(k))
	}
	return strings.Join(id, "\x00")
}
