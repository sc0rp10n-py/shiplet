package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func dockerEnabled() bool { return os.Getenv("SHIPLET_DOCKER_TESTS") == "1" }

func skipWithoutDocker(t *testing.T) {
	t.Helper()
	if !dockerEnabled() {
		t.Skip("set SHIPLET_DOCKER_TESTS=1 to run Docker tests")
	}
}

// compose runs docker compose with the rendered file on stdin. The process
// environment is passed on minus COMPOSE_*, which would change behavior.
func dockerCompose(t *testing.T, yaml []byte, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "-f", "-"}, args...)...)
	cmd.Dir = t.TempDir()
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "COMPOSE_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Stdin = bytes.NewReader(yaml)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// dockerAccepts fails the test when docker compose rejects the file. It runs
// for every file rendered through renderOK when Docker tests are enabled.
func dockerAccepts(t *testing.T, yaml []byte) {
	t.Helper()
	if out, err := dockerCompose(t, yaml, "config", "-q"); err != nil {
		t.Errorf("docker compose rejected the rendered file: %v\n%s\n%s", err, out, yaml)
	}
}

type composeJSON struct {
	Name     string
	Services map[string]struct {
		Image       string
		Environment map[string]string
		MemLimit    any `json:"mem_limit"`
		Labels      map[string]string
		Ports       []struct {
			HostIP    string `json:"host_ip"`
			Target    int
			Published string
		}
		Command []string
	}
}

func dockerConfig(t *testing.T, yaml []byte) composeJSON {
	t.Helper()
	out, err := dockerCompose(t, yaml, "config", "--format", "json")
	if err != nil {
		t.Fatalf("docker compose config: %v\n%s", err, out)
	}
	var c composeJSON
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatalf("parse config output: %v\n%s", err, out)
	}
	// config prints "$" as "$$" so its output can be used as input again.
	for _, s := range c.Services {
		for k, v := range s.Environment {
			s.Environment[k] = strings.ReplaceAll(v, "$$", "$")
		}
	}
	return c
}

