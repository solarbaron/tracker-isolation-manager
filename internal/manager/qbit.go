package manager

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

// QbitClient is what the manager needs from a qBittorrent client. It is called
// from one goroutine at a time.
type QbitClient interface {
	List(ctx context.Context) ([]core.Torrent, error)
	// Trackers returns the tracker addresses of one torrent.
	Trackers(ctx context.Context, hash string) ([]string, error)
	Prefs(ctx context.Context) (map[string]any, error)
	SetPrefs(ctx context.Context, p map[string]any) error
	Pause(ctx context.Context, hashes []string) error
	SetPort(ctx context.Context, port int) error
	// SetLimits makes these the only speed limits, in KiB per second, 0 = none.
	// Calling it again when nothing changed writes nothing.
	SetLimits(ctx context.Context, down, up int64) error
	Transfer(ctx context.Context) (Transfer, error)
}

// Transfer holds totals from sync/maindata's server_state.
type Transfer struct {
	DownSpeed int64
	UpSpeed   int64
	Ratio     float64 // global_ratio, all-time
	FreeSpace int64   // free_space_on_disk; negative = not known
}

// forcedPrefs mirror helper.qbitForced, in the names of the Web API.
func forcedPrefs() map[string]any {
	return map[string]any{
		"dht": false, "pex": false, "lsd": false, "upnp": false,
		"current_network_interface": "tun0", "current_interface_address": "",
		"proxy_type": "None", "anonymous_mode": false, "i2p_enabled": false,
		"announce_ip": "", "merge_trackers": false, "enable_embedded_tracker": false,
		"add_trackers_enabled": false, "add_trackers_from_url_enabled": false,
		"reannounce_when_address_changed": false,
		"autorun_enabled":                 false, "autorun_program": "",
		"autorun_on_torrent_added_enabled": false, "autorun_on_torrent_added_program": "",
		"rss_processing_enabled": false, "rss_auto_downloading_enabled": false,
		"temp_path_enabled": false, "random_port": false, "dyndns_enabled": false,
		"web_ui_upnp": false, "bypass_local_auth": false, "bypass_auth_subnet_whitelist_enabled": false,
	}
}

// critical settings must be present and right. The others are skipped if this
// version of qBittorrent does not know them.
var critical = []string{"dht", "pex", "lsd", "upnp", "current_network_interface", "proxy_type", "announce_ip"}

