package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// outsideDir is a folder next to the checkout with files a repo must not reach.
func outsideDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(filepath.Join(d, "secret.txt"), []byte("TOPSECRET=outside-value\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(d, "other.yml"), []byte("services:\n  evil:\n    image: evil\n"), 0o644))
	must(t, os.MkdirAll(filepath.Join(d, "ctx"), 0o755))
	must(t, os.WriteFile(filepath.Join(d, "ctx", "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	return d
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(name), 0o755))
	must(t, os.Symlink(target, name))
}

func TestSymlinkEscapes(t *testing.T) {
	out := outsideDir(t)
	const head = "services:\n  svc:\n    image: nginx\n"
	type tc struct {
		name    string
		file    string // ComposeFile, default compose.yml
		files   map[string]string
		links   map[string]string // path in repo -> target
		svc     core.Service
		wantErr string // text in a plain error
		wantOpt string // option of a policy violation
	}
	built := core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkDocker}
	cases := []tc{
		{name: "compose file is a symlink out", links: map[string]string{"compose.yml": filepath.Join(out, "other.yml")}, svc: workerSvc("evil"), wantErr: "leaves the repository"},
		{name: "compose file in a symlinked folder", file: "sub/other.yml", links: map[string]string{"sub": out}, svc: workerSvc("evil"), wantErr: "leaves the repository"},
		{name: "compose file path with dotdot", file: "../x.yml", files: map[string]string{"compose.yml": head}, svc: workerSvc("svc"), wantErr: "outside the repository"},
		{name: "include symlink", files: map[string]string{"compose.yml": "include:\n  - inc.yml\n" + head}, links: map[string]string{"inc.yml": filepath.Join(out, "other.yml")}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "include absolute path", files: map[string]string{"compose.yml": "include:\n  - " + filepath.Join(out, "other.yml") + "\n" + head}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "include dotdot", files: map[string]string{"compose.yml": "include:\n  - ../other.yml\n" + head}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "include remote https", files: map[string]string{"compose.yml": "include:\n  - https://example.com/c.yml\n" + head}, svc: workerSvc("svc"), wantErr: "remote"},
		{name: "include remote git", files: map[string]string{"compose.yml": "include:\n  - git@github.com:a/b.git\n" + head}, svc: workerSvc("svc"), wantErr: "remote"},
		{name: "include remote oci", files: map[string]string{"compose.yml": "include:\n  - oci://docker.io/a/b:1\n" + head}, svc: workerSvc("svc"), wantErr: "remote"},
		{name: "include env_file", files: map[string]string{"compose.yml": "include:\n  - path: inc.yml\n    env_file: [../x.env]\n" + head, "inc.yml": "services:\n  inc:\n    image: x\n"}, svc: workerSvc("svc"), wantErr: "not supported"},
		{name: "include project_directory", files: map[string]string{"compose.yml": "include:\n  - path: inc.yml\n    project_directory: /\n" + head, "inc.yml": "services:\n  inc:\n    image: x\n"}, svc: workerSvc("svc"), wantErr: "not supported"},
		{name: "include variable path", files: map[string]string{"compose.yml": "include:\n  - ${X}/inc.yml\n" + head}, svc: workerSvc("svc"), wantErr: "variables in include"},
		{name: "included project .env symlink", files: map[string]string{"compose.yml": "include:\n  - sub/inc.yml\n" + head, "sub/inc.yml": "services:\n  inc:\n    image: x\n"}, links: map[string]string{"sub/.env": filepath.Join(out, "secret.txt")}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "extends symlink", files: map[string]string{"compose.yml": "services:\n  svc:\n    extends:\n      file: base.yml\n      service: evil\n"}, links: map[string]string{"base.yml": filepath.Join(out, "other.yml")}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "extends dotdot", files: map[string]string{"compose.yml": "services:\n  svc:\n    extends:\n      file: ../other.yml\n      service: evil\n"}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "env_file symlink", files: map[string]string{"compose.yml": head + "    env_file: [secrets.env]\n"}, links: map[string]string{"secrets.env": filepath.Join(out, "secret.txt")}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "env_file in symlinked folder", files: map[string]string{"compose.yml": head + "    env_file: [d/secret.txt]\n"}, links: map[string]string{"d": out}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "env_file absolute", files: map[string]string{"compose.yml": head + "    env_file: [" + filepath.Join(out, "secret.txt") + "]\n"}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "env_file dotdot", files: map[string]string{"compose.yml": head + "    env_file: [../secret.txt]\n"}, svc: workerSvc("svc"), wantErr: "leaves the repository"},
		{name: "label_file symlink", files: map[string]string{"compose.yml": head + "    label_file: [l.env]\n"}, links: map[string]string{"l.env": filepath.Join(out, "secret.txt")}, svc: workerSvc("svc")},
		{name: "build context symlink to out", files: map[string]string{"compose.yml": "services:\n  svc:\n    build: ./ctx\n"}, links: map[string]string{"ctx": filepath.Join(out, "ctx")}, svc: built, wantOpt: "build.context"},
		{name: "build context root", files: map[string]string{"compose.yml": "services:\n  svc:\n    build: /\n"}, svc: built, wantOpt: "build.context"},
		{name: "dockerfile symlink out", files: map[string]string{"compose.yml": "services:\n  svc:\n    build: .\n"}, links: map[string]string{"Dockerfile": filepath.Join(out, "ctx", "Dockerfile")}, svc: built, wantOpt: "build.dockerfile"},
		{name: "dockerfile absolute", files: map[string]string{"compose.yml": "services:\n  svc:\n    build:\n      context: .\n      dockerfile: " + filepath.Join(out, "ctx", "Dockerfile") + "\n"}, svc: built, wantOpt: "build.dockerfile"},
		{name: "additional_contexts outside", files: map[string]string{"compose.yml": "services:\n  svc:\n    build:\n      context: .\n      additional_contexts:\n        x: " + out + "\n", "Dockerfile": "FROM x"}, svc: built, wantOpt: "build.additional_contexts.x"},
		{name: "bind symlink to /", files: singleCompose("    volumes: ['./rootlink:/host']\n"), links: map[string]string{"rootlink": "/"}, svc: workerSvc("svc"), wantOpt: "volumes[0]"},
		{name: "bind symlink to /etc", files: singleCompose("    volumes: ['./etc:/host']\n"), links: map[string]string{"etc": "/etc"}, svc: workerSvc("svc"), wantOpt: "volumes[0]"},
		{name: "bind symlink to docker socket", files: singleCompose("    volumes: ['./sock:/s']\n"), links: map[string]string{"sock": "/var/run/docker.sock"}, svc: workerSvc("svc"), wantOpt: "volumes[0]"},
		{name: "bind below symlinked folder", files: singleCompose("    volumes: ['./d/new:/x']\n"), links: map[string]string{"d": out}, svc: workerSvc("svc"), wantOpt: "volumes[0]"},
		{name: "bind dangling symlink", files: singleCompose("    volumes: ['./dang:/x']\n"), links: map[string]string{"dang": "/nonexistent/place"}, svc: workerSvc("svc"), wantOpt: "volumes[0]"},
		{name: "secret file symlink", files: map[string]string{"compose.yml": head + "    secrets: [tok]\nsecrets:\n  tok:\n    file: ./tok.txt\n"}, links: map[string]string{"tok.txt": filepath.Join(out, "secret.txt")}, svc: workerSvc("svc"), wantOpt: "secrets.tok.file"},
		{name: "config file symlink", files: map[string]string{"compose.yml": head + "    configs: [cfg]\nconfigs:\n  cfg:\n    file: ./cfg.txt\n"}, links: map[string]string{"cfg.txt": filepath.Join(out, "secret.txt")}, svc: workerSvc("svc"), wantOpt: "configs.cfg.file"},
		{name: "secret file absolute", files: map[string]string{"compose.yml": head + "    secrets: [tok]\nsecrets:\n  tok:\n    file: /etc/passwd\n"}, svc: workerSvc("svc"), wantOpt: "secrets.tok.file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t, c.files)
			for name, target := range c.links {
				link(t, target, filepath.Join(dir, name))
			}
			in := baseInput(t, dir, c.svc)
			if c.file != "" {
				in.Project.ComposeFile = c.file
			}
			_, err := Render(context.Background(), in)
			if err == nil {
				if c.name == "label_file symlink" {
					return // checked below
				}
				t.Fatal("expected an error")
			}
			if c.wantErr != "" && !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error %q lacks %q", err, c.wantErr)
			}
			if c.wantOpt != "" {
				var pe *PolicyError
				if !asPolicy(err, &pe) || !hasViolation(pe.Violations, c.wantOpt) {
					t.Fatalf("want violation %q, got %v", c.wantOpt, err)
				}
			}
			if strings.Contains(err.Error(), "outside-value") {
				t.Fatal("error text leaks file content")
			}
		})
	}
}

