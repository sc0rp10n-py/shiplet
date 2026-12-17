package build

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

const (
	testBuilder  = "shiplet-test-builder"
	testMemoryMB = 384
)

var (
	madeTags  []string
	madeMu    sync.Mutex
	dockerRun = os.Getenv("SHIPLET_DOCKER_TESTS") == "1"
)

// TestMain removes the builder and the images the tests made.
func TestMain(m *testing.M) {
	code := m.Run()
	if dockerRun {
		ctx := context.Background()
		for _, tag := range madeTags {
			exec.CommandContext(ctx, "docker", "image", "rm", tag).Run()
		}
		New(Options{BuilderName: testBuilder}).RemoveBuilder(ctx)
	}
	for _, d := range cleanupDirs {
		os.RemoveAll(d)
	}
	os.Exit(code)
}

func dockerBuilder(t *testing.T) *Builder {
	t.Helper()
	if !dockerRun {
		t.Skip("set SHIPLET_DOCKER_TESTS=1 to run Docker tests")
	}
	b := New(Options{BuilderName: testBuilder, MemoryMB: testMemoryMB, CPUs: 2, TempDir: t.TempDir()})
	if err := b.EnsureBuilder(t.Context()); err != nil {
		t.Fatal(err)
	}
	return b
}

var tagCounter int

func newTag() string {
	madeMu.Lock()
	defer madeMu.Unlock()
	tagCounter++
	tag := fmt.Sprintf("shiplet-test-build:t%d-%d", os.Getpid(), tagCounter)
	madeTags = append(madeTags, tag)
	return tag
}

func req(dockerfile string) core.BuildRequest {
	return core.BuildRequest{ContextDir: mustTempDir(), DockerfileBody: []byte(dockerfile), Tag: newTag()}
}

func mustTempDir() string {
	d, err := os.MkdirTemp("", "shiplet-test-ctx-*")
	if err != nil {
		panic(err)
	}
	madeMu.Lock()
	defer madeMu.Unlock()
	cleanupDirs = append(cleanupDirs, d)
	return d
}

var cleanupDirs []string

func runImage(t *testing.T, tag string, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", append([]string{"run", "--rm", "--name", fmt.Sprintf("shiplet-test-run-%d", time.Now().UnixNano()), tag}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	return string(out)
}

