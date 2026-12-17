package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

const (
	sitePrefix     = "shiplet-"
	defaultTimeout = 5 * time.Minute
	probeTimeout   = 15 * time.Second
	maxErrorText   = 2000
)

// ErrNotRunning is returned by Apply when the Caddy container is down.
var ErrNotRunning = errors.New("caddy is not running")

// Options configures a Manager.
type Options struct {
	Dir     string // the Caddy repo, e.g. /opt/caddy
	Scheme  string // "" or "http", see RenderOptions
	TempDir string // where the private temp file goes; default os.TempDir()
	Timeout time.Duration
}

// Manager implements core.Proxy with scripts/site.sh.
type Manager struct {
	dir, scheme, tempDir string
	timeout              time.Duration
}

var _ core.Proxy = (*Manager)(nil)

// New returns a Manager. Nothing is checked until the first call.
func New(o Options) *Manager {
	m := &Manager{dir: o.Dir, scheme: o.Scheme, tempDir: o.TempDir, timeout: o.Timeout}
	if m.tempDir == "" {
		m.tempDir = os.TempDir()
	}
	if m.timeout <= 0 {
		m.timeout = defaultTimeout
	}
	return m
}

// Apply writes the site and reloads Caddy. If the new config is invalid the
// old site keeps serving.
//
// It always calls site.sh, even when the file on disk already has the same
// content. The file does not prove the running Caddy has loaded it: if the
// worker was killed after site.sh moved the file into place but before the
// reload, a retry would skip the reload and report a site as live that is
// not. site.sh is cheap and a reload with an unchanged config is a no-op.
func (m *Manager) Apply(ctx context.Context, site core.Site) error {
	data, err := Render(site, RenderOptions{Scheme: m.scheme})
	if err != nil {
		return fmt.Errorf("caddy: %w", err)
	}
	if err := m.checkScript(); err != nil {
		return err
	}
	// site.sh exits 0 with only a warning when Caddy is down, which would
	// make a dead deploy look live. So check first.
	if err := m.requireRunning(ctx); err != nil {
		return err
	}

	file, err := m.writeTemp(data)
	if err != nil {
		return err
	}
	defer os.Remove(file)

	if err := m.runSite(ctx, hashes(site), "add", sitePrefix+site.Name, file); err != nil {
		return err
	}
	// Caddy may have stopped while site.sh was running.
	if err := m.requireRunning(ctx); err != nil {
		return fmt.Errorf("%w while the site was being applied; it is saved but not live", err)
	}
	return nil
}

// Remove deletes a site. A site that does not exist is not an error.
func (m *Manager) Remove(ctx context.Context, name string) error {
	if err := ValidSiteName(name); err != nil {
		return fmt.Errorf("caddy: %w", err)
	}
	if err := m.checkScript(); err != nil {
		return err
	}
	if _, err := os.Stat(m.siteFile(name)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	err := m.runSite(ctx, nil, "rm", sitePrefix+name)
	if err != nil && strings.Contains(err.Error(), "no such site") {
		return nil // removed by someone else in between
	}
	return err
}

// Running reports whether the Caddy container is up. It asks Docker the same
// question site.sh does.
func (m *Manager) Running(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	stdout, stderr, err := m.run(ctx, "docker", "ps", "-q", "-f", "name=^caddy$", "-f", "status=running")
	if err != nil {
		return false, fmt.Errorf("caddy: cannot ask docker whether caddy is running: %s", describe(err, stderr, stdout))
	}
	return strings.TrimSpace(stdout) != "", nil
}

// Sites lists the sites Shiplet installed, without the prefix. Hand-made
// sites are not included.
func (m *Manager) Sites(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(m.dir, "conf", "sites"))
	if err != nil {
		return nil, fmt.Errorf("caddy: list sites: %w", err)
	}
	var names []string
	for _, e := range entries {
		base, ok := strings.CutSuffix(e.Name(), ".caddy")
		if !ok || e.IsDir() {
			continue
		}
		name, ok := strings.CutPrefix(base, sitePrefix)
		if ok && ValidSiteName(name) == nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (m *Manager) siteFile(name string) string {
	return filepath.Join(m.dir, "conf", "sites", sitePrefix+name+".caddy")
}

func (m *Manager) script() string { return filepath.Join(m.dir, "scripts", "site.sh") }

func (m *Manager) checkScript() error {
	if m.dir == "" {
		return errors.New("caddy: the Caddy directory is not set")
	}
	if st, err := os.Stat(m.script()); err != nil || st.IsDir() {
		return fmt.Errorf("caddy: %s not found; is %s the Caddy repo?", m.script(), m.dir)
	}
	return nil
}

func (m *Manager) requireRunning(ctx context.Context) error {
	ok, err := m.Running(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: start it with `make up` in %s", ErrNotRunning, m.dir)
	}
	return nil
}

// writeTemp puts the rendered file in a private temp file (mode 0600).
func (m *Manager) writeTemp(data []byte) (string, error) {
	dir, err := filepath.Abs(m.tempDir)
	if err != nil {
		return "", fmt.Errorf("caddy: temp dir: %w", err)
	}
	f, err := os.CreateTemp(dir, "shiplet-site-*.caddy")
	if err != nil {
		return "", fmt.Errorf("caddy: create temp file: %w", err)
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("caddy: write temp file: %w", err)
	}
	return f.Name(), nil
}

// runSite runs site.sh. The strings in redact are removed from error text.
func (m *Manager) runSite(ctx context.Context, redact []string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	stdout, stderr, err := m.run(ctx, m.script(), args...)
	if err == nil {
		return nil
	}
	text := describe(err, stderr, stdout)
	for _, s := range redact {
		text = strings.ReplaceAll(text, s, "[hash]")
	}
	if ctx.Err() != nil {
		return fmt.Errorf("caddy: site.sh %s stopped: %v (%s)", args[0], ctx.Err(), text)
	}
	return fmt.Errorf("caddy: %s", text)
}

func hashes(site core.Site) []string {
	var out []string
	for _, h := range site.Hosts {
		if h.AuthHash != "" {
			out = append(out, h.AuthHash)
		}
	}
	return out
}

// run starts a child with a minimal environment. SIGTERM lets site.sh clean
// up its staging folder and lock.
func (m *Manager) run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = minimalEnv()
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

func minimalEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if v, ok := os.LookupEnv("DOCKER_HOST"); ok {
		env = append(env, "DOCKER_HOST="+v)
	}
	return env
}

// describe turns a failed command into short text: stderr if there is any
// (site.sh prints its errors there), else stdout, else the Go error. Docker
// Compose progress lines and Caddy's JSON log lines are cleaned up, and only
// the end is kept, because site.sh puts its summary line last.
func describe(err error, stderr, stdout string) string {
	text := tidy(stderr)
	if text == "" {
		text = tidy(stdout)
	}
	if text == "" {
		text = err.Error()
	}
	if len(text) > maxErrorText {
		text = "..." + text[len(text)-maxErrorText:]
	}
	return text
}

var composeProgressRe = regexp.MustCompile(`^(Container|Network|Volume) \S+\s+(Creating|Created|Starting|Started|Running|Waiting|Healthy|Removing|Removed)$`)

func tidy(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "error: "))
		if line == "" || composeProgressRe.MatchString(line) {
			continue
		}
		if strings.HasPrefix(line, "{") {
			var entry struct{ Level, Msg string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg != "" {
				if entry.Level == "info" || entry.Level == "debug" {
					continue
				}
				line = entry.Msg
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
