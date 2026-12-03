package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"tim/internal/arr"
	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

func TestCreate(t *testing.T) {
	w := newWorld(t)
	out := w.want(200, "POST", "/api/silos", input("alpha", " A.Example.org. ", "a.example.org", "b.example.org"))
	x := w.get("alpha")
	keys := []string{x.Spec.GateKey, x.Spec.CtrlKey, x.Spec.QbitPass, x.ArrPass, x.ProxyPass, x.Cross.APIKey}
	seen := map[string]bool{}
	for _, k := range keys {
		if !regexp.MustCompile(`^[A-Za-z0-9]{40}$`).MatchString(k) || seen[k] {
			t.Errorf("bad or repeated key %q", k)
		}
		seen[k] = true
	}
	if err := x.Spec.Validate(); err != nil {
		t.Error(err)
	}
	if !slices.Equal(x.Spec.Domains, []string{"a.example.org", "b.example.org"}) || x.Enabled || x.Spec.AllowHTTP {
		t.Errorf("%+v", x)
	}
	s := out["silo"].(dict)
	if s["vpn"].(dict)["WIREGUARD_PRIVATE_KEY"] != "" || s["has_vpn"].(dict)["WIREGUARD_PRIVATE_KEY"] != true || s["vpn"].(dict)["WIREGUARD_ENDPOINT_IP"] != "198.51.100.7" {
		t.Error(s)
	}
	w.want(409, "POST", "/api/silos", input("alpha", "c.example.org"))
	for _, bad := range []string{"", "A", "general", "x-probe", "-a", "a/b", "../x"} {
		w.want(400, "POST", "/api/silos", input(bad, "d.example.org"))
	}
	e := input("beta", "d.example.org")
	e["storage"] = []string{"nowhere"}
	w.want(400, "POST", "/api/silos", e)
	e = input("beta", "d.example.org")
	e["vpn"].(dict)["WIREGUARD_ENDPOINT_IP"] = "192.168.1.1"
	w.want(400, "POST", "/api/silos", e)
	if len(w.st.silos) != 1 {
		t.Errorf("%d silos", len(w.st.silos))
	}
}

func TestRandomKey(t *testing.T) {
	count := map[rune]int{}
	for range 500 {
		for _, c := range randomKey(40) {
			count[c]++
		}
	}
	if len(count) != 62 {
		t.Errorf("%d different letters", len(count))
	}
	for c, n := range count { // about 322 each
		if n < 220 || n > 440 {
			t.Errorf("%c came %d times", c, n)
		}
	}
}

