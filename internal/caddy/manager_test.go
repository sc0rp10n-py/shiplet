package caddy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// fake is a stand-in Caddy repo plus a fake docker in PATH. The scripts keep
// their state in plain files, because the Manager gives children almost no
// environment.
type fake struct {
	t     *testing.T
	root  string // state files
	dir   string // the "Caddy repo"
	calls string // call log
}

func newFake(t *testing.T) *fake {
	t.Helper()
	root := t.TempDir()
	f := &fake{t: t, root: root, dir: filepath.Join(root, "caddy"), calls: filepath.Join(root, "calls.log")}
	for _, d := range []string{filepath.Join(f.dir, "scripts"), filepath.Join(f.dir, "conf", "sites"), filepath.Join(root, "bin"), filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.write(filepath.Join(root, "bin", "docker"), 0o755, fmt.Sprintf(`#!/bin/sh
echo "docker $*" >> %[1]s/calls.log
if [ -f %[1]s/docker_fails ]; then echo "Cannot connect to the Docker daemon" >&2; exit 1; fi
if [ -f %[1]s/running ]; then echo 4947e0ef8dd3; fi
`, root))
	f.write(filepath.Join(f.dir, "scripts", "site.sh"), 0o755, fmt.Sprintf(`#!/bin/bash
echo "site.sh $*" >> %[1]s/calls.log
env | sort > %[1]s/env.txt
mode=$(cat %[1]s/mode 2>/dev/null || echo ok)
case "$mode" in
ok)
  if [ "$1" = add ]; then
    ls -l "$3" | cut -c1-10 > %[1]s/tempmode.txt
    cp "$3" %[1]s/caddy/conf/sites/$2.caddy
    echo "Site '$2' is live"
  else
    [ -f %[1]s/caddy/conf/sites/$2.caddy ] || { echo "error: no such site: $2 (see: make sites)" >&2; exit 1; }
    rm %[1]s/caddy/conf/sites/$2.caddy
  fi ;;
invalid)
  echo "Error: adapting config: Caddyfile:7: unrecognized directive" >&2
  cat "$3" >&2
  echo "error: config is invalid, nothing was changed" >&2
  exit 1 ;;
long)
  for i in $(seq 1 400); do echo "noise line $i padding padding padding padding" >&2; done
  echo "error: the last line matters" >&2
  exit 1 ;;
stop)
  rm -f %[1]s/running
  echo "Site '$2' is live" ;;
sleep)
  exec sleep 30 ;;
esac
`, root))
	f.set("running", "")
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	return f
}

func (f *fake) write(path string, mode os.FileMode, body string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) set(name, body string) { f.write(filepath.Join(f.root, name), 0o644, body) }
func (f *fake) unset(name string)     { os.Remove(filepath.Join(f.root, name)) }

func (f *fake) callLog() string {
	b, _ := os.ReadFile(f.calls)
	return string(b)
}

func (f *fake) manager() *Manager {
	return New(Options{Dir: f.dir, Scheme: "http", TempDir: filepath.Join(f.root, "tmp"), Timeout: 5 * time.Second})
}

func (f *fake) siteFile(name string) string {
	return filepath.Join(f.dir, "conf", "sites", "shiplet-"+name+".caddy")
}

func authSite() core.Site {
	return core.Site{Name: "app-prod", Hosts: []core.SiteHost{{
		Host: "app.example.com", AuthUser: "bob", AuthHash: testHash,
		Routes: []core.SiteRoute{{Path: "", Port: 3000}},
	}}}
}

func TestApplyCallsSiteScriptInOrder(t *testing.T) {
	f := newFake(t)
	f.set("mode", "ok")
	t.Setenv("DOCKER_HOST", "unix:///fake.sock")
	t.Setenv("SHIPLET_TEST_SECRET", "do-not-leak")

	site := authSite()
	if err := f.manager().Apply(context.Background(), site); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(f.callLog()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "docker ps") || !strings.HasPrefix(lines[2], "docker ps") ||
		!strings.HasPrefix(lines[1], "site.sh add shiplet-app-prod ") {
		t.Fatalf("unexpected calls:\n%s", f.callLog())
	}
	if !strings.Contains(lines[0], "name=^caddy$") || !strings.Contains(lines[0], "status=running") {
		t.Errorf("docker ps arguments: %s", lines[0])
	}
	want, _ := Render(site, RenderOptions{Scheme: "http"})
	got, err := os.ReadFile(f.siteFile("app-prod"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("site file: %v\n%s", err, got)
	}
	if mode, _ := os.ReadFile(filepath.Join(f.root, "tempmode.txt")); strings.TrimSpace(string(mode)) != "-rw-------" {
		t.Errorf("temp file mode = %q", mode)
	}
	// The temp file is cleaned up, and sits in TempDir.
	if left, _ := os.ReadDir(filepath.Join(f.root, "tmp")); len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
	if !strings.Contains(lines[1], filepath.Join(f.root, "tmp")) {
		t.Errorf("temp file not in TempDir: %s", lines[1])
	}

	env, _ := os.ReadFile(filepath.Join(f.root, "env.txt"))
	for _, line := range strings.Split(strings.TrimSpace(string(env)), "\n") {
		k, _, _ := strings.Cut(line, "=")
		switch k {
		case "PATH", "HOME", "DOCKER_HOST":
		case "PWD", "SHLVL", "_", "OLDPWD": // added by bash itself
		default:
			t.Errorf("child got unexpected variable %q", k)
		}
	}
	if !strings.Contains(string(env), "DOCKER_HOST=unix:///fake.sock") {
		t.Error("DOCKER_HOST was not passed on")
	}
}

func TestApplyInvalidSiteCallsNothing(t *testing.T) {
	f := newFake(t)
	site := authSite()
	site.Hosts[0].Host = "bad host"
	if err := f.manager().Apply(context.Background(), site); err == nil {
		t.Fatal("expected error")
	}
	if log := f.callLog(); log != "" {
		t.Errorf("commands ran for an invalid site:\n%s", log)
	}
}

func TestApplyFailsBeforeSiteScriptWhenCaddyIsDown(t *testing.T) {
	f := newFake(t)
	f.unset("running")
	err := f.manager().Apply(context.Background(), authSite())
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "make up") {
		t.Errorf("error does not say how to fix it: %v", err)
	}
	if strings.Contains(f.callLog(), "site.sh") {
		t.Errorf("site.sh was called:\n%s", f.callLog())
	}
}

func TestApplyFailsWhenCaddyStopsDuringApply(t *testing.T) {
	f := newFake(t)
	f.set("mode", "stop")
	err := f.manager().Apply(context.Background(), authSite())
	if !errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyDockerErrorIsReported(t *testing.T) {
	f := newFake(t)
	f.set("docker_fails", "")
	err := f.manager().Apply(context.Background(), authSite())
	if err == nil || !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") || errors.Is(err, ErrNotRunning) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(f.callLog(), "site.sh") {
		t.Error("site.sh was called")
	}
	if _, err := f.manager().Running(context.Background()); err == nil {
		t.Error("Running should report the docker error")
	}
}

func TestRunning(t *testing.T) {
	f := newFake(t)
	m := f.manager()
	if ok, err := m.Running(context.Background()); err != nil || !ok {
		t.Fatalf("running: %v %v", ok, err)
	}
	f.unset("running")
	if ok, err := m.Running(context.Background()); err != nil || ok {
		t.Fatalf("stopped: %v %v", ok, err)
	}
}

func TestApplyErrorTextIsReadable(t *testing.T) {
	f := newFake(t)
	f.set("mode", "invalid")
	err := f.manager().Apply(context.Background(), authSite())
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "config is invalid, nothing was changed") || !strings.Contains(msg, "unrecognized directive") {
		t.Errorf("message lost the reason: %q", msg)
	}
	if strings.Contains(msg, "error: ") || strings.HasSuffix(msg, "\n") {
		t.Errorf("message not trimmed: %q", msg)
	}
	if strings.Contains(msg, testHash) || !strings.Contains(msg, "[hash]") {
		t.Errorf("hash not redacted: %q", msg)
	}
	if _, statErr := os.Stat(f.siteFile("app-prod")); statErr == nil {
		t.Error("a site file exists after a failed apply")
	}
}

