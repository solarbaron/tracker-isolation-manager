package qbit

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// limiter behaves like qBittorrent 5.2.4 does (see TestRealLimits): limits are
// rounded down to full KiB, at least 1 KiB, and what does not fit is no limit.
type limiter struct {
	fake  *fake
	slow  bool
	calls []string
	deaf  bool // takes new settings and forgets them
}

func (l *limiter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	api := strings.TrimPrefix(r.URL.Path, "/api/v2/")
	switch api {
	case "transfer/speedLimitsMode":
		fmt.Fprint(w, map[bool]int{false: 0, true: 1}[l.slow])
		return
	case "transfer/setSpeedLimitsMode":
		l.calls = append(l.calls, api+" "+r.FormValue("mode"))
		l.slow = r.FormValue("mode") != "0" || l.fake.prefs["scheduler_enabled"] == true
		return
	case "app/setPreferences":
		l.calls = append(l.calls, api)
		if l.deaf {
			return
		}
		before := maps.Clone(l.fake.prefs)
		l.fake.ServeHTTP(w, r)
		for _, k := range []string{"dl_limit", "up_limit"} {
			v, isNum := l.fake.prefs[k].(float64)
			switch {
			case !isNum || v == before[k]:
			case v > 2147483647 || v < 0:
				l.fake.prefs[k] = 0.0
			case v > 0:
				l.fake.prefs[k] = float64(max(int64(v)/1024, 1) * 1024)
			}
		}
		return
	}
	l.fake.ServeHTTP(w, r)
}

func limitSetup(t *testing.T) (*limiter, *Client) {
	l := &limiter{fake: &fake{status: 204, prefs: map[string]any{"dl_limit": 0.0, "up_limit": 0.0,
		"scheduler_enabled": false, "limit_lan_peers": true, "limit_utp_rate": true, "limit_tcp_overhead": false, "dht": false}}}
	s := httptest.NewServer(l)
	t.Cleanup(s.Close)
	return l, New(s.URL, "u", "p&=w", nil)
}

func TestSetLimits(t *testing.T) {
	ctx := context.Background()
	l, c := limitSetup(t)
	set := func(down, up int64) {
		t.Helper()
		l.calls = nil
		if err := c.SetLimits(ctx, down, up); err != nil {
			t.Fatal(err)
		}
		d, u, err := c.Limits(ctx)
		if err != nil || d != min(down, mostKiB) || u != min(up, mostKiB) {
			t.Fatalf("wanted %d %d, got %d %d %v", down, up, d, u, err)
		}
	}
	set(0, 0)
	if len(l.calls) != 0 {
		t.Fatal("wrote without need:", l.calls)
	}
	set(1000, 1)
	if l.fake.prefs["dl_limit"] != 1024000.0 || l.fake.prefs["up_limit"] != 1024.0 {
		t.Fatal("not in bytes:", l.fake.prefs)
	}
	if l.fake.prefs["limit_tcp_overhead"] != false || l.fake.prefs["dht"] != false || len(l.calls) != 1 {
		t.Fatal("changed more than it should:", l.calls, l.fake.prefs)
	}
	set(1000, 1)
	if len(l.calls) != 0 {
		t.Fatal("wrote without need:", l.calls)
	}
	// The largest allowed limit must not turn into no limit.
	set(12_000_000, 12_000_000)
	if l.fake.prefs["dl_limit"] == 0.0 {
		t.Fatal("a very high limit became no limit")
	}
	set(12_000_000, 12_000_000)
	if len(l.calls) != 0 {
		t.Fatal("wrote without need:", l.calls)
	}
	// A limit that was taken away is really gone.
	set(0, 0)
	if l.fake.prefs["dl_limit"] != 0.0 {
		t.Fatal(l.fake.prefs)
	}
	if c.SetLimits(ctx, -1, 0) == nil || c.SetLimits(ctx, 0, -1) == nil {
		t.Fatal("a negative limit was taken")
	}
}

