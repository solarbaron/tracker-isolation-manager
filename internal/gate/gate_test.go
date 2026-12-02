package gate

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"tim/internal/spec"
)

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
