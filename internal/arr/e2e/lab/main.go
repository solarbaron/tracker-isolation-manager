// Command lab plays the outside world for TestRealProwlarr: a trap that answers
// every name and logs every visit, and a proxy in the place of TIM's that plays
// the trackers and Prowlarr's own sites and logs every request.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	mu    sync.Mutex
	lines []string
	modes = map[string]string{} // user -> "", 403, 502, drop, slow
)

func logf(f string, a ...any) {
	mu.Lock()
	defer mu.Unlock()
	lines = append(lines, fmt.Sprintf(f, a...))
	fmt.Println(lines[len(lines)-1])
}

func mode(user string) string {
	mu.Lock()
	defer mu.Unlock()
	return modes[user]
}

func main() {
	switch os.Args[1] {
	case "trap": // trap OWN-IP NAME=IP...
		names := map[string]string{}
		for _, a := range os.Args[3:] {
			n, ip, _ := strings.Cut(a, "=")
			names[n] = ip
		}
		for _, p := range []string{"80", "443", "8080", "8443"} {
			go trap(p)
		}
		go dns(os.Args[2], names)
	case "mux": // mux FOLDER: writes FOLDER/ca.pem
		makeCA(os.Args[2])
		makeDefinitions()
		go mux()
	}
	http.HandleFunc("GET /log", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		io.WriteString(w, strings.Join(append([]string{}, lines...), "\n"))
	})
	http.HandleFunc("POST /clear", func(http.ResponseWriter, *http.Request) { mu.Lock(); lines = nil; mu.Unlock() })
	http.HandleFunc("POST /mode", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		modes[r.FormValue("user")] = r.FormValue("mode")
		mu.Unlock()
	})
	http.ListenAndServe(":9000", nil)
}

// --- the trap ---

func dns(self string, names map[string]string) {
	pc, err := net.ListenPacket("udp", ":53")
	if err != nil {
		panic(err)
	}
	b := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(b)
		if err != nil || n < 17 {
			continue
		}
		q := append([]byte{}, b[:n]...)
		var name []string
		i := 12
		for i < n && q[i] != 0 && i+1+int(q[i]) <= n {
			l := int(q[i])
			name = append(name, string(q[i+1:i+1+l]))
			i += 1 + l
		}
		if i+5 > n {
			continue
		}
		host := strings.ToLower(strings.Join(name, "."))
		ip := names[host]
		if ip == "" {
			logf("DNS %s", host)
			ip = self
		}
		a := q[:i+5]
		a[2], a[3] = 0x81, 0x80
		copy(a[6:12], make([]byte, 6))
		if a[i+1] == 0 && a[i+2] == 1 {
			a[7] = 1
			a = append(a, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4)
			a = append(a, net.ParseIP(ip).To4()...)
		}
		pc.WriteTo(a, from)
	}
}

var nameRe = regexp.MustCompile(`[a-z0-9-]+(\.[a-z0-9-]+)+`)

func trap(port string) {
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		panic(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			b := make([]byte, 1000)
			n, _ := c.Read(b)
			logf("TRAP %s %s", port, strings.Join(nameRe.FindAllString(string(b[:n]), 3), " "))
		}()
	}
}

// --- the proxy ---

var (
	caKey  *ecdsa.PrivateKey
	caCert *x509.Certificate
	leafs  = map[string]*tls.Certificate{}
	logins = map[string]string{"general": "general-pass", "alpha": "proxy-pass-alpha", "beta": "proxy-pass-beta"}
	sites  = map[string][]string{"general": {"prowlarr.servarr.com", "indexers.prowlarr.com"}, "alpha": {"trka.test"}, "beta": {"trkb.test"}}
)

func makeCA(dir string) {
	caKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "lab"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, t, t, &caKey.PublicKey, caKey)
	caCert, _ = x509.ParseCertificate(der)
	if err := os.WriteFile(dir+"/ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		panic(err)
	}
}