func TestNothingGoesAroundTheLimits(t *testing.T) {
	ctx := context.Background()
	l, c := limitSetup(t)
	for k, bad := range map[string]any{"scheduler_enabled": true, "limit_lan_peers": false, "limit_utp_rate": false, "limit_tcp_overhead": true, "dl_limit": 0.0, "up_limit": 99999744.0} {
		l.fake.prefs[k] = bad
		l.slow = k == "scheduler_enabled" // it switches the other limits on
		if err := c.SetLimits(ctx, 500, 600); err != nil {
			t.Fatal(k, err)
		}
		if p := l.fake.prefs; p["scheduler_enabled"] != false || p["limit_lan_peers"] != true || p["limit_utp_rate"] != true || p["limit_tcp_overhead"] != false ||
			p["dl_limit"] != 512000.0 || p["up_limit"] != 614400.0 || l.slow {
			t.Fatal(k, p, l.slow)
		}
	}
	// The other limits can also be on by themselves.
	l.slow = true
	if err := c.SetLimits(ctx, 500, 600); err != nil || l.slow {
		t.Fatal(err, l.slow)
	}
	// Someone who says yes and does nothing is found out.
	l.deaf = true
	if c.SetLimits(ctx, 1, 1) == nil {
		t.Fatal("not noticed that nothing changed")
	}
}

func TestLimitsOfAnotherVersion(t *testing.T) {
	ctx := context.Background()
	l, c := limitSetup(t)
	delete(l.fake.prefs, "limit_lan_peers")
	l.calls = nil
	if err := c.SetLimits(ctx, 0, 0); err != nil || len(l.calls) != 0 {
		t.Fatal(err, l.calls)
	}
	delete(l.fake.prefs, "dl_limit")
	if _, _, err := c.Limits(ctx); err == nil {
		t.Fatal("made up a limit")
	}
}