func TestDockerAcceptsRenderedFiles(t *testing.T) {
	skipWithoutDocker(t)
	in := realistic(t)
	in.Shared = map[string]string{
		"DB_PASSWORD": "pa$$ $word ${X} \"q\" 'q'",
		"NEWLINES":    "a\nb\r\nc\n",
		"UNICODE":     "päss 密码 🔑",
		"YAMLISH":     "- a: b # c\n---\n*x &y !z",
		"EMPTY":       "",
		"BACKSLASH":   `C:\x\n"\"`,
	}
	in.PerSvc = map[string]map[string]string{"api": {"API_KEY": "k$$ey"}}
	out := renderOK(t, in) // also validated by renderOK
	cfg := dockerConfig(t, out.YAML)
	if cfg.Name != out.ProjectName {
		t.Errorf("project name %q", cfg.Name)
	}
	want := func(svc string, shared bool) map[string]string {
		m := map[string]string{"SHIPLET_ENV": "prod"}
		if shared {
			for k, v := range in.Shared {
				m[k] = v
			}
		}
		for k, v := range in.PerSvc[svc] {
			m[k] = v
		}
		return m
	}
	for name, shared := range map[string]bool{"api-green": true, "web-blue": true, "worker": true, "db": false} {
		svc := name
		if i := strings.LastIndex(name, "-"); i > 0 && (strings.HasSuffix(name, "-green") || strings.HasSuffix(name, "-blue")) {
			svc = name[:i]
		}
		for k, v := range want(svc, shared) {
			got, ok := cfg.Services[name].Environment[k]
			if !ok && v == "" {
				continue // docker prints empty values as ""
			}
			if got != v {
				t.Errorf("%s %s: docker sees %q, want %q", name, k, got, v)
			}
		}
	}
	// Quotes, dollars and the compose-file text survive.
	if got := cfg.Services["api-green"].Environment["LABEL_ME"]; got != `quote " and $dollar` {
		t.Errorf("LABEL_ME %q", got)
	}
	if got := cfg.Services["api-green"].Environment["DATABASE_URL"]; got != "postgres://app:"+in.Shared["DB_PASSWORD"]+"@db:5432/app" {
		t.Errorf("DATABASE_URL %q", got)
	}
	// The masked file is valid for docker too.
	dockerAccepts(t, out.MaskedYAML)
	// And so are the other shapes: generated mode, job, recreate web.
	gen := baseInput(t, "", core.Service{Name: "site", Type: core.ServiceWeb, Framework: core.FrameworkNext, Port: 3000},
		core.Service{Name: "report", Type: core.ServiceJob, Framework: core.FrameworkDocker})
	gen.Project.ComposeFile, gen.CheckoutDir = "", ""
	renderOK(t, gen)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func fetch(port int) (string, error) {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return strings.TrimSpace(string(b)), nil
}

func waitFor(t *testing.T, port int, want string) {
	t.Helper()
	var last string
	for i := 0; i < 60; i++ {
		got, err := fetch(port)
		if err == nil && got == want {
			return
		}
		last = fmt.Sprintf("%q %v", got, err)
		time.Sleep(time.Second)
	}
	t.Fatalf("port %d never answered %q (last %s)", port, want, last)
}

func containerID(t *testing.T, yaml []byte, svc string) string {
	t.Helper()
	out, err := dockerCompose(t, yaml, "ps", "-q", svc)
	if err != nil {
		t.Fatalf("ps %s: %v\n%s", svc, err, out)
	}
	return strings.TrimSpace(out)
}

// TestDockerSwapKeepsDatabase starts a real postgres and a small web service,
// swaps blue to green, and checks that postgres is not touched.
func TestDockerSwapKeepsDatabase(t *testing.T) {
	skipWithoutDocker(t)
	compose := "services:\n" +
		"  db:\n" +
		"    image: postgres:17-alpine\n" +
		"    environment:\n      POSTGRES_PASSWORD: ${PGPASS}\n" +
		"    volumes: ['pgdata:/var/lib/postgresql/data']\n" +
		"    healthcheck:\n      test: ['CMD-SHELL', 'pg_isready -U postgres']\n      interval: 2s\n      timeout: 3s\n      retries: 20\n" +
		"  web:\n" +
		"    image: python:3-alpine\n" +
		"    command: ['sh', '-c', 'mkdir -p /www && echo \"$$APP_VERSION\" > /www/index.html && cd /www && exec python -m http.server 8080']\n" +
		"    ports: ['80:8080']\n" +
		"volumes:\n  pgdata:\n"
	dir := repo(t, map[string]string{"compose.yml": compose})
	slug := fmt.Sprintf("test-%d", time.Now().UnixNano()%1e9)
	svcs := []core.Service{
		{Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkImage, Port: 8080},
		{Name: "db", Type: core.ServiceData, Framework: core.FrameworkImage},
	}
	in := baseInput(t, dir, svcs...)
	in.Project.Slug = slug
	in.Slots = map[string]core.Slots{"web": {BluePort: freePort(t), GreenPort: freePort(t)}}
	tricky := "a$b $$ ${X} \"q\" 'q'\nline2 密码"
	in.Shared = map[string]string{"PGPASS": "test-pass-123", "TRICKY": tricky}
	in.Limits = core.Limits{MemoryMB: 512, CPUs: 1, PIDs: 300}

	// Remove exactly this project when done, whatever happens.
	var lastYAML []byte
	t.Cleanup(func() {
		if lastYAML == nil {
			return
		}
		if out, err := dockerCompose(t, lastYAML, "down", "-v", "--remove-orphans", "--timeout", "3"); err != nil {
			t.Logf("cleanup: %v\n%s", err, out)
		}
	})

	deploy := func(version string, target core.Color) core.RenderOutput {
		in.PerSvc = map[string]map[string]string{"web": {"APP_VERSION": version}}
		in.Target = map[string]core.Color{"web": target}
		out := renderOK(t, in)
		must(t, Materialize(out))
		lastYAML = out.YAML
		return out
	}

	// Deploy 1: blue.
	out1 := deploy("v1", core.Blue)
	if out, err := dockerCompose(t, out1.YAML, "up", "-d", "--wait", "--no-build", "db", "web-blue"); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	waitFor(t, in.Slots["web"].BluePort, "v1")
	dbBefore := containerID(t, out1.YAML, "db")
	if dbBefore == "" {
		t.Fatal("db is not running")
	}

	// Deploy 2: green, while blue keeps serving.
	out2 := deploy("v2", core.Green)
	if out2.Services[0].Compose != "web-green" && out2.Services[1].Compose != "web-green" {
		t.Fatalf("services %+v", out2.Services)
	}
	if out, err := dockerCompose(t, out2.YAML, "up", "-d", "--wait", "--no-build", "db", "web-green"); err != nil {
		t.Fatalf("up green: %v\n%s", err, out)
	}
	waitFor(t, in.Slots["web"].GreenPort, "v2")
	waitFor(t, in.Slots["web"].BluePort, "v1") // old slot untouched until told to stop
	if got := containerID(t, out2.YAML, "db"); got != dbBefore {
		t.Errorf("postgres was recreated: %s -> %s", dbBefore, got)
	}

	// The other color's definition is enough to stop and remove it.
	if out, err := dockerCompose(t, out2.YAML, "stop", "web-blue"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if out, err := dockerCompose(t, out2.YAML, "rm", "-f", "web-blue"); err != nil {
		t.Fatalf("rm: %v\n%s", err, out)
	}
	if _, err := fetch(in.Slots["web"].BluePort); err == nil {
		t.Error("blue still answers after stop")
	}
	waitFor(t, in.Slots["web"].GreenPort, "v2")
	if got := containerID(t, out2.YAML, "db"); got != dbBefore {
		t.Errorf("postgres changed: %s -> %s", dbBefore, got)
	}

	// The container sees the value byte for byte, not the escaped text.
	id := containerID(t, out2.YAML, "web-green")
	envJSON, err := exec.Command("docker", "inspect", "-f", "{{json .Config.Env}}", id).Output()
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	must(t, json.Unmarshal(envJSON, &env))
	found := false
	for _, e := range env {
		if e == "TRICKY="+tricky {
			found = true
		}
	}
	if !found {
		t.Errorf("container env lacks the exact TRICKY value: %v", env)
	}

	// Only loopback is published.
	cfg := dockerConfig(t, out2.YAML)
	for _, name := range []string{"web-blue", "web-green"} {
		p := cfg.Services[name].Ports
		if len(p) != 1 || p[0].HostIP != "127.0.0.1" {
			t.Errorf("%s ports %+v", name, p)
		}
	}
	// And the database really is unreachable from outside.
	for _, c := range []string{"db"} {
		if len(cfg.Services[c].Ports) != 0 {
			t.Errorf("%s publishes ports", c)
		}
	}
}
