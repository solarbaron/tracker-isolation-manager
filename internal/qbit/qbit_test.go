package qbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const hash = "0123456789abcdef0123456789abcdef01234567"

// fake answers like qBittorrent. Sessions can be ended to test logging in again.
type fake struct {
	mu      sync.Mutex
	logins  int
	sid     string
	status  int // of a good login
	badPass bool
	prefs   map[string]any
	last    *http.Request
	body    string
	form    map[string]string
	files   []string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last = r
	if r.Header.Get("Origin") != "" || r.Header.Get("Referer") != "" {
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/api/v2/auth/login" {
		f.logins++
		if f.badPass || r.FormValue("username") != "u" || r.FormValue("password") != "p&=w" {
			w.WriteHeader(401)
			return
		}
		f.sid = fmt.Sprintf("s%d+/=", f.logins)
		w.Header().Add("Set-Cookie", "QBT_SID_8080="+f.sid+"; HttpOnly; path=/")
		w.WriteHeader(f.status)
		if f.status == 200 {
			io.WriteString(w, "Ok.")
		}
		return
	}
	if f.sid == "" || r.Header.Get("Cookie") != "QBT_SID_8080="+f.sid {
		w.WriteHeader(403)
		return
	}
	f.form, f.files = map[string]string{}, nil
	if r.Method == "POST" {
		r.ParseMultipartForm(1 << 20)
		for k, v := range r.PostForm {
			f.form[k] = v[0]
		}
		if r.MultipartForm != nil {
			for _, l := range r.MultipartForm.File {
				for _, h := range l {
					f.files = append(f.files, h.Filename)
				}
			}
		}
	}
	switch strings.TrimPrefix(r.URL.Path, "/api/v2/") {
	case "app/version":
		io.WriteString(w, "v5.2.4")
	case "torrents/info":
		io.WriteString(w, `[{"hash":"`+hash+`","name":"n","state":"stoppedUP","seeding_time":60,"private":true}]`)
	case "torrents/trackers":
		io.WriteString(w, `[{"url":"** [DHT] **"},{"url":"** [PeX] **"},{"url":"** [LSD] **"},{"url":"** [DHT] ** https://x.example/"},{"url":"https://t.example/k/announce","status":2,"tier":0}]`)
	case "app/preferences":
		json.NewEncoder(w).Encode(f.prefs)
	case "app/setPreferences":
		var m map[string]any
		json.Unmarshal([]byte(f.form["json"]), &m)
		for k, v := range m {
			f.prefs[k] = v
		}
	case "torrents/start", "torrents/stop", "torrents/delete", "torrents/recheck", "torrents/add":
	case "redirect":
		http.Redirect(w, r, "https://elsewhere.example/", 302)
	default:
		w.WriteHeader(404)
	}
}