// TestRealLimits runs against the real program. It needs Docker and
// TIM_REAL_QBIT=1. The container has no network but loopback and is asked from
// inside, so nothing can leave.
func TestRealLimits(t *testing.T) {
	if os.Getenv("TIM_REAL_QBIT") != "1" {
		t.Skip("set TIM_REAL_QBIT=1")
	}
	c, restart := realQbit(t)
	ctx, stop := context.WithTimeout(context.Background(), 4*time.Minute)
	defer stop()
	for {
		if v, err := c.Version(ctx); err == nil {
			t.Log(v)
			break
		} else if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
	check := func(down, up int64) {
		t.Helper()
		d, u, err := c.Limits(ctx)
		if err != nil || d != down || u != up {
			t.Fatalf("wanted %d %d, got %d %d %v", down, up, d, u, err)
		}
		// What the program really uses, whatever the settings say.
		var now struct {
			Down int64 `json:"dl_rate_limit"`
			Up   int64 `json:"up_rate_limit"`
		}
		if err := c.get(ctx, "transfer/info", nil, &now); err != nil || now.Down != down*1024 || now.Up != up*1024 {
			t.Fatalf("wanted %d %d, in force are %+v %v", down, up, now, err)
		}
	}
	set := func(down, up int64) {
		t.Helper()
		if err := c.SetLimits(ctx, down, up); err != nil {
			t.Fatal(err)
		}
		check(min(down, mostKiB), min(up, mostKiB))
	}
	check(0, 0)
	for _, l := range [][2]int64{{1024, 512}, {1, 1}, {2097151, 2097150}, {2097152, 0}, {12_000_000, 12_000_000}, {0, 0}, {333, 777}} {
		set(l[0], l[1])
	}

	// The alternative limits replace the normal ones, and they stay on when the
	// timetable that switched them on is off again.
	if err := c.post(ctx, "transfer/setSpeedLimitsMode", url.Values{"mode": {"1"}}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPrefs(ctx, Prefs{"dl_limit": 5 << 20}); err != nil {
		t.Fatal(err)
	}
	set(333, 777)
	all := Prefs{"schedule_from_hour": 0, "schedule_from_min": 0, "schedule_to_hour": 23, "schedule_to_min": 59, "scheduler_days": 0,
		"scheduler_enabled": true, "alt_dl_limit": 0, "alt_up_limit": 0, "limit_lan_peers": false, "limit_utp_rate": false}
	if err := c.SetPrefs(ctx, all); err != nil {
		t.Fatal(err)
	}
	for mode := 0; mode == 0; time.Sleep(2 * time.Second) { // it looks once a minute
		if err := c.get(ctx, "transfer/speedLimitsMode", nil, &mode); err != nil {
			t.Fatal("the timetable never switched the limits off: ", err)
		}
	}
	set(333, 777)
	time.Sleep(70 * time.Second)
	check(333, 777)

	// They survive a restart, so a start is slow from its first second.
	time.Sleep(6 * time.Second) // it saves its settings every few seconds
	restart()
	for {
		if _, err := c.Version(ctx); err == nil {
			break
		} else if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
	check(333, 777)
}

// realQbit starts the real program. Requests go through "docker exec curl", so
// the container needs no network.
func realQbit(t *testing.T) (c *Client, restart func()) {
	salt, suffix := make([]byte, 16), make([]byte, 4)
	rand.Read(salt)
	rand.Read(suffix)
	key, err := pbkdf2.Key(sha512.New, "p&=w", salt, 100000, 64)
	if err != nil {
		t.Fatal(err)
	}
	e := base64.StdEncoding.EncodeToString
	dir, name := t.TempDir(), "qlimit-"+hex.EncodeToString(suffix)
	os.WriteFile(filepath.Join(dir, "qBittorrent.conf"), []byte("[LegalNotice]\nAccepted=true\n[Preferences]\nWebUI\\Username=u\nWebUI\\Password_PBKDF2=\"@ByteArray("+e(salt)+":"+e(key)+")\"\nWebUI\\HostHeaderValidation=false\n"), 0o644)
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	run("create", "--name", name, "--network", "none", "-e", "WEBUI_PORT=8080", "linuxserver/qbittorrent:5.2.4")
	run("cp", dir, name+":/config/qBittorrent")
	run("start", name)
	hc := &http.Client{Transport: inside{name}}
	return New("http://127.0.0.1:8080", "u", "p&=w", hc), func() { run("restart", name) }
}

// inside sends requests from inside a container.
type inside struct{ name string }

func (i inside) RoundTrip(r *http.Request) (*http.Response, error) {
	args := []string{"exec", "-i", i.name, "curl", "-s", "-X", r.Method, "-o", "/tmp/out", "-D", "/tmp/head", "-w", "%{http_code}", "--data-binary", "@-"}
	for _, h := range []string{"Content-Type", "Cookie"} {
		if v := r.Header.Get(h); v != "" {
			args = append(args, "-H", h+": "+v)
		}
	}
	cmd := exec.CommandContext(r.Context(), "docker", append(args, r.URL.String())...)
	cmd.Stdin = r.Body
	code, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("curl: %w", err)
	}
	out, err := exec.CommandContext(r.Context(), "docker", "exec", i.name, "sh", "-c", "cat /tmp/out; : >/tmp/out").Output()
	if err != nil {
		return nil, err
	}
	head, _ := exec.CommandContext(r.Context(), "docker", "exec", i.name, "cat", "/tmp/head").Output()
	w := httptest.NewRecorder()
	for _, l := range strings.Split(string(head), "\n") {
		if k, v, found := strings.Cut(strings.TrimSpace(l), ":"); found {
			w.Header().Add(k, strings.TrimSpace(v))
		}
	}
	w.Header().Del("Content-Length")
	var n int
	if json.Unmarshal(code, &n) != nil || n == 0 {
		return nil, fmt.Errorf("curl said %q", code)
	}
	w.WriteHeader(n)
	w.Write(out)
	return w.Result(), nil
}
