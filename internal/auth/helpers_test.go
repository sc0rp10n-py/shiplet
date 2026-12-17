package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const dashboard = "http://shiplet.example.com"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type ghUser struct {
	ID    int64
	Login string
}

// fakeGH is the parts of GitHub that setup and login talk to. The test plays
// the browser, so there is no authorize page, only the code it would create.
type fakeGH struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	pem         string
	ownerType   string
	ownerID     int64
	conversions int
	usedCodes   map[string]bool
	codes       map[string]grant // login code -> who and for which PKCE challenge
	tokens      map[string]ghUser
	exchanges   []url.Values
}

type grant struct {
	user      ghUser
	challenge string
}

func newFakeGH(t *testing.T) *fakeGH {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGH{t: t, ownerType: "User", ownerID: 7, usedCodes: map[string]bool{}, codes: map[string]grant{}, tokens: map[string]ghUser{},
		pem: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGH) serve(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app-manifests/"):
		g.conversions++
		code := strings.Split(r.URL.Path, "/")[2]
		if g.usedCodes[code] || !strings.HasPrefix(code, "good") {
			reply(404, map[string]string{"message": "Not Found"})
			return
		}
		g.usedCodes[code] = true
		reply(201, map[string]any{"id": 4242, "slug": "shiplet-abc", "client_id": "Iv1.abc", "client_secret": "the-client-secret",
			"webhook_secret": "the-webhook-secret", "pem": g.pem, "html_url": "https://github.com/apps/shiplet-abc",
			"owner": map[string]any{"id": g.ownerID, "type": g.ownerType}})

	case r.Method == "POST" && r.URL.Path == "/login/oauth/access_token":
		r.ParseForm()
		g.exchanges = append(g.exchanges, r.PostForm)
		gr, ok := g.codes[r.PostForm.Get("code")]
		delete(g.codes, r.PostForm.Get("code")) // codes work once
		if !ok || r.PostForm.Get("client_id") != "Iv1.abc" || r.PostForm.Get("client_secret") != "the-client-secret" ||
			r.PostForm.Get("redirect_uri") != dashboard+"/auth/callback" ||
			github.Challenge(r.PostForm.Get("code_verifier")) != gr.challenge {
			reply(200, map[string]string{"error": "bad_verification_code"})
			return
		}
		tok := "gho_" + gr.user.Login
		g.tokens[tok] = gr.user
		reply(200, map[string]string{"access_token": tok, "token_type": "bearer"})

	case r.URL.Path == "/user":
		u, ok := g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			reply(401, map[string]string{"message": "Bad credentials"})
			return
		}
		reply(200, map[string]any{"id": u.ID, "login": u.Login})

	default:
		reply(404, map[string]string{"message": "no route"})
	}
}

// authorize is what GitHub does when the user clicks "Authorize": it checks
// the request and returns the callback the browser is sent to.
func (g *fakeGH) authorize(t *testing.T, location string, user ghUser) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, g.srv.URL+"/login/oauth/authorize?") {
		t.Fatalf("login redirects to %q", location)
	}
	q := u.Query()
	if q.Get("client_id") != "Iv1.abc" || q.Get("redirect_uri") != dashboard+"/auth/callback" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Fatalf("authorize query = %v", q)
	}
	code := "code-" + user.Login + "-" + q.Get("state")[:6]
	g.mu.Lock()
	g.codes[code] = grant{user, q.Get("code_challenge")}
	g.mu.Unlock()
	return "/auth/callback?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(q.Get("state"))
}

// ---------------------------------------------------------------- site

type site struct {
	t         *testing.T
	st        *store.Store
	a         *Auth
	srv       *httptest.Server
	gh        *fakeGH
	clk       *clock
	installed int
	ip        string
}

func newSite(t *testing.T) *site {
	t.Helper()
	dir := t.TempDir()
	if err := secrets.GenerateKeys(filepath.Join(dir, "priv"), filepath.Join(dir, "pub")); err != nil {
		t.Fatal(err)
	}
	sealer, err := secrets.LoadSealer(filepath.Join(dir, "pub"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &site{t: t, st: st, gh: newFakeGH(t), clk: &clock{t: time.Now()}, ip: "203.0.113.9"}
	cfg := config.Config{BaseDomain: "example.com", DashboardHost: "shiplet.example.com", Scheme: "http"}
	s.a = New(Options{
		Config: cfg, Store: st, Version: "test", Now: s.clk.Now, BcryptCost: 4,
		GitHub:      &github.Setup{Config: cfg, Store: st, Sealer: sealer, Endpoints: github.Endpoints{Web: s.gh.srv.URL, API: s.gh.srv.URL}},
		OnInstalled: func(context.Context) { s.installed++ },
	})
	mux := http.NewServeMux()
	s.a.Routes(mux)
	s.a.ProtectedRoutes(mux)
	mux.Handle("GET /api/secret", s.a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := core.PrincipalFrom(r.Context())
		json.NewEncoder(w).Encode(map[string]any{"login": p.Username, "role": p.Role, "ok": ok})
	})))
	mux.Handle("POST /api/change", s.a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// browser is a client with its own cookies that never follows redirects.
type browser struct {
	s   *site
	c   *http.Client
	jar *cookiejar.Jar
	ip  string
}

func (s *site) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{s: s, jar: jar, ip: s.ip, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type reply struct {
	Status int
	Header http.Header
	Body   string
}

func (r reply) Location() string { return r.Header.Get("Location") }

func (b *browser) do(method, path string, body any, h map[string]string) reply {
	b.s.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, b.s.srv.URL+path, rd)
	if err != nil {
		b.s.t.Fatal(err)
	}
	req.Header.Set("X-Real-IP", b.ip)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.s.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, resp.Header, string(data)}
}

func (b *browser) get(path string) reply { return b.do("GET", path, nil, nil) }

// post sends what the dashboard's own JavaScript would.
func (b *browser) post(path string, body any) reply {
	return b.do("POST", path, body, map[string]string{"Origin": dashboard, "Sec-Fetch-Site": "same-origin"})
}

func (b *browser) cookie(name string) string {
	u, _ := url.Parse(b.s.srv.URL)
	for _, c := range b.jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (b *browser) state() map[string]any {
	b.s.t.Helper()
	r := b.get("/api/state")
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil || r.Status != 200 {
		b.s.t.Fatalf("state: %d %q", r.Status, r.Body)
	}
	return m
}

func (b *browser) phase() string { return b.state()["phase"].(string) }

// ---------------------------------------------------------------- steps

func (s *site) newCode() string {
	s.t.Helper()
	code, err := NewSetupCode(context.Background(), s.st)
	if err != nil {
		s.t.Fatal(err)
	}
	return code
}

func (b *browser) mustStatus(r reply, want int, what string) reply {
	b.s.t.Helper()
	if r.Status != want {
		b.s.t.Fatalf("%s: status %d, want %d (%s)", what, r.Status, want, r.Body)
	}
	return r
}

// unlock, create and install the App. Ends with the browser on the login phase.
func (b *browser) setUpApp() {
	b.s.t.Helper()
	b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": b.s.newCode()}), 204, "unlock")
	b.createApp()
	b.mustStatus(b.get("/auth/installed?installation_id=1&setup_action=install"), 302, "installed")
}

func (b *browser) createApp() {
	b.s.t.Helper()
	r := b.mustStatus(b.post("/api/setup/manifest", map[string]string{}), 200, "manifest")
	var form struct{ Action, Manifest string }
	json.Unmarshal([]byte(r.Body), &form)
	u, _ := url.Parse(form.Action)
	b.mustStatus(b.get("/auth/app-created?code=good1&state="+url.QueryEscape(u.Query().Get("state"))), 302, "app-created")
}

// logIn runs the whole GitHub login as the given user and returns the callback reply.
func (b *browser) logIn(u ghUser) reply {
	b.s.t.Helper()
	r := b.mustStatus(b.get("/auth/login"), 302, "login")
	return b.get(b.s.gh.authorize(b.s.t, r.Location(), u))
}
