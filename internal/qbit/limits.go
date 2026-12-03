package qbit

import (
	"context"
	"errors"
	"net/url"
)

// mostKiB is the highest limit qBittorrent can hold. It takes anything larger as
// "no limit" (measured with 5.2.4).
const mostKiB = 2097151

// limitPrefs are the settings behind two speed limits. The numbers are in bytes
// per second there. The others are the ways around a limit: a timetable that
// switches to other limits, and peers or connections that are not counted (both
// ran at full speed when measured). Counting the overhead is off, as it is by
// default: with it, a low upload limit halves the download.
func limitPrefs(down, up int64) map[string]any {
	return map[string]any{
		"dl_limit": int(min(down, mostKiB) * 1024), "up_limit": int(min(up, mostKiB) * 1024),
		"scheduler_enabled": false, "limit_lan_peers": true, "limit_utp_rate": true, "limit_tcp_overhead": false,
	}
}

// SetLimits makes these the only speed limits, in KiB per second, 0 = none.
// Nothing is written if they are in force already.
func (c *Client) SetLimits(ctx context.Context, down, up int64) error {
	if down < 0 || up < 0 {
		return errors.New("a speed limit must not be negative")
	}
	fix, slow, err := c.limitDrift(ctx, down, up)
	if err != nil {
		return err
	}
	if len(fix) > 0 {
		if err := c.SetPrefs(ctx, fix); err != nil {
			return err
		}
	}
	if slow {
		// After the timetable is off, or it would switch them on again.
		if err := c.post(ctx, "transfer/setSpeedLimitsMode", url.Values{"mode": {"0"}}); err != nil {
			return err
		}
	}
	if len(fix) == 0 && !slow {
		return nil
	}
	if fix, slow, err = c.limitDrift(ctx, down, up); err != nil {
		return err
	}
	if len(fix) > 0 || slow {
		return errors.New("qBittorrent did not accept the speed limits")
	}
	return nil
}

// limitDrift returns the settings that are wrong, and whether the "alternative"
// limits are in use. Those replace the normal ones.
func (c *Client) limitDrift(ctx context.Context, down, up int64) (map[string]any, bool, error) {
	p, err := c.Prefs(ctx)
	if err != nil {
		return nil, false, err
	}
	var mode int
	if err := c.get(ctx, "transfer/speedLimitsMode", nil, &mode); err != nil {
		return nil, false, err
	}
	fix := map[string]any{}
	for k, want := range limitPrefs(down, up) {
		got, known := p[k]
		// Another version may not have all of them, but the two limits must exist.
		if (known || k == "dl_limit" || k == "up_limit") && !same(want, got) {
			fix[k] = want
		}
	}
	return fix, mode != 0, nil
}

// Limits returns the normal limits in KiB per second, 0 = none.
func (c *Client) Limits(ctx context.Context) (down, up int64, err error) {
	p, err := c.Prefs(ctx)
	if err != nil {
		return 0, 0, err
	}
	d, okD := p["dl_limit"].(float64)
	u, okU := p["up_limit"].(float64)
	if !okD || !okU {
		return 0, 0, errors.New("qBittorrent did not tell its speed limits")
	}
	return int64(d) / 1024, int64(u) / 1024, nil
}
