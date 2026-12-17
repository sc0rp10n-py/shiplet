package rollout

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestTouches(t *testing.T) {
	for _, c := range []struct {
		files, watch []string
		want         bool
	}{
		{[]string{"api/main.py"}, []string{"api"}, true},
		{[]string{"api2/main.py"}, []string{"api"}, false},
		{[]string{"README.md"}, []string{"."}, true},
		{nil, []string{"."}, false},
		{[]string{"pnpm-lock.yaml"}, []string{"apps/web", "pnpm-lock.yaml"}, true},
		{[]string{"x"}, []string{""}, false},
	} {
		if got := touches(c.files, c.watch); got != c.want {
			t.Errorf("touches(%v, %v) = %v", c.files, c.watch, got)
		}
	}
}

func TestInside(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "repo", "api"), 0o755)
	os.WriteFile(filepath.Join(root, "secret"), nil, 0o600)
	os.Symlink(filepath.Join(root, "secret"), filepath.Join(root, "repo", "link"))
	os.Symlink("api", filepath.Join(root, "repo", "ok"))
	repo := filepath.Join(root, "repo")
	for _, p := range []string{"", ".", "api", "ok", "api/../api"} {
		if _, err := inside(repo, p); err != nil {
			t.Errorf("inside(%q): %v", p, err)
		}
	}
	for _, p := range []string{"..", "../secret", "/etc", "link", "missing", "api/../../secret"} {
		if got, err := inside(repo, p); err == nil {
			t.Errorf("inside(%q) = %s, want an error", p, got)
		}
	}
}

func TestBuildValues(t *testing.T) {
	v := values{
		shared:      map[string]string{"A": "1", "B": "2", "C": "3"},
		sharedBuild: map[string]string{"A": "1", "B": "2"},
		perSvc:      map[string]map[string]string{"api": {"B": "runtime", "D": "4"}},
		perSvcBuild: map[string]map[string]string{"api": {"D": "4"}},
	}
	// B is overridden by a runtime-only value, so the build sees neither.
	if got, want := v.buildFor("api"), map[string]string{"A": "1", "D": "4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, want := v.buildFor("web"), map[string]string{"A": "1", "B": "2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestBuildSite(t *testing.T) {
	env := core.Environment{AuthUser: "u", AuthHash: "h"}
	routes := []core.Route{
		{ServiceID: 1, Host: "a.com"}, {ServiceID: 2, Host: "a.com", Path: "/api/*"}, {ServiceID: 3, Host: "c.com"},
	}
	slots := []core.Slots{
		{ServiceID: 1, BluePort: 20000, GreenPort: 20001, Active: core.Blue},
		{ServiceID: 2, BluePort: 20002, GreenPort: 20003, Active: core.Green},
		{ServiceID: 3, BluePort: 20004, GreenPort: 20005},
	}
	got := buildSite("x-prod", env, routes, slots, nil)
	want := core.Site{Name: "x-prod", Hosts: []core.SiteHost{{Host: "a.com", AuthUser: "u", AuthHash: "h",
		Routes: []core.SiteRoute{{Port: 20000}, {Path: "/api/*", Port: 20003}}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("live site: %+v", got)
	}
	got = buildSite("x-prod", env, routes, slots, map[int64]core.Color{1: core.Green, 2: core.Blue, 3: core.Blue})
	if got.Hosts[0].Routes[0].Port != 20001 || got.Hosts[0].Routes[1].Port != 20002 || len(got.Hosts) != 2 {
		t.Errorf("next site: %+v", got)
	}
}