func setup(t *testing.T) (*fake, *Client) {
	f := &fake{status: 204, prefs: map[string]any{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, New(s.URL+"/", "u", "p&=w", nil)
}

func TestLogin(t *testing.T) {
	ctx := context.Background()
	for _, st := range []int{200, 204} {
		f, c := setup(t)
		f.status = st
		if v, err := c.Version(ctx); err != nil || v != "v5.2.4" {
			t.Fatal(v, err)
		}
		if f.logins != 1 {
			t.Fatal("logins", f.logins)
		}
		f.sid = "ended"
		if err := c.Pause(ctx, hash); err != nil {
			t.Fatal(err)
		}
		if f.logins != 2 || f.form["hashes"] != hash {
			t.Fatal("did not log in again and repeat the body", f.logins, f.form)
		}
	}
}

func TestLoginOnceForMany(t *testing.T) {
	f, c := setup(t)
	var wg sync.WaitGroup
	var bad atomic.Int32
	for range 30 {
		wg.Go(func() {
			if _, err := c.List(context.Background()); err != nil {
				bad.Add(1)
			}
		})
	}
	wg.Wait()
	if bad.Load() != 0 || f.logins != 1 {
		t.Fatal(bad.Load(), f.logins)
	}
}

func TestWrongPasswordIsNotHammered(t *testing.T) {
	f, c := setup(t)
	f.badPass = true
	for range 5 {
		_, err := c.List(context.Background())
		if !errors.Is(err, ErrLogin) || strings.Contains(err.Error(), "p&=w") {
			t.Fatal(err)
		}
	}
	if f.logins != 1 {
		t.Fatal("logins", f.logins)
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	_, c := setup(t)
	c.lock <- struct{}{}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if _, err := c.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestErrorsHideAddresses(t *testing.T) {
	c := New("http://127.0.0.1:1/secretpath", "u", "p", nil)
	_, err := c.List(context.Background())
	if err == nil || strings.Contains(err.Error(), "secretpath") {
		t.Fatal(err)
	}
}

func TestCalls(t *testing.T) {
	ctx := context.Background()
	f, c := setup(t)
	l, err := c.List(ctx)
	if err != nil || len(l) != 1 || !l[0].Stopped() || l[0].SeedingTime != 60 || l[0].Private == nil || !*l[0].Private {
		t.Fatal(l, err)
	}
	tr, err := c.Trackers(ctx, hash)
	if err != nil || len(tr) != 2 || tr[0].URL != "** [DHT] ** https://x.example/" {
		t.Fatal("only the three exact rows may be left out", tr, err)
	}
	for _, x := range []struct {
		want string
		do   func() error
	}{
		{"torrents/stop", func() error { return c.Pause(ctx, hash) }},
		{"torrents/start", func() error { return c.Resume(ctx, hash) }},
		{"torrents/recheck", func() error { return c.Recheck(ctx, hash) }},
		{"torrents/delete", func() error { return c.Delete(ctx, hash, false) }},
	} {
		if err := x.do(); err != nil || f.last.URL.Path != "/api/v2/"+x.want || f.last.Method != "POST" {
			t.Fatal(x.want, f.last.URL.Path, err)
		}
	}
	if f.form["deleteFiles"] != "false" {
		t.Fatal(f.form)
	}
	if err := c.Delete(ctx, hash, true); err != nil || f.form["deleteFiles"] != "true" {
		t.Fatal(f.form, err)
	}
	yes := true
	r := 1.5
	if err := c.Add(ctx, []byte("d1"), AddOptions{SavePath: "/a", Category: "c", Tags: []string{"x", "y"}, Stopped: &yes, RatioLimit: &r}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.form) != "map[category:c ratioLimit:1.5 savepath:/a stopped:true tags:x,y]" || fmt.Sprint(f.files) != "[0.torrent]" {
		t.Fatal(f.form, f.files)
	}
	if r, err := c.Call(ctx, "GET", "redirect", nil); err != nil || r.Code != 302 {
		t.Fatal("must not follow redirects", r, err)
	}
	var se *StatusError
	if err := c.post(ctx, "x/y", nil); !errors.Is(err, ErrNotFound) || errors.As(err, &se) {
		t.Fatal(err)
	}
}

func TestNeverAllTorrents(t *testing.T) {
	ctx := context.Background()
	f, c := setup(t)
	for _, h := range []string{"all", "", hash + "|all", hash[:39], strings.Replace(hash, "0", "g", 1)} {
		if c.Delete(ctx, h, true) == nil || c.Pause(ctx, h) == nil {
			t.Error(h)
		}
	}
	if c.Pause(ctx) == nil || f.logins != 0 {
		t.Error("something was sent")
	}
}

func TestPrefs(t *testing.T) {
	ctx := context.Background()
	f, c := setup(t)
	if n := len(CheckPrefs(Prefs{})); n != len(ForcedPrefs()) {
		t.Fatal("missing settings must count as wrong", n)
	}
	b, _ := json.Marshal(ForcedPrefs())
	json.Unmarshal(b, &f.prefs)
	if d, err := c.EnforcePrefs(ctx); err != nil || len(d) != 0 {
		t.Fatal(d, err)
	}
	// Would download a country list from an outside site.
	f.prefs["resolve_peer_countries"] = true
	if d, err := c.EnforcePrefs(ctx); err != nil || fmt.Sprint(d) != "[resolve_peer_countries]" || f.prefs["resolve_peer_countries"] != false {
		t.Fatal(d, err)
	}
	f.prefs["dht"], f.prefs["current_network_interface"], f.prefs["announce_port"] = true, "eth0", 5
	f.prefs["scan_dirs"] = map[string]any{"/x": 0}
	d, err := c.EnforcePrefs(ctx)
	if err != nil || fmt.Sprint(d) != "[announce_port current_network_interface dht scan_dirs]" {
		t.Fatal(d, err)
	}
	if left := CheckPrefs(f.prefs); len(left) != 0 {
		t.Fatal(left)
	}
	if c.SetPort(ctx, 0) == nil || c.SetPort(ctx, 70000) == nil {
		t.Fatal("bad port")
	}
	if err := c.SetPort(ctx, 5000); err != nil || f.prefs["listen_port"] != float64(5000) {
		t.Fatal(err)
	}
}
