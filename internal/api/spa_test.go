package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func spaGet(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestSPA(t *testing.T) {
	h := SPA(fstest.MapFS{
		"index.html":       {Data: []byte("<html>app</html>")},
		"assets/app.1a.js": {Data: []byte("console.log(1)")},
		"favicon.svg":      {Data: []byte("<svg/>")},
	})
	cases := []struct {
		method, path string
		code         int
		body, cache  string
	}{
		{"GET", "/", 200, "app", "no-cache"},
		{"GET", "/index.html", 200, "app", "no-cache"},
		{"GET", "/projects/my-app/settings", 200, "app", "no-cache"},
		{"GET", "/projects/", 200, "app", "no-cache"},
		{"GET", "/assets/app.1a.js", 200, "console.log(1)", "public, max-age=31536000, immutable"},
		{"GET", "/favicon.svg", 200, "<svg/>", "no-cache"},
		{"GET", "/assets/missing.js", 404, "", ""},
		{"GET", "/assets", 200, "app", "no-cache"}, // a client route, not a file
		{"GET", "/apix", 200, "app", "no-cache"},   // only /api itself is reserved
		{"GET", "/../../etc/passwd", 200, "app", "no-cache"},
		{"GET", "/api/nope", 404, "not found", ""},
		{"GET", "/api", 404, "not found", ""},
		{"POST", "/api/nope", 404, "not found", ""},
		{"GET", "/auth/whatever", 404, "not found", ""},
		{"GET", "/hooks/github", 404, "not found", ""},
		{"HEAD", "/", 200, "", "no-cache"},
		{"POST", "/", 405, "", ""},
		{"DELETE", "/assets/app.1a.js", 405, "", ""},
	}
	for _, c := range cases {
		rec := spaGet(h, c.method, c.path)
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != c.code || !strings.Contains(string(body), c.body) {
			t.Errorf("%s %s: %d %q", c.method, c.path, rec.Code, body)
		}
		if got := rec.Header().Get("Cache-Control"); c.cache != "" && got != c.cache {
			t.Errorf("%s %s: Cache-Control %q, want %q", c.method, c.path, got, c.cache)
		}
	}
	if ct := spaGet(h, "GET", "/assets/app.1a.js").Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("content type %q", ct)
	}
	if ct := spaGet(h, "GET", "/api/x").Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("api 404 content type %q", ct)
	}
}

func TestSPAWithoutBuild(t *testing.T) {
	h := SPA(fstest.MapFS{})
	if rec := spaGet(h, "GET", "/"); rec.Code != 404 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	rec := spaGet(h, "GET", "/")
	want := "default-src 'self'; img-src 'self' https://avatars.githubusercontent.com data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://github.com"
	if got := rec.Header().Get("Content-Security-Policy"); got != want {
		t.Errorf("CSP %q", got)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("%v", rec.Header())
	}
	if rec.Header().Get("Strict-Transport-Security") != "" {
		t.Error("HSTS over plain http")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Error("no HSTS over https")
	}
	req = httptest.NewRequest("GET", "https://x/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS for a TLS request")
	}
}
