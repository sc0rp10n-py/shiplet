// Package build implements core.Builder with the Docker CLI and a dedicated,
// memory-capped BuildKit container.
package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/templates"
)

// Options configures the builder.
type Options struct {
	// BuilderName is the buildx builder Shiplet owns. It is the only builder
	// this package creates, removes or prunes.
	BuilderName string
	MemoryMB    int     // 0 = no limit
	CPUs        float64 // 0 = no limit
	TempDir     string  // "" = os.TempDir()
	// NoDefaultIgnore turns off the built-in .dockerignore that is used for
	// DockerfileBody builds when the context has none of its own.
	NoDefaultIgnore bool
}

// Builder builds images one at a time.
type Builder struct {
	opts Options
	sem  chan struct{}
}

var _ core.Builder = (*Builder)(nil)

// New returns a Builder. It does not touch Docker; call EnsureBuilder first.
func New(opts Options) *Builder {
	return &Builder{opts: opts, sem: make(chan struct{}, 1)}
}

// childEnv is the environment of every docker process: what the CLI needs to
// find its daemon and config, nothing else.
func childEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "TMPDIR", "DOCKER_HOST", "DOCKER_CONFIG",
		"DOCKER_CONTEXT", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "BUILDX_CONFIG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (b *Builder) lock(ctx context.Context) (unlock func(), err error) {
	select {
	case b.sem <- struct{}{}:
		return func() { <-b.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Build builds one image. Only one build runs at a time; others wait.
func (b *Builder) Build(ctx context.Context, req core.BuildRequest, log io.Writer) error {
	if (req.DockerfilePath == "") == (len(req.DockerfileBody) == 0) {
		return errors.New("build: set exactly one of DockerfilePath and DockerfileBody")
	}
	if req.Tag == "" || !filepath.IsAbs(req.ContextDir) {
		return errors.New("build: Tag and an absolute ContextDir are required")
	}
	if err := b.checkName(); err != nil {
		return err
	}
	for k := range req.Secrets {
		if err := core.ValidEnvKey(k); err != nil {
			return fmt.Errorf("build: secret name %q: %w", k, err)
		}
	}
	for k := range req.Args {
		if err := core.ValidEnvKey(k); err != nil {
			return fmt.Errorf("build: build arg name %q: %w", k, err)
		}
	}

	unlock, err := b.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	tmp, err := os.MkdirTemp(b.opts.TempDir, "shiplet-build-*") // mode 0700
	if err != nil {
		return fmt.Errorf("build: temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	args := []string{"buildx", "build", "--builder", b.opts.BuilderName, "--progress=plain", "--provenance=false", "--load"}

	dockerfile := req.DockerfilePath
	if len(req.DockerfileBody) > 0 {
		dockerfile = filepath.Join(tmp, "Dockerfile")
		if err := os.WriteFile(dockerfile, req.DockerfileBody, 0o600); err != nil {
			return fmt.Errorf("build: write Dockerfile: %w", err)
		}
		if err := b.writeIgnore(dockerfile, req.ContextDir); err != nil {
			return err
		}
	}
	args = append(args, "-f", dockerfile, "-t", req.Tag)
	if req.Target != "" {
		args = append(args, "--target", req.Target)
	}
	for _, k := range sortedKeys(req.Labels) {
		args = append(args, "--label", k+"="+req.Labels[k])
	}

	var masked []string
	for _, k := range sortedKeys(req.Args) {
		// Never through the environment: names come from the repo, and one like
		// LD_PRELOAD would run code in this process tree. Build args are
		// visible in the image history anyway.
		args = append(args, "--build-arg", k+"="+req.Args[k])
		masked = append(masked, req.Args[k])
	}
	if len(req.Secrets) > 0 {
		secretFile := filepath.Join(tmp, "secrets.env")
		if err := os.WriteFile(secretFile, secretFileBody(req.Secrets), 0o600); err != nil {
			return fmt.Errorf("build: write secrets: %w", err)
		}
		args = append(args, "--secret", "id="+core.BuildSecretID+",src="+secretFile)
		for _, v := range req.Secrets {
			masked = append(masked, v)
		}
	}
	args = append(args, req.ContextDir)

	tail := &tailBuffer{max: 16 << 10}
	out := NewMasker(io.MultiWriter(log, tail), masked)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = childEnv()
	cmd.Stdout, cmd.Stderr = out, out
	// Interrupt lets buildx cancel the solve in BuildKit before it exits.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 15 * time.Second

	runErr := cmd.Run()
	out.Close()
	if runErr == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("build %s canceled: %w", req.Tag, ctx.Err())
	}
	if b.outOfMemory(runErr, tail.String()) {
		return fmt.Errorf("build %s ran out of memory (builder limit %s); use less memory in the build or raise the limit", req.Tag, b.memoryText())
	}
	if msg := lastErrorLine(tail.String()); msg != "" {
		return fmt.Errorf("build %s failed: %s", req.Tag, msg)
	}
	return fmt.Errorf("build %s failed: %w", req.Tag, runErr)
}

func (b *Builder) memoryText() string {
	if b.opts.MemoryMB <= 0 {
		return "none set"
	}
	return fmt.Sprintf("%d MB", b.opts.MemoryMB)
}

var oomRe = regexp.MustCompile(`cannot allocate memory|exit code: 137|out of memory`)

func (b *Builder) outOfMemory(runErr error, output string) bool {
	var ee *exec.ExitError
	if errors.As(runErr, &ee) && ee.ExitCode() == 137 {
		return true
	}
	return oomRe.MatchString(output)
}

// lastErrorLine finds the last "ERROR:" line of the plain progress output,
// which BuildKit prints once at the end. The output is already masked.
func lastErrorLine(out string) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "ERROR: "); ok {
			if len(rest) > 400 {
				rest = rest[:400] + "..."
			}
			return rest
		}
	}
	return ""
}

// writeIgnore puts a default <Dockerfile>.dockerignore beside the Dockerfile.
// BuildKit prefers it over the context's own .dockerignore, so it is skipped
// when the repo has one.
func (b *Builder) writeIgnore(dockerfile, contextDir string) error {
	if b.opts.NoDefaultIgnore {
		return nil
	}
	if _, err := os.Stat(filepath.Join(contextDir, ".dockerignore")); err == nil {
		return nil
	}
	if err := os.WriteFile(dockerfile+".dockerignore", templates.Dockerignore(), 0o600); err != nil {
		return fmt.Errorf("build: write dockerignore: %w", err)
	}
	return nil
}

// secretFileBody is the BuildSecretID format: one KEY='value' line per value,
// with single quotes inside values written as '\”.
func secretFileBody(secrets map[string]string) []byte {
	var buf bytes.Buffer
	for _, k := range sortedKeys(secrets) {
		fmt.Fprintf(&buf, "%s='%s'\n", k, strings.ReplaceAll(secrets[k], "'", `'\''`))
	}
	return buf.Bytes()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }
