package caddy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// These tests use a real Caddy repo with Caddy running on this machine
// (Linux, Docker, port 80 reachable). They only run when SHIPLET_CADDY_DIR is
// set. All sites they create are named caddytest-* and removed afterwards.

func realManager(t *testing.T) *Manager {
	t.Helper()
	dir := os.Getenv("SHIPLET_CADDY_DIR")
	if dir == "" {
		t.Skip("SHIPLET_CADDY_DIR is not set")
	}
	m := New(Options{Dir: dir, Scheme: "http", TempDir: t.TempDir(), Timeout: 3 * time.Minute})
	if ok, err := m.Running(context.Background()); err != nil || !ok {
		t.Fatalf("caddy must be running for this test: %v %v", ok, err)
	}
	t.Cleanup(func() { removeTestSites(t, m) })
	return m
}

func removeTestSites(t *testing.T, m *Manager) {
	names, err := m.Sites(context.Background())
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	for _, n := range names {
		if strings.HasPrefix(n, "caddytest-") {
			if err := m.Remove(context.Background(), n); err != nil {
				t.Errorf("cleanup %s: %v", n, err)
			}
		}
	}
}

// backend answers every request with "<name> <path>".
func backend(t *testing.T, name string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", name, r.URL.Path)
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return ln.Addr().(*net.TCPAddr).Port
}

