//go:build stack

package stack

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	hookSecret = "hook-secret-of-the-fake"
	repoToken  = "ghs_repo_token"
	repoID     = 4711
	repoName   = "me/shop"
)

// gitHub pretends to be github.com and api.github.com. The sandbox points
// those names here and trusts our certificate, so Shiplet runs unchanged.
type gitHub struct {
	repos  string // folder with bare repositories, served over plain HTTP
	appKey []byte

	mu       sync.Mutex
	statuses []string // "sha state"
	denied   int      // git requests without the right token
}

func startGitHub(t *testing.T, addr, caFile string) *gitHub {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	g := &gitHub{
		repos:  t.TempDir(),
		appKey: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
	}
	cert, ca := certificate(t, "github.com", "api.github.com")
	must(t, os.WriteFile(caFile, ca, 0o644))

	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST api.github.com/app-manifests/{code}/conversions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{"id": 1, "slug": "shiplet-test", "client_id": "Iv1.x", "client_secret": "client-secret",
			"webhook_secret": hookSecret, "pem": string(g.appKey), "html_url": "https://github.com/apps/shiplet-test",
			"owner": map[string]any{"id": 7, "type": "User"}})
	})
	mux.HandleFunc("POST github.com/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("client_secret") != "client-secret" || r.Form.Get("code_verifier") == "" {
			reply(w, map[string]string{"error": "bad_verification_code"})
			return
		}
		reply(w, map[string]string{"access_token": "user-" + r.Form.Get("code")})
	})
	mux.HandleFunc("GET api.github.com/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer user-owner" {
			reply(w, map[string]any{"id": 7, "login": "me"})
			return
		}
		reply(w, map[string]any{"id": 8, "login": "stranger"})
	})
	mux.HandleFunc("GET api.github.com/app/installations", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []map[string]any{{"id": 99}})
	})
	mux.HandleFunc("POST api.github.com/app/installations/99/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{"token": repoToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	})
	mux.HandleFunc("GET api.github.com/installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"repositories": []map[string]any{{"id": repoID, "full_name": repoName, "private": true, "default_branch": "main", "pushed_at": time.Now().UTC()}}})
	})
	mux.HandleFunc("POST api.github.com/repos/me/shop/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ State string }
		json.NewDecoder(r.Body).Decode(&in)
		g.mu.Lock()
		g.statuses = append(g.statuses, r.PathValue("sha")+" "+in.State)
		g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		reply(w, map[string]any{})
	})
	files := http.FileServer(http.Dir(g.repos))
	mux.HandleFunc("GET github.com/me/", func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != repoToken {
			g.mu.Lock()
			g.denied++
			g.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	})
	l, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}})
	must(t, err)
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return g
}

func certificate(t *testing.T, hosts ...string) (tls.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "Shiplet test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		DNSNames: hosts, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	must(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// workTree is the developer's copy of the repository.
type workTree struct {
	*testing.T
	gh  *gitHub
	dir string
}

func (g *gitHub) create(t *testing.T, example string) *workTree {
	w := &workTree{t, g, filepath.Join(t.TempDir(), "shop")}
	run(t, "", "cp", "-r", example, w.dir)
	bare := filepath.Join(g.repos, repoName+".git")
	run(t, "", "git", "init", "-q", "--bare", "-b", "main", bare)
	run(t, w.dir, "git", "init", "-q", "-b", "main")
	run(t, w.dir, "git", "remote", "add", "origin", bare)
	return w
}

func (w *workTree) edit(file, old, new string) {
	w.Helper()
	p := filepath.Join(w.dir, file)
	b, err := os.ReadFile(p)
	must(w.T, err)
	if !strings.Contains(string(b), old) {
		w.Fatalf("%s has no %q", file, old)
	}
	must(w.T, os.WriteFile(p, []byte(strings.ReplaceAll(string(b), old, new)), 0o644))
}

// push commits everything and returns the commit. It does not send a webhook.
func (w *workTree) push(branch, msg string) string {
	w.Helper()
	run(w.T, w.dir, "git", "checkout", "-q", "-B", branch)
	run(w.T, w.dir, "git", "add", "-A")
	run(w.T, w.dir, "git", "-c", "user.name=dev", "-c", "user.email=dev@example.com", "commit", "-q", "--allow-empty", "-m", msg)
	run(w.T, w.dir, "git", "push", "-q", "-f", "origin", branch)
	run(w.T, filepath.Join(w.gh.repos, repoName+".git"), "git", "update-server-info")
	return run(w.T, w.dir, "git", "rev-parse", "HEAD")
}

func pushEvent(branch, sha, msg string) []byte {
	b, _ := json.Marshal(map[string]any{
		"ref": "refs/heads/" + branch, "after": sha, "repository": map[string]any{"id": repoID},
		"head_commit": map[string]any{"message": msg, "author": map[string]any{"name": "dev"}},
	})
	return b
}

func sign(body []byte, secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// client reaches everything under the test domain through the real Caddy.
func client(jar http.CookieJar) *http.Client {
	return &http.Client{
		Jar: jar, Timeout: time.Minute,
		Transport:     &http.Transport{Dial: func(string, string) (net.Conn, error) { return net.Dial("tcp", "127.0.0.1:80") }},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func query(t *testing.T, link, key string) string {
	t.Helper()
	u, err := url.Parse(link)
	must(t, err)
	if u.Query().Get(key) == "" {
		t.Fatalf("no %s in %q", key, link)
	}
	return u.Query().Get(key)
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var _ = fmt.Sprint
