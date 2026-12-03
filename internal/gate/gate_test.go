package gate

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"tim/internal/spec"
)

// No test here may ask a real name server.
func TestMain(m *testing.M) {
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no name server")
	}}
	os.Exit(m.Run())
}

func TestSafeHost(t *testing.T) {
	for h, want := range map[string]bool{
		"tracker.org": true, "8.8.8.8": true, "localhost": false, "tim-a-vpn": false, "127.0.0.1": false,
		"127.1": false, "0x7f.1": false, "10.0.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "x.localhost": false,
		"host.docker.internal": false, "2130706433": false, "0.0.0.0": false, "tracker.org.": true, "": false,
	} {
		if SafeHost(h) != want {
			t.Errorf("SafeHost(%q) = %v", h, !want)
		}
	}
}

func TestPermitAndFailClosed(t *testing.T) {
	dialed := []string{}
	h := &Handler{Key: "k", Allow: func(x string) bool { return spec.HostAllowed(x, []string{"tracker-a.org"}) },
		Dial: func(_ context.Context, _, a string) (net.Conn, error) {
			dialed = append(dialed, a)
			return nil, errors.New("exit down")
		}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	get := func(target, key string) (int, error) {
		pu, _ := url.Parse(srv.URL)
		pu.User = url.UserPassword("x", key)
		c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
		r, err := c.Get(target)
		if err != nil {
			return 0, err
		}
		r.Body.Close()
		return r.StatusCode, nil
	}
	for _, c := range []struct{ url, key string }{
		{"https://tracker-b.org/", "k"}, {"https://tracker-a.org/", "wrong"}, {"https://tracker-a.org:8080/", "k"},
		{"https://127.0.0.1/", "k"}, {"https://tracker-a.org.evil.com/", "k"},
	} {
		if code, err := get(c.url, c.key); err == nil && code == 200 {
			t.Errorf("%v allowed", c)
		}
	}
	if code, _ := get("http://tracker-a.org/", "k"); code != 403 {
		t.Errorf("plain http gave %d", code)
	}
	if len(dialed) != 0 {
		t.Fatalf("dialed %v", dialed)
	}
	if code, err := get("https://tracker-a.org/", "k"); err == nil && code == 200 {
		t.Error("succeeded with exit down")
	}
	if len(dialed) != 1 || dialed[0] != "tracker-a.org:443" {
		t.Errorf("dialed %v", dialed)
	}
}

func TestHomeExitRefusesPrivate(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	web, _, err := Dialers(Config{Web: spec.WebExit{Kind: spec.WebHome}, VPNHost: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := web(context.Background(), "tcp", srv.Listener.Addr().String()); err == nil {
		c.Close()
		t.Fatal("reached a private address")
	}
}

// The gate's keys go to gluetun only, which is never on a public address.
func TestInsideRefusesPublic(t *testing.T) {
	const public = "198.51.100.7"
	for _, c := range []Config{
		{Web: spec.WebExit{Kind: spec.WebVPN}, VPNHost: public},
		{Web: spec.WebExit{Kind: spec.WebVPN}, VPNHost: public, AllowHTTP: true},
		{Web: spec.WebExit{Kind: spec.WebVPN}, VPNHost: "2001:db8::7"},
	} {
		web, vpn, err := Dialers(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []DialFunc{web, vpn} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := d(ctx, "tcp", "tracker-a.org:443")
			cancel()
			if err == nil || !strings.Contains(err.Error(), "public address refused") {
				t.Errorf("%s: %v", c.VPNHost, err)
			}
		}
	}

	// gluetun itself is reached.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := (&http.Request{Header: http.Header{"Authorization": r.Header["Proxy-Authorization"]}}).BasicAuth(); !ok || u != "tim" || p != "k" {
			t.Error("no key")
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	d := connectVia(dialer(time.Second, privateOnly), srv.Listener.Addr().String(), "tim", "k")
	c, err := d(context.Background(), "tcp", "tracker-a.org:443")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

// The relays carry qBittorrent's login and the control key.
func TestRelay(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	for _, x := range []struct {
		target string
		ok     bool
	}{{target.Listener.Addr().String(), true}, {"198.51.100.7:8080", false}} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(l.Addr().String())
		l.Close()
		if err := relay("127.0.0.1", port, x.target); err != nil {
			t.Fatal(err)
		}
		// A refused address is closed at once; one that is tried takes longer.
		hc := &http.Client{Timeout: 3 * time.Second}
		r, err := hc.Get("http://127.0.0.1:" + port + "/")
		var ne net.Error
		if x.ok && (err != nil || r.StatusCode != 204) || !x.ok && (err == nil || errors.As(err, &ne) && ne.Timeout()) {
			t.Errorf("%s: %v", x.target, err)
		}
	}
}

// A search domain added to gluetun's name would ask the home network for it.
func TestNamesAreRooted(t *testing.T) {
	for _, c := range []struct {
		conf Config
		want string
	}{
		{Config{Web: spec.WebExit{Kind: spec.WebVPN}, VPNHost: "vpn.tim.invalid"}, "vpn.tim.invalid."},
		{Config{Web: spec.WebExit{Kind: spec.WebVPN}, VPNHost: "vpn"}, "vpn."},
		{Config{Web: spec.WebExit{Kind: spec.WebHome}, VPNHost: "vpn"}, "tracker-a.org."},
		{Config{Web: spec.WebExit{Kind: spec.WebProxy, ProxyURL: "http://u:p@proxy.example:3128"}, VPNHost: "vpn"}, "proxy.example."},
		{Config{Web: spec.WebExit{Kind: spec.WebProxy, ProxyURL: "socks5://u:p@proxy.example:1080"}, VPNHost: "vpn"}, "proxy.example."},
	} {
		web, _, err := Dialers(c.conf)
		if err != nil {
			t.Fatal(err)
		}
		_, err = web(context.Background(), "tcp", "tracker-a.org:443")
		var de *net.DNSError
		if !errors.As(err, &de) || de.Name != c.want {
			t.Errorf("wanted a lookup of %q: %v", c.want, err)
		}
	}
	for in, want := range map[string]string{"": "", "10.0.0.1": "10.0.0.1", "fd00::1": "fd00::1", "a.b.": "a.b.", "a.b": "a.b."} {
		if rooted(in) != want {
			t.Errorf("rooted(%q) = %q", in, rooted(in))
		}
	}
}
