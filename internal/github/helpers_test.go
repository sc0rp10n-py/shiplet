package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeClock is a settable time source.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// request is one call the fake GitHub received.
type request struct {
	Method, Path, Query, Auth string
	Body                      string
}

// fakeGH is just enough of GitHub's API.
type fakeGH struct {
	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey
	clk *fakeClock

	mu            sync.Mutex
	reqs          []request
	installations []installation
	repos         map[int64][]apiRepo // by installation
	tokenScopes   map[string]tokenScope
	tokenN        int
	expiresIn     time.Duration
	statusCode    int // when set, answers statuses calls with it
	reposStatus   int // when set, answers repository lists with it
	rateLimited   bool
	conversion    map[string]any
	usedCodes     map[string]bool
}

type tokenScope struct {
	Installation int64
	Body         map[string]any
}

func newFakeGH(t *testing.T, clk *fakeClock) *fakeGH {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGH{t: t, key: key, clk: clk, repos: map[int64][]apiRepo{}, tokenScopes: map[string]tokenScope{},
		expiresIn: time.Hour, usedCodes: map[string]bool{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGH) pem() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(g.key)}))
}

func (g *fakeGH) endpoints() Endpoints { return Endpoints{Web: g.srv.URL, API: g.srv.URL} }

func (g *fakeGH) calls(method, pathPrefix string) []request {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []request
	for _, r := range g.reqs {
		if r.Method == method && strings.HasPrefix(r.Path, pathPrefix) {
			out = append(out, r)
		}
	}
	return out
}

