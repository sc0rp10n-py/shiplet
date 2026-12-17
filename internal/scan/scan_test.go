package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

type files map[string]string

func mapFS(f files) fstest.MapFS {
	m := fstest.MapFS{}
	for p, c := range f {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	return m
}

// line summarises a proposal: name framework type root context port.
func line(p core.Proposal) string {
	s := p.Service
	return fmt.Sprintf("%s %s %s root=%s ctx=%s port=%d", s.Name, s.Framework, s.Type, s.Root, s.Context, s.Port)
}

func lines(res core.ScanResult) []string {
	var out []string
	for _, p := range res.Services {
		out = append(out, line(p))
	}
	return out
}

const (
	nextPkg    = `{"name":"n","dependencies":{"next":"15","react":"19"}}`
	vitePkg    = `{"name":"v","dependencies":{"react":"19"},"devDependencies":{"vite":"7"}}`
	fastifyPkg = `{"name":"f","scripts":{"start":"node index.js"},"dependencies":{"fastify":"5"}}`
	workerPkg  = `{"name":"w","scripts":{"start":"node worker.js"}}`
)

func TestScanDetection(t *testing.T) {
	tests := []struct {
		name  string
		files files
		want  []string
	}{
		{"empty", files{"README.md": "hi"}, nil},
		{"dockerfile with expose", files{"Dockerfile": "FROM alpine\nEXPOSE 8080/tcp\n"},
			[]string{"web dockerfile web root=. ctx=. port=8080"}},
		{"dockerfile without expose", files{"Dockerfile": "FROM alpine\nCMD [\"x\"]\n"},
			[]string{"app dockerfile worker root=. ctx=. port=0"}},
		{"dockerfile expose last stage", files{"Dockerfile": "FROM a AS build\nEXPOSE 1111\nFROM b\nEXPOSE $PORT 9090\n"},
			[]string{"web dockerfile web root=. ctx=. port=9090"}},
		{"dockerfile beats framework", files{"Dockerfile": "FROM x\n", "package.json": nextPkg},
			[]string{"app dockerfile worker root=. ctx=. port=0"}},
		{"nextjs", files{"package.json": nextPkg, "package-lock.json": "{}"},
			[]string{"web nextjs web root=. ctx=. port=3000"}},
		{"react vite", files{"package.json": vitePkg, "package-lock.json": "{}"},
			[]string{"web react web root=. ctx=. port=8080"}},
		{"react without vite is not matched", files{"package.json": `{"dependencies":{"react":"19"}}`}, nil},
		{"fastapi", files{"requirements.txt": "fastapi\nuvicorn", "main.py": "from fastapi import FastAPI\napp = FastAPI()\n"},
			[]string{"web fastapi web root=. ctx=. port=8000"}},
		{"flask", files{"requirements.txt": "Flask==3.0\n", "app.py": "app = Flask(__name__)\n"},
			[]string{"web flask web root=. ctx=. port=8000"}},
		{"fastify", files{"package.json": fastifyPkg, "package-lock.json": "{}"},
			[]string{"web fastify web root=. ctx=. port=3000"}},
		{"plain python worker", files{"main.py": "print(1)"},
			[]string{"app python worker root=. ctx=. port=0"}},
		{"plain node worker", files{"package.json": workerPkg},
			[]string{"app node worker root=. ctx=. port=0"}},
		{"plain node web by express", files{"package.json": `{"scripts":{"start":"node a.js"},"dependencies":{"express":"5"}}`},
			[]string{"web node web root=. ctx=. port=3000"}},
		{"plain node web by nestjs", files{"package.json": `{"scripts":{"start":"nest start"},"dependencies":{"@nestjs/core":"11"}}`},
			[]string{"web node web root=. ctx=. port=3000"}},
		{"plain node web by hono", files{"package.json": `{"scripts":{"start":"node a.js"},"dependencies":{"hono":"4"}}`},
			[]string{"web node web root=. ctx=. port=3000"}},
		{"node bin is a service", files{"package.json": `{"bin":{"x":"./cli.js"}}`},
			[]string{"app node worker root=. ctx=. port=0"}},
		{"library is not a service", files{"package.json": `{"name":"lib","main":"index.js","dependencies":{"lodash":"4"}}`}, nil},
		{"python library without entry", files{"requirements.txt": "requests", "a.py": "x=1", "b.py": "y=2"}, nil},
		{"a lone .py file in a folder is a worker", files{"lib/util.py": "x=1"},
			[]string{"lib python worker root=lib ctx=lib port=0"}},
		{"order: next beats fastapi", files{"package.json": nextPkg, "requirements.txt": "fastapi", "main.py": "app = FastAPI()"},
			[]string{"web nextjs web root=. ctx=. port=3000"}},
		{"order: fastapi beats fastify", files{"package.json": fastifyPkg, "requirements.txt": "fastapi", "main.py": "app = FastAPI()"},
			[]string{"web fastapi web root=. ctx=. port=8000"}},
		{"order: fastify beats plain python", files{"package.json": fastifyPkg, "main.py": "print(1)"},
			[]string{"web fastify web root=. ctx=. port=3000"}},
		{"order: plain python beats plain node", files{"package.json": workerPkg, "main.py": "print(1)"},
			[]string{"app python worker root=. ctx=. port=0"}},
		{"pyproject deps", files{"pyproject.toml": "[project]\nname='x'\ndependencies = [\n  'fastapi>=0.1',\n]\n", "main.py": "app = FastAPI()"},
			[]string{"web fastapi web root=. ctx=. port=8000"}},
		{"poetry deps", files{"pyproject.toml": "[tool.poetry.dependencies]\npython = \"^3.11\"\nflask = \"*\"\n", "app.py": "app = Flask(__name__)"},
			[]string{"web flask web root=. ctx=. port=8000"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Scan(mapFS(tc.files))
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(res); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestScanFolders(t *testing.T) {
	tests := []struct {
		name  string
		files files
		want  []string
	}{
		{"services in sub folders", files{
			"web/package.json":     nextPkg,
			"api/requirements.txt": "fastapi", "api/main.py": "app = FastAPI()",
			"jobs/loop.py": "print(1)",
		}, []string{
			"api fastapi web root=api ctx=api port=8000",
			"jobs python worker root=jobs ctx=jobs port=0",
			"web nextjs web root=web ctx=web port=3000",
		}},
		{"depth 3 is found, depth 4 is not", files{
			"a/b/c/package.json":   nextPkg,
			"a/b/c/d/package.json": nextPkg,
		}, []string{"c nextjs web root=a/b/c ctx=a/b/c port=3000"}},
		{"skipped folders", files{
			"node_modules/x/package.json": nextPkg,
			".git/x/package.json":         nextPkg,
			".next/package.json":          nextPkg,
			"dist/package.json":           nextPkg,
			"build/package.json":          nextPkg,
			"out/package.json":            nextPkg,
			"venv/main.py":                "x",
			".venv/main.py":               "x",
			"__pycache__/main.py":         "x",
			"vendor/package.json":         nextPkg,
			"target/package.json":         nextPkg,
			".hidden/package.json":        nextPkg,
			".github/workflows/a.yml":     "x",
		}, nil},
		{"matched folder is not searched deeper", files{
			"app/package.json":        nextPkg,
			"app/tools/package.json":  nextPkg,
			"app/tools/other/main.py": "x",
		}, []string{"app nextjs web root=app ctx=app port=3000"}},
		{"root requirements next to services", files{
			"requirements.txt":     "black\npytest\n",
			"api/main.py":          "from fastapi import FastAPI\napp = FastAPI()",
			"api/requirements.txt": "fastapi",
			"web/package.json":     nextPkg,
		}, []string{
			"api fastapi web root=api ctx=api port=8000",
			"web nextjs web root=web ctx=web port=3000",
		}},
		{"root requirements with a lone helper script next to services", files{
			"requirements.txt": "black\n",
			"setup.py":         "x",
			"web/package.json": nextPkg,
		}, []string{"web nextjs web root=web ctx=web port=3000"}},
		{"root framework deps but no app, services below", files{
			"requirements.txt":         "fastapi\n",
			"backend/main.py":          "from fastapi import FastAPI\napp = FastAPI()",
			"backend/requirements.txt": "fastapi",
		}, []string{"backend fastapi web root=backend ctx=backend port=8000"}},
		{"root framework deps but no app, nothing below", files{
			"requirements.txt": "fastapi\n",
			"README.md":        "x",
		}, []string{"web fastapi web root=. ctx=. port=8000"}},
		{"loose root script with folders is weak", files{
			"tool.py":          "print(1)",
			"web/package.json": nextPkg,
		}, []string{"web nextjs web root=web ctx=web port=3000"}},
		{"loose root script alone", files{"tool.py": "print(1)"},
			[]string{"app python worker root=. ctx=. port=0"}},
		{"duplicate folder names", files{
			"a/api/package.json": fastifyPkg,
			"b/api/package.json": fastifyPkg,
			"c/api/package.json": fastifyPkg,
		}, []string{
			"api fastify web root=a/api ctx=a/api port=3000",
			"b-api fastify web root=b/api ctx=b/api port=3000",
			"c-api fastify web root=c/api ctx=c/api port=3000",
		}},
		{"duplicate names get a number when the parent does not help", files{
			"a/api/package.json":   fastifyPkg,
			"b/api/package.json":   fastifyPkg,
			"x/b/api/package.json": fastifyPkg,
		}, []string{
			"api fastify web root=a/api ctx=a/api port=3000",
			"b-api fastify web root=b/api ctx=b/api port=3000",
			"api-2 fastify web root=x/b/api ctx=x/b/api port=3000",
		}},
		{"names are cleaned", files{
			"My_App/package.json":    fastifyPkg,
			"svc-green/package.json": fastifyPkg,
			"Ünï code/package.json":  fastifyPkg,
		}, []string{
			"my-app fastify web root=My_App ctx=My_App port=3000",
			"svc-green-app fastify web root=svc-green ctx=svc-green port=3000",
			"n-code fastify web root=Ünï code ctx=Ünï code port=3000",
		}},
		{"root worker is app", files{"worker.py": "x"},
			[]string{"app python worker root=. ctx=. port=0"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Scan(mapFS(tc.files))
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(res); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestScanNames(t *testing.T) {
	// Every proposed name must pass the core check, whatever the folder.
	f := files{}
	// "..x" is a dot folder and is skipped.
	for _, d := range []string{"-", "..x", "A", "x--y", "a b", "svc-blue", strings.Repeat("long", 12), "日本語", "123"} {
		f[d+"/package.json"] = fastifyPkg
	}
	res, err := Scan(mapFS(f))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range res.Services {
		if err := core.ValidServiceName(p.Service.Name); err != nil {
			t.Errorf("%q: %v", p.Service.Name, err)
		}
		if seen[p.Service.Name] {
			t.Errorf("duplicate name %q", p.Service.Name)
		}
		seen[p.Service.Name] = true
	}
	if len(res.Services) != 8 {
		t.Errorf("want 8 services, got %d", len(res.Services))
	}
}

func TestScanWorkspaces(t *testing.T) {
	shared := `{"name":"@x/shared","main":"index.js","dependencies":{"@x/util":"*"}}`
	util := `{"name":"@x/util","main":"index.js"}`
	app := func(name string, deps string) string {
		return `{"name":"` + name + `","scripts":{"start":"node index.js"},"dependencies":{"fastify":"5"` + deps + `}}`
	}
	web := `{"name":"@x/web","dependencies":{"react":"19","@x/shared":"workspace:*"},"devDependencies":{"vite":"7"}}`

	t.Run("npm workspaces", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"package.json":                 `{"name":"root","private":true,"scripts":{"start":"turbo start"},"workspaces":["apps/*","packages/*"]}`,
			"package-lock.json":            "{}",
			"apps/api/package.json":        app("@x/api", `,"@x/shared":"*"`),
			"apps/web/package.json":        web,
			"packages/shared/package.json": shared,
			"packages/util/package.json":   util,
		}))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"api fastify web root=apps/api ctx=. port=3000",
			"web react web root=apps/web ctx=. port=8080",
		}
		if got := lines(res); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("got %v want %v", got, want)
		}
		api := res.Services[0].Service
		wantWatch := []string{"apps/api", "packages/shared", "packages/util", "package-lock.json", "package.json"}
		if strings.Join(api.WatchPaths, ",") != strings.Join(wantWatch, ",") {
			t.Errorf("api watch paths = %v", api.WatchPaths)
		}
		webSvc := res.Services[1].Service
		wantWeb := []string{"apps/web", "packages/shared", "packages/util", "package-lock.json", "package.json"}
		if strings.Join(webSvc.WatchPaths, ",") != strings.Join(wantWeb, ",") {
			t.Errorf("web watch paths = %v", webSvc.WatchPaths)
		}
		for _, p := range res.Services {
			if len(p.Notes) != 0 {
				t.Errorf("%s: unexpected notes %v", p.Service.Name, p.Notes)
			}
		}
	})

	t.Run("pnpm workspace file, yarn object form", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"package.json":       `{"workspaces":{"packages":["svc/*"]}}`,
			"yarn.lock":          "",
			"svc/a/package.json": app("a", ""),
			"svc/b/package.json": app("b", `,"a":"*"`),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(lines(res), "|"); got != "a fastify web root=svc/a ctx=. port=3000|b fastify web root=svc/b ctx=. port=3000" {
			t.Fatalf("got %s", got)
		}
		if got := strings.Join(res.Services[1].Service.WatchPaths, ","); got != "svc/b,svc/a,yarn.lock,package.json" {
			t.Errorf("watch = %s", got)
		}
		res, err = Scan(mapFS(files{
			"package.json":           `{"private":true}`,
			"pnpm-workspace.yaml":    "packages:\n  - 'apps/*'\n  - '!apps/skip'\n",
			"pnpm-lock.yaml":         "",
			"apps/a/package.json":    app("a", ""),
			"apps/skip/package.json": app("skip", ""),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(lines(res), "|"); got != "a fastify web root=apps/a ctx=. port=3000" {
			t.Fatalf("pnpm: got %s", got)
		}
	})

	t.Run("root that is an app is kept", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"package.json":            `{"workspaces":["packages/*"],"dependencies":{"next":"15"}}`,
			"package-lock.json":       "{}",
			"packages/a/package.json": app("a", ""),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(lines(res), "|"); got != "web nextjs web root=. ctx=. port=3000|a fastify web root=packages/a ctx=. port=3000" {
			t.Fatalf("got %s", got)
		}
	})

	t.Run("member without root lockfile keeps its folder", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"package.json":        `{"workspaces":["apps/*"]}`,
			"apps/a/package.json": app("a", ""),
			"apps/a/yarn.lock":    "",
		}))
		if err != nil {
			t.Fatal(err)
		}
		s := res.Services[0].Service
		if s.Context != "apps/a" || len(s.WatchPaths) != 0 {
			t.Fatalf("context %q watch %v", s.Context, s.WatchPaths)
		}
	})

	t.Run("other services next to a workspace are found", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"package.json":        `{"workspaces":["apps/*"]}`,
			"package-lock.json":   "{}",
			"apps/a/package.json": app("a", ""),
			"apps/a/sub/main.py":  "x",
			"ml/main.py":          "print(1)",
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(lines(res), "|"); got != "a fastify web root=apps/a ctx=. port=3000|ml python worker root=ml ctx=ml port=0" {
			t.Fatalf("got %s", got)
		}
	})

	t.Run("workspace root with Dockerfile is one service", func(t *testing.T) {
		res, err := Scan(mapFS(files{
			"Dockerfile":          "FROM x\nEXPOSE 80\n",
			"package.json":        `{"workspaces":["apps/*"]}`,
			"apps/a/package.json": app("a", ""),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Services) != 1 || res.Services[0].Service.Framework != core.FrameworkDocker {
			t.Fatalf("got %v", lines(res))
		}
	})
}

func TestScanNotes(t *testing.T) {
	tests := []struct {
		name  string
		files files
		want  string // substring of one note, "" for no notes
	}{
		{"fastify listen without host", files{"package.json": fastifyPkg, "package-lock.json": "{}",
			"index.js": "app.listen({ port: 3000 })"}, "pass host"},
		{"fastify listen with host", files{"package.json": fastifyPkg, "package-lock.json": "{}",
			"index.js": "app.listen({ port: 3000, host: '0.0.0.0' })"}, ""},
		{"fastify listen with positional host", files{"package.json": fastifyPkg, "package-lock.json": "{}",
			"index.js": "app.listen(3000, '0.0.0.0')"}, ""},
		{"fastify entry from main", files{"package.json": `{"main":"src/app.js","dependencies":{"fastify":"5"}}`, "package-lock.json": "{}",
			"src/app.js": "f.listen(3000)"}, "pass host"},
		{"flask guessed", files{"requirements.txt": "flask", "x.py": "print(1)"}, "app:app"},
		{"flask found", files{"requirements.txt": "flask", "app.py": "app = Flask(__name__)"}, ""},
		{"flask factory", files{"requirements.txt": "flask", "app.py": "def create_app():\n    return Flask(__name__)\n"}, ""},
		{"fastapi guessed", files{"requirements.txt": "fastapi", "x.py": "print(1)"}, "main:app"},
		{"missing node lockfile", files{"package.json": nextPkg}, "No lockfile"},
		{"missing pyproject lockfile", files{"pyproject.toml": "[project]\ndependencies=['fastapi']\n", "main.py": "app = FastAPI()"}, "No lockfile"},
		{"broken package.json", files{"package.json": "{nope"}, "could not be read"},
		{"truncated package.json over 1 MB", files{"package.json": `{"name":"x","pad":"` + strings.Repeat("a", 2<<20) + `"}`}, "could not be read"},
		{"broken pyproject", files{"pyproject.toml": "[project]\ndependencies = [\n 'fastapi'\n", "requirements.txt": "fastapi", "main.py": "app = FastAPI()"}, "pyproject.toml could not be read"},
		{"plain python entry", files{"worker.py": "x"}, "python worker.py"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Scan(mapFS(tc.files))
			if err != nil {
				t.Fatalf("a bad manifest must not be an error: %v", err)
			}
			if len(res.Services) != 1 {
				t.Fatalf("want one proposal, got %v", lines(res))
			}
			notes := res.Services[0].Notes
			if tc.want == "" {
				if len(notes) != 0 {
					t.Fatalf("unexpected notes %v", notes)
				}
				return
			}
			for _, n := range notes {
				if strings.Contains(n, tc.want) {
					return
				}
			}
			t.Fatalf("no note containing %q in %v", tc.want, notes)
		})
	}
}