// A label_file that escapes must not leak into the output.
func TestLabelFileEscapeIsIgnored(t *testing.T) {
	out := outsideDir(t)
	dir := repo(t, map[string]string{"compose.yml": "services:\n  svc:\n    image: nginx\n    label_file: [l.env]\n"})
	link(t, filepath.Join(out, "secret.txt"), filepath.Join(dir, "l.env"))
	res, err := Render(context.Background(), baseInput(t, dir, workerSvc("svc")))
	if err == nil {
		if strings.Contains(string(res.YAML), "outside-value") {
			t.Fatal("outside file content reached the output")
		}
	}
}

func TestSymlinkInsideRepoIsFine(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml":   "services:\n  svc:\n    image: nginx\n    volumes: ['./alias/app.conf:/etc/app.conf']\n    env_file: [env.link]\n",
		"real/app.conf": "listen 80;\n",
		"real.env":      "FROM_FILE=yes\n",
	})
	link(t, "real", filepath.Join(dir, "alias"))
	link(t, "real.env", filepath.Join(dir, "env.link"))
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	if len(out.Binds) != 1 || !strings.HasSuffix(out.Binds[0].Dst, "/app.conf") {
		t.Fatalf("binds: %+v", out.Binds)
	}
	if !strings.Contains(string(out.YAML), "FROM_FILE: \"yes\"") && !strings.Contains(string(out.YAML), "FROM_FILE: yes") {
		t.Errorf("env_file through an inside symlink was not read:\n%s", out.YAML)
	}
}