// wrongPrefs lists the forced settings that differ.
func wrongPrefs(forced, cur map[string]any) []string {
	var out []string
	for k, want := range forced {
		got, ok := cur[k]
		if !ok && !slices.Contains(critical, k) {
			continue
		}
		if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func paused(t *core.Torrent) bool {
	return strings.HasPrefix(t.State, "stopped") || strings.HasPrefix(t.State, "paused")
}

// downloading also covers stalled and queued downloads: they continue by
// themselves.
func downloading(t *core.Torrent) bool {
	return t.Progress < 1 && !paused(t) && t.State != "error" && t.State != "missingFiles"
}

// OwesSeed reports whether deleting the torrent would break the silo's rules.
// Every rule that is set must be met. Some trackers accept either one; asking
// for both errs towards keeping the torrent.
func OwesSeed(r core.Rules, t core.Torrent) bool {
	if t.Progress <= 0 || r.MinSeedHours <= 0 && r.MinRatio <= 0 {
		return false
	}
	if r.MinSeedHours > 0 && (t.Progress < 1 || t.SeedTime < int64(r.MinSeedHours)*3600) {
		return true
	}
	// qBittorrent says -1 for "no limit": uploaded something, downloaded nothing.
	return r.MinRatio > 0 && t.Ratio >= 0 && t.Ratio < r.MinRatio
}

// foreignTracker names the host of the first tracker that is not the silo's.
// Never the full address: it holds the passkey.
func foreignTracker(trackers, domains []string) (string, bool) {
	for _, raw := range trackers {
		raw = strings.TrimSpace(raw)
		// qBittorrent lists DHT, PeX and LSD as if they were trackers.
		if raw == "" || strings.HasPrefix(raw, "** [") {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "an unreadable address", true
		}
		if !spec.HostAllowed(u.Hostname(), domains) {
			return u.Hostname(), true
		}
	}
	return "", false
}

// maintain is the part of a cycle that needs qBittorrent: forced settings, the
// speed limits, the tracker audit, the forwarded port, free space and numbers.
// The settings and the audit are safety checks; their outcome is the check
// "settings". The others only warn.
func (a *silo) maintain(ctx context.Context, s *core.Silo, q QbitClient) core.Check {
	ctx, cancel := context.WithTimeout(ctx, a.m.o.MaintainMax)
	defer cancel()
	bad := func(d string, err error) core.Check {
		if err != nil {
			d += ": " + helper.Redact(err.Error())
		}
		return core.Check{Name: "settings", Detail: d + ".", At: time.Now()}
	}
	prefs, err := q.Prefs(ctx)
	if err != nil {
		return bad("qBittorrent's settings could not be read", err)
	}
	forced := a.m.o.ForcedPrefs()
	if wrong := wrongPrefs(forced, prefs); len(wrong) > 0 {
		fix := map[string]any{}
		for _, k := range wrong {
			fix[k] = forced[k]
		}
		if err := q.SetPrefs(ctx, fix); err != nil {
			return bad("qBittorrent's settings could not be put right", err)
		}
		if prefs, err = q.Prefs(ctx); err != nil {
			return bad("qBittorrent's settings could not be read", err)
		}
		if still := wrongPrefs(forced, prefs); len(still) > 0 {
			return bad("qBittorrent does not keep these settings: "+strings.Join(still, ", "), nil)
		}
		a.m.event(a.slug, "warn", "Some qBittorrent settings were put back to their safe values: "+strings.Join(wrong, ", ")+".")
	}

	a.setLimits(ctx, s)

	list, err := q.List(ctx)
	if err != nil {
		return bad("the torrents could not be listed", err)
	}
	if err := a.audit(ctx, s, q, list); err != nil {
		return bad("the trackers of the torrents could not be checked", err)
	}

	a.syncPort(ctx, s, q, prefs)
	tr, err := q.Transfer(ctx)
	if err != nil {
		a.m.event(a.slug, "warn", "The free space could not be read.")
	} else {
		a.numbers(s, tr)
		a.freeSpace(ctx, s, q, list)
	}
	a.mu.Lock()
	a.st.Torrents = len(list)
	a.mu.Unlock()
	return core.Check{Name: "settings", OK: true, Detail: "qBittorrent's settings and trackers are as they should be.", At: time.Now()}
}

// audit pauses torrents that list a tracker of someone else.
func (a *silo) audit(ctx context.Context, s *core.Silo, q QbitClient, list []core.Torrent) error {
	known := map[string]bool{}
	for i := range list {
		t := &list[i]
		a.alive()
		trs, err := q.Trackers(ctx, t.Hash)
		if err != nil {
			// It may have been deleted a moment ago.
			again, lerr := q.List(ctx)
			if lerr != nil {
				return lerr
			}
			if slices.ContainsFunc(again, func(x core.Torrent) bool { return x.Hash == t.Hash }) {
				return err
			}
			continue
		}
		host, foreign := foreignTracker(trs, s.Spec.Domains)
		if !foreign {
			continue
		}
		known[t.Hash] = true
		if paused(t) && a.foreign[t.Hash] {
			continue // already dealt with, still paused
		}
		if !paused(t) {
			if err := q.Pause(ctx, []string{t.Hash}); err != nil {
				return err
			}
		}
		a.m.event(a.slug, "alarm", fmt.Sprintf("The torrent %q lists a tracker that does not belong to this silo (%s). It is paused.", t.Name, host))
	}
	a.foreign = known
	return nil
}

func (a *silo) syncPort(ctx context.Context, s *core.Silo, q QbitClient, prefs map[string]any) {
	port, err := a.m.forwardedPort(ctx, &s.Spec)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		a.m.event(a.slug, "warn", "The forwarded port could not be read.")
		return
	}
	a.mu.Lock()
	a.st.Port = port
	a.mu.Unlock()
	if port == 0 || fmt.Sprint(prefs["listen_port"]) == fmt.Sprint(port) {
		return
	}
	if err := q.SetPort(ctx, port); err != nil {
		a.m.event(a.slug, "warn", "qBittorrent did not take the forwarded port.")
		return
	}
	a.m.event(a.slug, "info", fmt.Sprintf("qBittorrent now uses the forwarded port %d.", port))
}

func (a *silo) numbers(s *core.Silo, tr Transfer) {
	if tr.FreeSpace >= 0 && len(s.Spec.Storage) > 0 {
		a.m.mu.Lock()
		a.m.free[s.Spec.Storage[0]] = freeValue{tr.FreeSpace, time.Now()}
		a.m.mu.Unlock()
	}
	free := a.m.freeOf(s.Spec.Storage)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.DownSpeed, a.st.UpSpeed, a.st.Ratio, a.st.FreeSpace = tr.DownSpeed, tr.UpSpeed, tr.Ratio, free
}

// freeOf returns what is known about storage places. qBittorrent only reports
// the place it saves to, so the others come from silos that save there.
func (m *Manager) freeOf(names []string) map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int64{}
	for _, n := range names {
		if f, ok := m.free[n]; ok && time.Since(f.at) < 15*time.Minute {
			out[n] = f.bytes
		}
	}
	return out
}

// freeSpace pauses downloads on storage that is nearly full. They are not
// resumed by themselves: the person decides what to delete.
func (a *silo) freeSpace(ctx context.Context, s *core.Silo, q QbitClient, list []core.Torrent) {
	if len(s.Spec.Storage) == 0 {
		return
	}
	set := a.m.settings(ctx)
	free := a.m.freeOf(s.Spec.Storage)
	var roots map[string]string
	if c, err := a.m.config(ctx); err == nil {
		roots = c.Storage
	}
	for _, name := range slices.Sorted(maps.Keys(free)) {
		limit := set.minFree(name, a.m.o.DefaultMinFreeGB)
		if free[name] >= limit {
			continue
		}
		var hs []string
		for i := range list {
			if t := &list[i]; downloading(t) && storageOf(t.SavePath, s, roots) == name {
				hs = append(hs, t.Hash)
			}
		}
		if len(hs) == 0 {
			continue
		}
		if err := q.Pause(ctx, hs); err != nil {
			a.m.event(a.slug, "alarm", "Storage "+name+" is nearly full, and the downloads could not be paused.")
			continue
		}
		a.m.event(a.slug, "warn", fmt.Sprintf("Storage %s has less than %d GB free. Downloads to it are paused.", name, limit>>30))
	}
}

func storageOf(savePath string, s *core.Silo, roots map[string]string) string {
	for _, n := range s.Spec.Storage {
		if r := roots[n]; r != "" && strings.HasPrefix(savePath+"/", helper.SiloDir(r, s.Spec.Slug)+"/") {
			return n
		}
	}
	return s.Spec.Storage[0]
}