func TestApplyLongErrorKeepsTheEnd(t *testing.T) {
	f := newFake(t)
	f.set("mode", "long")
	err := f.manager().Apply(context.Background(), authSite())
	if err == nil || !strings.HasSuffix(err.Error(), "the last line matters") {
		t.Fatalf("err = %v", err)
	}
	if len(err.Error()) > maxErrorText+100 {
		t.Errorf("message is %d bytes", len(err.Error()))
	}
}

func TestApplyTimeout(t *testing.T) {
	f := newFake(t)
	f.set("mode", "sleep")
	m := New(Options{Dir: f.dir, Scheme: "http", TempDir: f.root, Timeout: 300 * time.Millisecond})
	start := time.Now()
	err := m.Apply(context.Background(), authSite())
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("did not stop promptly")
	}
}

func TestApplyCanceled(t *testing.T) {
	f := newFake(t)
	f.set("mode", "sleep")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	if err := f.manager().Apply(ctx, authSite()); err == nil {
		t.Fatal("expected error")
	}
}

func TestMissingScript(t *testing.T) {
	f := newFake(t)
	m := New(Options{Dir: filepath.Join(f.root, "nowhere")})
	if err := m.Apply(context.Background(), authSite()); err == nil || !strings.Contains(err.Error(), "site.sh") {
		t.Errorf("apply: %v", err)
	}
	if err := m.Remove(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "site.sh") {
		t.Errorf("remove: %v", err)
	}
	if err := New(Options{}).Apply(context.Background(), authSite()); err == nil {
		t.Error("empty dir accepted")
	}
}