func (g *fakeGH) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// checkJWT verifies an App JWT the way GitHub would.
func (g *fakeGH) checkJWT(auth string) bool {
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(&g.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct{ Iat, Exp, Iss int64 }
	json.Unmarshal(raw, &c)
	now := g.clk.Now().Unix()
	return string(hdr) == `{"alg":"RS256","typ":"JWT"}` && c.Exp-now <= 600 && c.Exp-now > 0 && c.Iat <= now && c.Iss == 4242
}

func (g *fakeGH) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	g.mu.Lock()
	g.reqs = append(g.reqs, request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), string(body)})
	g.mu.Unlock()
	auth := r.Header.Get("Authorization")
	path := r.URL.Path
	switch {
	case r.Method == "POST" && strings.HasPrefix(path, "/app-manifests/"):
		code := strings.Split(path, "/")[2]
		g.mu.Lock()
		used, conv := g.usedCodes[code], g.conversion
		g.usedCodes[code] = true
		g.mu.Unlock()
		if used || conv == nil {
			g.reply(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		g.reply(w, 201, conv)

	case path == "/app/installations":
		if !g.checkJWT(auth) {
			g.reply(w, 401, map[string]string{"message": "bad jwt"})
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		g.reply(w, 200, slicePage(g.installations, page))

	case r.Method == "POST" && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		if !g.checkJWT(auth) {
			g.reply(w, 401, map[string]string{"message": "bad jwt"})
			return
		}
		id, _ := strconv.ParseInt(strings.Split(path, "/")[3], 10, 64)
		g.mu.Lock()
		known := false
		for _, in := range g.installations {
			known = known || in.ID == id
		}
		g.tokenN++
		tok := fmt.Sprintf("ghs_token%d", g.tokenN)
		var b map[string]any
		json.Unmarshal(body, &b)
		g.tokenScopes[tok] = tokenScope{id, b}
		exp := g.clk.Now().Add(g.expiresIn)
		g.mu.Unlock()
		if !known {
			g.reply(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		g.reply(w, 201, map[string]any{"token": tok, "expires_at": exp.Format(time.RFC3339)})

	case path == "/installation/repositories":
		g.mu.Lock()
		sc, ok := g.tokenScopes[strings.TrimPrefix(auth, "Bearer ")]
		g.mu.Unlock()
		if !ok {
			g.reply(w, 401, map[string]string{"message": "bad token"})
			return
		}
		if g.reposStatus != 0 {
			if g.rateLimited {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", "1900000000")
			}
			g.reply(w, g.reposStatus, map[string]string{"message": "nope"})
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		g.reply(w, 200, map[string]any{"total_count": len(g.repos[sc.Installation]), "repositories": slicePage(g.repos[sc.Installation], page)})

	case r.Method == "POST" && strings.Contains(path, "/statuses/"):
		g.mu.Lock()
		code := g.statusCode
		g.mu.Unlock()
		if code != 0 {
			g.reply(w, code, map[string]string{"message": "boom"})
			return
		}
		g.reply(w, 201, map[string]string{})

	default:
		g.reply(w, 404, map[string]string{"message": "no such route " + path})
	}
}

func slicePage[T any](all []T, page int) []T {
	if page < 1 {
		page = 1
	}
	lo := (page - 1) * perPage
	if lo >= len(all) {
		return []T{}
	}
	return all[lo:min(lo+perPage, len(all))]
}

// ---------------------------------------------------------------- environment

type env struct {
	t      *testing.T
	st     *store.Store
	q      *queue.Queue
	opener core.Opener
	sealer core.Sealer
	clk    *fakeClock
	gh     *fakeGH
	cfg    config.Config
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	if err := secrets.GenerateKeys(filepath.Join(dir, "priv"), filepath.Join(dir, "pub")); err != nil {
		t.Fatal(err)
	}
	opener, err := secrets.LoadOpener(filepath.Join(dir, "priv"))
	if err != nil {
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
	clk := &fakeClock{t: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	return &env{t: t, st: st, q: queue.New(st.DB()), opener: opener, sealer: sealer, clk: clk, gh: newFakeGH(t, clk),
		cfg: config.Config{BaseDomain: "example.com", DashboardHost: "shiplet.example.com", Scheme: "https"}}
}

func (e *env) client() *Client {
	return &Client{Store: e.st, Queue: e.q, Opener: e.opener, Dashboard: e.cfg.DashboardURL(),
		Endpoints: e.gh.endpoints(), Now: e.clk.Now, Log: quiet}
}

func (e *env) setup() *Setup {
	return &Setup{Config: e.cfg, Store: e.st, Sealer: e.sealer, Endpoints: e.gh.endpoints()}
}

// seedApp stores an App the way Convert does.
func (e *env) seedApp() {
	e.t.Helper()
	ctx := context.Background()
	sealed, err := e.sealer.Seal([]byte(e.gh.pem()))
	if err != nil {
		e.t.Fatal(err)
	}
	info, _ := json.Marshal(App{ID: 4242, Slug: "shiplet-test", ClientID: "Iv1.abc", OwnerID: 7, OwnerType: "User"})
	for k, v := range map[string][]byte{KeyPrivateKey: sealed, KeyApp: info, KeyWebhookSecret: []byte("hook-secret")} {
		if err := e.st.SetSetting(ctx, k, v); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) project(slug string, repoID int64, mode core.BuildMode) core.Project {
	e.t.Helper()
	p, err := e.st.CreateProject(context.Background(), store.NewProject{
		Slug: slug, RepoID: repoID, RepoFullName: "me/" + slug, DefaultBranch: "main", BuildMode: mode,
		Services: []core.Service{{Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkNode, Root: ".", Context: ".", Port: 3000, HealthPath: "/"}},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) envOf(p core.Project, name core.EnvName) core.Environment {
	e.t.Helper()
	v, err := e.st.GetEnvironmentByName(context.Background(), p.ID, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) enableDev(p core.Project) core.Environment {
	e.t.Helper()
	v := e.envOf(p, core.EnvDev)
	v.Enabled = true
	if err := e.st.UpdateEnvironment(context.Background(), v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) repo(id, installation int64, name string) {
	e.t.Helper()
	err := e.st.UpsertRepos(context.Background(), []core.Repo{{ID: id, InstallationID: installation, FullName: name, DefaultBranch: "main"}})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) deployments(envID int64) []core.Deployment {
	e.t.Helper()
	l, err := e.st.ListDeployments(context.Background(), envID, 0, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

type taskRow struct{ Kind, Lock, Payload, State string }

func (e *env) tasks() []taskRow {
	e.t.Helper()
	rows, err := e.st.DB().Query("SELECT kind, lock, payload, state FROM tasks ORDER BY id")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []taskRow
	for rows.Next() {
		var r taskRow
		if err := rows.Scan(&r.Kind, &r.Lock, &r.Payload, &r.State); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func sha(n int) string { return fmt.Sprintf("%040x", n) }

func fmtInt(n int64) string { return strconv.FormatInt(n, 10) }