func leaf(host string) tls.Certificate {
	mu.Lock()
	defer mu.Unlock()
	if leafs[host] == nil {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		t := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 6, 0)}
		der, _ := x509.CreateCertificate(rand.Reader, t, caCert, &k.PublicKey, caKey)
		leafs[host] = &tls.Certificate{Certificate: [][]byte{der, caCert.Raw}, PrivateKey: k}
	}
	return *leafs[host]
}

func mux() {
	ln, err := net.Listen("tcp", ":8422")
	if err != nil {
		panic(err)
	}
	for {
		if c, err := ln.Accept(); err == nil {
			go proxy(c)
		}
	}
}

func answer(w io.Writer, code int, head, body string) {
	fmt.Fprintf(w, "HTTP/1.1 %d x\r\n%sContent-Length: %d\r\n\r\n%s", code, head, len(body), body)
}

func proxy(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	for {
		r, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		a := r.Header.Get("Proxy-Authorization")
		if a == "" {
			answer(c, 407, "Proxy-Authenticate: Basic realm=\"tim\"\r\n", "")
			continue
		}
		raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
		user, pass, _ := strings.Cut(string(raw), ":")
		host, _, _ := net.SplitHostPort(r.Host)
		if r.Method != "CONNECT" {
			host = r.URL.Hostname()
		}
		now := mode(user)
		logf("PROXY %s %s %s", user, r.Method, host)
		ok := r.Method == "CONNECT" && logins[user] == pass && pass != ""
		mine := false
		for _, s := range sites[user] {
			mine = mine || host == s || strings.HasSuffix(host, "."+s)
		}
		switch {
		case now == "drop":
			return
		case now == "502":
			answer(c, 502, "Connection: close\r\n", "")
			return
		case !ok || !mine || now == "403":
			answer(c, 403, "Connection: close\r\n", "")
			return
		case now == "slow": // as long as TIM's own pause can be
			time.Sleep(6 * time.Second)
		}
		answer(c, 200, "", "")
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{leaf(host)}})
		tb := bufio.NewReader(tc)
		for {
			r, err := http.ReadRequest(tb)
			if err != nil || mode(user) != now {
				return
			}
			io.Copy(io.Discard, r.Body)
			logf("SITE %s %s %s t=%s", user, host, r.URL.Path, r.URL.Query().Get("t"))
			serve(tc, host, r)
		}
	}
}

func serve(w io.Writer, host string, r *http.Request) {
	const typ = "Content-Type: "
	switch {
	case host == "indexers.prowlarr.com":
		b, ok := defs[r.URL.Path]
		if !ok {
			answer(w, 404, "", "")
			return
		}
		answer(w, 200, typ+"application/json\r\n", string(b))
	case host == "prowlarr.servarr.com":
		body := "{}"
		if strings.Contains(r.URL.Path, "notification") {
			body = "[]"
		} else if strings.Contains(r.URL.Path, "time") {
			body = `{"dateTimeUtc":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
		}
		answer(w, 200, typ+"application/json\r\n", body)
	case strings.HasSuffix(r.URL.Path, "/api"):
		q := r.URL.Query()
		body := `<?xml version="1.0"?><error code="100" description="Incorrect user credentials"/>`
		if q.Get("apikey") == "good-passkey-1234567890" {
			body = `<?xml version="1.0"?><caps><server title="x"/><limits max="100" default="50"/><searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,season,ep"/></searching><categories><category id="5000" name="TV"><subcat id="5040" name="HD"/></category></categories></caps>`
			if q.Get("t") != "caps" {
				body = fmt.Sprintf(`<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel><item><title>Some.Show.S01E01.720p</title><guid>https://%[1]s/t/1</guid><link>https://%[1]s/dl/1</link><pubDate>%s</pubDate><size>1000000</size><enclosure url="https://%[1]s/dl/1" length="1000000" type="application/x-bittorrent"/><torznab:attr name="category" value="5040"/><torznab:attr name="seeders" value="3"/></item></channel></rss>`, host, time.Now().UTC().Format(time.RFC1123Z))
			}
		}
		answer(w, 200, typ+"application/rss+xml\r\n", body)
	default:
		answer(w, 200, typ+"text/html\r\n", `<html><body><a href="/logout">logout</a><table><tr class="r"><td><a class="n" href="/t/1">Some.Show.S01E01.720p</a></td><td><a class="d" href="/dl/1">dl</a></td><td class="s">1 GB</td><td class="se">3</td></tr></table></body></html>`)
	}
}

