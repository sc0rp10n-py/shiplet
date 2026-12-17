//go:build e2e

// Package e2e tests the deploy engine with real Docker and a real Caddy. It
// must run on Linux, as root, with the Caddy repo up. See test/e2e/run.sh.
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const domain = "apps.localhost"

func bin() string { return os.Getenv("SHIPLET_BIN") }

func environ() []string {
	return append(os.Environ(), "BASE_DOMAIN="+domain, "SCHEME=http",
		"DATA_DIR=/var/lib/shiplet-e2e", "CONFIG_DIR=/etc/shiplet-e2e", "CADDY_DIR=/opt/caddy",
		"BUILD_MEMORY_MB=1800")
}

func TestMain(m *testing.M) {
	cmd := exec.Command(bin(), "init")
	cmd.Env = environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Printf("init: %v\n%s", err, out)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// repo copies an example into a fresh git repo.
type repo struct {
	t    *testing.T
	dir  string
	slug string
}

func newRepo(t *testing.T, example, slug string) *repo {
	t.Helper()
	r := &repo{t, filepath.Join(t.TempDir(), slug), slug}
	sh(t, "", "cp", "-r", filepath.Join(os.Getenv("SHIPLET_EXAMPLES"), example), r.dir)
	sh(t, r.dir, "git", "init", "-q", "-b", "main")
	r.commit("first")
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "ps", "-a", "--filter", "name=shiplet-"+slug).CombinedOutput()
			t.Logf("%s", out)
		}
		removeProject(t, slug)
	})
	return r
}

func removeProject(t *testing.T, slug string) {
	for _, env := range []string{"prod", "dev"} {
		name := "shiplet-" + slug + "-" + env
		exec.Command("docker", "compose", "-p", name, "down", "--volumes", "--timeout", "1").Run()
		exec.Command("/opt/caddy/scripts/site.sh", "rm", name).Run()
	}
}

func (r *repo) commit(msg string) string {
	r.t.Helper()
	sh(r.t, r.dir, "git", "add", "-A")
	sh(r.t, r.dir, "git", "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-qm", msg)
	return sh(r.t, r.dir, "git", "rev-parse", "HEAD")
}

