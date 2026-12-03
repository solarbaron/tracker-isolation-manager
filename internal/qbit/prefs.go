package qbit

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"sort"
)

// Prefs are qBittorrent's settings by name. Some values are secrets.
type Prefs = map[string]any

func (c *Client) Prefs(ctx context.Context) (Prefs, error) {
	var p Prefs
	err := c.get(ctx, "app/preferences", nil, &p)
	return p, err
}

// SetPrefs changes only the settings named in p.
func (c *Client) SetPrefs(ctx context.Context, p map[string]any) error {
	b, err := json.Marshal(p)
	if err != nil {
		return errors.New("the settings could not be written")
	}
	return c.post(ctx, "app/setPreferences", url.Values{"json": {string(b)}})
}

// SetPort sets the port other people connect to.
func (c *Client) SetPort(ctx context.Context, port int) error {
	if port < 1 || port > 65535 {
		return errors.New("the port is not valid")
	}
	return c.SetPrefs(ctx, map[string]any{"listen_port": port, "random_port": false, "upnp": false})
}

// ForcedPrefs are the settings every silo must have. A fresh map each time.
func ForcedPrefs() map[string]any {
	return map[string]any{
		// Peers may only come from the tracker.
		"dht": false, "pex": false, "lsd": false,
		// Only the VPN. qBittorrent keeps the name even while tun0 is away.
		"current_network_interface": "tun0", "current_interface_address": "",
		"upnp": false, "random_port": false, "web_ui_upnp": false, "i2p_enabled": false,
		"proxy_type": "None", "proxy_bittorrent": false, "proxy_peer_connections": false, "proxy_rss": false, "proxy_misc": false,
		// Must not tell trackers another address, or announce by itself.
		"announce_ip": "", "announce_port": 0, "reannounce_when_address_changed": false,
		// Must look like a normal client.
		"anonymous_mode": false,
		// Nothing but the guard may add torrents or trackers.
		"add_trackers_enabled": false, "add_trackers": "", "add_trackers_from_url_enabled": false, "add_trackers_url": "", "merge_trackers": false,
		"rss_processing_enabled": false, "rss_auto_downloading_enabled": false, "scan_dirs": map[string]any{},
		// Nothing may be run, mailed or served.
		"autorun_enabled": false, "autorun_program": "", "autorun_on_torrent_added_enabled": false, "autorun_on_torrent_added_program": "",
		"mail_notification_enabled": false, "dyndns_enabled": false, "enable_embedded_tracker": false, "embedded_tracker_port_forwarding": false,
		// No side doors into the web API.
		"bypass_local_auth": false, "bypass_auth_subnet_whitelist_enabled": false, "alternative_webui_enabled": false,
		// Trackers: no look-alike names, no addresses inside this machine, real certificates.
		"idn_support_enabled": false, "ssrf_mitigation": true, "validate_https_tracker_certificate": true, "ignore_ssl_errors": false,
		// No name lookups for every peer, and no download of a country list.
		"resolve_peer_host_names": false, "resolve_peer_countries": false,
	}
}

// CheckPrefs names the forced settings that are different or missing.
func CheckPrefs(p Prefs) []string {
	var bad []string
	for k, want := range ForcedPrefs() {
		if got, ok := p[k]; !ok || !same(want, got) {
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	return bad
}

// EnforcePrefs writes back what drifted, looks again, and fails if anything is
// still wrong. It returns what had drifted.
func (c *Client) EnforcePrefs(ctx context.Context) ([]string, error) {
	p, err := c.Prefs(ctx)
	if err != nil {
		return nil, err
	}
	bad := CheckPrefs(p)
	if len(bad) == 0 {
		return nil, nil
	}
	all, fix := ForcedPrefs(), map[string]any{}
	for _, k := range bad {
		fix[k] = all[k]
	}
	if err := c.SetPrefs(ctx, fix); err != nil {
		return bad, err
	}
	if p, err = c.Prefs(ctx); err != nil {
		return bad, err
	}
	if left := CheckPrefs(p); len(left) > 0 {
		return bad, errors.New("qBittorrent did not accept the setting " + left[0])
	}
	return bad, nil
}

func same(want, got any) bool {
	switch w := want.(type) {
	case int:
		switch g := got.(type) {
		case float64:
			return g == float64(w)
		case int:
			return g == w
		}
		return false
	case map[string]any:
		g, ok := got.(map[string]any)
		return ok && len(g) == len(w) && (len(w) == 0 || reflect.DeepEqual(w, g))
	}
	return reflect.DeepEqual(want, got)
}
