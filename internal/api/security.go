package api

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

const (
	cookieName = "tim_session"
	// The store ends a session after 30 days without use.
	cookieAge = 30 * 24 * 3600
)

// Style attributes are allowed because the page uses them for bars and charts.
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self'; frame-src 'self'; manifest-src 'self'; form-action 'self'; " +
	"base-uri 'none'; object-src 'none'; frame-ancestors 'none'"

// "sandbox" without allow-same-origin is the important part, see browser.go.
// The page in the browser's container starts itself with an inline script.
const browserCSP = "sandbox allow-scripts; default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; media-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; worker-src 'none'; " +
	"frame-src 'none'; form-action 'none'; base-uri 'none'; object-src 'none'; frame-ancestors 'self'"

func (s *Server) headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	// "no-referrer" would turn the Origin of some requests into "null".
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("X-Robots-Tag", "noindex")
	if s.d.SecureCookie {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// hostOK stops DNS rebinding: a website that points its own name at this
// server. Public names must be listed; names that only exist at home are fine.
func (s *Server) hostOK(host string) bool {
	h := host
	if x, _, err := net.SplitHostPort(host); err == nil {
		h = x
	}
	h = strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
	if h == "" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil || h == "localhost" {
		return true
	}
	if len(s.hosts) > 0 {
		return s.hosts[h]
	}
	if !strings.Contains(h, ".") {
		return true
	}
	for _, end := range []string{".localhost", ".local", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(h, end) {
			return true
		}
	}
	return false
}

// originOK reports whether the Origin header names this very page.
func (s *Server) originOK(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if s.d.SecureCookie && u.Scheme != "https" {
		return false
	}
	trim := func(h string) string {
		port := map[string]string{"http": ":80", "https": ":443"}[u.Scheme]
		return strings.TrimSuffix(strings.ToLower(h), port)
	}
	return trim(u.Host) == trim(r.Host)
}

// csrf refuses requests started by another website.
func (s *Server) csrf(r *http.Request, private bool) *apiError {
	foreign := fail(403, "This request came from another website.")
	hasOrigin := len(r.Header.Values("Origin")) > 0
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.Header.Get("X-TIM") != "1" {
			return fail(403, "The X-TIM header is missing.")
		}
		if hasOrigin && !s.originOK(r) {
			return foreign
		}
	}
	if !private {
		return nil
	}
	if hasOrigin && !s.originOK(r) {
		return foreign
	}
	// Another program on the same server counts as "same-site", so only the
	// page itself and the address bar are accepted.
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return nil
	}
	return foreign
}

func token(r *http.Request) string {
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value
	}
	return ""
}

func (s *Server) loggedIn(r *http.Request) bool {
	t := token(r)
	return t != "" && s.d.Auth.Valid(r.Context(), t)
}

func (s *Server) setCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: age,
		HttpOnly: true, Secure: s.d.SecureCookie, SameSite: http.SameSiteStrictMode})
}

// clientIP believes X-Forwarded-For only from a trusted proxy, and reads it
// from the right, because the left part can be made up by the visitor.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap()
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && s.trusted(ip); i-- {
		next, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = next.Unmap()
	}
	return ip.String()
}

func (s *Server) trusted(ip netip.Addr) bool {
	for _, p := range s.d.TrustedProxies {
		if p.Contains(ip.WithZone("")) {
			return true
		}
	}
	return false
}