func TestScanSymlinksAreNotFollowed(t *testing.T) {
	m := mapFS(files{"real/package.json": nextPkg})
	m["link"] = &fstest.MapFile{Mode: os.ModeSymlink | 0o777, Data: []byte("real")}
	m["package.json"] = &fstest.MapFile{Mode: os.ModeSymlink | 0o777, Data: []byte("real/package.json")}
	res, err := Scan(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := lines(res); len(got) != 1 || !strings.Contains(got[0], "root=real") {
		t.Fatalf("got %v", got)
	}
}

func TestScanSymlinksOnDisk(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "package.json"), []byte(nextPkg), 0o644))
	must(t, os.Symlink(outside, filepath.Join(dir, "linked")))
	must(t, os.Symlink(filepath.Join(outside, "package.json"), filepath.Join(dir, "package.json")))
	res, err := Scan(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Services) != 0 {
		t.Fatalf("followed a symlink: %v", lines(res))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestScanComposeFiles(t *testing.T) {
	res, err := Scan(mapFS(files{
		"docker-compose.yml":             "",
		"compose.dev.yaml":               "",
		"compose.prod.yml":               "",
		"docker-compose.override.yml":    "",
		"compose.yaml":                   "",
		"deploy/compose.production.yaml": "",
		"docker-compose.test.yml":        "",
		"compose.txt":                    "",
		"mycompose.yml":                  "",
		"node_modules/x/compose.yml":     "",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"compose.prod.yml", "deploy/compose.production.yaml",
		"compose.yaml", "docker-compose.yml",
		"compose.dev.yaml", "docker-compose.override.yml", "docker-compose.test.yml",
	}
	if strings.Join(res.ComposeFiles, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v", res.ComposeFiles)
	}
}

func TestScanRootError(t *testing.T) {
	if _, err := Scan(fstest.MapFS{}); err != nil {
		t.Fatalf("empty fs is a valid repo: %v", err)
	}
	if _, err := Scan(os.DirFS(filepath.Join(t.TempDir(), "missing"))); err == nil {
		t.Fatal("want an error for a missing folder")
	}
}

func TestScanResultShape(t *testing.T) {
	res, err := Scan(mapFS(files{"package.json": nextPkg, "package-lock.json": "{}"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.CommitSHA != "" || res.Services == nil || res.ComposeFiles == nil || res.Services[0].Notes == nil {
		t.Fatalf("empty fields must be empty, not nil, for JSON: %+v", res)
	}
}

// Every example proposes what its folder is about, and every proposed service
// has a toolchain.
func TestScanExamples(t *testing.T) {
	tests := []struct {
		dir     string
		want    []string
		compose []string
	}{
		{"nextjs-single", []string{"web nextjs web root=. ctx=. port=3000"}, nil},
		{"react-single", []string{"web react web root=. ctx=. port=8080"}, nil},
		{"flask-single", []string{"web flask web root=. ctx=. port=8000"}, nil},
		{"fastapi-single", []string{"web fastapi web root=. ctx=. port=8000"}, nil},
		{"fastify-single", []string{"web fastify web root=. ctx=. port=3000"}, nil},
		{"fullstack", []string{
			"backend fastapi web root=backend ctx=backend port=8000",
			"frontend nextjs web root=frontend ctx=frontend port=3000",
			"scripts python worker root=scripts ctx=scripts port=0",
		}, nil},
		{"fullstack-compose", []string{
			"api dockerfile web root=api ctx=api port=8000",
			"web dockerfile web root=web ctx=web port=3000",
			"worker dockerfile worker root=worker ctx=worker port=0",
		}, []string{"compose.yaml", "compose.dev.yaml"}},
		{"pnpm-workspace", []string{
			"api fastify web root=apps/api ctx=. port=3000",
			"web react web root=apps/web ctx=. port=8080",
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.dir, func(t *testing.T) {
			fsys := os.DirFS(filepath.Join("..", "..", "examples", tc.dir))
			res, err := Scan(fsys)
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(res); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if strings.Join(res.ComposeFiles, ",") != strings.Join(tc.compose, ",") {
				t.Errorf("compose files = %v", res.ComposeFiles)
			}
			for _, p := range res.Services {
				if p.Service.Framework == core.FrameworkDocker {
					continue // brings its own Dockerfile
				}
				if len(p.Notes) != 0 && !strings.HasPrefix(p.Notes[0], "Starts with") {
					t.Errorf("%s: notes %v", p.Service.Name, p.Notes)
				}
				if _, err := Toolchain(fsys, p.Service); err != nil {
					t.Errorf("%s: toolchain: %v", p.Service.Name, err)
				}
			}
		})
	}
	// The workspace services watch the shared package.
	res, _ := Scan(os.DirFS("../../examples/pnpm-workspace"))
	for _, p := range res.Services {
		want := []string{"apps/" + p.Service.Name, "packages/shared", "pnpm-lock.yaml", "package.json"}
		if strings.Join(p.Service.WatchPaths, ",") != strings.Join(want, ",") {
			t.Errorf("%s watch = %v", p.Service.Name, p.Service.WatchPaths)
		}
	}
}
