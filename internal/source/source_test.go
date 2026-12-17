package source

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Ada", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFetchCheckoutChanged(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	sh(t, repo, "init", "-q", "-b", "main")
	write(t, repo+"/a.txt", "1")
	write(t, repo+"/api/x y.txt", "1")
	write(t, repo+"/.gitattributes", "a.txt export-ignore\n")
	sh(t, repo, "add", ".")
	sh(t, repo, "commit", "-qm", "first\n\nbody")
	first := sh(t, repo, "rev-parse", "HEAD")

	g := &Git{Dir: t.TempDir()}
	r := Remote{Key: "1", URL: repo, Local: true}
	c, err := g.Fetch(ctx, r, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Commit{first, "first", "Ada"}); c != want {
		t.Fatalf("got %+v, want %+v", c, want)
	}

	write(t, repo+"/api/x y.txt", "2")
	sh(t, repo, "commit", "-qam", "second")
	second, err := g.Fetch(ctx, r, "main")
	if err != nil {
		t.Fatal(err)
	}
	files, ok := g.Changed(ctx, r, first, second.SHA)
	if !ok || !reflect.DeepEqual(files, []string{"api/x y.txt"}) {
		t.Fatalf("changed = %v %v", files, ok)
	}

	dest := filepath.Join(t.TempDir(), "out")
	if err := g.Checkout(ctx, r, first, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest + "/api/x y.txt"); string(b) != "1" {
		t.Fatalf("checkout has %q", b)
	}
	if _, err := os.Stat(dest + "/a.txt"); err != nil {
		t.Fatal("export-ignore must not drop files:", err)
	}
	if _, err := os.Stat(dest + "/.git"); err == nil {
		t.Fatal("checkout contains .git")
	}
	if heads, err := g.Heads(ctx, r); err != nil || heads["main"] != second.SHA {
		t.Fatalf("heads = %v %v", heads, err)
	}

	// A commit that was force-pushed away is still in the mirror.
	sh(t, repo, "reset", "-q", "--hard", first)
	if c, err := g.Fetch(ctx, r, second.SHA); err != nil || c.SHA != second.SHA {
		t.Fatalf("old commit: %v %v", c, err)
	}
}

func TestRejects(t *testing.T) {
	ctx := context.Background()
	g := &Git{Dir: t.TempDir()}
	repo := t.TempDir()
	sh(t, repo, "init", "-q", "-b", "main")
	write(t, repo+"/a", "1")
	sh(t, repo, "add", ".")
	sh(t, repo, "commit", "-qm", "x")
	local := Remote{Key: "1", URL: repo, Local: true}

	for _, ref := range []string{"nope", "--help", "main --x", strings.Repeat("a", 40)} {
		if _, err := g.Fetch(ctx, local, ref); !errors.Is(err, ErrNoCommit) {
			t.Errorf("Fetch(%q) = %v, want ErrNoCommit", ref, err)
		}
	}
	for _, r := range []Remote{
		{Key: "../x", URL: repo, Local: true},
		{Key: "1", URL: "--upload-pack=touch /tmp/x", Local: true},
		{Key: "2", URL: repo}, // file access needs Local
		{Key: "3", URL: "ext::sh -c id"},
	} {
		if _, err := g.Fetch(ctx, r, "main"); err == nil {
			t.Errorf("Fetch(%+v) succeeded", r)
		}
	}
}

func TestTokenStaysOutOfErrors(t *testing.T) {
	g := &Git{Dir: t.TempDir()}
	_, err := g.Fetch(context.Background(), Remote{Key: "1", URL: "https://127.0.0.1:1/x.git", Token: "ghs_secret"}, "main")
	if err == nil || strings.Contains(err.Error(), "ghs_secret") {
		t.Fatalf("err = %v", err)
	}
}