func (r *repo) revert() {
	r.t.Helper()
	sh(r.t, r.dir, "git", "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "revert", "--no-edit", "HEAD")
}

func (r *repo) replace(file, old, new string) {
	r.t.Helper()
	p := filepath.Join(r.dir, file)
	b, err := os.ReadFile(p)
	if err != nil || !bytes.Contains(b, []byte(old)) {
		r.t.Fatalf("%s does not contain %q (%v)", file, old, err)
	}
	if err := os.WriteFile(p, bytes.ReplaceAll(b, []byte(old), []byte(new)), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) command(flags ...string) *exec.Cmd {
	args := append([]string{"admin", "deploy", "--slug", r.slug}, flags...)
	cmd := exec.Command(bin(), append(args, r.dir)...)
	cmd.Env = environ()
	return cmd
}

func (r *repo) deploy(flags ...string) (string, error) {
	out, err := r.command(flags...).CombinedOutput()
	return string(out), err
}

func (r *repo) mustDeploy(flags ...string) string {
	r.t.Helper()
	out, err := r.deploy(flags...)
	if err != nil {
		r.t.Fatalf("deploy failed: %v\n%s", err, out)
	}
	return out
}

func (r *repo) mustFail(want string, flags ...string) string {
	r.t.Helper()
	out, err := r.deploy(flags...)
	if err == nil || !strings.Contains(out, want) {
		r.t.Fatalf("want a failure mentioning %q, got %v\n%s", want, err, out)
	}
	return out
}

func sh(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

var client = &http.Client{Timeout: 10 * time.Second}

func get(host string) (int, string, error) {
	req, _ := http.NewRequest("GET", "http://127.0.0.1/", nil)
	req.Host = host + "." + domain
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func wantBody(t *testing.T, host string, parts ...string) {
	t.Helper()
	code, body, err := get(host)
	if err != nil || code != 200 {
		t.Fatalf("%s: status %d, %v\n%s", host, code, err, body)
	}
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Fatalf("%s: body lacks %q:\n%s", host, p, body)
		}
	}
}

// load hammers a host until stop is called and returns what went wrong.
func load(host string) (stop func() (total, failed int64, sample string)) {
	ctx, cancel := context.WithCancel(context.Background())
	var total, failed atomic.Int64
	var sample atomic.Value
	sample.Store("")
	done := make(chan struct{})
	for range 4 {
		go func() {
			for ctx.Err() == nil {
				code, _, err := get(host)
				total.Add(1)
				if err != nil || code != 200 {
					failed.Add(1)
					sample.Store(fmt.Sprintf("status %d, %v", code, err))
				}
				time.Sleep(5 * time.Millisecond)
			}
			done <- struct{}{}
		}()
	}
	return func() (int64, int64, string) {
		cancel()
		for range 4 {
			<-done
		}
		return total.Load(), failed.Load(), sample.Load().(string)
	}
}

func containerID(t *testing.T, project, service string) string {
	t.Helper()
	return sh(t, "", "docker", "ps", "-q", "--no-trunc",
		"--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service="+service)
}

func TestNextJSDeployWithoutDowntime(t *testing.T) {
	r := newRepo(t, "nextjs-single", "t-next")
	r.mustDeploy("--set", "GREETING=bonjour $HOME 'x'")
	wantBody(t, "t-next", "bonjour $HOME", "1.0.0")

	r.replace("lib/version.js", "1.0.0", "2.0.0")
	r.commit("v2")
	stop := load("t-next")
	r.mustDeploy()
	time.Sleep(time.Second)
	if total, failed, sample := stop(); failed > 0 || total < 100 {
		t.Fatalf("%d of %d requests failed during the deploy: %s", failed, total, sample)
	}
	wantBody(t, "t-next", "2.0.0")
}

func TestFailuresKeepOldVersion(t *testing.T) {
	r := newRepo(t, "fastify-single", "t-fail")
	first := r.mustDeploy("--set", "GREETING=super-secret-value")
	if strings.Contains(first, "super-secret-value") {
		t.Fatal("secret value in the log")
	}
	wantBody(t, "t-fail", "super-secret-value", "1.0.0")

	t.Run("broken build", func(t *testing.T) {
		r := &repo{t, r.dir, r.slug}
		r.replace("package.json", `"dependencies"`, `"dependenciez"`)
		r.replace("package.json", `"start"`, `"build": "exit 3", "start"`)
		r.commit("broken build")
		r.mustFail("build")
		wantBody(t, "t-fail", "1.0.0")
		r.revert()
	})
	t.Run("crash on start", func(t *testing.T) {
		r := &repo{t, r.dir, r.slug}
		r.replace("index.js", "const app", `console.log("super-secret-value boom"); process.exit(7);`+"\nconst app")
		r.commit("crash")
		out := r.mustFail("web stopped right after starting")
		if !strings.Contains(out, "*** boom") || strings.Contains(out, "super-secret-value") {
			t.Fatalf("container output missing or not masked:\n%s", out)
		}
		wantBody(t, "t-fail", "1.0.0")
		r.revert()
	})
	t.Run("server error", func(t *testing.T) {
		r := &repo{t, r.dir, r.slug}
		r.replace("index.js", "return reply.type", "return reply.code(500).type")
		r.commit("500")
		r.mustFail("did not become healthy")
		wantBody(t, "t-fail", "1.0.0")
		r.revert()
	})
	t.Run("failed release command", func(t *testing.T) {
		r := &repo{t, r.dir, r.slug}
		r.mustFail("release command", "--release", serviceName(t, first)+"=echo migrating; exit 4")
		wantBody(t, "t-fail", "1.0.0")
		r.mustDeploy("--release", serviceName(t, first)+"=test -n \"$GREETING\"")
	})
	t.Run("host already used in Caddy", func(t *testing.T) {
		// Another site claims a host of this project: Caddy rejects the config.
		other := &repo{t, r.dir, r.slug}
		site := "/opt/caddy/conf/sites/handmade.caddy"
		if err := os.WriteFile(site, []byte("http://t-fail."+domain+" {\n\trespond \"handmade\"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(site)
		other.mustFail("ambiguous site")
		wantBody(t, "t-fail", "1.0.0")
	})
	names := sh(t, "", "docker", "ps", "-a", "--filter", "label=com.docker.compose.project=shiplet-t-fail-prod", "--format", "{{.Names}}")
	if strings.Count(names, "\n") != 0 {
		t.Fatalf("leftover containers:\n%s", names)
	}
}

// serviceName reads the first service from the import output.
func serviceName(t *testing.T, out string) string {
	t.Helper()
	_, rest, _ := strings.Cut(out, "Service ")
	name, _, ok := strings.Cut(rest, ":")
	if !ok {
		t.Fatalf("no service in output:\n%s", out)
	}
	return name
}

func TestRollback(t *testing.T) {
	r := newRepo(t, "flask-single", "t-roll")
	first := r.mustDeploy("--set", "GREETING=hey")
	id := strings.Fields(first[strings.Index(first, "Deployment "):])[1]
	r.replace("app.py", "1.0.0", "2.0.0")
	r.commit("v2")
	r.mustDeploy()
	wantBody(t, "t-roll", "2.0.0")
	out := r.mustDeploy("--rollback", id)
	if strings.Contains(out, "Building ") {
		t.Fatalf("rollback built something:\n%s", out)
	}
	wantBody(t, "t-roll", "1.0.0")
}

func TestManyServicesWithoutCompose(t *testing.T) {
	r := newRepo(t, "fullstack", "t-full")
	out := r.mustDeploy("--set", "GREETING=ciao")
	t.Log(out)
	main, other := "t-full", "t-full-backend"
	wantBody(t, main, "ciao")
	wantBody(t, other, "ciao")
	worker := containerID(t, "shiplet-t-full-prod", "scripts")
	if worker == "" {
		t.Fatal("worker is not running")
	}

	// Only the backend changes, so only the backend is built.
	r.replace("backend/main.py", "1.0.0", "2.0.0")
	r.commit("backend v2")
	out = r.mustDeploy()
	if !strings.Contains(out, "Building backend") || strings.Contains(out, "Building frontend") || strings.Contains(out, "Building scripts") {
		t.Fatalf("wrong services built:\n%s", out)
	}
	if containerID(t, "shiplet-t-full-prod", "scripts") != worker {
		t.Error("unchanged worker was restarted")
	}

	// A crashing worker fails the deploy and the old worker comes back.
	r.replace("scripts/worker.py", "def main", "raise SystemExit(5)\n\n\ndef main")
	r.replace("backend/main.py", "2.0.0", "3.0.0")
	r.commit("crashing worker")
	r.mustFail("scripts stopped right after starting")
	for _, host := range []string{main, other} {
		if _, body, _ := get(host); strings.Contains(body, "3.0.0") {
			t.Error("new version went live although the deploy failed")
		}
	}
	if containerID(t, "shiplet-t-full-prod", "scripts") == "" {
		t.Error("old worker was not restored")
	}
}

func TestComposeKeepsDatabase(t *testing.T) {
	r := newRepo(t, "fullstack-compose", "t-comp")
	r.mustDeploy("--compose", "compose.yaml", "--set", "GREETING=salut", "--set", "POSTGRES_PASSWORD=p$w'd")
	wantBody(t, "t-comp", "salut", "compose")
	db := containerID(t, "shiplet-t-comp-prod", "db")
	psql := func(q string) string {
		return sh(t, "", "docker", "exec", db, "psql", "-U", "app", "-tAc", q)
	}
	for i := 0; ; i++ { // postgres restarts once while it initialises
		if exec.Command("docker", "exec", db, "psql", "-h", "127.0.0.1", "-U", "app", "-c", "select 1").Run() == nil {
			break
		}
		if i > 60 {
			t.Fatal("postgres never came up")
		}
		time.Sleep(time.Second)
	}
	psql("create table t (v text); insert into t values ('kept')")

	r.replace("api/main.py", "1.0.0", "2.0.0")
	r.commit("api v2")
	r.mustDeploy("--set", "GREETING=salut2")
	wantBody(t, "t-comp", "salut2")
	if got := containerID(t, "shiplet-t-comp-prod", "db"); got != db {
		t.Fatal("database container was recreated by an unrelated change")
	}
	if got := psql("select v from t"); got != "kept" {
		t.Fatalf("data = %q", got)
	}
	ports := sh(t, "", "docker", "ps", "--filter", "label=com.docker.compose.project=shiplet-t-comp-prod", "--format", "{{.Ports}}")
	for _, p := range strings.Fields(strings.ReplaceAll(ports, ",", " ")) {
		if strings.Contains(p, "->") && !strings.HasPrefix(p, "127.0.0.1:2") {
			t.Errorf("port published outside loopback: %s", p)
		}
	}
}

func TestBlockedCompose(t *testing.T) {
	r := newRepo(t, "fullstack-compose", "t-evil")
	r.replace("compose.yaml", "  worker:\n", "  worker:\n    privileged: true\n    volumes: [\"/:/host\"]\n")
	r.commit("evil")
	out := r.mustFail("blocked Compose options", "--compose", "compose.yaml")
	if !strings.Contains(out, "privileged") {
		t.Fatalf("no reason given:\n%s", out)
	}
	if c := containerID(t, "shiplet-t-evil-prod", "db"); c != "" {
		t.Fatal("something was started")
	}
}

func TestKilledMidDeployRecovers(t *testing.T) {
	r := newRepo(t, "fastify-single", "t-kill")
	r.mustDeploy("--set", "GREETING=alive")
	for _, at := range []string{"Building ", "Starting ", "is ready"} {
		t.Run(strings.TrimSpace(at), func(t *testing.T) {
			old := "1.0.0"
			if b, _ := os.ReadFile(filepath.Join(r.dir, "version.js")); !bytes.Contains(b, []byte(old)) {
				old = "2.0.0"
			}
			next := map[string]string{"1.0.0": "2.0.0", "2.0.0": "1.0.0"}[old]
			r := &repo{t, r.dir, r.slug}
			r.replace("version.js", old, next)
			// A new file defeats the build cache, so there is something to kill.
			os.WriteFile(filepath.Join(r.dir, "nonce"), []byte(at+time.Now().String()), 0o644)
			r.commit("next")

			cmd := r.command()
			out, _ := cmd.StdoutPipe()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			seen, id := "", ""
			buf := make([]byte, 4096)
			for !strings.Contains(seen, at) {
				n, err := out.Read(buf)
				if err != nil {
					t.Fatalf("never saw %q:\n%s", at, seen)
				}
				seen += string(buf[:n])
			}
			cmd.Process.Kill()
			cmd.Wait()
			id = strings.Fields(seen[strings.Index(seen, "Deployment "):])[1]
			wantBody(t, "t-kill", "alive")

			stop := load("t-kill")
			r.mustDeploy("--resume", id)
			if total, failed, sample := stop(); failed > 0 {
				t.Errorf("%d of %d requests failed while recovering: %s", failed, total, sample)
			}
			wantBody(t, "t-kill", "alive", next)
		})
	}
}

func TestDevIsSeparate(t *testing.T) {
	r := newRepo(t, "fastapi-single", "t-two")
	r.mustDeploy("--set", "GREETING=from-prod")
	sh(t, r.dir, "git", "checkout", "-qb", "dev")
	r.mustDeploy("--env", "dev", "--set", "GREETING=from-dev")
	wantBody(t, "t-two", "from-prod")
	wantBody(t, "t-two-dev", "from-dev")
}
