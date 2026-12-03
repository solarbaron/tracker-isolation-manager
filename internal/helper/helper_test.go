package helper

import (
	"slices"
	"strings"
	"testing"

	"tim/internal/spec"
)

// gluetun must not tell anyone about the exit or download block lists, and a
// silo must not be able to switch that back on.
func TestVPNEnv(t *testing.T) {
	env := vpnEnv(&spec.Silo{GateKey: "k", Timezone: "Asia/Tokyo", VPN: map[string]string{"VPN_TYPE": "wireguard"}}, "172.18.0.0/16")
	for _, want := range []string{"PUBLICIP_ENABLED=off", "BLOCK_MALICIOUS=off", "BLOCK_SURVEILLANCE=off", "BLOCK_ADS=off", "DNS_UPDATE_PERIOD=0",
		"VERSION_INFORMATION=off", "VPN_TYPE=wireguard", "HTTPPROXY_PASSWORD=k", "TZ=Asia/Tokyo"} {
		if !slices.Contains(env, want) {
			t.Errorf("%s is missing in %v", want, env)
		}
	}
	seen := map[string]bool{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if seen[k] {
			t.Errorf("%s is set twice", k)
		}
		seen[k] = true
		if strings.HasPrefix(k, "HEALTH_") || strings.HasPrefix(k, "FIREWALL") {
			t.Errorf("%s must stay as gluetun has it", k)
		}
	}
	for k := range spec.GluetunEnv {
		for _, p := range []string{"PUBLICIP", "BLOCK_", "DNS", "DOT", "VERSION", "HEALTH", "UPDATER"} {
			if strings.HasPrefix(k, p) {
				t.Errorf("a silo may set %s", k)
			}
		}
	}
}

func TestEchoHost(t *testing.T) {
	t.Setenv("TIM_STATE", "/srv/tim")
	t.Setenv("TIM_STORAGE", "tank=/tank")
	for in, want := range map[string]string{"": "api.ipify.org", "Ip.Example.org": "ip.example.org",
		"https://ip.example.org/": "", "ip.example.org/x": "", "ip.example.org:443": "", "localhost": "", "10.0.0.1": ""} {
		t.Setenv("TIM_ECHO_HOST", in)
		c, err := LoadConfig()
		if want == "" && err == nil || want != "" && (err != nil || c.EchoHost != want) {
			t.Errorf("%q gave %q, %v", in, c.EchoHost, err)
		}
	}
}

func TestMergeINI(t *testing.T) {
	old := "[BitTorrent]\nSession\\DHTEnabled=true\nSession\\MaxConnections=9\n\n[Preferences]\nWebUI\\Port=1\nGeneral\\Locale=en\nConnection\\ResolvePeerCountries=true\n"
	f := qbitForced("u", `"h"`, "/x")
	got := mergeINI(old, f)
	for _, want := range []string{"Session\\DHTEnabled=false\n", "Session\\MaxConnections=9\n", "WebUI\\Port=8080\n", "General\\Locale=en\n", "[LegalNotice]\nAccepted=true\n", "Connection\\ResolvePeerCountries=false\n", "Connection\\ResolvePeerHostNames=false\n", "Session\\Interface=tun0\n"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("want %q once in\n%s", want, got)
		}
	}
	if strings.Contains(got, "DHTEnabled=true") {
		t.Error("kept old value")
	}
	if mergeINI(got, f) != got {
		t.Error("not stable")
	}
	if len(f["BitTorrent"]) == 0 {
		t.Error("input changed")
	}
}

func TestRedact(t *testing.T) {
	in := "GET https://tracker.org/abcdef0123456789abcdef0123456789/announce?x=1 socks5://me:secret@1.2.3.4:1080 key=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	out := Redact(in)
	for _, bad := range []string{"abcdef0123", "secret", "AAAA", "announce"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q left in %q", bad, out)
		}
	}
	if !strings.Contains(out, "tracker.org") {
		t.Error("host removed")
	}
}

// The home network's own domain must not be added to a silo's lookups. The
// torrent client uses the VPN's network and with it this setting.
func TestNoSearchDomain(t *testing.T) {
	h := &Helper{cfg: Config{Images: map[string]string{}}}
	for _, kind := range []spec.WebExitKind{spec.WebVPN, spec.WebHome} {
		s := &spec.Silo{Slug: "alpha", Web: spec.WebExit{Kind: kind}}
		for name, c := range map[string]m{"vpn": h.vpnConfig(s, "172.18.0.0/16", "/d", "/a", "/r"), "gate": h.gateConfig(s)} {
			if got, _ := c["HostConfig"].(m)["DnsSearch"].([]string); !slices.Equal(got, []string{"."}) {
				t.Errorf("%s, web %s: %v", name, kind, got)
			}
		}
		// Only a web exit that needs it puts the gate on the internet.
		_, direct := h.gateConfig(s)["NetworkingConfig"].(m)["EndpointsConfig"].(m)["tim-alpha-web"]
		if direct != (kind == spec.WebHome) {
			t.Errorf("web %s: on the web network: %v", kind, direct)
		}
	}
}
