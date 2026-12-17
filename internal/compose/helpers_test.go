package compose

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"gopkg.in/yaml.v3"
)

// repo writes files into a new checkout folder and returns its path.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func webSvc(name string) core.Service {
	return core.Service{Name: name, Type: core.ServiceWeb, Framework: core.FrameworkImage, Port: 8080}
}

// baseInput is a one-service project rendered from compose.yml.
func baseInput(t *testing.T, checkout string, svcs ...core.Service) core.RenderInput {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := core.RenderInput{
		Project:     core.Project{Slug: "myapp", ComposeFile: "compose.yml"},
		Environment: core.Environment{Name: core.EnvProd},
		Services:    svcs,
		CheckoutDir: checkout,
		BindsDir:    filepath.Join(base, "binds"),
		DataDir:     filepath.Join(base, "data"),
		Images:      map[string]string{},
		Slots:       map[string]core.Slots{},
		Target:      map[string]core.Color{},
		Shared:      map[string]string{},
		PerSvc:      map[string]map[string]string{},
		Limits:      core.Limits{MemoryMB: 256, CPUs: 0.5, PIDs: 200},
	}
	for i, s := range svcs {
		if s.Framework != core.FrameworkImage {
			in.Images[s.Name] = "shiplet/myapp/prod/" + s.Name + ":abc"
		}
		if s.Type == core.ServiceWeb {
			in.Slots[s.Name] = core.Slots{BluePort: 20000 + 2*i, GreenPort: 20001 + 2*i}
			in.Target[s.Name] = core.Green
		}
	}
	return in
}

// renderYAML renders and fails the test on error.
func renderOK(t *testing.T, in core.RenderInput) core.RenderOutput {
	t.Helper()
	out, err := Render(context.Background(), in)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if dockerEnabled() {
		dockerAccepts(t, out.YAML)
	}
	return out
}

// blocked renders and returns the violations, failing when none come back.
func blocked(t *testing.T, in core.RenderInput) []core.Violation {
	t.Helper()
	_, err := Render(context.Background(), in)
	var pe *PolicyError
	if !errors.As(err, &pe) {
		t.Fatalf("want PolicyError, got %v", err)
	}
	return pe.Violations
}

func hasViolation(vs []core.Violation, option string) bool {
	for _, v := range vs {
		if strings.HasPrefix(v.Option, option) {
			return true
		}
	}
	return false
}

// single renders one image service with the given Compose body (the part
// below "svc:").
func singleCompose(body string) map[string]string {
	return map[string]string{"compose.yml": "services:\n  svc:\n    image: nginx:alpine\n" + body}
}

func asPolicy(err error, target **PolicyError) bool { return errors.As(err, target) }

func unmarshal(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := yaml.Unmarshal(b, v); err != nil {
		t.Fatalf("output is not valid YAML: %v\n%s", err, b)
	}
}

func renderErr(t *testing.T, in core.RenderInput) error {
	t.Helper()
	_, err := Render(context.Background(), in)
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}
