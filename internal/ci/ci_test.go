package ci

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const repoID = 42

// github is a stand-in for GitHub's token issuer.
type github struct {
	*httptest.Server
	key *rsa.PrivateKey
}

func newGitHub(t *testing.T) *github {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &github{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": g.URL, "jwks_uri": g.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

func (g *github) token(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "k"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(sig).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type fixture struct {
	*testing.T
	gh     *github
	srv    *Server
	web    *httptest.Server
	store  *store.Store
	sha    string
	proj   core.Project
	docker string // log of docker calls
}

// newFixture has one Actions project, "shop", with a Flask service and a
// build-time and a runtime value, plus a fake docker.
func newFixture(t *testing.T) *fixture {
	ctx := context.Background()
	dir := t.TempDir()
	f := &fixture{T: t, gh: newGitHub(t), docker: filepath.Join(dir, "docker.log")}

	repo := filepath.Join(dir, "repo")
	write(t, filepath.Join(repo, "api/app.py"), "app = 1\n")
	write(t, filepath.Join(repo, "api/requirements.txt"), "flask\ngunicorn\n")
	for _, args := range [][]string{{"init", "-qb", "main"}, {"add", "."}, {"commit", "-qm", "first"}} {
		git(t, repo, args...)
	}
	f.sha = git(t, repo, "rev-parse", "HEAD")

	bin := filepath.Join(dir, "bin")
	write(t, filepath.Join(bin, "docker"), `#!/bin/sh
printf '%s\n' "docker $*" >> '`+f.docker+`'
while [ $# -gt 0 ]; do
  case "$1" in
    --config) cat "$2/config.json" >> '`+f.docker+`' ;;
    --secret) cat "${2#*src=}" >> '`+f.docker+`' ;;
    --metadata-file) echo '{"containerimage.digest":"sha256:`+strings.Repeat("a", 64)+`"}' > "$2" ;;
    --password-stdin) cat >/dev/null ;;
  esac
  shift
done
`)
	os.Chmod(filepath.Join(bin, "docker"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	priv, pub := filepath.Join(dir, "keys/private"), filepath.Join(dir, "keys/public")
	must(t, secrets.GenerateKeys(priv, pub))
	opener, err := secrets.LoadOpener(priv)
	must(t, err)
	sealer, err := secrets.LoadSealer(pub)
	must(t, err)
	seal := func(v string) []byte {
		b, err := sealer.Seal([]byte(v))
		must(t, err)
		return b
	}

	f.store, err = store.Open(ctx, filepath.Join(dir, "db"))
	must(t, err)
	t.Cleanup(func() { f.store.Close() })
	f.proj, err = f.store.CreateProject(ctx, store.NewProject{
		Slug: "shop", RepoID: repoID, RepoFullName: "Me/Shop", DefaultBranch: "main", BuildMode: core.BuildActions,
		Services: []core.Service{{Name: "api", Type: core.ServiceWeb, Framework: core.FrameworkFlask, Root: "api", Context: "api", Port: 8000, HealthPath: "/"}},
		EnvVars: []store.NewEnvVar{
			{Env: core.EnvProd, Key: "BUILD_VALUE", Ciphertext: seal("it's built"), BuildTime: true},
			{Env: core.EnvProd, Key: "RUNTIME_ONLY", Ciphertext: seal("never-in-ci")},
		},
	})
	must(t, err)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.srv = &Server{
		Store: f.store, Queue: queue.New(f.store.DB()), TempDir: dir, Issuer: f.gh.URL, Log: log,
		Engine: &rollout.Engine{
			Store: f.store, Secrets: opener, HashKey: []byte("k"), WorkDir: dir, LogDir: dir, Log: log,
			Git:    &source.Git{Dir: filepath.Join(dir, "git")},
			Policy: func(string) core.Policy { return core.Policy{} },
			Limits: core.Limits{MemoryMB: 512, CPUs: 1, PIDs: 256},
			Remote: func(context.Context, int64, string) (source.Remote, error) {
				return source.Remote{Key: "42", URL: repo, Local: true}, nil
			},
		},
	}
	f.web = httptest.NewServer(f.srv.Handler())
	t.Cleanup(f.web.Close)
	f.srv.DashboardURL = f.web.URL
	return f
}

func (f *fixture) claims(change map[string]any) map[string]any {
	c := map[string]any{
		"iss": f.gh.URL, "aud": f.web.URL, "sub": "repo:Me/Shop", "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(),
		"repository_id": "42", "repository": "Me/Shop", "ref": "refs/heads/main", "sha": f.sha,
		"event_name": "push", "workflow_ref": "Me/Shop/.github/workflows/shiplet.yml@refs/heads/main",
	}
	for k, v := range change {
		c[k] = v
	}
	return c
}

func (f *fixture) call(method, path, token string, body any) (int, map[string]any) {
	f.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, f.web.URL+path, bytes.NewReader(b))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	must(f.T, err)
	defer res.Body.Close()
	var out map[string]any
	must(f.T, json.NewDecoder(res.Body).Decode(&out))
	return res.StatusCode, out
}

func (f *fixture) good() string { return f.gh.token(f.T, f.gh.key, f.claims(nil)) }

func TestIdentity(t *testing.T) {
	f := newFixture(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, c := range map[string]struct {
		change map[string]any
		code   int
	}{
		"good":                 {nil, 200},
		"manual run":           {map[string]any{"event_name": "workflow_dispatch"}, 200},
		"other server":         {map[string]any{"aud": "https://other.example.com"}, 401},
		"other issuer":         {map[string]any{"iss": "https://evil.example.com"}, 401},
		"expired":              {map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}, 401},
		"other repo":           {map[string]any{"repository_id": "43"}, 404},
		"no repo":              {map[string]any{"repository_id": ""}, 403},
		"other branch":         {map[string]any{"ref": "refs/heads/x", "workflow_ref": "Me/Shop/.github/workflows/shiplet.yml@refs/heads/x"}, 404},
		"dev is off":           {map[string]any{"ref": "refs/heads/dev", "workflow_ref": "Me/Shop/.github/workflows/shiplet.yml@refs/heads/dev"}, 404},
		"tag":                  {map[string]any{"ref": "refs/tags/main", "workflow_ref": "Me/Shop/.github/workflows/shiplet.yml@refs/tags/main"}, 403},
		"pull request":         {map[string]any{"event_name": "pull_request"}, 403},
		"pull request target":  {map[string]any{"event_name": "pull_request_target"}, 403},
		"other workflow":       {map[string]any{"workflow_ref": "Me/Shop/.github/workflows/x.yml@refs/heads/main"}, 403},
		"workflow of a branch": {map[string]any{"workflow_ref": "Me/Shop/.github/workflows/shiplet.yml@refs/heads/x"}, 403},
		"workflow elsewhere":   {map[string]any{"workflow_ref": "Evil/Shop/.github/workflows/shiplet.yml@refs/heads/main"}, 403},
		"bad commit":           {map[string]any{"sha": "--upload-pack=x"}, 403},
	} {
		t.Run(name, func(t *testing.T) {
			if code, out := f.call("POST", "/ci/v1/plan", f.gh.token(t, f.gh.key, f.claims(c.change)), nil); code != c.code {
				t.Errorf("got %d %v, want %d", code, out, c.code)
			}
		})
	}
	if code, _ := f.call("POST", "/ci/v1/plan", f.gh.token(t, other, f.claims(nil)), nil); code != 401 {
		t.Errorf("foreign signature: %d", code)
	}
	if code, _ := f.call("POST", "/ci/v1/plan", "", nil); code != 401 {
		t.Errorf("no token: %d", code)
	}
}

func TestServerBuiltProjectIsNotExposed(t *testing.T) {
	f := newFixture(t)
	f.proj.BuildMode = core.BuildServer
	must(t, f.store.UpdateProject(context.Background(), f.proj))
	if code, _ := f.call("POST", "/ci/v1/plan", f.good(), nil); code != 404 {
		t.Errorf("got %d", code)
	}
}

func TestDeployChecks(t *testing.T) {
	f := newFixture(t)
	digest := "sha256:" + strings.Repeat("b", 64)
	tag := f.sha[:12] + "-0123abcd"
	body := func(img map[string]string) map[string]any {
		return map[string]any{"project": "shop", "env": "prod", "images": map[string]any{"api": img}, "registryUser": "me", "registryToken": "tok"}
	}
	for name, b := range map[string]any{
		"digest is a flag": body(map[string]string{"tag": tag, "digest": "--x"}),
		"no digest":        body(map[string]string{"tag": tag}),
		"other commit":     body(map[string]string{"tag": "000000000000-0123abcd", "digest": digest}),
		"tag with path":    body(map[string]string{"tag": tag + "/../x", "digest": digest}),
		"reuse unknown":    body(map[string]string{"reuse": "shiplet/other/prod/api:x"}),
		"missing service":  map[string]any{"project": "shop", "env": "prod"},
		"other project":    map[string]any{"project": "bank", "env": "prod"},
		"other env":        map[string]any{"project": "shop", "env": "dev"},
	} {
		if code, out := f.call("POST", "/ci/v1/deploy", f.good(), b); code < 400 || code >= 500 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if b, _ := os.ReadFile(f.docker); strings.Contains(string(b), "pull") {
		t.Errorf("docker was used: %s", b)
	}

	code, out := f.call("POST", "/ci/v1/deploy", f.good(), body(map[string]string{"tag": tag, "digest": digest}))
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	imgs, _ := f.store.GetDeploymentImages(context.Background(), int64(out["id"].(float64)))
	if len(imgs) != 1 || imgs[0].Image != "shiplet/shop/prod/api:"+tag {
		t.Errorf("images %+v", imgs)
	}
	// Another repository cannot see it.
	if code, _ := f.call("GET", "/ci/v1/deployments/1", f.gh.token(t, f.gh.key, f.claims(map[string]any{"repository_id": "43"})), nil); code != 404 {
		t.Errorf("foreign status: %d", code)
	}
	if left, _ := filepath.Glob(filepath.Join(f.srv.TempDir, "registry-*")); len(left) != 0 {
		t.Errorf("credentials left behind: %v", left)
	}
}

// TestAction runs the real action script against the real server.
func TestAction(t *testing.T) {
	for _, tool := range []string{"bash", "jq", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	f := newFixture(t)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer request-token" || r.URL.Query().Get("audience") != f.web.URL {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"value": f.good()})
	}))
	defer tokens.Close()

	// Stands in for the worker.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		for ctx.Err() == nil {
			f.store.SetDeploymentStatus(ctx, 1, core.DeployFailed, "health check failed")
			time.Sleep(50 * time.Millisecond)
		}
	}()

	script, _ := filepath.Abs("../../action/deploy.sh")
	cmd := exec.Command("bash", script)
	cmd.Dir = filepath.Join(filepath.Dir(f.docker), "repo")
	cmd.Env = append(os.Environ(), "SHIPLET_URL="+f.web.URL+"/", "REGISTRY_USER=me", "REGISTRY_TOKEN=job-token", "REPO_URL=https://github.com/Me/Shop",
		"ACTIONS_ID_TOKEN_REQUEST_URL="+tokens.URL+"/?v=1", "ACTIONS_ID_TOKEN_REQUEST_TOKEN=request-token")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil || !strings.Contains(out, "::error::shop: health check failed") {
		t.Fatalf("a failed deploy must fail the workflow: %v\n%s", err, out)
	}
	if !strings.Contains(out, "::add-mask::it's built") {
		t.Errorf("build value not masked:\n%s", out)
	}
	logged, _ := os.ReadFile(f.docker)
	for _, want := range []string{
		"-t ghcr.io/me/shop/shop/prod/api:" + f.sha[:12] + "-",
		"--build-arg " + core.BuildHashArg + "=",
		`BUILD_VALUE='it'\''s built'`,
		"pull --quiet ghcr.io/me/shop/shop/prod/api@sha256:" + strings.Repeat("a", 64),
		`"auth":"bWU6am9iLXRva2Vu"`,
	} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("docker log misses %q:\n%s", want, logged)
		}
	}
	if strings.Contains(out+string(logged), "never-in-ci") {
		t.Error("a runtime value reached CI")
	}
}

func TestWorkflow(t *testing.T) {
	w := NewWorkflow(core.Project{RepoFullName: "me/shop", DefaultBranch: "feature/x"}, []string{"main", "dev", "main"}, "https://shiplet.example.com", "o/shiplet/action@abc", "arm64")
	for _, want := range []string{`branches: ["dev", "main"]`, "ubuntu-24.04-arm", "uses: o/shiplet/action@abc", "url: https://shiplet.example.com", "group: shiplet-${{ github.ref }}"} {
		if !strings.Contains(w.Content, want) {
			t.Errorf("missing %q in\n%s", want, w.Content)
		}
	}
	if !strings.HasPrefix(w.CommitURL, "https://github.com/me/shop/new/feature/x?filename=.github%2Fworkflows%2Fshiplet.yml&value=") {
		t.Error(w.CommitURL)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(body), 0o644))
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}
