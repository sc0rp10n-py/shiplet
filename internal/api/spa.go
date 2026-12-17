package api

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// SecurityHeaders sets the headers every response carries. HSTS is sent only
// for requests that arrived over https (directly, or through the proxy).
func SecurityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; img-src 'self' https://avatars.githubusercontent.com data:; " +
		"style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; " +
		"form-action 'self' https://github.com"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		// Not "no-referrer": browsers then send "Origin: null" on same-origin
		// POSTs, which would fail the origin check.
		h.Set("Referrer-Policy", "same-origin")
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// outsideSPA are the path prefixes that never fall back to index.html.
var outsideSPA = []string{"/api", "/auth", "/hooks", "/ci"}

// SPA serves the built UI. Unknown GET paths get index.html so that client
// routes work on reload, except below /api, /auth, /hooks and /ci (404) and
// missing files in /assets/ (404).
func SPA(dist fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		for _, prefix := range outsideSPA {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				writeError(w, http.StatusNotFound, "not found")
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+p), "/")
		if name == "" {
			name = "index.html"
		}
		if serveFile(w, r, dist, name) {
			return
		}
		if strings.HasPrefix(name, "assets/") || !serveFile(w, r, dist, "index.html") {
			http.NotFound(w, r)
		}
	})
}

// serveFile serves a regular file and reports whether it exists.
func serveFile(w http.ResponseWriter, r *http.Request, dist fs.FS, name string) bool {
	f, err := dist.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		body, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		rs = bytes.NewReader(body)
	}
	switch {
	case strings.HasPrefix(name, "assets/"):
		// File names carry a content hash.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, rs)
	return true
}
