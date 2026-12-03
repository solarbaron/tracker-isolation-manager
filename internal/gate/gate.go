// Package gate is the only way out for a silo's website traffic. It sits on the
// silo's link network (which has no internet) and its egress network, and will
// only ever dial the exit chosen for the silo. If that exit is down, requests
// fail; there is no second choice.
package gate

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/proxy"

	"tim/internal/netname"
	"tim/internal/spec"
)

const (
	PortBrowse  = "3128" // browser: any public https site, through the web exit
	PortTracker = "3129" // Prowlarr and friends: this silo's tracker only
	PortVPN     = "3130" // address check through the torrent exit only
	PortQbit    = "8080" // relay to qBittorrent
	PortCtrl    = "8000" // relay to the VPN's control server
)

type Config struct {
	Bind      string // address on the link network
	Web       spec.WebExit
	Domains   []string
	Key       string
	EchoHost  string // the only host reachable on PortVPN
	VPNHost   string // gluetun's name on the egress network
	AllowHTTP bool
}

// dialTimeout is how long an exit may take before the request fails.
const dialTimeout = 18 * time.Second

type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Ports a website may use. 8080 and 8000 are absent so that nothing can be
// tricked into reaching qBittorrent or the VPN control server.
var webPorts = map[string]bool{"443": true, "8443": true, "2053": true, "2083": true, "2087": true, "2096": true}

func publicOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !IsPublic(ip) {
		return errors.New("private address refused")
	}
	return nil
}

// privateOnly is for gluetun, which is always on a private network. A public
// answer to its name comes from somewhere else, and must not get the keys.
func privateOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || IsPublic(ip) {
		return errors.New("public address refused")
	}
	return nil
}

// rooted ends a name with a dot, so that no search domain is ever added to it.
func rooted(host string) string {
	if host == "" || strings.HasSuffix(host, ".") || net.ParseIP(host) != nil {
		return host
	}
	return host + "."
}

// dialer looks names up exactly as they are and checks every address with
// control before connecting.
func dialer(timeout time.Duration, control func(network, address string, c syscall.RawConn) error) DialFunc {
	d := &net.Dialer{Timeout: timeout, Control: control}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, p, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		return d.DialContext(ctx, network, net.JoinHostPort(rooted(h), p))
	}
}

func IsPublic(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil && (ip4[0] == 0 || ip4[0] >= 224 || ip4[0] == 100 && ip4[1]&0xc0 == 64) {
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast()
}

// connectVia opens addr through an HTTP CONNECT proxy reached with dial.
func connectVia(dial DialFunc, proxyAddr, user, pass string) DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, err
		}
		dl := time.Now().Add(30 * time.Second)
		if d, ok := ctx.Deadline(); ok && d.Before(dl) {
			dl = d
		}
		c.SetDeadline(dl)
		h := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
		if user != "" {
			h += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
		}
		if _, err := io.WriteString(c, h+"\r\n"); err != nil {
			c.Close()
			return nil, err
		}
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
		if err != nil {
			c.Close()
			return nil, err
		}
		if resp.StatusCode != 200 {
			c.Close()
			return nil, fmt.Errorf("exit refused: %s", resp.Status)
		}
		c.SetDeadline(time.Time{})
		return &bufConn{Conn: c, r: br}, nil
	}
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *bufConn) CloseWrite() error {
	if cw, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

type ctxDialer struct{ d DialFunc }

func (c ctxDialer) Dial(n, a string) (net.Conn, error) { return c.d(context.Background(), n, a) }
func (c ctxDialer) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	return c.d(ctx, n, a)
}

// Dialers builds the two exits of a silo.
func Dialers(c Config) (web, vpn DialFunc, err error) {
	outside := dialer(15*time.Second, publicOnly)
	if c.AllowHTTP { // tests keep their proxy on a private network
		outside = dialer(15*time.Second, nil)
	}
	vpn = connectVia(dialer(15*time.Second, privateOnly), net.JoinHostPort(c.VPNHost, "8888"), "tim", c.Key)
	switch c.Web.Kind {
	case spec.WebVPN:
		return vpn, vpn, nil
	case spec.WebHome:
		return dialer(15*time.Second, publicOnly), vpn, nil
	case spec.WebProxy:
		u, err := spec.ParseProxy(c.Web.ProxyURL)
		if err != nil {
			return nil, nil, err
		}
		under := outside
		if c.Web.ViaVPN {
			under = vpn
		}
		pass, _ := u.User.Password()
		if u.Scheme == "http" {
			return connectVia(under, u.Host, u.User.Username(), pass), vpn, nil
		}
		var auth *proxy.Auth
		if u.User != nil {
			auth = &proxy.Auth{User: u.User.Username(), Password: pass}
		}
		// The name is handed to the proxy, so no DNS question leaves from here.
		sd, err := proxy.SOCKS5("tcp", u.Host, auth, ctxDialer{under})
		if err != nil {
			return nil, nil, err
		}
		return sd.(proxy.ContextDialer).DialContext, vpn, nil
	}
	return nil, nil, errors.New("unknown web exit")
}

type Handler struct {
	Dial      DialFunc
	Allow     func(host string) bool
	Key       string // empty: no key needed
	AllowHTTP bool
}

