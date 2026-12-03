package guard

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tim/internal/qbit"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestRealQbittorrent runs against the real program. It needs Docker and
// TIM_REAL_QBIT=1. Trackers use names ending in .example, which never exist, and
// the container has no working name lookup.
func TestRealQbittorrent(t *testing.T) {
	if os.Getenv("TIM_REAL_QBIT") != "1" {
		t.Skip("set TIM_REAL_QBIT=1")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha512.New, qbitPass, salt, 100000, 64)
	if err != nil {
		t.Fatal(err)
	}
	e := base64.StdEncoding.EncodeToString
	dir := t.TempDir()
	conf := filepath.Join(dir, "qBittorrent.conf")
	os.WriteFile(conf, []byte("[LegalNotice]\nAccepted=true\n[BitTorrent]\nSession\\DefaultSavePath=/tank/silos/alpha/torrents\n[Preferences]\nWebUI\\Username=tim\nWebUI\\Password_PBKDF2=\"@ByteArray("+e(salt)+":"+e(key)+")\"\nWebUI\\HostHeaderValidation=false\nWebUI\\LocalHostAuth=true\n"), 0o644)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	name := "gq-" + hex.EncodeToString(suffix)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	docker(t, "create", "--name", name, "--dns", "127.0.0.1", "-p", "127.0.0.1::8080", "-e", "WEBUI_PORT=8080", "linuxserver/qbittorrent:5.2.4")
	docker(t, "cp", dir, name+":/config/qBittorrent")
	docker(t, "start", name)
	docker(t, "exec", name, "sh", "-c", "mkdir -p /tank/silos/alpha/torrents && chown -R abc /tank")
	base := "http://" + strings.Split(docker(t, "port", name, "8080"), "\n")[0]

	ctx, stop := context.WithTimeout(context.Background(), 3*time.Minute)
	defer stop()
	var c *qbit.Client
	for {
		c = qbit.New(base, "tim", qbitPass, nil)
		v, err := c.Version(ctx)
		if err == nil {
			if v != "v5.2.4" {
				t.Fatal(v)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err, docker(t, "logs", name))
		}
		time.Sleep(time.Second)
	}
	if _, err := qbit.New(base, "tim", "wrong", nil).Version(ctx); err != qbit.ErrLogin {
		t.Error("wrong password:", err)
	}

	t.Run("settings", func(t *testing.T) {
		drift, err := c.EnforcePrefs(ctx)
		if err != nil || !strings.Contains(fmt.Sprint(drift), "dht") {
			t.Fatal(drift, err)
		}
		if err := c.SetPort(ctx, 51234); err != nil {
			t.Fatal(err)
		}
		if err := c.SetPrefs(ctx, map[string]any{"dht": true, "pex": true, "upnp": true, "current_network_interface": "", "proxy_type": "SOCKS5", "autorun_enabled": true,
			"autorun_program": "x", "rss_auto_downloading_enabled": true, "add_trackers_enabled": true, "add_trackers": "udp://x.example:1", "scan_dirs": map[string]any{"/tank/silos/alpha/torrents": 1}}); err != nil {
			t.Fatal(err)
		}
		drift, err = c.EnforcePrefs(ctx)
		if err != nil || len(drift) != 11 {
			t.Fatal(drift, err)
		}
		p, err := c.Prefs(ctx)
		if err != nil || len(qbit.CheckPrefs(p)) != 0 || p["listen_port"] != float64(51234) {
			t.Fatal(qbit.CheckPrefs(p), err)
		}
		if _, err := c.Transfer(ctx); err != nil {
			t.Error(err)
		}
		if _, err := c.Totals(ctx); err != nil {
			t.Error(err)
		}
	})

	l := newLab(t)
	const host = "tracker-a.example"
	l.st.silos["alpha"].Spec.Domains = []string{host}
	var addr atomic.Value
	addr.Store(base)
	g := newServer(l.st, func(string) (string, string, string) { return addr.Load().(string), "tim", qbitPass }, Options{}, time.Now)
	hs := httptest.NewServer(g)
	t.Cleanup(hs.Close)
	l.g, l.url = g, hs.URL
	cookie := l.cookie("alpha")
	call := func(method, api, body string) resp {
		t.Helper()
		ct := ""
		if method == "POST" {
			ct = form
		}
		return l.do(method, "/alpha/api/v2/"+api, ct, cookie, []byte(body))
	}
	add := func(b []byte, fields ...string) resp {
		t.Helper()
		return l.do("POST", "/alpha/api/v2/torrents/add", mtype, cookie, multi(append([]string{file("a.torrent", b)}, fields...)...))
	}
	// Each torrent needs its own name, or it would be the same one.
	torrent := func(name, top string) []byte {
		in := "6:lengthi1e4:name" + s(name) + "12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaa7:privatei1e"
		return []byte("d" + top + "4:infod" + in + "ee")
	}
	tr := func(n string) string { return "https://t." + host + "/PASSKEY123/" + n }

	t.Run("first contact like Sonarr", func(t *testing.T) {
		if r := l.do("GET", "/alpha/api/v2/app/webapiVersion", "", "", nil); r.code != 403 {
			t.Error(r)
		}
		for _, api := range []string{"app/webapiVersion", "app/version", "app/preferences", "torrents/categories", "torrents/info?category=tv", "transfer/info"} {
			if r := call("GET", api, ""); r.code != 200 || r.body == "" || strings.Contains(r.body, "web_ui") {
				t.Error(api, r)
			}
		}
		for _, x := range [][2]string{{"createCategory", "category=tv"}, {"createCategory", "category=tim-cross&savePath=/tank/silos/alpha/torrents/cross"}, {"editCategory", "category=tv&savePath=/tank/silos/alpha/torrents/tv"}, {"createTags", "tags=cross-seed"}} {
			if r := call("POST", "torrents/"+x[0], x[1]); r.code != 200 {
				t.Error(x, r)
			}
		}
		if r := call("GET", "torrents/categories", ""); !strings.Contains(r.body, "/tank/silos/alpha/torrents/cross") {
			t.Error(r)
		}
	})

	// qBittorrent answers before it has finished adding.
	settled := func(hash string) *qbit.Torrent {
		t.Helper()
		for range 50 {
			if x, err := c.Get(ctx, hash); err == nil && !strings.HasPrefix(x.State, "checking") {
				return x
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("the torrent did not show up")
		return nil
	}
	gone := func(hash string) bool {
		for range 50 {
			if _, err := c.Get(ctx, hash); err == qbit.ErrNotFound {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		return false
	}

	var hash string
	t.Run("add a good torrent", func(t *testing.T) {
		r := add(torrent("good", "8:announce"+s(tr("one"))), field("category", "tv"), field("stopped", "True"), field("ratioLimit", "2"), field("foo", "bar"))
		var a struct {
			IDs []string `json:"added_torrent_ids"`
		}
		if r.code != 200 || json.Unmarshal([]byte(r.body), &a) != nil || len(a.IDs) != 1 {
			t.Fatal(r)
		}
		hash = a.IDs[0]
		x := settled(hash)
		if x.Category != "tv" || !x.Stopped() || x.RatioLimit != 2 || x.Private == nil || !*x.Private {
			t.Fatalf("%+v", x)
		}
		if r := add(torrent("good", "8:announce"+s(tr("one")))); r.code != 409 {
			t.Error("the same one again", r)
		}
	})

	t.Run("refused torrents never arrive", func(t *testing.T) {
		for i, top := range []string{
			"8:announce" + s("https://tracker-b.example/PASSKEY123/announce"),
			"8:announce" + s(tr("x")) + "13:announce-listll" + s("https://tracker-b.example/PASSKEY123") + "ee",
			"8:announce" + s(tr("x")) + "8:announce" + s("https://tracker-b.example/"),
			"8:announce" + s("https://"+host+"@tracker-b.example/"),
			"8:announce" + s(tr("x")) + "5:nodesll1:ai1eee",
		} {
			if r := add(torrent(fmt.Sprint("bad", i), top)); r.code != 415 || strings.Contains(r.body, "PASSKEY") {
				t.Error(top, r)
			}
		}
		if r := l.do("POST", "/alpha/api/v2/torrents/add", mtype, cookie, multi(field("urls", "magnet:?xt=urn:btih:"+h1))); r.code != 415 {
			t.Error(r)
		}
		if l, err := c.List(ctx); err != nil || len(l) != 1 {
			t.Error(len(l), err)
		}
		for _, e := range l.st.events {
			if strings.Contains(e.Text, "PASSKEY") {
				t.Error(e)
			}
		}
	})

	// Whatever the guard accepts, qBittorrent must see the same trackers as we do.
	t.Run("both read the same trackers", func(t *testing.T) {
		for i, top := range []string{
			"8:announce0:13:announce-listll" + s(tr("2")) + "ee",
			"13:announce-listll" + s(tr("1")) + s(tr("2")) + "el" + s("udp://"+host+":6969/a") + "ee8:announce" + s(tr("1")),
			"8:announce" + s("https://T."+strings.ToUpper(host)+":8443/PASSKEY/a?b=c&d=%41@x") + "8:url-list0:",
			"8:announce" + s("https://"+host) + "13:announce-listle",
			"9:publisher1:x8:announce" + s(tr("only")) + "8:encoding5:UTF-8",
		} {
			b := torrent(fmt.Sprint("same", i), top)
			want, err := CheckTorrent(b, []string{host})
			if err != nil {
				t.Fatal(top, err)
			}
			if r := add(b, field("stopped", "true")); r.code != 200 || !strings.Contains(r.body, want.InfoHash) {
				t.Fatal(i, r, want.InfoHash)
			}
			settled(want.InfoHash)
			got, err := c.Trackers(ctx, want.InfoHash)
			if err != nil || len(got) == 0 {
				t.Fatal(i, got, err)
			}
			ours := strings.Join(want.Trackers, "\n")
			for _, g := range got {
				if !strings.Contains(ours+"\n", g.URL+"\n") || CheckTrackerURL(g.URL, []string{host}) != nil {
					t.Errorf("%d: qBittorrent sees %q, we see %q", i, g.URL, ours)
				}
			}
			if err := c.Delete(ctx, want.InfoHash, false); err != nil || !gone(want.InfoHash) {
				t.Error("not deleted", err)
			}
		}
	})

	t.Run("list without passkeys", func(t *testing.T) {
		for _, x := range [][2]string{{"torrents/info", "includeTrackers=true&includeFiles=true"}, {"torrents/trackers", "hash=" + hash}, {"torrents/properties", "hash=" + hash}, {"torrents/files", "hash=" + hash}} {
			for _, m := range []string{"GET", "POST"} {
				api, body := x[0], x[1]
				if m == "GET" {
					api, body = api+"?"+body, ""
				}
				r := call(m, api, body)
				if r.code != 200 || strings.Contains(r.body, "PASSKEY") || len(r.body) < 10 {
					t.Error(m, api, r)
				}
				if x[0] == "torrents/trackers" && (!strings.Contains(r.body, "https://t."+host+"/") || strings.Contains(r.body, "DHT")) {
					t.Error(r.body)
				}
			}
		}
	})

	t.Run("change and delete", func(t *testing.T) {
		for _, x := range []string{"stop", "pause", "setShareLimits&ratioLimit=1&seedingTimeLimit=60", "setForceStart&value=False", "addTags&tags=cross-seed", "setCategory&category=tim-cross", "recheck", "start", "stop"} {
			api, more, _ := strings.Cut(x, "&")
			if r := call("POST", "torrents/"+api, "hashes="+hash+"&"+more); r.code != 200 {
				t.Error(api, r)
			}
		}
		x, err := c.Get(ctx, hash)
		if err != nil || x.RatioLimit != 1 || x.SeedTimeLimit != 60 || x.Category != "tim-cross" || x.Tags != "cross-seed" {
			t.Errorf("%+v %v", x, err)
		}
		if r := call("POST", "torrents/addTrackers", "hash="+hash+"&urls="+url.QueryEscape("https://tracker-b.example/")); r.code != 404 {
			t.Error(r)
		}
		if tr, err := c.Trackers(ctx, hash); err != nil || len(tr) != 1 {
			t.Error(len(tr), err)
		}
		if r := call("POST", "app/setPreferences", `json={"dht":true}`); r.code != 409 {
			t.Error(r)
		}
		if p, err := c.Prefs(ctx); err != nil || len(qbit.CheckPrefs(p)) != 0 {
			t.Error(err)
		}
		if r := call("POST", "torrents/delete", "hashes=all&deleteFiles=true"); r.code != 400 {
			t.Error(r)
		}
		// Sonarr leaves out deleteFiles to keep the files.
		if r := call("POST", "torrents/delete", "hashes="+hash); r.code != 200 {
			t.Error(r)
		}
		if l, err := c.List(ctx); !gone(hash) || err != nil || len(l) != 0 {
			t.Error("still there", len(l), err)
		}
	})

	t.Run("works again after a restart", func(t *testing.T) {
		docker(t, "restart", name)
		// Docker may hand out another port.
		addr.Store("http://" + strings.Split(docker(t, "port", name, "8080"), "\n")[0])
		for range 60 {
			if r := call("GET", "app/version", ""); r.code == 200 {
				if !bytes.Equal([]byte(r.body), []byte("v5.2.4")) {
					t.Error(r.body)
				}
				return
			}
			time.Sleep(time.Second)
		}
		t.Error("no answer after the restart")
	})
}