func TestRemove(t *testing.T) {
	f := newFake(t)
	m := f.manager()
	ctx := context.Background()

	if err := m.Remove(ctx, "ghost"); err != nil {
		t.Fatalf("missing site: %v", err)
	}
	if strings.Contains(f.callLog(), "site.sh") {
		t.Error("site.sh called for a site that does not exist")
	}

	if err := m.Apply(ctx, authSite()); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "app-prod"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.callLog(), "site.sh rm shiplet-app-prod") {
		t.Errorf("calls:\n%s", f.callLog())
	}
	if _, err := os.Stat(f.siteFile("app-prod")); err == nil {
		t.Error("file still there")
	}
	if err := m.Remove(ctx, "app-prod"); err != nil {
		t.Errorf("second remove: %v", err)
	}

	for _, bad := range []string{"", "../x", "a b", "A", "a\n"} {
		if err := m.Remove(ctx, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
}

func TestRemoveRaceWithAnotherRemover(t *testing.T) {
	f := newFake(t)
	// The file exists when we look, but site.sh says it is gone.
	f.write(f.siteFile("app-prod"), 0o644, "x")
	f.write(filepath.Join(f.dir, "scripts", "site.sh"), 0o755,
		"#!/bin/bash\necho 'error: no such site: shiplet-app-prod (see: make sites)' >&2\nexit 1\n")
	if err := f.manager().Remove(context.Background(), "app-prod"); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestRemoveReportsRealFailures(t *testing.T) {
	f := newFake(t)
	f.write(f.siteFile("app-prod"), 0o644, "x")
	f.set("mode", "invalid")
	err := f.manager().Remove(context.Background(), "app-prod")
	if err == nil || !strings.Contains(err.Error(), "config is invalid") {
		t.Errorf("err = %v", err)
	}
}

func TestSites(t *testing.T) {
	f := newFake(t)
	sites := filepath.Join(f.dir, "conf", "sites")
	for _, name := range []string{
		"shiplet-b.caddy", "shiplet-a-prod.caddy", "handmade.caddy", "shiplet-.caddy", "shiplet-Bad.caddy",
		"shiplet-a.b.caddy", "shiplet-note.txt", "shiplet-c.caddy.bak",
	} {
		f.write(filepath.Join(sites, name), 0o644, "x")
	}
	if err := os.Mkdir(filepath.Join(sites, "shiplet-dir.caddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := f.manager().Sites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a-prod,b" {
		t.Errorf("sites = %v", got)
	}
	if _, err := New(Options{Dir: filepath.Join(f.root, "nowhere")}).Sites(context.Background()); err == nil {
		t.Error("missing dir should be an error")
	}
}

func TestApplyDoesNotSkipIdenticalContent(t *testing.T) {
	f := newFake(t)
	m := f.manager()
	site := authSite()
	want, _ := Render(site, RenderOptions{Scheme: "http"})
	// Same file already on disk, as after a worker killed before the reload.
	f.write(f.siteFile("app-prod"), 0o644, string(want))
	if err := m.Apply(context.Background(), site); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.callLog(), "site.sh add") {
		t.Error("site.sh was skipped")
	}
}

func TestDescribeCleansComposeAndCaddyNoise(t *testing.T) {
	stderr := ` Container caddy-caddy-run-429e06ed18e0 Creating 
 Container caddy-caddy-run-429e06ed18e0 Created 
{"level":"info","ts":1797441636.38,"msg":"using config from file","file":"/etc/caddy/Caddyfile"}
{"level":"error","ts":1797441636.38,"msg":"adapting config using caddyfile: ambiguous site definition: http://a.example.com"}
error: config is invalid, nothing was changed
`
	got := describe(errors.New("exit status 1"), stderr, "")
	want := "adapting config using caddyfile: ambiguous site definition: http://a.example.com\nconfig is invalid, nothing was changed"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := describe(errors.New("exit status 1"), "", ""); got != "exit status 1" {
		t.Errorf("empty output: %q", got)
	}
}