func (h *Handler) authed(r *http.Request) bool {
	if h.Key == "" {
		return true
	}
	enc, ok := strings.CutPrefix(r.Header.Get("Proxy-Authorization"), "Basic ")
	if !ok {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return false
	}
	_, pass, _ := strings.Cut(string(raw), ":")
	return subtle.ConstantTimeCompare([]byte(pass), []byte(h.Key)) == 1
}

// SafeHost rejects names that can only mean something inside this machine or
// network: bare container names, localhost, and private addresses.
func SafeHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return IsPublic(ip)
	}
	if !strings.Contains(host, ".") || strings.Contains(host, ":") {
		return false
	}
	for _, s := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, s) {
			return false
		}
	}
	// 0x7f.1, 127.1 and friends are addresses in disguise.
	last := host[strings.LastIndexByte(host, '.')+1:]
	return last != "" && (last[0] < '0' || last[0] > '9')
}

func (h *Handler) permit(host, port string, plain bool) error {
	if plain {
		if !h.AllowHTTP {
			return errors.New("plain http is not allowed")
		}
	} else if !webPorts[port] {
		return errors.New("this port is not allowed")
	}
	if !SafeHost(host) {
		return errors.New("this address is not allowed")
	}
	if !h.Allow(host) {
		return errors.New("this site does not belong to the silo")
	}
	return nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authed(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="tim"`)
		http.Error(w, "TIM: key required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		h.connect(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "TIM: this is a proxy", http.StatusBadRequest)
		return
	}
	port := r.URL.Port()
	if port == "" {
		port = "80"
	}
	if err := h.permit(r.URL.Hostname(), port, true); err != nil {
		http.Error(w, "TIM blocked this: "+err.Error(), http.StatusForbidden)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	// The Host header must match the address we checked.
	out.Host = r.URL.Host
	for _, k := range []string{"Proxy-Authorization", "Proxy-Connection", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade", "X-Forwarded-For", "Forwarded", "Via"} {
		out.Header.Del(k)
	}
	tr := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		return h.Dial(ctx, n, a)
	}, DisableKeepAlives: true, ResponseHeaderTimeout: 60 * time.Second, DisableCompression: true}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		http.Error(w, "TIM: the exit is down or refused the connection", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func (h *Handler) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err == nil {
		err = h.permit(host, port, false)
	}
	if err != nil {
		http.Error(w, "TIM blocked this: "+err.Error(), http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	up, err := h.Dial(ctx, "tcp", net.JoinHostPort(host, port))
	cancel()
	if err != nil {
		http.Error(w, "TIM: the exit is down or refused the connection", http.StatusBadGateway)
		return
	}
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "TIM: internal error", 500)
		return
	}
	c, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	pipe(&bufConn{Conn: c, r: buf.Reader}, up)
}

func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
	}
}

func relay(bind, port, target string) error {
	l, err := net.Listen("tcp", net.JoinHostPort(bind, port))
	if err != nil {
		return err
	}
	dial := dialer(10*time.Second, privateOnly)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				log.Fatal(err)
			}
			go func() {
				defer c.Close()
				u, err := dial(context.Background(), "tcp", target)
				if err != nil {
					return
				}
				defer u.Close()
				pipe(c, u)
			}()
		}
	}()
	return nil
}

func Run(c Config) error {
	if c.Key == "" || len(c.Domains) == 0 || c.Bind == "" || c.VPNHost == "" {
		return errors.New("gate: incomplete settings")
	}
	web, vpn, err := Dialers(c)
	if err != nil {
		return err
	}
	any := func(string) bool { return true }
	mine := func(h string) bool { return spec.HostAllowed(h, c.Domains) }
	echo := func(h string) bool { return strings.EqualFold(h, c.EchoHost) }
	errs := make(chan error, 3)
	serve := func(port string, h *Handler) {
		s := &http.Server{Addr: net.JoinHostPort(c.Bind, port), Handler: h, ReadHeaderTimeout: 15 * time.Second, MaxHeaderBytes: 64 << 10,
			ErrorLog: log.New(io.Discard, "", 0)} // request lines can hold passkeys
		go func() { errs <- s.ListenAndServe() }()
	}
	serve(PortBrowse, &Handler{Dial: web, Allow: any, AllowHTTP: c.AllowHTTP})
	serve(PortTracker, &Handler{Dial: web, Allow: mine, Key: c.Key, AllowHTTP: c.AllowHTTP})
	serve(PortVPN, &Handler{Dial: vpn, Allow: echo, Key: c.Key, AllowHTTP: c.AllowHTTP})
	for _, p := range []string{PortQbit, PortCtrl} {
		if err := relay(c.Bind, p, net.JoinHostPort(c.VPNHost, p)); err != nil {
			return err
		}
	}
	log.Printf("gate: ready, web exit is %q", c.Web.Kind)
	return <-errs
}

// LinkAddr finds our address on the link network through its alias. The name
// exists there and nowhere else, so we never listen on the egress side.
func LinkAddr(name string) (string, error) {
	name = netname.Full(name)
	var last error
	for i := 0; i < 30; i++ {
		as, err := net.LookupHost(name)
		if err == nil && len(as) == 1 {
			return as[0], nil
		}
		last = fmt.Errorf("looking up %s: %v %v", name, as, err)
		time.Sleep(time.Second)
	}
	return "", last
}

// ProxyURL is how the controller addresses one of the gate's proxies.
func ProxyURL(host, port, key string) *url.URL {
	return &url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), User: url.UserPassword("tim", key)}
}