func TestIncludeAndExtendsInsideRepo(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml":  "include:\n  - sub/inc.yml\nservices:\n  svc:\n    extends:\n      file: base.yml\n      service: base\n",
		"base.yml":     "services:\n  base:\n    image: nginx\n    environment:\n      FROM_BASE: '1'\n",
		"sub/inc.yml":  "services:\n  inc:\n    image: redis\n    volumes: ['./data.txt:/data.txt']\n",
		"sub/data.txt": "hello\n",
	})
	in := baseInput(t, dir, workerSvc("svc"), workerSvc("inc"))
	out := renderOK(t, in)
	if !strings.Contains(string(out.YAML), "FROM_BASE") || !strings.Contains(string(out.YAML), "redis") {
		t.Errorf("include or extends not applied:\n%s", out.YAML)
	}
	if len(out.Binds) != 1 || filepath.Base(out.Binds[0].Dst) != "data.txt" {
		t.Errorf("binds: %+v", out.Binds)
	}
}

func TestProcessEnvironmentIsInvisible(t *testing.T) {
	t.Setenv("HOST_SECRET", "host-secret-value")
	t.Setenv("COMPOSE_PROJECT_NAME", "hijack")
	t.Setenv("COMPOSE_PROFILES", "debug")
	t.Setenv("COMPOSE_FILE", "/etc/other.yml")
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  svc:\n    image: nginx\n    environment:\n      A: ${HOST_SECRET}\n      B: ${HOST_SECRET:-fallback}\n      HOST_SECRET:\n    labels:\n      x: ${COMPOSE_PROJECT_NAME}\n    profiles: [debug]\n",
		".env":        "FROM_DOTENV=leak\nHOST_SECRET=dotenv-value\n",
	})
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	y := string(out.YAML)
	for _, bad := range []string{"host-secret-value", "hijack", "dotenv-value", "leak"} {
		if strings.Contains(y, bad) {
			t.Errorf("output contains %q:\n%s", bad, y)
		}
	}
	if !strings.Contains(y, "fallback") {
		t.Errorf("default not used:\n%s", y)
	}
	if !hasWarning(out, "variable HOST_SECRET is not set") {
		t.Errorf("no warning for unset variable: %v", out.Warnings)
	}
}