// --- Prowlarr's list of trackers ---

var defs = map[string][]byte{}

func makeDefinitions() {
	const base = "/master/12" // what Prowlarr 3.1.0 asks for
	var list []map[string]any
	var zb bytes.Buffer
	z := zip.NewWriter(&zb)
	for _, d := range []struct{ id, name, kind, link string }{{"timtesta", "Tim Test A", "private", "https://trka.test/"},
		{"timtestb", "Tim Test B", "semi-private", "https://trkb.test/"}, {"timpublic", "Tim Public", "public", "https://pub.test/"}} {
		links := []string{d.link, strings.Replace(d.link, "://", "://www.", 1), strings.Replace(d.link, "https", "http", 1), "https://elsewhere.test/"}
		list = append(list, map[string]any{"id": d.id, "file": d.id, "implementation": "cardigann", "name": d.name, "protocol": "torrent",
			"description": d.name + " is a test", "type": d.kind, "language": "en-US", "links": links, "login": map[string]any{}, "sha": strings.Repeat("0", 40),
			"caps": map[string]any{"categorymappings": []any{map[string]any{"id": "1", "cat": "TV", "desc": "TV"}}, "modes": map[string]any{"search": []string{"q"}, "tv-search": []string{"q", "season", "ep"}}},
			"settings": []map[string]any{{"name": "username", "type": "text", "label": "Username"}, {"name": "password", "type": "password", "label": "Password"},
				{"name": "cookie", "type": "text", "label": "Cookie"}, {"name": "info_cookie", "type": "info_cookie"},
				{"name": "freeleech", "type": "checkbox", "label": "Search freeleech only", "default": "false"},
				{"name": "sort", "type": "select", "label": "Sort requested from site", "default": "4", "options": map[string]string{"4": "created", "7": "seeders"}},
				{"name": "info_tpp", "type": "info", "label": "Results Per Page", "default": "Set <b>Torrents per page:</b> to <b>100</b>."}}})
		y := fmt.Sprintf("---\nid: %s\nname: %s\ndescription: \"a test\"\nlanguage: en-US\ntype: %s\nencoding: UTF-8\nlinks:\n  - %s\n%s", d.id, d.name, d.kind, strings.Join(links, "\n  - "), yml)
		f, _ := z.Create(d.id + ".yml")
		f.Write([]byte(y))
		defs[base+"/"+d.id] = []byte(y)
	}
	z.Close()
	defs[base], _ = json.Marshal(list)
	defs[base+"/package.zip"] = zb.Bytes()
}

const yml = `caps:
  categorymappings:
    - {id: 1, cat: TV, desc: "TV"}
  modes:
    search: [q]
    tv-search: [q, season, ep]
settings:
  - name: username
    type: text
    label: Username
  - name: password
    type: password
    label: Password
  - name: cookie
    type: text
    label: Cookie
  - name: info_cookie
    type: info_cookie
  - name: freeleech
    type: checkbox
    label: Search freeleech only
    default: false
  - name: sort
    type: select
    label: Sort requested from site
    default: 4
    options:
      4: created
      7: seeders
  - name: info_tpp
    type: info
    label: Results Per Page
    default: "Set <b>Torrents per page:</b> to <b>100</b>."
login:
  method: cookie
  inputs:
    cookie: "{{ .Config.cookie }}"
search:
  paths:
    - path: browse
  inputs:
    q: "{{ .Keywords }}"
  rows:
    selector: tr.r
  fields:
    category:
      text: 1
    title:
      selector: a.n
    details:
      selector: a.n
      attribute: href
    download:
      selector: a.d
      attribute: href
    size:
      selector: td.s
    seeders:
      selector: td.se
    leechers:
      text: 0
    date:
      text: now
    downloadvolumefactor:
      text: 1
    uploadvolumefactor:
      text: 1
`