func TestDockerBuildAndImageManagement(t *testing.T) {
	b := dockerBuilder(t)
	ctx := t.Context()
	r := req("FROM alpine:3.20\nCOPY . /app\nRUN ls -A /app > /list\n")
	for _, f := range []string{"keep.txt", ".env", ".env.local", ".git/config", "node_modules/x/index.js", "sub/__pycache__/y.pyc"} {
		path := filepath.Join(r.ContextDir, f)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte("x"), 0o644)
	}
	r.Labels = map[string]string{"shiplet.test": "yes"}
	var log bytes.Buffer
	if err := b.Build(ctx, r, &log); err != nil {
		t.Fatalf("build: %v\n%s", err, log.String())
	}
	list := runImage(t, r.Tag, "cat", "/list")
	if strings.TrimSpace(list) != "keep.txt\nsub" && strings.Fields(list)[0] != "keep.txt" || strings.Contains(list, "node_modules") ||
		strings.Contains(list, ".env") || strings.Contains(list, ".git") {
		t.Fatalf("default ignore not applied, context has: %q", list)
	}
	if out := runImage(t, r.Tag, "ls", "/app/sub"); strings.Contains(out, "__pycache__") {
		t.Fatalf("nested __pycache__ copied: %q", out)
	}

	ok, err := b.ImageExists(ctx, r.Tag)
	if err != nil || !ok {
		t.Fatalf("ImageExists = %v, %v", ok, err)
	}
	if err := b.RemoveImage(ctx, r.Tag); err != nil {
		t.Fatal(err)
	}
	if ok, err = b.ImageExists(ctx, r.Tag); err != nil || ok {
		t.Fatalf("after remove: ImageExists = %v, %v", ok, err)
	}
	if err := b.RemoveImage(ctx, r.Tag); err != nil {
		t.Fatalf("removing a missing image: %v", err)
	}

	// The repo's own .dockerignore wins over the default.
	r2 := req("FROM alpine:3.20\nCOPY . /app\nRUN ls -A /app > /list\n")
	os.WriteFile(filepath.Join(r2.ContextDir, ".dockerignore"), []byte("skip.txt\n"), 0o644)
	os.WriteFile(filepath.Join(r2.ContextDir, "skip.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(r2.ContextDir, ".env"), []byte("x"), 0o644)
	if err := b.Build(ctx, r2, &log); err != nil {
		t.Fatal(err)
	}
	if list := runImage(t, r2.Tag, "cat", "/list"); strings.Contains(list, "skip.txt") || !strings.Contains(list, ".env") {
		t.Fatalf("own .dockerignore not used: %q", list)
	}

	// Target stage.
	r3 := req("FROM alpine:3.20 AS one\nRUN echo one > /stage\nFROM alpine:3.20 AS two\nRUN echo two > /stage\n")
	r3.Target = "one"
	if err := b.Build(ctx, r3, &log); err != nil {
		t.Fatal(err)
	}
	if out := runImage(t, r3.Tag, "cat", "/stage"); strings.TrimSpace(out) != "one" {
		t.Fatalf("target ignored: %q", out)
	}

	// Own Dockerfile by path.
	r4 := req("")
	r4.DockerfileBody = nil
	r4.DockerfilePath = filepath.Join(r4.ContextDir, "My.Dockerfile")
	os.WriteFile(r4.DockerfilePath, []byte("FROM alpine:3.20\nRUN echo path > /p\n"), 0o644)
	if err := b.Build(ctx, r4, &log); err != nil {
		t.Fatal(err)
	}
	if ok, _ := b.ImageExists(ctx, r4.Tag); !ok {
		t.Fatal("image from DockerfilePath missing")
	}
}

func TestDockerSecretsAndArgsAreHidden(t *testing.T) {
	b := dockerBuilder(t)
	ctx := t.Context()
	const secret = "s3cr3t'value-XYZ" // quote on purpose
	const secret2 = "multi-line-one\nmulti-line-two"
	const arg = "arg-value-QRS"
	r := req(`FROM alpine:3.20
ARG MYARG
RUN --mount=type=secret,id=shiplet_env . /run/secrets/shiplet_env && echo "token=$TOKEN" > /out && echo "using $TOKEN" && echo "$ML" && echo "arg=$MYARG"
`)
	r.Secrets = map[string]string{"TOKEN": secret, "ML": secret2}
	r.Args = map[string]string{"MYARG": arg}
	tmp := t.TempDir()
	b.opts.TempDir = tmp
	var log bytes.Buffer
	if err := b.Build(ctx, r, &log); err != nil {
		t.Fatalf("build: %v\n%s", err, log.String())
	}
	for _, leak := range []string{secret, "multi-line-one", "multi-line-two", arg} {
		if strings.Contains(log.String(), leak) {
			t.Fatalf("log leaks %q:\n%s", leak, log.String())
		}
	}
	if !strings.Contains(log.String(), "using ***") || !strings.Contains(log.String(), "arg=***") {
		t.Fatalf("log not masked as expected:\n%s", log.String())
	}
	// The secret reached the RUN step (written to /out by the test's own Dockerfile).
	if out := runImage(t, r.Tag, "cat", "/out"); strings.TrimSpace(out) != "token="+secret {
		t.Fatalf("secret did not reach RUN: %q", out)
	}
	// But the build did not record it in the image history.
	hist, err := exec.Command("docker", "history", "--no-trunc", r.Tag).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hist), secret) || strings.Contains(string(hist), "multi-line-one") {
		t.Fatalf("history leaks the secret:\n%s", hist)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestDockerHashArgBustsCache(t *testing.T) {
	b := dockerBuilder(t)
	ctx := t.Context()
	dockerfile := `FROM alpine:3.20
ARG SHIPLET_BUILD_HASH
RUN --mount=type=secret,id=shiplet_env . /run/secrets/shiplet_env && echo "$V $(date +%s%N)" > /out
`
	build := func(value, hash string) string {
		r := req(dockerfile)
		r.Secrets = map[string]string{"V": value}
		r.Args = map[string]string{core.BuildHashArg: hash}
		var log bytes.Buffer
		if err := b.Build(ctx, r, &log); err != nil {
			t.Fatalf("build: %v\n%s", err, log.String())
		}
		return runImage(t, r.Tag, "cat", "/out")
	}
	first := build("one", "hash-1")
	same := build("one", "hash-1")
	changed := build("two", "hash-2")
	if first != same {
		t.Fatalf("same hash was rebuilt: %q vs %q", first, same)
	}
	if first == changed || !strings.HasPrefix(changed, "two ") {
		t.Fatalf("changed hash did not rebuild: %q vs %q", first, changed)
	}
}

func TestDockerMemoryCapAndBuilderSurvives(t *testing.T) {
	b := dockerBuilder(t)
	ctx := t.Context()
	// tail keeps a never-ending line in memory.
	r := req("FROM alpine:3.20\nRUN tail /dev/zero\n")
	var log bytes.Buffer
	err := b.Build(ctx, r, &log)
	if err == nil {
		t.Fatal("expected out of memory failure")
	}
	if !strings.Contains(err.Error(), "ran out of memory") || !strings.Contains(err.Error(), fmt.Sprintf("%d MB", testMemoryMB)) {
		t.Fatalf("unclear error: %v", err)
	}
	// The builder is still usable.
	ok := req("FROM alpine:3.20\nRUN echo fine\n")
	if err := b.Build(ctx, ok, &log); err != nil {
		t.Fatalf("builder did not survive: %v", err)
	}
	// Other failures are not reported as memory problems.
	bad := req("FROM alpine:3.20\nRUN exit 3\n")
	err = b.Build(ctx, bad, &log)
	if err == nil || strings.Contains(err.Error(), "memory") || !strings.Contains(err.Error(), "exit code: 3") {
		t.Fatalf("error = %v", err)
	}
}

func TestDockerCancelStopsBuild(t *testing.T) {
	b := dockerBuilder(t)
	r := req("FROM alpine:3.20\nRUN echo started && sleep 300\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pr := &signalWriter{needle: "started", hit: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- b.Build(ctx, r, pr) }()
	select {
	case <-pr.hit:
	case err := <-done:
		t.Fatalf("build ended early: %v", err)
	case <-time.After(90 * time.Second):
		t.Fatal("build did not reach the sleep step")
	}
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("cancel did not stop the build")
	}
	t.Logf("stopped %v after cancel", time.Since(start))

	// A cancelled build must not block or break the next one.
	ok := req("FROM alpine:3.20\nRUN echo after-cancel\n")
	if err := b.Build(t.Context(), ok, &bytes.Buffer{}); err != nil {
		t.Fatalf("build after cancel: %v", err)
	}
}

// signalWriter closes hit when the needle shows up in the output.
type signalWriter struct {
	mu     sync.Mutex
	needle string
	buf    strings.Builder
	hit    chan struct{}
	done   bool
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.done {
		w.buf.Write(p)
		if strings.Contains(w.buf.String(), w.needle) {
			w.done = true
			close(w.hit)
		}
	}
	return len(p), nil
}

func TestDockerBuildersAreSerialAndCancelWhileWaiting(t *testing.T) {
	b := dockerBuilder(t)
	// Hold the build lock by hand, as a running build would.
	unlock, _ := b.lock(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := b.Build(ctx, req("FROM alpine:3.20\n"), &bytes.Buffer{})
	unlock()
	if err == nil || ctx.Err() == nil {
		t.Fatalf("waiting build should stop when ctx ends, got %v", err)
	}
}

func TestDockerPruneCache(t *testing.T) {
	b := dockerBuilder(t)
	if err := b.Build(t.Context(), req("FROM alpine:3.20\nRUN echo prune-me > /x\n"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := b.PruneCache(t.Context(), 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := b.PruneCache(t.Context(), 0); err == nil {
		t.Fatal("zero limit accepted")
	}
	if err := New(Options{BuilderName: "desktop-linux"}).PruneCache(t.Context(), 1<<30); err == nil {
		t.Fatal("pruned a builder that is not ours")
	}
}

// Keep last: it recreates the builder with other limits.
func TestDockerEnsureBuilderRecreatesOnLimitChange(t *testing.T) {
	b := dockerBuilder(t)
	ctx := t.Context()
	inspect := func() string {
		out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.Memory}}", "buildx_buildkit_"+testBuilder+"0").CombinedOutput()
		if err != nil {
			t.Fatalf("inspect: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got, want := inspect(), fmt.Sprint(testMemoryMB<<20); got != want {
		t.Fatalf("memory = %s, want %s", got, want)
	}
	// Same limits: nothing changes, the container keeps its ID.
	id := func() string {
		out, _ := exec.Command("docker", "inspect", "--format", "{{.Id}}", "buildx_buildkit_"+testBuilder+"0").Output()
		return string(out)
	}
	before := id()
	if err := b.EnsureBuilder(ctx); err != nil || id() != before {
		t.Fatalf("builder recreated without a change: %v", err)
	}

	smaller := New(Options{BuilderName: testBuilder, MemoryMB: testMemoryMB - 64, CPUs: 2})
	if err := smaller.EnsureBuilder(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := inspect(), fmt.Sprint((testMemoryMB-64)<<20); got != want {
		t.Fatalf("memory after change = %s, want %s", got, want)
	}
	if err := smaller.Build(ctx, req("FROM alpine:3.20\nRUN echo ok\n"), &bytes.Buffer{}); err != nil {
		t.Fatalf("build on recreated builder: %v", err)
	}
}

// A repo's Compose file chooses build arg names. They must not reach the
// environment of the docker CLI.
func TestDockerBuildArgsStayOutOfTheCLIEnvironment(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "docker")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nenv > "+dir+"/env\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	b := New(Options{BuilderName: "shiplet-test-fake", TempDir: dir})
	err := b.Build(context.Background(), core.BuildRequest{
		ContextDir: dir, DockerfileBody: []byte("FROM scratch"), Tag: "x",
		Args: map[string]string{"LD_PRELOAD": "/evil.so", "GIT_SSH_COMMAND": "evil"},
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(dir + "/env")
	if err != nil || strings.Contains(string(env), "evil") {
		t.Fatalf("docker CLI environment: %v\n%s", err, env)
	}
}