func hasWarning(out core.RenderOutput, sub string) bool {
	for _, w := range out.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func TestVariablesFromSharedAndPerSvc(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  a:\n    image: nginx:${TAG}\n    environment:\n      URL: ${URL}\n      PASS:\n  b:\n    image: nginx:${TAG}\n    environment:\n      URL: ${URL:-none}\n",
	})
	in := baseInput(t, dir, workerSvc("a"), workerSvc("b"))
	in.Images = map[string]string{}
	in.Shared = map[string]string{"TAG": "1.27", "URL": "shared"}
	in.PerSvc = map[string]map[string]string{"a": {"URL": "for-a", "PASS": "pw"}}
	out := renderOK(t, in)
	var doc struct {
		Services map[string]struct {
			Image       string
			Environment map[string]string
		}
	}
	unmarshal(t, out.YAML, &doc)
	if doc.Services["a"].Image != "nginx:1.27" || doc.Services["a"].Environment["URL"] != "for-a" {
		t.Errorf("a: %+v", doc.Services["a"])
	}
	if doc.Services["b"].Environment["URL"] != "shared" {
		t.Errorf("b: %+v", doc.Services["b"])
	}
	if doc.Services["a"].Environment["PASS"] != "pw" {
		t.Errorf("nil env value not taken from PerSvc")
	}
}

func TestRequiredVariableIsAnError(t *testing.T) {
	dir := repo(t, singleCompose("    environment:\n      A: ${NEEDED:?set NEEDED please}\n"))
	err := renderErr(t, baseInput(t, dir, workerSvc("svc")))
	if !strings.Contains(err.Error(), "NEEDED") {
		t.Fatalf("got %v", err)
	}
}

func TestMissingEnvFileIsAWarning(t *testing.T) {
	dir := repo(t, singleCompose("    env_file: [.env.gitignored]\n"))
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	if !hasWarning(out, ".env.gitignored") {
		t.Errorf("warnings: %v", out.Warnings)
	}
}

func TestProfilesAndUnlistedServices(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  svc:\n    image: nginx\n    profiles: [prod]\n  debugger:\n    image: busybox\n    profiles: [debug]\n  other:\n    image: redis\n"})
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	y := string(out.YAML)
	if strings.Contains(y, "busybox") || strings.Contains(y, "redis") || strings.Contains(y, "profiles") {
		t.Errorf("unlisted service or profile in output:\n%s", y)
	}
	if !hasWarning(out, `"debugger"`) || !hasWarning(out, `"other"`) {
		t.Errorf("warnings: %v", out.Warnings)
	}
	if _, err := Render(context.Background(), baseInput(t, dir, workerSvc("nothere"))); err == nil {
		t.Error("listing a service that is not in the file must fail")
	}
}