// get sends a request to Caddy on 127.0.0.1:80 with the given Host header.
func get(t *testing.T, host, path, user, pass string) (int, string) {
	t.Helper()
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:80")
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest("GET", "http://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s%s: %v", host, path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func expect(t *testing.T, host, path, want string) {
	t.Helper()
	code, body := get(t, host, path, "", "")
	if code != 200 || body != want {
		t.Errorf("GET %s%s = %d %q, want 200 %q", host, path, code, body, want)
	}
}

func simpleSite(name, host string, port int) core.Site {
	return core.Site{Name: name, Hosts: []core.SiteHost{{Host: host, Routes: []core.SiteRoute{{Port: port}}}}}
}

func TestRealAddUpdateRemove(t *testing.T) {
	m := realManager(t)
	ctx := context.Background()
	p1, p2 := backend(t, "one"), backend(t, "two")
	host := "add.caddytest.invalid"

	if err := m.Apply(ctx, simpleSite("caddytest-add", host, p1)); err != nil {
		t.Fatal(err)
	}
	expect(t, host, "/hello", "one /hello")
	if names, _ := m.Sites(ctx); !contains(names, "caddytest-add") {
		t.Errorf("Sites() = %v", names)
	}

	if err := m.Apply(ctx, simpleSite("caddytest-add", host, p2)); err != nil {
		t.Fatal(err)
	}
	expect(t, host, "/hello", "two /hello")

	// Applying the same site again works and keeps serving.
	if err := m.Apply(ctx, simpleSite("caddytest-add", host, p2)); err != nil {
		t.Fatal(err)
	}
	expect(t, host, "/", "two /")

	if err := m.Remove(ctx, "caddytest-add"); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, host, "/hello", "", ""); strings.HasPrefix(body, "two") {
		t.Errorf("site still served after remove: %q", body)
	}
	if names, _ := m.Sites(ctx); contains(names, "caddytest-add") {
		t.Errorf("Sites() = %v", names)
	}
	if err := m.Remove(ctx, "caddytest-add"); err != nil {
		t.Errorf("second remove: %v", err)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func permutations(r []core.SiteRoute) [][]core.SiteRoute {
	if len(r) <= 1 {
		return [][]core.SiteRoute{append([]core.SiteRoute(nil), r...)}
	}
	var out [][]core.SiteRoute
	for i := range r {
		rest := append(append([]core.SiteRoute(nil), r[:i]...), r[i+1:]...)
		for _, p := range permutations(rest) {
			out = append(out, append([]core.SiteRoute{r[i]}, p...))
		}
	}
	return out
}

func TestRealPathPriority(t *testing.T) {
	m := realManager(t)
	ctx := context.Background()
	root, api, v2, v2x := backend(t, "root"), backend(t, "api"), backend(t, "v2"), backend(t, "v2x")
	host := "paths.caddytest.invalid"
	routes := []core.SiteRoute{{Port: root}, {Path: "/api/*", Port: api}, {Path: "/api/v2/*", Port: v2}, {Path: "/api/v2/x/*", Port: v2x}}

	perms := permutations(routes)
	t.Logf("%d input orders", len(perms))
	for i, p := range perms {
		site := core.Site{Name: "caddytest-paths", Hosts: []core.SiteHost{{Host: host, Routes: p}}}
		// Applying every order is slow, so check every 3rd plus the reverse.
		if i%3 != 0 && i != len(perms)-1 {
			continue
		}
		if err := m.Apply(ctx, site); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{
			"/":              "root /",
			"/other":         "root /other",
			"/api":           "api /api",
			"/apix/y":        "root /apix/y",
			"/api/":          "api /api/",
			"/api/users":     "api /api/users",
			"/api/v2":        "v2 /api/v2",
			"/api/v2/":       "v2 /api/v2/",
			"/api/v2/users":  "v2 /api/v2/users",
			"/api/v2/x/deep": "v2x /api/v2/x/deep",
			"/api/v2x/q":     "api /api/v2x/q",
		} {
			code, body := get(t, host, path, "", "")
			if code != 200 || body != want {
				t.Errorf("order %v: GET %s = %d %q, want %q", p, path, code, body, want)
			}
		}
	}
}

func TestRealBasicAuth(t *testing.T) {
	m := realManager(t)
	ctx := context.Background()
	port := backend(t, "secret")
	host := "auth.caddytest.invalid"
	hash, err := bcrypt.GenerateFromPassword([]byte("s3cret pass"), 4)
	if err != nil {
		t.Fatal(err)
	}
	site := simpleSite("caddytest-auth", host, port)
	site.Hosts[0].AuthUser = "dev.user"
	site.Hosts[0].AuthHash = string(hash)
	if err := m.Apply(ctx, site); err != nil {
		t.Fatal(err)
	}
	if code, _ := get(t, host, "/", "", ""); code != 401 {
		t.Errorf("no credentials: %d", code)
	}
	if code, _ := get(t, host, "/", "dev.user", "wrong"); code != 401 {
		t.Errorf("wrong password: %d", code)
	}
	if code, _ := get(t, host, "/", "other", "s3cret pass"); code != 401 {
		t.Errorf("wrong user: %d", code)
	}
	if code, body := get(t, host, "/x", "dev.user", "s3cret pass"); code != 200 || body != "secret /x" {
		t.Errorf("good credentials: %d %q", code, body)
	}
}

func TestRealInvalidConfigKeepsOldSite(t *testing.T) {
	m := realManager(t)
	ctx := context.Background()
	p1, p2 := backend(t, "old"), backend(t, "new")
	host := "keep.caddytest.invalid"

	if err := m.Apply(ctx, simpleSite("caddytest-keep", host, p1)); err != nil {
		t.Fatal(err)
	}
	// A second site with the same host makes the whole config invalid.
	err := m.Apply(ctx, simpleSite("caddytest-keep2", host, p2))
	if err == nil {
		t.Fatal("a duplicate host was accepted")
	}
	t.Logf("error text: %v", err)
	if strings.Contains(err.Error(), "\n\n\n") || strings.HasPrefix(err.Error(), "caddy: error:") {
		t.Errorf("error text is messy: %q", err)
	}
	expect(t, host, "/", "old /")
	names, _ := m.Sites(ctx)
	if contains(names, "caddytest-keep2") {
		t.Errorf("failed site was left behind: %v", names)
	}

	// A normal update still works after the failure.
	if err := m.Apply(ctx, simpleSite("caddytest-keep", host, p2)); err != nil {
		t.Fatal(err)
	}
	expect(t, host, "/", "new /")
}

func TestRealParallelApplies(t *testing.T) {
	m := realManager(t)
	ctx := context.Background()
	const n = 10
	ports := make([]int, n)
	for i := range ports {
		ports[i] = backend(t, "b"+strconv.Itoa(i))
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			site := simpleSite("caddytest-par"+strconv.Itoa(i), "par"+strconv.Itoa(i)+".caddytest.invalid", ports[i])
			errs[i] = m.Apply(ctx, site)
		}()
	}
	wg.Wait()
	t.Logf("10 parallel applies took %s", time.Since(start).Round(time.Millisecond))
	for i, err := range errs {
		if err != nil {
			t.Errorf("apply %d: %v", i, err)
		}
	}
	for i := 0; i < n; i++ {
		expect(t, "par"+strconv.Itoa(i)+".caddytest.invalid", "/p", fmt.Sprintf("b%d /p", i))
	}
}

// Stops the shared Caddy for a few seconds, so it needs its own switch.
func TestRealCaddyStopped(t *testing.T) {
	if os.Getenv("SHIPLET_CADDY_STOP_TEST") != "1" {
		t.Skip("SHIPLET_CADDY_STOP_TEST is not 1")
	}
	m := realManager(t)
	ctx := context.Background()
	port := backend(t, "x")
	host := "down.caddytest.invalid"
	if err := m.Apply(ctx, simpleSite("caddytest-down", host, port)); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		out, err := exec.Command("make", "-C", m.dir, "up").CombinedOutput()
		if err != nil {
			t.Errorf("could not start caddy again: %v\n%s", err, out)
		}
	})
	if out, err := exec.Command("docker", "stop", "caddy").CombinedOutput(); err != nil {
		t.Fatalf("docker stop: %v\n%s", err, out)
	}
	before, _ := os.ReadFile(m.siteFile("caddytest-down"))

	err := m.Apply(ctx, simpleSite("caddytest-down", host, backend(t, "y")))
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("err = %v", err)
	}
	t.Logf("error text: %v", err)
	after, _ := os.ReadFile(m.siteFile("caddytest-down"))
	if string(before) != string(after) {
		t.Error("the site file changed although Caddy is down")
	}
	if ok, err := m.Running(ctx); err != nil || ok {
		t.Errorf("Running = %v %v", ok, err)
	}
}

// Render sorts routes itself, but the real guarantee is Caddy's: it orders
// reverse_proxy routes by path length whatever the file says. Write a file
// with the catch-all first, bypassing Render, to prove it.
func TestRealCaddyOrdersRoutesByItself(t *testing.T) {
	m := realManager(t)
	root, api, v2 := backend(t, "root"), backend(t, "api"), backend(t, "v2")
	host := "raw.caddytest.invalid"
	raw := fmt.Sprintf("http://%s {\n\timport app 127.0.0.1:%d\n\timport app /api/* 127.0.0.1:%d\n\timport app /api/v2/* 127.0.0.1:%d\n}\n",
		host, root, api, v2)
	file := m.tempDir + "/raw.caddy"
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.runSite(context.Background(), nil, "add", "shiplet-caddytest-raw", file); err != nil {
		t.Fatal(err)
	}
	expect(t, host, "/x", "root /x")
	expect(t, host, "/api/x", "api /api/x")
	expect(t, host, "/api/v2/x", "v2 /api/v2/x")
}
