package build

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func masked(t *testing.T, values []string, writes ...string) string {
	t.Helper()
	var out bytes.Buffer
	m := NewMasker(&out, values)
	for _, w := range writes {
		if n, err := m.Write([]byte(w)); err != nil || n != len(w) {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMasker(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		writes []string
		want   string
	}{
		{"simple", []string{"hunter2!"}, []string{"pass is hunter2! ok\n"}, "pass is *** ok\n"},
		{"short values ignored", []string{"abc"}, []string{"abc abc\n"}, "abc abc\n"},
		{"longest first", []string{"secret", "secret-longer"}, []string{"x secret-longer y secret\n"}, "x *** y ***\n"},
		{"split over writes", []string{"topsecret"}, []string{"a tops", "ecret b\n"}, "a *** b\n"},
		{"split over many writes", []string{"topsecret"}, []string{"t", "o", "p", "s", "e", "c", "r", "e", "t", "\n"}, "***\n"},
		{"no trailing newline flushed on close", []string{"topsecret"}, []string{"end topsecret"}, "end ***"},
		{"multi-line value masks each line", []string{"line-one\nline-two\nxy"}, []string{"a line-one\nb line-two c\nxy\n"}, "a ***\nb *** c\nxy\n"},
		{"crlf value", []string{"line-one\r\nline-two"}, []string{"line-two\n"}, "***\n"},
		{"several occurrences", []string{"abcd"}, []string{"abcd abcd\nabcd\n"}, "*** ***\n***\n"},
		{"no values", nil, []string{"plain\n"}, "plain\n"},
		{"empty value", []string{""}, []string{"plain\n"}, "plain\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := masked(t, tt.values, tt.writes...); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMaskerLongLineWithoutNewline(t *testing.T) {
	secret := "SECRET-VALUE-123"
	long := strings.Repeat("x", 70000)
	// The secret sits right across the point where the pending line is cut.
	got := masked(t, []string{secret}, long, secret[:7], secret[7:], long)
	if strings.Contains(got, "SECRET") || strings.Count(got, "***") != 1 || len(got) != 2*len(long)+3 {
		t.Fatalf("bad output: %d bytes, %d masks, leak=%v", len(got), strings.Count(got, "***"), strings.Contains(got, "SECRET"))
	}
}

func TestSecretFileBody(t *testing.T) {
	secrets := map[string]string{
		"PLAIN": "abc",
		"QUOTE": `it's a 'test'`,
		"MULTI": "line1\nline2 $HOME `id` \"x\"",
		"EMPTY": "",
		"SLASH": `back\slash`,
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "env")
	if err := os.WriteFile(file, secretFileBody(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	for k, want := range secrets {
		out, err := exec.Command("sh", "-c", `. "$1"; eval "printf %s \"\$$2\""`, "sh", file, k).Output()
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != want {
			t.Errorf("%s = %q, want %q", k, out, want)
		}
	}
}

func TestBuildRejectsBadRequests(t *testing.T) {
	b := New(Options{BuilderName: "shiplet-test-builder"})
	ctx := t.Context()
	var log bytes.Buffer
	good := core.BuildRequest{ContextDir: t.TempDir(), DockerfileBody: []byte("FROM scratch\n"), Tag: "shiplet-test-x:1"}
	cases := map[string]func(r *core.BuildRequest){
		"both dockerfiles": func(r *core.BuildRequest) { r.DockerfilePath = "/x/Dockerfile" },
		"no dockerfile":    func(r *core.BuildRequest) { r.DockerfileBody = nil },
		"relative context": func(r *core.BuildRequest) { r.ContextDir = "rel" },
		"no tag":           func(r *core.BuildRequest) { r.Tag = "" },
		"bad secret key":   func(r *core.BuildRequest) { r.Secrets = map[string]string{"A B": "value"} },
	}
	for name, mod := range cases {
		req := good
		mod(&req)
		if err := b.Build(ctx, req, &log); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if err := New(Options{BuilderName: "default"}).Build(ctx, good, &log); err == nil {
		t.Error("builder name default accepted")
	}
}
