package compose

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestInspectRealistic(t *testing.T) {
	co, _ := filepath.Abs("testdata/realistic")
	props, vios, err := Inspect(context.Background(), co, "compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(vios) != 0 {
		t.Errorf("violations %+v", vios)
	}
	got := map[string]core.Service{}
	for _, p := range props {
		got[p.Service.Name] = p.Service
	}
	if len(got) != 4 {
		t.Fatalf("services %v", got)
	}
	want := map[string]struct {
		typ  core.ServiceType
		fw   core.Framework
		port int
	}{
		"web":    {core.ServiceWeb, core.FrameworkDocker, 3000},
		"api":    {core.ServiceWeb, core.FrameworkDocker, 8000},
		"worker": {core.ServiceWorker, core.FrameworkDocker, 0},
		"db":     {core.ServiceData, core.FrameworkImage, 5432},
	}
	for name, w := range want {
		s := got[name]
		if s.Type != w.typ || s.Framework != w.fw || s.Port != w.port {
			t.Errorf("%s: %+v", name, s)
		}
	}
	if s := got["web"]; s.Context != "web" || s.Dockerfile != "web/Dockerfile" || s.Root != "web" {
		t.Errorf("web paths: %+v", s)
	}
	if s := got["api"]; s.Context != "." || s.Dockerfile != "api/Dockerfile" || s.Root != "api" {
		t.Errorf("api paths: %+v", s)
	}
}

func TestInspectReportsViolationsAndSurvivesMissingVariables(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": `services:
  agent:
    image: portainer/agent
    privileged: true
    ports: ["${PORT:?need a port}:9001"]
    volumes: ['/var/run/docker.sock:/var/run/docker.sock']
  site:
    image: nginx
    ports: ["80:80"]
`})
	props, vios, err := Inspect(context.Background(), dir, "compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(props) != 2 || !hasViolation(vios, "privileged") || !hasViolation(vios, "volumes[0]") {
		t.Errorf("props %d vios %+v", len(props), vios)
	}
	for _, v := range vios {
		if v.Service != "agent" {
			t.Errorf("violation for %q", v.Service)
		}
	}
}

func TestInspectRefusesEscapes(t *testing.T) {
	out := outsideDir(t)
	dir := repo(t, nil)
	link(t, filepath.Join(out, "other.yml"), filepath.Join(dir, "compose.yml"))
	if _, _, err := Inspect(context.Background(), dir, "compose.yml"); err == nil || !strings.Contains(err.Error(), "leaves the repository") {
		t.Errorf("got %v", err)
	}
	if _, _, err := Inspect(context.Background(), dir, "../x.yml"); err == nil {
		t.Error("dotdot accepted")
	}
}

func TestInspectTypeGuess(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": `services:
  app:
    build: .
    ports: ["8080:80"]
    volumes: ["uploads:/up"]
  cache:
    image: redis
    expose: ["6379"]
  proxy:
    image: nginx
    ports: ["80:80"]
    volumes: ["./conf:/etc/nginx:ro"]
  postgres:
    image: postgres
    volumes: ["pg:/var/lib/postgresql/data"]
  cron:
    build: ./cron
volumes:
  uploads:
  pg:
`, "Dockerfile": "FROM x", "cron/Dockerfile": "FROM x"})
	props, _, err := Inspect(context.Background(), dir, "compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]core.ServiceType{}
	for _, p := range props {
		types[p.Service.Name] = p.Service.Type
	}
	want := map[string]core.ServiceType{"app": core.ServiceWeb, "cache": core.ServiceWeb, "proxy": core.ServiceWeb, "postgres": core.ServiceData, "cron": core.ServiceWorker}
	for k, v := range want {
		if types[k] != v {
			t.Errorf("%s: %s, want %s", k, types[k], v)
		}
	}
}
