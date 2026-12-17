package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Found while attacking the code: Docker follows a symlink in a bind source,
// so a container that plants a link in its writable data folder could get the
// host mounted by naming the link in a later deploy.
func TestDataDirSymlinkAttack(t *testing.T) {
	out := outsideDir(t)
	cases := map[string]struct {
		compose string
		plant   func(dataDir string)
		opt     string
	}{
		"link as the folder": {
			compose: "services:\n  svc:\n    image: x\n    volumes: ['./box/link:/h']\n",
			plant: func(d string) {
				must(t, os.MkdirAll(filepath.Join(d, "box"), 0o755))
				must(t, os.Symlink(out, filepath.Join(d, "box", "link")))
			},
		},
		"link above the folder": {
			compose: "services:\n  svc:\n    image: x\n    volumes: ['./evil/sub:/h']\n",
			plant:   func(d string) { must(t, os.MkdirAll(d, 0o755)); must(t, os.Symlink(out, filepath.Join(d, "evil"))) },
		},
		"link to root": {
			compose: "services:\n  svc:\n    image: x\n    volumes: ['./root:/h']\n",
			plant:   func(d string) { must(t, os.MkdirAll(d, 0o755)); must(t, os.Symlink("/", filepath.Join(d, "root"))) },
		},
		"link to the docker socket": {
			compose: "services:\n  svc:\n    image: x\n    volumes: ['./sock:/s']\n",
			plant: func(d string) {
				must(t, os.MkdirAll(d, 0o755))
				must(t, os.Symlink("/var/run/docker.sock", filepath.Join(d, "sock")))
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := repo(t, map[string]string{"compose.yml": c.compose})
			in := baseInput(t, dir, workerSvc("svc"))
			c.plant(in.DataDir)
			vs := blocked(t, in)
			if !hasViolation(vs, "volumes") || !strings.Contains(vs[0].Reason, "symlink") {
				t.Fatalf("violations %+v", vs)
			}
		})
	}
}

// A link that appears between Render and Materialize is caught too.
func TestMaterializeCatchesLateSymlink(t *testing.T) {
	out := outsideDir(t)
	dir := repo(t, map[string]string{"compose.yml": "services:\n  svc:\n    image: x\n    volumes: ['./state/db:/d']\n"})
	in := baseInput(t, dir, workerSvc("svc"))
	res := renderOK(t, in)
	must(t, os.MkdirAll(in.DataDir, 0o755))
	must(t, os.Symlink(out, filepath.Join(in.DataDir, "state")))
	if err := Materialize(res); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "db")); err == nil {
		t.Error("Materialize created a folder through the link")
	}
}

func TestNestedDataDirsAreRefused(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  a:\n    image: x\n    volumes: ['./data:/d']\n  b:\n    image: x\n    volumes: ['./data/inner:/i']\n  c:\n    image: x\n    volumes: ['./other:/o', './other2:/o2']\n"})
	vs := blocked(t, baseInput(t, dir, workerSvc("a"), workerSvc("b"), workerSvc("c")))
	if len(vs) != 1 || vs[0].Service != "b" || !strings.Contains(vs[0].Reason, "inside data folder") {
		t.Fatalf("violations %+v", vs)
	}
}

func TestHostPathIsOutputCleaned(t *testing.T) {
	dir := repo(t, singleCompose("    volumes: ['/srv/data/./a/../b:/x']\n"))
	in := baseInput(t, dir, workerSvc("svc"))
	in.Policy.HostPaths = []string{"/srv/data"}
	out := renderOK(t, in)
	if !strings.Contains(string(out.YAML), "source: /srv/data/b\n") {
		t.Errorf("host path not cleaned:\n%s", out.YAML)
	}
	// A path that only looks inside the allowed folder is judged by what it is.
	dir = repo(t, singleCompose("    volumes: ['/srv/data/../../etc:/x']\n"))
	in = baseInput(t, dir, workerSvc("svc"))
	in.Policy.HostPaths = []string{"/srv/data"}
	blocked(t, in)
}

// Values from Shared cannot be used to switch a blocked option on.
func TestInterpolationCannotBypassChecks(t *testing.T) {
	cases := map[string]struct {
		body   string
		shared map[string]string
		opt    string
	}{
		"privileged": {"    privileged: ${P:-false}\n", map[string]string{"P": "true"}, "privileged"},
		"network":    {"    network_mode: ${NM}\n", map[string]string{"NM": "host"}, "network_mode"},
		"bind":       {"    volumes: ['${D}:/x']\n", map[string]string{"D": "/etc"}, "volumes[0]"},
		"socket":     {"    volumes: ['${S}:/s']\n", map[string]string{"S": "/var/run/docker.sock"}, "volumes[0]"},
		"cap":        {"    cap_add: ['${C}']\n", map[string]string{"C": "SYS_ADMIN"}, "cap_add"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := repo(t, singleCompose(c.body))
			in := baseInput(t, dir, workerSvc("svc"))
			in.Shared = c.shared
			if vs := blocked(t, in); !hasViolation(vs, c.opt) {
				t.Fatalf("violations %+v", vs)
			}
		})
	}
}