func TestRulesBetweenSilos(t *testing.T) {
	change := func(d dict, f func(d, vpn, web dict)) dict {
		f(d, d["vpn"].(dict), d["web"].(dict))
		return d
	}
	first := change(input("alpha", "tracker.example.org"), func(d, vpn, web dict) {
		web["kind"], web["proxy_url"] = "proxy", "socks5://user:pass@Proxy.example.net:1080"
	})
	home := change(input("homely", "home.example.org"), func(d, vpn, web dict) { web["kind"] = "home" })
	ovpn := change(input("opera", "opera.example.org"), func(d, vpn, web dict) {
		clear(vpn)
		maps.Copy(vpn, dict{"VPN_TYPE": "openvpn", "VPN_SERVICE_PROVIDER": "acme", "OPENVPN_USER": "u1", "OPENVPN_PASSWORD": "p1", "SERVER_COUNTRIES": "Norway"})
	})
	for _, c := range []struct {
		name   string
		domain string
		f      func(d, vpn, web dict)
		status int
	}{
		{"nothing shared", "other.example.org", func(d, vpn, web dict) {}, 200},
		{"same domain", "tracker.example.org", func(d, vpn, web dict) {}, 409},
		{"same domain, other spelling", "TRACKER.example.org.", func(d, vpn, web dict) {}, 409},
		{"subdomain of the other", "cdn.tracker.example.org", func(d, vpn, web dict) {}, 409},
		{"parent of the other", "example.org", func(d, vpn, web dict) {}, 409},
		{"looks alike only", "mytracker.example.org", func(d, vpn, web dict) {}, 200},
		{"second home exit", "z.example.net", func(d, vpn, web dict) { web["kind"] = "home" }, 409},
		{"same proxy", "z.example.net", func(d, vpn, web dict) {
			web["kind"], web["proxy_url"] = "proxy", "socks5://user:pass@proxy.example.net:1080"
		}, 409},
		{"same proxy, other scheme and slash", "z.example.net", func(d, vpn, web dict) {
			web["kind"], web["proxy_url"] = "proxy", "http://user:pass@PROXY.example.net:1080/"
		}, 409},
		{"other login at the same seller", "z.example.net", func(d, vpn, web dict) {
			web["kind"], web["proxy_url"] = "proxy", "socks5://user2:pass@proxy.example.net:1080"
		}, 200},
		{"same VPN key and server", "z.example.net", func(d, vpn, web dict) { vpn["WIREGUARD_PRIVATE_KEY"] = "key-of-alpha" }, 409},
		{"same VPN key and server, extra choice", "z.example.net", func(d, vpn, web dict) {
			vpn["WIREGUARD_PRIVATE_KEY"], vpn["SERVER_CITIES"] = "key-of-alpha", "Oslo"
		}, 409},
		{"same VPN key, other server", "z.example.net", func(d, vpn, web dict) {
			vpn["WIREGUARD_PRIVATE_KEY"], vpn["WIREGUARD_ENDPOINT_IP"] = "key-of-alpha", "198.51.100.8"
		}, 200},
		{"same OpenVPN login and place", "z.example.net", func(d, vpn, web dict) {
			clear(vpn)
			maps.Copy(vpn, dict{"VPN_TYPE": "openvpn", "VPN_SERVICE_PROVIDER": "acme", "OPENVPN_USER": "u1", "OPENVPN_PASSWORD": "p2", "SERVER_COUNTRIES": "norway "})
		}, 409},
		{"same OpenVPN login, other place", "z.example.net", func(d, vpn, web dict) {
			clear(vpn)
			maps.Copy(vpn, dict{"VPN_TYPE": "openvpn", "VPN_SERVICE_PROVIDER": "acme", "OPENVPN_USER": "u1", "OPENVPN_PASSWORD": "p1", "SERVER_COUNTRIES": "Sweden"})
		}, 200},
	} {
		w := newWorld(t)
		for _, d := range []dict{first, home, ovpn} {
			w.want(200, "POST", "/api/silos", d)
		}
		next := change(input("beta", c.domain), c.f)
		rec := w.do("POST", "/api/silos", next)
		if rec.Code != c.status {
			t.Errorf("create, %s: %d %s", c.name, rec.Code, rec.Body)
		}
		for _, secret := range []string{"key-of-alpha", "pass@", "user:", "u1", "p1"} {
			if rec.Code != 200 && strings.Contains(rec.Body.String(), secret) {
				t.Errorf("%s: the error shows a secret: %s", c.name, rec.Body)
			}
		}
		// The same rule must hold for a silo that exists already.
		w = newWorld(t)
		for _, d := range []dict{first, home, ovpn, input("beta", "start.example.com")} {
			w.want(200, "POST", "/api/silos", d)
		}
		before := w.get("beta")
		rec = w.do("PUT", "/api/silos/beta", next)
		if rec.Code != c.status {
			t.Errorf("change, %s: %d %s", c.name, rec.Code, rec.Body)
		}
		if rec.Code != 200 && fmt.Sprint(w.get("beta").Spec) != fmt.Sprint(before.Spec) {
			t.Errorf("change, %s: saved although refused", c.name)
		}
		if (rec.Code == 200) != w.man.called("apply beta") {
			t.Errorf("change, %s: wrong apply", c.name)
		}
	}
}

// A number of Prowlarr is never given to a second silo.
func TestNumberOfAnotherSilo(t *testing.T) {
	w := newWorld(t)
	put := func(status int, slug string, body dict) {
		t.Helper()
		e := w.want(status, "PUT", "/api/silos/"+slug, body)
		if status == 409 && e["error"] != `The silo "Silo alpha" already has number 1 in Prowlarr. Remove it there first.` {
			t.Error(e)
		}
	}
	in := input("alpha", "a.example.org")
	in["indexers"] = []int{1, 2}
	w.want(200, "POST", "/api/silos", in)
	in = input("beta", "b.example.org")
	in["indexers"] = []int{3, 1}
	w.want(409, "POST", "/api/silos", in)
	in["indexers"] = []int{3}
	w.want(200, "POST", "/api/silos", in)
	put(409, "beta", dict{"indexers": []int{3, 1}})
	if x := w.get("beta"); !slices.Equal(x.Indexers, []int{3}) {
		t.Error(x.Indexers)
	}
	// The way of TIM's own page: first away from one, then to the other.
	put(200, "alpha", dict{"indexers": []int{2}})
	put(200, "beta", dict{"indexers": []int{1, 3}})

	// A database that has one number in two silos already. Other changes are possible,
	// with and without the list, and so is every way to put it right.
	x := w.get("alpha")
	x.Indexers = []int{1, 2}
	w.st.PutSilo(t.Context(), x)
	put(200, "alpha", dict{"name": "Silo alpha"})
	put(200, "beta", dict{"indexers": []int{3, 1}, "name": "B"})
	put(200, "beta", dict{"indexers": []int{4, 3, 1}})
	put(200, "beta", dict{"indexers": []int{3}})
	put(409, "beta", dict{"indexers": []int{3, 1}})
	put(200, "alpha", dict{"indexers": []int{}})
	put(200, "beta", dict{"indexers": []int{3, 1, 2}})
}

