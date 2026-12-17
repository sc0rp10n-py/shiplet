// Package source fetches commits with git. It keeps one bare mirror per repo
// and writes plain checkouts without a .git folder.
package source

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Remote says where a repo lives and how to read it.
type Remote struct {
	Key   string // mirror folder name, e.g. the GitHub repo ID
	URL   string
	Token string // optional GitHub installation token
	// Local allows file paths as URL. Only for `shiplet admin deploy`.
	Local bool
}

// Commit describes a fetched commit.
type Commit struct {
	SHA     string
	Message string // first line
	Author  string
}

// Git manages the mirrors in Dir.
type Git struct {
	Dir string

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

var (
	shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// ErrNoCommit means the branch or commit does not exist.
var ErrNoCommit = errors.New("commit not found in the repository")

// Fetch updates the mirror and resolves a branch name or full commit SHA.
func (g *Git) Fetch(ctx context.Context, r Remote, ref string) (Commit, error) {
	defer g.lock(r.Key)()
	dir, err := g.mirror(ctx, r)
	if err != nil {
		return Commit{}, err
	}
	if _, err := g.git(ctx, r, dir, "fetch", "--quiet", "--prune", "--no-tags", "--force", r.URL, "+refs/heads/*:refs/heads/*"); err != nil {
		return Commit{}, fmt.Errorf("fetch repository: %w", err)
	}
	rev := ref
	if !shaRe.MatchString(ref) {
		rev = "refs/heads/" + ref
	} else if _, err := g.git(ctx, r, dir, "cat-file", "-e", ref+"^{commit}"); err != nil {
		// Force-pushed away from every branch. GitHub still serves it for a while.
		if _, err := g.git(ctx, r, dir, "fetch", "--quiet", "--no-tags", r.URL, ref); err != nil {
			return Commit{}, ErrNoCommit
		}
	}
	out, err := g.git(ctx, r, dir, "log", "-1", "--format=%H%x00%s%x00%an", "--end-of-options", rev)
	if err != nil {
		return Commit{}, ErrNoCommit
	}
	parts := strings.SplitN(strings.TrimRight(out, "\n"), "\x00", 3)
	if len(parts) != 3 {
		return Commit{}, fmt.Errorf("unexpected git output %q", out)
	}
	return Commit{SHA: parts[0], Message: parts[1], Author: parts[2]}, nil
}

// Checkout writes the files of a fetched commit into dest, which must not
// exist yet. Submodules and Git LFS content are not fetched.
func (g *Git) Checkout(ctx context.Context, r Remote, sha, dest string) error {
	if !shaRe.MatchString(sha) {
		return ErrNoCommit
	}
	defer g.lock(r.Key)()
	dir, err := g.mirror(ctx, r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	index := dest + ".index"
	defer os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := g.gitEnv(ctx, r, dir, env, "read-tree", sha); err != nil {
		return fmt.Errorf("check out %.12s: %w", sha, err)
	}
	if _, err := g.gitEnv(ctx, r, dir, env, "--work-tree="+dest, "checkout-index", "--all", "--force"); err != nil {
		return fmt.Errorf("check out %.12s: %w", sha, err)
	}
	return nil
}

// Changed lists files that differ between two commits. ok is false when the
// old commit is no longer available, so callers should assume everything did.
func (g *Git) Changed(ctx context.Context, r Remote, from, to string) (files []string, ok bool) {
	if !shaRe.MatchString(from) || !shaRe.MatchString(to) {
		return nil, false
	}
	defer g.lock(r.Key)()
	dir, err := g.mirror(ctx, r)
	if err != nil {
		return nil, false
	}
	out, err := g.git(ctx, r, dir, "diff", "--name-only", "--no-renames", "-z", from, to)
	if err != nil {
		return nil, false
	}
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, true
}

// Heads returns the commit of every branch without fetching anything.
func (g *Git) Heads(ctx context.Context, r Remote) (map[string]string, error) {
	out, err := g.git(ctx, r, "", "ls-remote", "--heads", "--end-of-options", r.URL)
	if err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	heads := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		sha, ref, found := strings.Cut(line, "\t")
		if found {
			heads[strings.TrimPrefix(ref, "refs/heads/")] = sha
		}
	}
	return heads, nil
}

// Forget deletes the mirror of a repo.
func (g *Git) Forget(key string) error {
	if !keyRe.MatchString(key) {
		return fmt.Errorf("invalid mirror name %q", key)
	}
	defer g.lock(key)()
	return os.RemoveAll(filepath.Join(g.Dir, key+".git"))
}

func (g *Git) lock(key string) (unlock func()) {
	g.mu.Lock()
	if g.locks == nil {
		g.locks = map[string]*sync.Mutex{}
	}
	l := g.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		g.locks[key] = l
	}
	g.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (g *Git) mirror(ctx context.Context, r Remote) (string, error) {
	if !keyRe.MatchString(r.Key) {
		return "", fmt.Errorf("invalid mirror name %q", r.Key)
	}
	dir := filepath.Join(g.Dir, r.Key+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if _, err := g.git(ctx, r, dir, "init", "--quiet", "--bare"); err != nil {
		return "", fmt.Errorf("create mirror: %w", err)
	}
	return dir, nil
}

func (g *Git) git(ctx context.Context, r Remote, dir string, args ...string) (string, error) {
	return g.gitEnv(ctx, r, dir, nil, args...)
}

func (g *Git) gitEnv(ctx context.Context, r Remote, dir string, env []string, args ...string) (string, error) {
	if strings.HasPrefix(r.URL, "-") {
		return "", errors.New("invalid repository URL")
	}
	if dir != "" {
		args = append([]string{"--git-dir=" + dir}, args...)
	}
	// Hooks and filters from anywhere but this command line stay off.
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "core.fsmonitor=false"}, args...)
	protocols := "https"
	if r.Local {
		protocols = "file"
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.Dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=" + protocols,
	}, env...)
	if r.Local {
		// The repo may belong to another user than the worker (root).
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*")
	} else if r.Token != "" {
		// Through the environment, so it shows in no process list or error.
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + r.Token))
		cmd.Env = append(cmd.Env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}