// Options that arrive through YAML merge keys, extends, includes and
// overrides are checked after loading, like any other.
func TestInjectedOptionsAreChecked(t *testing.T) {
	cases := map[string]map[string]string{
		"merge key":      {"compose.yml": "x-bad: &bad\n  privileged: true\nservices:\n  svc:\n    <<: *bad\n    image: x\n"},
		"extends":        {"compose.yml": "services:\n  svc:\n    extends:\n      file: base.yml\n      service: b\n", "base.yml": "services:\n  b:\n    image: x\n    pid: host\n"},
		"include":        {"compose.yml": "include: [inc.yml]\n", "inc.yml": "services:\n  svc:\n    image: x\n    volumes: ['/:/host']\n"},
		"override":       {"compose.yml": "services:\n  svc:\n    image: x\n    cap_add: [SYS_ADMIN]\n    cap_drop: !reset []\n"},
		"nested include": {"compose.yml": "include: [a/a.yml]\n", "a/a.yml": "include: [b/b.yml]\n", "a/b/b.yml": "services:\n  svc:\n    image: x\n    devices: ['/dev/mem']\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			dir := repo(t, files)
			blocked(t, baseInput(t, dir, workerSvc("svc")))
		})
	}
}

func TestFifoAsEnvFileDoesNotHang(t *testing.T) {
	dir := repo(t, singleCompose("    env_file: [pipe]\n"))
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip("no mkfifo")
	}
	done := make(chan error, 1)
	go func() { _, err := Render(context.Background(), baseInput(t, dir, workerSvc("svc"))); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO env_file was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Render hangs on a FIFO")
	}
}

func TestAliasBombIsRejected(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-a: &a0 [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	for i := 1; i < 10; i++ {
		b.WriteString("x-" + string(rune('a'+i)) + ": &a" + string(rune('0'+i)) + " [")
		for j := 0; j < 9; j++ {
			b.WriteString("*a" + string(rune('0'+i-1)) + ",")
		}
		b.WriteString("]\n")
	}
	b.WriteString("services:\n  svc:\n    image: x\n    labels:\n      a: *a9\n")
	dir := repo(t, map[string]string{"compose.yml": b.String()})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = Render(context.Background(), baseInput(t, dir, workerSvc("svc")))
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("alias bomb was not stopped")
	}
}

func TestReferencesToSwappedServicesAreRefused(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  web:\n    image: x\n  side:\n    image: x\n    network_mode: service:web\n    volumes_from: [web]\n"})
	vs := blocked(t, baseInput(t, dir, webSvc("web"), workerSvc("side")))
	if !hasViolation(vs, "network_mode") || !hasViolation(vs, "volumes_from[0]") {
		t.Fatalf("violations %+v", vs)
	}
}

func TestOversizedFilesAreRefused(t *testing.T) {
	dir := repo(t, singleCompose("    env_file: [big.env]\n"))
	must(t, os.WriteFile(filepath.Join(dir, "big.env"), []byte("A="+strings.Repeat("x", maxFileSize)), 0o644))
	err := renderErr(t, baseInput(t, dir, workerSvc("svc")))
	if !strings.Contains(err.Error(), "larger") {
		t.Errorf("got %v", err)
	}
}

func TestRenderRejectsBadInput(t *testing.T) {
	dir := repo(t, singleCompose(""))
	for name, mutate := range map[string]func(*core.RenderInput){
		"bad slug":         func(in *core.RenderInput) { in.Project.Slug = "Bad Slug" },
		"bad service name": func(in *core.RenderInput) { in.Services[0].Name = "web-blue" },
		"bad env key":      func(in *core.RenderInput) { in.Shared = map[string]string{"A B": "x"} },
		"relative binds":   func(in *core.RenderInput) { in.BindsDir = "binds" },
		"no services":      func(in *core.RenderInput) { in.Services = nil },
	} {
		t.Run(name, func(t *testing.T) {
			in := baseInput(t, dir, workerSvc("svc"))
			mutate(&in)
			renderErr(t, in)
		})
	}
}