func TestSavingOwnSiloAgainIsFine(t *testing.T) {
	w := newWorld(t)
	d := input("alpha", "a.example.org")
	d["web"] = dict{"kind": "home"}
	w.want(200, "POST", "/api/silos", d)
	w.want(200, "PUT", "/api/silos/alpha", d)
}

func TestSecretsAreKept(t *testing.T) {
	w := newWorld(t)
	d := input("alpha", "a.example.org")
	d["web"] = dict{"kind": "proxy", "proxy_url": "socks5://u:p@proxy.example.net:1080", "via_vpn": true}
	d["vpn"].(dict)["WIREGUARD_PRESHARED_KEY"] = "shared-one"
	w.want(200, "POST", "/api/silos", d)
	was := w.get("alpha")
	put := func(status int, body dict) map[string]any {
		t.Helper()
		return w.want(status, "PUT", "/api/silos/alpha", body)
	}

	// "" keeps, left out keeps, a normal setting that is left out goes.
	put(200, dict{"name": "New name", "vpn": dict{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom", "WIREGUARD_PRIVATE_KEY": "", "WIREGUARD_ENDPOINT_IP": "198.51.100.9"},
		"web": dict{"kind": "proxy", "proxy_url": "", "via_vpn": true}})
	x := w.get("alpha")
	if x.Name != "New name" || x.Spec.VPN["WIREGUARD_PRIVATE_KEY"] != "key-of-alpha" || x.Spec.VPN["WIREGUARD_PRESHARED_KEY"] != "shared-one" ||
		x.Spec.VPN["WIREGUARD_ENDPOINT_IP"] != "198.51.100.9" || x.Spec.VPN["WIREGUARD_ENDPOINT_PORT"] != "" || x.Spec.Web.ProxyURL != "socks5://u:p@proxy.example.net:1080" {
		t.Errorf("%+v", x.Spec)
	}
	if x.Spec.GateKey != was.Spec.GateKey || x.ArrPass != was.ArrPass || x.ProxyPass != was.ProxyPass || x.Spec.QbitUser != was.Spec.QbitUser || x.Cross.APIKey != was.Cross.APIKey {
		t.Error("a generated key changed")
	}
	// null removes one secret.
	put(200, dict{"vpn": dict{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom", "WIREGUARD_PRESHARED_KEY": nil}})
	if v := w.get("alpha").Spec.VPN; v["WIREGUARD_PRESHARED_KEY"] != "" || v["WIREGUARD_PRIVATE_KEY"] != "key-of-alpha" {
		t.Error(v)
	}
	// A new value replaces.
	put(200, dict{"vpn": dict{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom", "WIREGUARD_PRIVATE_KEY": "new-key"}})
	if v := w.get("alpha").Spec.VPN["WIREGUARD_PRIVATE_KEY"]; v != "new-key" {
		t.Error(v)
	}
	// Another VPN type must not leave the old key behind.
	put(200, dict{"vpn": dict{"VPN_TYPE": "openvpn", "VPN_SERVICE_PROVIDER": "acme", "OPENVPN_USER": "me", "OPENVPN_PASSWORD": "pw"}})
	if v := w.get("alpha").Spec.VPN; v["WIREGUARD_PRIVATE_KEY"] != "" || v["OPENVPN_USER"] != "me" {
		t.Error(v)
	}
	// Leaving the proxy exit forgets the proxy.
	put(200, dict{"web": dict{"kind": "vpn"}})
	if v := w.get("alpha").Spec.Web; v.ProxyURL != "" || v.ViaVPN {
		t.Error(v)
	}
	put(400, dict{"web": dict{"kind": "proxy"}})
	put(400, dict{"slug": "other"})
	put(400, dict{"vpn": dict{"FIREWALL": "off", "VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom"}})
	put(400, dict{"rules": dict{"vpn_allowed": "maybe"}})
	put(400, dict{"rules": dict{"min_ratio": -1}})
	w.want(404, "PUT", "/api/silos/nobody", dict{})

	put(200, dict{"rules": dict{"min_seed_hours": 72, "last_login": "2026-12-01T00:00:00Z"}})
	put(200, dict{"rules": dict{"last_login": nil}})
	if r := w.get("alpha").Rules; r.MinSeedHours != 72 || r.LastLogin != nil || r.VPNAllowed != "unknown" {
		t.Errorf("%+v", r)
	}
}

func TestPinnedAddressSurvivesSave(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	x := w.get("alpha")
	x.PinnedWebIP, x.Enabled = "198.51.100.77", true
	w.st.PutSilo(t.Context(), x)
	w.want(200, "PUT", "/api/silos/alpha", input("alpha", "b.example.org"))
	if x := w.get("alpha"); x.PinnedWebIP != "198.51.100.77" || !x.Enabled {
		t.Errorf("%+v", x)
	}
}

// Plants secrets everywhere and looks for them in every answer.
func TestNoAnswerShowsSecrets(t *testing.T) {
	const mark = "PLANTEDSECRET"
	n := 0
	planted := []string{}
	secret := func() string {
		n++
		v := fmt.Sprintf("%s%026d", mark, n)
		planted = append(planted, v)
		return v
	}
	w := newWorld(t)
	for _, slug := range []string{"alpha", "beta"} {
		x := newSilo(slug, w.now)
		x.Name = slug
		x.Spec.Domains, x.Spec.Storage = []string{slug + ".example.org"}, []string{"tank"}
		x.Spec.GateKey, x.Spec.CtrlKey, x.Spec.QbitPass = secret(), secret(), secret()
		x.ArrPass, x.ProxyPass, x.Cross.APIKey = secret(), secret(), secret()
		x.Cross.Receive = true
		x.Spec.Web = spec.WebExit{Kind: spec.WebProxy, ProxyURL: "socks5://" + secret() + ":" + secret() + "@" + slug + ".proxy.example.net:1080"}
		x.Spec.VPN = map[string]string{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom"}
		for k := range spec.GluetunEnv {
			if secretVPN(k) && !strings.HasPrefix(k, "OPENVPN_") {
				x.Spec.VPN[k] = secret()
			}
		}
		w.st.PutSilo(t.Context(), x)
		// The same secrets as they might turn up in texts from elsewhere.
		leak := "broken: " + x.Spec.Web.ProxyURL + " " + x.Spec.QbitPass + " " + x.Spec.VPN["WIREGUARD_PRIVATE_KEY"]
		w.man.states[slug] = core.State{Phase: core.Blocked, Reason: leak, Checks: []core.Check{{Name: "web_ip", Detail: leak}}}
		w.man.logs += leak
	}
	w.arr.set = ArrSettings{Prowlarr: ArrServer{"http://prowlarr:9696", secret()}, Apps: []ArrApp{{ID: "a1", Kind: "sonarr", Name: "TV", URL: "http://sonarr:8989", Key: secret()}}}
	w.st.PutSetting(t.Context(), "general_proxy_pass", secret())
	hash := strings.Repeat("a", 40)
	w.tor.list = []core.Torrent{{Hash: hash, Name: "a name", Progress: 1}}
	// Prowlarr, with a login that is not in use and a secret that is filled in.
	w.d.ProwlarrURL, w.d.ProwlarrKey = "http://prowlarr:9696", func() (string, error) { return w.arr.set.Prowlarr.Key, nil }
	w.st.PutSetting(t.Context(), loginKey, pageLogin{User: "tim", Pass: secret()})
	w.arr.state = arr.SetupState{LoginSet: true}
	w.arr.defs = []arr.Definition{{ID: "7", Name: "Seven"}}
	w.arr.fields = []arr.Field{{Name: "key", Type: "text", Secret: true, Value: secret()}, {Name: "pass", Type: "password", Value: secret()}}
	w.arr.trackers = []arr.Tracker{{ID: 7, Name: "Seven", Slug: "alpha"}}
	x := w.get("alpha")
	x.Indexers = []int{7}
	w.st.PutSilo(t.Context(), x)

	typed := secret() // what the person types in for a new tracker
	actions := map[string][]string{
		"/api/silos/{slug}/{action}":                 {"start", "stop", "check", "plugtest", "accept-address", "browser-start", "browser-stop", "nope"},
		"/api/silos/{slug}/torrents/{hash}/{action}": {"pause", "resume", "recheck", "delete", "nope"},
		"/api/silos/{slug}/trackers/{id}/{action}":   {"enable", "disable", "test", "nope"},
	}
	round := func(name string) {
		for _, rt := range w.routes {
			if rt.method == "DELETE" || rt.pattern == "/api/logout" || rt.pattern == "/api/password" {
				continue
			}
			list := actions[rt.pattern]
			if list == nil {
				list = []string{""}
			}
			for _, a := range list {
				p := strings.NewReplacer("{slug}", "alpha", "{hash}", hash, "{action}", a, "{id}", "7").Replace(rt.pattern)
				if rt.pattern == "/api/silos/{slug}/logs" {
					p += "?part=vpn"
				}
				body := any("{}")
				if rt.method == "GET" {
					body = nil
				}
				if rt.pattern == "/api/silos/{slug}/trackers" {
					body = dict{"definition": "7", "name": "Eight", "url": "https://alpha.example.org/", "fields": dict{"pass": typed}}
				}
				rec := w.do(rt.method, p, body)
				text := rec.Body.String()
				for _, v := range planted {
					if strings.HasSuffix(rt.pattern, "/connect") {
						if x := w.get("alpha"); v == x.ArrPass || v == x.ProxyPass {
							continue // meant to be shown
						}
					}
					if strings.Contains(text, v) {
						t.Errorf("%s: %s %s shows a secret: %s", name, rt.method, p, text)
						break
					}
				}
			}
		}
	}
	round("blocked")
	// Most calls about torrents and trackers need a running silo.
	running := func() {
		for _, slug := range []string{"alpha", "beta"} {
			st := w.man.states[slug]
			st.Phase = core.Running
			w.man.states[slug] = st
		}
	}
	running()
	round("all well")
	if len(planted) < 20 {
		t.Fatalf("only %d secrets planted", len(planted))
	}
	x = w.get("alpha")
	var login pageLogin
	w.st.GetSetting(t.Context(), loginKey, &login)
	why := "failed at " + x.Spec.Web.ProxyURL + " with " + x.Spec.GateKey + " key " + w.arr.set.Prowlarr.Key + " " + x.Spec.VPN["WIREGUARD_PRIVATE_KEY"] + " " + login.Pass + " " + typed
	bad := errors.New(why)
	w.man.err, w.tor.err, w.arr.err, w.x.err = bad, bad, bad, bad
	running()
	round("everything fails")
	w.arr.err = &arr.UserError{Text: why}
	round("everything fails in plain words")
	w.arr.err, w.arr.syncErr, w.arr.enableErr = nil, bad, &arr.UserError{Text: why}
	round("half of it fails")
	w.arr.syncErr = nil
	round("turning on fails")
	if c := w.arr.log(); !strings.Contains(c, "enable alpha 7 true") || !strings.Contains(c, "test alpha 7") || !strings.Contains(c, "setup") || !strings.Contains(c, "add alpha") {
		t.Errorf("not everything was tried: %s", c)
	}
	for _, e := range w.st.events {
		if strings.Contains(e.Text, mark) {
			t.Errorf("an event shows a secret: %s", e.Text)
		}
	}
}

func TestScrubShortSecrets(t *testing.T) {
	x := newSilo("alpha", time.Now())
	x.Spec.VPN = map[string]string{"OPENVPN_USER": "bobby", "OPENVPN_PASSWORD": "hunter22"}
	x.Spec.Web = spec.WebExit{Kind: spec.WebProxy, ProxyURL: "http://me99:pw-9@p.example.net:80"}
	if got := scrub("login bobby/hunter22 and me99:pw-9", x); strings.ContainsAny(got, "29") || strings.Contains(got, "bobby") {
		t.Error(got)
	}
}

func TestSiloActions(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	for action, call := range map[string]string{"start": "start alpha", "stop": "stop alpha", "check": "check alpha", "accept-address": "accept alpha", "browser-start": "bstart alpha", "browser-stop": "bstop alpha"} {
		out := w.want(200, "POST", "/api/silos/alpha/"+action, nil)
		if !w.man.called(call) || out["state"] == nil {
			t.Error(action, out)
		}
	}
	if out := w.want(200, "POST", "/api/silos/alpha/plugtest", nil); out["plug_test"] == nil {
		t.Error(out)
	}
	w.want(404, "POST", "/api/silos/alpha/nope", nil)
	w.want(404, "POST", "/api/silos/beta/start", nil)
	w.want(404, "POST", "/api/silos/BAD!/start", nil)
	w.want(400, "GET", "/api/silos/alpha/logs?part=../x", nil)
	c := w.want(200, "GET", "/api/silos/alpha/connect", nil)
	x := w.get("alpha")
	g, p := c["guard"].(dict), c["proxy"].(dict)
	if g["host"] != "tim" || g["port"] != 8421.0 || g["url_base"] != "/alpha" || g["user"] != "alpha" || g["password"] != x.ArrPass ||
		p["host"] != "tim" || p["port"] != 8422.0 || p["user"] != "alpha" || p["password"] != x.ProxyPass {
		t.Error(c)
	}
	w.man.err = errors.New("no VPN\nno gate")
	if e := w.want(502, "POST", "/api/silos/alpha/start", nil); e["error"] != "The silo could not be started: no VPN; no gate" {
		t.Error(e)
	}
	w.man.err = nil
	w.want(400, "DELETE", "/api/silos/alpha", dict{"confirm": "beta"})
	w.want(400, "DELETE", "/api/silos/alpha", nil)
	w.man.err = errors.New("helper down")
	w.want(502, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
	w.get("alpha")
	w.man.err = nil
	w.want(200, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
	w.want(404, "GET", "/api/silos/alpha", nil)
	w.want(404, "DELETE", "/api/silos/alpha", dict{"confirm": "alpha"})
}

func TestOverviewWarnings(t *testing.T) {
	day := 24 * time.Hour
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	at := func(d time.Duration) *time.Time { v := w.now.Add(d); return &v }
	for _, c := range []struct {
		name string
		f    func(x *core.Silo, st *core.State)
		want string // "" = no warning about the silo
	}{
		{"fine", func(x *core.Silo, st *core.State) {}, ""},
		{"blocked", func(x *core.Silo, st *core.State) { st.Phase, st.Reason = core.Blocked, "same address" }, "blocked by a safety check"},
		{"failed", func(x *core.Silo, st *core.State) { st.Phase = core.Failed }, "something broke"},
		{"never tested", func(x *core.Silo, st *core.State) { st.PlugTest = nil }, "never been run"},
		{"never tested but off", func(x *core.Silo, st *core.State) { st.PlugTest = nil; x.Enabled = false }, ""},
		{"failed test", func(x *core.Silo, st *core.State) { st.PlugTest.OK = false }, "test failed"},
		{"old test", func(x *core.Silo, st *core.State) { st.PlugTest.At = w.now.Add(-31 * day) }, "more than 30 days"},
		{"proxy soon", func(x *core.Silo, st *core.State) {
			x.Spec.Web.Kind, x.Rules.ProxyExpires = spec.WebProxy, at(13*day+time.Hour)
		}, "runs out in 13 days"},
		{"proxy later", func(x *core.Silo, st *core.State) {
			x.Spec.Web.Kind, x.Rules.ProxyExpires = spec.WebProxy, at(15*day)
		}, ""},
		{"proxy gone", func(x *core.Silo, st *core.State) {
			x.Spec.Web.Kind, x.Rules.ProxyExpires = spec.WebProxy, at(-day)
		}, "has run out"},
		{"proxy not used", func(x *core.Silo, st *core.State) { x.Rules.ProxyExpires = at(-day) }, ""},
		{"login overdue", func(x *core.Silo, st *core.State) { x.Rules.LoginEveryDays, x.Rules.LastLogin = 60, at(-60*day) }, "overdue"},
		{"login soon", func(x *core.Silo, st *core.State) { x.Rules.LoginEveryDays, x.Rules.LastLogin = 60, at(-58*day) }, "due in 2 days"},
		{"login fine", func(x *core.Silo, st *core.State) { x.Rules.LoginEveryDays, x.Rules.LastLogin = 60, at(-50*day) }, ""},
		{"login unknown", func(x *core.Silo, st *core.State) { x.Rules.LoginEveryDays = 60 }, "No login is recorded"},
	} {
		x := w.get("alpha")
		x.Enabled = true
		st := core.State{Phase: core.Running, PlugTest: &core.PlugTest{At: w.now.Add(-day), OK: true}}
		c.f(x, &st)
		got := strings.Join(warnings(x, &st, w.now), "\n")
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}

	o := w.want(200, "GET", "/api/overview", nil)
	if fmt.Sprint(o["warnings"]) != "[Two-step login is off. Turn it on in the settings.]" || o["home_ip"] != "203.0.113.9" || o["version"] != "v9" || o["storage"].(dict)["tank"] != "/tank" {
		t.Error(o)
	}
	w = newWorld(t, func(d *Deps) {
		d.HomeIP = func() string { return "" }
		d.HelperConfig = func(context.Context) (*helper.PublicConfig, error) { return nil, errors.New("no socket") }
		d.Warnings = func() []string { return []string{"Extra."} }
	})
	w.auth.totp = true
	o = w.want(200, "GET", "/api/overview", nil)
	for _, part := range []string{"Extra.", "helper cannot be reached", "home address is not known"} {
		if !strings.Contains(fmt.Sprint(o["warnings"]), part) {
			t.Errorf("no %q in %v", part, o["warnings"])
		}
	}
	if strings.Contains(fmt.Sprint(o["warnings"]), "Two-step") {
		t.Error(o["warnings"])
	}
}

func TestEventsAndSettings(t *testing.T) {
	w := newWorld(t)
	for i := range 5 {
		w.st.AddEvent(t.Context(), "alpha", "info", fmt.Sprint(i))
	}
	if l := w.want(200, "GET", "/api/events?slug=alpha&limit=2", nil)["events"].([]any); len(l) != 2 || l[0].(dict)["text"] != "4" {
		t.Error(l)
	}
	w.want(400, "GET", "/api/events?limit=-1", nil)
	w.want(400, "GET", "/api/events?slug=../x", nil)
	s := w.want(200, "GET", "/api/settings", nil)
	if s["check_minutes"] != 5.0 || s["browser_idle_minutes"] != 30.0 {
		t.Error(s)
	}
	w.want(200, "PUT", "/api/settings", dict{"check_minutes": 10, "min_free_gb": dict{"tank": 500, "music": 200}, "browser_idle_minutes": 0})
	w.want(200, "PUT", "/api/settings", dict{"min_free_gb": dict{"music": 300}})
	s = w.want(200, "GET", "/api/settings", nil)
	if s["check_minutes"] != 10.0 || fmt.Sprint(s["min_free_gb"]) != "map[music:300]" {
		t.Error(s)
	}
	for _, bad := range []dict{{"check_minutes": 0}, {"check_minutes": 61}, {"browser_idle_minutes": -1}, {"min_free_gb": dict{"../x": 1}}, {"min_free_gb": dict{"tank": -1}}} {
		w.want(400, "PUT", "/api/settings", bad)
	}
}

func TestArr(t *testing.T) {
	w := newWorld(t)
	w.want(200, "PUT", "/api/arr", dict{"prowlarr": dict{"url": "http://prowlarr:9696/", "key": "prowlarrkey1"},
		"apps": []dict{{"kind": "sonarr", "name": "TV", "url": "http://sonarr:8989", "key": "sonarrkey12"}}})
	id := w.arr.set.Apps[0].ID
	if w.arr.set.Prowlarr.URL != "http://prowlarr:9696" || id == "" {
		t.Error(w.arr.set)
	}
	out := w.want(200, "PUT", "/api/arr", dict{"prowlarr": dict{"url": "http://prowlarr:9696"},
		"apps": []dict{{"id": id, "kind": "sonarr", "name": "TV 2", "url": "http://sonarr:8989", "key": ""}, {"id": 0, "kind": "radarr", "url": "http://radarr:7878"}}})
	a := w.arr.set
	if a.Prowlarr.Key != "prowlarrkey1" || a.Apps[0].Key != "sonarrkey12" || a.Apps[0].Name != "TV 2" || a.Apps[1].Key != "" || a.Apps[1].ID == "" {
		t.Errorf("%+v", a)
	}
	w.want(200, "PUT", "/api/arr", dict{})
	if fmt.Sprint(w.arr.set) != fmt.Sprint(a) {
		t.Errorf("an empty save changed something: %+v", w.arr.set)
	}
	apps := out["apps"].([]any)
	if apps[0].(dict)["has_key"] != true || apps[0].(dict)["key"] != "" || apps[1].(dict)["has_key"] != false {
		t.Error(apps)
	}
	for _, bad := range []dict{
		{"prowlarr": dict{"url": "ftp://x"}}, {"prowlarr": dict{"url": "http://u:p@x"}}, {"prowlarr": dict{"url": "http://x", "key": "bad key!!"}},
		{"apps": []dict{{"kind": "bazarr", "url": "http://x"}}}, {"apps": []dict{{"kind": "sonarr"}}},
		{"apps": []dict{{"id": "a", "kind": "sonarr", "url": "http://x"}, {"id": "a", "kind": "sonarr", "url": "http://y"}}},
	} {
		w.want(400, "PUT", "/api/arr", bad)
	}
	if out := w.want(200, "POST", "/api/arr/sync", nil); fmt.Sprint(out["changes"]) != "[one]" || out["findings"] == nil {
		t.Error(out)
	}
	// Failed halfway: the changes must still be shown.
	w.arr.err = errors.New("no answer, key prowlarrkey1")
	out = w.want(200, "POST", "/api/arr/sync", nil)
	if text := fmt.Sprint(out); !strings.Contains(text, "[one]") || !strings.Contains(text, "no answer") || strings.Contains(text, "prowlarrkey1") {
		t.Error(out)
	}
	w.want(502, "POST", "/api/arr/audit", nil)
	w.arr.err = nil
	if out := w.want(200, "POST", "/api/arr/audit", nil); out["findings"] == nil {
		t.Error(out)
	}
	w.want(200, "GET", "/api/arr/indexers", nil)
}

func TestCross(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	key := w.get("alpha").Cross.APIKey
	w.want(409, "POST", "/api/cross/alpha/run", nil)
	w.want(200, "PUT", "/api/cross/alpha", dict{"share": true, "receive": true, "link_type": "reflink", "match": "strict", "delay_secs": 60, "limit": 50, "library": dict{"tank": []string{"films", "tv-shows/new"}}})
	if c := w.get("alpha").Cross; c.APIKey != key || !c.Receive || len(c.Library["tank"]) != 2 {
		t.Errorf("%+v", c)
	}
	w.want(200, "PUT", "/api/cross/alpha", dict{"library": dict{"music": []string{"music"}}})
	if c := w.get("alpha").Cross; len(c.Library) != 1 || !c.Share {
		t.Errorf("%+v", c)
	}
	w.want(200, "POST", "/api/cross/alpha/run", nil)
	for _, bad := range []dict{{"link_type": "symlink"}, {"match": "any"}, {"delay_secs": 5}, {"limit": 0}, {"api_key": "short"},
		{"library": dict{"tank": []string{"../etc"}}}, {"library": dict{"tank": []string{"/etc"}}}, {"library": dict{"tank": []string{"silos/beta"}}}} {
		w.want(400, "PUT", "/api/cross/alpha", bad)
	}
	w.want(404, "PUT", "/api/cross/nobody", dict{})
	if out := w.want(200, "GET", "/api/cross", nil); out["silos"].([]any)[0].(dict)["running"] != true || out["results"] == nil {
		t.Error(out)
	}
}

func TestMissingParts(t *testing.T) {
	w := newWorld(t, func(d *Deps) { d.Torrents, d.Arr, d.Cross, d.CheckTorrent = nil, nil, nil, nil })
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	x := w.get("alpha")
	x.Cross.Receive = true
	w.st.PutSilo(t.Context(), x)
	for _, c := range [][2]string{{"GET", "/api/silos/alpha/torrents"}, {"GET", "/api/arr"}, {"PUT", "/api/arr"}, {"POST", "/api/arr/sync"}, {"POST", "/api/cross/alpha/run"}} {
		w.want(http.StatusServiceUnavailable, c[0], c[1], nil)
	}
	w.want(200, "GET", "/api/cross", nil)
}

func TestLimits(t *testing.T) {
	w := newWorld(t)
	d := input("alpha", "a.example.org")
	d["limits"] = dict{"down_kib": 1000, "up_kib": 200}
	out := w.want(200, "POST", "/api/silos", d)
	if l := out["silo"].(dict)["limits"].(dict); l["down_kib"] != 1000.0 || l["up_kib"] != 200.0 {
		t.Error(out)
	}
	is := func(down, up int64, applied bool) {
		t.Helper()
		if l := w.get("alpha").Limits; l != (core.Limits{Down: down, Up: up}) {
			t.Errorf("%+v", l)
		}
		if w.man.called("apply alpha") != applied {
			t.Errorf("stopped or checked again: %v", !applied)
		}
		w.man.calls = nil
	}
	is(1000, 200, false)
	put := func(status int, body dict) map[string]any { return w.want(status, "PUT", "/api/silos/alpha", body) }

	// Only the limits: nothing is stopped or checked again.
	put(200, dict{"limits": dict{"down_kib": 5000, "up_kib": 0}})
	is(5000, 0, false)
	put(200, dict{"limits": dict{"up_kib": 7}}) // half of it: the rest stays
	is(5000, 7, false)
	put(200, dict{"limits": dict{"up_kib": 7}}) // saved again
	is(5000, 7, false)
	d["limits"] = dict{"down_kib": 1, "up_kib": 2} // the page may send the whole silo
	put(200, d)
	is(1, 2, false)
	// The answer of one call, sent back with other limits.
	got := w.want(200, "GET", "/api/silos/alpha", nil)["silo"].(dict)
	got["limits"] = dict{"down_kib": 3, "up_kib": 4}
	put(200, got)
	is(3, 4, false)

	// Left out: they stay, and other changes are applied.
	put(200, dict{"name": "New"})
	is(3, 4, true)
	put(200, dict{"limits": dict{"down_kib": 9}, "domains": []string{"b.example.org"}})
	is(9, 4, true)
	put(200, dict{"limits": dict{"down_kib": 10}, "lang": "de_DE.UTF-8"})
	is(10, 4, true)

	for _, bad := range []any{-1, core.MaxLimit + 1, 1.5, "fast", 1e30} {
		put(400, dict{"limits": dict{"down_kib": bad}})
		put(400, dict{"limits": dict{"up_kib": bad}})
		e := input("beta", "c.example.org")
		e["limits"] = dict{"up_kib": bad}
		w.want(400, "POST", "/api/silos", e)
	}
	put(200, dict{"limits": dict{"down_kib": core.MaxLimit, "up_kib": core.MaxLimit}})
	is(core.MaxLimit, core.MaxLimit, false)
	put(200, dict{"limits": dict{"down_kib": 0, "up_kib": 0}})
	is(0, 0, false)
}

// A silo from an older database has no limits at all.
func TestOldSiloHasNoLimits(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	if l := w.want(200, "GET", "/api/silos/alpha", nil)["silo"].(dict)["limits"].(dict); l["down_kib"] != 0.0 || l["up_kib"] != 0.0 {
		t.Error(l)
	}
}

// What a person did not send stays as it is now, also if it changed while the
// request was on its way.
func TestSaveDoesNotLoseANewTracker(t *testing.T) {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	r, send := io.Pipe()
	done := make(chan int)
	go func() {
		req := w.req("PUT", "/api/silos/alpha", nil)
		req.Body = r
		rec := httptest.NewRecorder()
		w.ServeHTTP(rec, req)
		done <- rec.Code
	}()
	io.WriteString(send, `{"name":`) // the request has begun
	if err := w.giveIndexer(t.Context(), "alpha", 71); err != nil {
		t.Fatal(err)
	}
	io.WriteString(send, `"Other"}`)
	send.Close()
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	if x := w.get("alpha"); x.Name != "Other" || !slices.Equal(x.Indexers, []int{71}) {
		t.Errorf("%+v", x)
	}
}
