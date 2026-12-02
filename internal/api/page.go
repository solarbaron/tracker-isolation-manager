package api

import (
	"bytes"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

func init() {
	// The base image has no list of file types.
	for ext, t := range map[string]string{".woff2": "font/woff2", ".webmanifest": "application/manifest+json", ".ico": "image/x-icon", ".js": "text/javascript; charset=utf-8"} {
		_ = mime.AddExtensionType(ext, t)
	}
}

// page serves the built web page. Addresses without a file belong to the page
// itself, which shows the right view.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, fail(http.StatusMethodNotAllowed, "This is not allowed here."))
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	b, found := s.file(name)
	if !found {
		if path.Ext(name) != "" && name != "index.html" {
			writeError(w, fail(404, "There is nothing at this address."))
			return
		}
		name = "index.html"
		if b, found = s.file(name); !found {
			writeError(w, fail(503, "The web page has not been built."))
			return
		}
	}
	if strings.HasPrefix(name, "assets/") {
		// Vite puts a hash in these names, so they never change.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}

// file never lists a folder and never serves hidden files.
func (s *Server) file(name string) ([]byte, bool) {
	if s.d.Web == nil || !fs.ValidPath(name) {
		return nil, false
	}
	for _, p := range strings.Split(name, "/") {
		if strings.HasPrefix(p, ".") {
			return nil, false
		}
	}
	st, err := fs.Stat(s.d.Web, name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	b, err := fs.ReadFile(s.d.Web, name)
	return b, err == nil
}
