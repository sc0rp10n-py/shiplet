package scan

import (
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func svc(fw core.Framework, root string) core.Service {
	return core.Service{Framework: fw, Root: root, Context: root}
}

func TestToolchainNode(t *testing.T) {
	tests := []struct {
		name  string
		files files
		svc   core.Service
		check func(t *testing.T, tc core.Toolchain)
	}{
		{"npm default", files{"package.json": `{"scripts":{"build":"next build"}}`, "package-lock.json": "{}"},
			svc(core.FrameworkNext, "."), func(t *testing.T, tc core.Toolchain) {
				eq(t, "pm", tc.PackageManager, "npm")
				eq(t, "install", tc.InstallCommand, "npm ci")
				eq(t, "build", tc.BuildCommand, "npm run build")
				eq(t, "node", tc.NodeVersion, "24")
				eq(t, "port", tc.Port, 3000)
				eq(t, "locked", tc.HasLockfile, true)
				eq(t, "start", tc.StartCommand, `next start -H 0.0.0.0 -p "${PORT:-3000}"`)
				eq(t, "standalone", tc.Standalone, false)
				eq(t, "root", tc.Root, ".")
			}},
		{"prisma in dev dependencies generates the client", files{"package.json": `{"devDependencies":{"prisma":"^6"},"dependencies":{"@prisma/client":"^6"}}`, "package-lock.json": "{}"},
			svc(core.FrameworkNode, "."), func(t *testing.T, tc core.Toolchain) {
				eq(t, "generate", tc.Generate, "prisma generate")
			}},
		{"prisma in the workspace root counts for a member", files{
			"package.json": `{"devDependencies":{"prisma":"^6"}}`, "package-lock.json": "{}",
			"apps/api/package.json": `{}`},
			core.Service{Framework: core.FrameworkNode, Root: "apps/api", Context: "."},
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "generate", tc.Generate, "prisma generate")
			}},
		{"the client alone cannot generate", files{"package.json": `{"dependencies":{"@prisma/client":"^6"}}`, "package-lock.json": "{}"},
			svc(core.FrameworkNode, "."), func(t *testing.T, tc core.Toolchain) {
				eq(t, "generate", tc.Generate, "")
			}},
		{"no prisma, no generate", files{"package.json": `{}`, "package-lock.json": "{}"},
			svc(core.FrameworkNext, "."), func(t *testing.T, tc core.Toolchain) {
				eq(t, "generate", tc.Generate, "")
			}},
		{"no lockfile means loose install", files{"package.json": `{}`}, svc(core.FrameworkNext, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "install", tc.InstallCommand, "npm install")
				eq(t, "locked", tc.HasLockfile, false)
				eq(t, "build", tc.BuildCommand, "next build")
			}},
		{"pnpm by lockfile", files{"package.json": `{}`, "pnpm-lock.yaml": ""}, svc(core.FrameworkFastify, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "pm", tc.PackageManager, "pnpm")
				eq(t, "install", tc.InstallCommand, "pnpm install --frozen-lockfile")
			}},
		{"packageManager field wins over lockfile", files{"package.json": `{"packageManager":"pnpm@9.1.0+sha512.abc"}`, "package-lock.json": ""},
			svc(core.FrameworkNode, "."), func(t *testing.T, tc core.Toolchain) {
				eq(t, "pm", tc.PackageManager, "pnpm")
				eq(t, "locked", tc.HasLockfile, false)
				eq(t, "install", tc.InstallCommand, "pnpm install")
			}},
		{"yarn classic", files{"package.json": `{}`, "yarn.lock": "# yarn lockfile v1\n"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "install", tc.InstallCommand, "yarn install --frozen-lockfile")
			}},
		{"yarn berry by field", files{"package.json": `{"packageManager":"yarn@4.9.2"}`, "yarn.lock": ""}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "install", tc.InstallCommand, "yarn install --immutable")
			}},
		{"yarn berry by lockfile", files{"package.json": `{}`, "yarn.lock": "# x\n\n__metadata:\n  version: 8\n"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "install", tc.InstallCommand, "yarn install --immutable")
			}},
		{"bun", files{"package.json": `{}`, "bun.lock": ""}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "pm", tc.PackageManager, "bun")
				eq(t, "install", tc.InstallCommand, "bun install --frozen-lockfile")
			}},
		{"bun binary lockfile", files{"package.json": `{}`, "bun.lockb": ""}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "pm", tc.PackageManager, "bun") }},
		{"node from engines", files{"package.json": `{"engines":{"node":">=22.1.0"}}`}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "22") }},
		{"node caret", files{"package.json": `{"engines":{"node":"^20.9 || ^22"}}`}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "20") }},
		{"node below minimum", files{"package.json": `{"engines":{"node":">=16"}}`}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "20") }},
		{"node from nvmrc", files{"package.json": `{}`, ".nvmrc": "v23.4.0\n"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "23") }},
		{"nvmrc lts alias is ignored", files{"package.json": `{}`, ".nvmrc": "lts/*\n", ".node-version": "22\n"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "22") }},
		{"engines beats nvmrc", files{"package.json": `{"engines":{"node":"22"}}`, ".nvmrc": "20"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "22") }},
		{"junk version", files{"package.json": `{"engines":{"node":"banana"}}`, ".nvmrc": "1234567"}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "node", tc.NodeVersion, "24") }},
		{"standalone", files{"package.json": `{}`, "next.config.mjs": "export default { output: 'standalone' }"}, svc(core.FrameworkNext, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "standalone", tc.Standalone, true)
				eq(t, "start", tc.StartCommand, "exec env HOSTNAME=0.0.0.0 node server.js")
			}},
		{"standalone in ts config", files{"package.json": `{}`, "next.config.ts": `const c = { output: "standalone" }`}, svc(core.FrameworkNext, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "standalone", tc.Standalone, true) }},
		{"react defaults", files{"package.json": `{"scripts":{"build":"vite build"}}`}, svc(core.FrameworkReact, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "out", tc.OutputDir, "dist")
				eq(t, "port", tc.Port, 8080)
			}},
		{"vite outDir", files{"package.json": `{}`, "vite.config.js": "export default { build: { outDir: 'public/app' } }"}, svc(core.FrameworkReact, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "out", tc.OutputDir, "public/app") }},
		{"vite outDir escaping the project is ignored", files{"package.json": `{}`, "vite.config.js": "outDir: '../x'"}, svc(core.FrameworkReact, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "out", tc.OutputDir, "dist") }},
		{"start from script", files{"package.json": `{"scripts":{"start":"node server.js --x","build":"tsc"}}`}, svc(core.FrameworkFastify, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "start", tc.StartCommand, "node server.js --x")
				eq(t, "build", tc.BuildCommand, "npm run build")
			}},
		{"start from main", files{"package.json": `{"main":"src/app.js"}`, "src/app.js": ""}, svc(core.FrameworkFastify, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "start", tc.StartCommand, "node src/app.js") }},
		{"start from bin", files{"package.json": `{"bin":"./bin/run.js"}`}, svc(core.FrameworkNode, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "start", tc.StartCommand, "node bin/run.js") }},
		{"overrides win", files{"package.json": `{"scripts":{"start":"node a.js","build":"x"}}`},
			core.Service{Framework: core.FrameworkFastify, Root: ".", Context: ".", BuildCommand: "make b", StartCommand: "node z.js", Port: 4000},
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "build", tc.BuildCommand, "make b")
				eq(t, "start", tc.StartCommand, "node z.js")
				eq(t, "port", tc.Port, 4000)
			}},
		{"workspace member", files{
			"package.json": `{"packageManager":"pnpm@10.1.0","workspaces":["apps/*"]}`, "pnpm-lock.yaml": "",
			"apps/web/package.json": `{"scripts":{"build":"vite build"}}`,
		}, core.Service{Framework: core.FrameworkReact, Root: "apps/web", Context: "."},
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "root", tc.Root, "apps/web")
				eq(t, "workspace", tc.Workspace, true)
				eq(t, "pm", tc.PackageManager, "pnpm")
				eq(t, "locked", tc.HasLockfile, true)
				eq(t, "build", tc.BuildCommand, "pnpm run build")
			}},
		{"member with its own lockfile is not a workspace build", files{
			"package.json": `{}`, "pnpm-lock.yaml": "",
			"apps/web/package.json": `{}`, "apps/web/package-lock.json": "",
		}, core.Service{Framework: core.FrameworkNext, Root: "apps/web", Context: "."},
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "workspace", tc.Workspace, false)
				eq(t, "pm", tc.PackageManager, "npm")
				eq(t, "root", tc.Root, "apps/web")
			}},
		{"empty context means root", files{"package.json": `{}`}, core.Service{Framework: core.FrameworkNext, Root: "."},
			func(t *testing.T, tc core.Toolchain) { eq(t, "root", tc.Root, ".") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.svc
			detects := strings.HasPrefix(tc.name, "start")
			if !detects && s.StartCommand == "" && (s.Framework == core.FrameworkNode || s.Framework == core.FrameworkFastify) {
				s.StartCommand = "node a.js" // these tests are not about the start command
			}
			got, err := Toolchain(mapFS(tc.files), s)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, "framework", got.Framework, tc.svc.Framework)
			tc.check(t, got)
		})
	}
}

func eq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestToolchainPython(t *testing.T) {
	fastapi := `from fastapi import FastAPI
app = FastAPI()
`
	tests := []struct {
		name  string
		files files
		svc   core.Service
		check func(t *testing.T, tc core.Toolchain)
	}{
		{"fastapi pip", files{"requirements.txt": "fastapi", "main.py": fastapi}, svc(core.FrameworkFastAPI, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "manager", tc.PythonManager, "pip")
				eq(t, "version", tc.PythonVersion, "3.13")
				eq(t, "port", tc.Port, 8000)
				eq(t, "install", tc.InstallCommand, "pip install -r requirements.txt")
				eq(t, "start", tc.StartCommand, `uvicorn main:app --host 0.0.0.0 --port "${PORT:-8000}"`)
			}},
		{"fastapi in a package with a custom name", files{"requirements.txt": "fastapi", "src/main.py": "", "app/__init__.py": "", "app/main.py": "api = FastAPI(title='x')\n"},
			svc(core.FrameworkFastAPI, "."), func(t *testing.T, tc core.Toolchain) {
				if !strings.Contains(tc.StartCommand, "app.main:api") {
					t.Errorf("start = %s", tc.StartCommand)
				}
			}},
		{"fastapi guess", files{"requirements.txt": "fastapi"}, svc(core.FrameworkFastAPI, "."),
			func(t *testing.T, tc core.Toolchain) {
				if !strings.Contains(tc.StartCommand, "main:app") {
					t.Errorf("start = %s", tc.StartCommand)
				}
			}},
		{"flask object", files{"requirements.txt": "flask", "app.py": "application = Flask(__name__)"}, svc(core.FrameworkFlask, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "start", tc.StartCommand, `gunicorn --bind "0.0.0.0:${PORT:-8000}" --worker-tmp-dir /dev/shm --workers 2 "app:application"`)
			}},
		{"flask factory", files{"requirements.txt": "flask", "wsgi.py": "def create_app():\n    pass\n"}, svc(core.FrameworkFlask, "."),
			func(t *testing.T, tc core.Toolchain) {
				if !strings.Contains(tc.StartCommand, `"wsgi:create_app()"`) {
					t.Errorf("start = %s", tc.StartCommand)
				}
			}},
		{"plain python main", files{"main.py": "x", "other.py": "y"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "start", tc.StartCommand, "python main.py")
				eq(t, "manager", tc.PythonManager, "none")
				eq(t, "install", tc.InstallCommand, "")
			}},
		{"plain python only file", files{"loop.py": "x"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "start", tc.StartCommand, "python loop.py") }},
		{"uv", files{"pyproject.toml": "[project]\nname='x'\n", "uv.lock": "", "main.py": "x"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "manager", tc.PythonManager, "uv")
				eq(t, "locked", tc.HasLockfile, true)
				if !strings.HasPrefix(tc.InstallCommand, "uv sync --frozen") {
					t.Errorf("install = %s", tc.InstallCommand)
				}
			}},
		{"poetry by table", files{"pyproject.toml": "[tool.poetry]\nname='x'\n", "main.py": "x"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "manager", tc.PythonManager, "poetry")
				eq(t, "locked", tc.HasLockfile, false)
			}},
		{"pyproject only uses pip with a dependency dump", files{"pyproject.toml": "[project]\nrequires-python='>=3.9'\n", "main.py": "x"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "manager", tc.PythonManager, "pip")
				if !strings.Contains(tc.InstallCommand, "tomllib") {
					t.Errorf("install = %s", tc.InstallCommand)
				}
			}},
		{"python-version file", files{"main.py": "x", ".python-version": "3.12.4\n"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "version", tc.PythonVersion, "3.12") }},
		{"python-version junk falls through", files{"main.py": "x", ".python-version": "pypy3.10\n", "pyproject.toml": "[project]\nrequires-python = '>=3.10,<3.13'\n"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "version", tc.PythonVersion, "3.12") }},
		{"requires-python range", files{"main.py": "x", "pyproject.toml": "[project]\nrequires-python = '>=3.14'\n"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "version", tc.PythonVersion, "3.14") }},
		{"requires-python compatible release", files{"main.py": "x", "pyproject.toml": "[project]\nrequires-python = '~=3.11.2'\n"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "version", tc.PythonVersion, "3.11") }},
		{"poetry caret", files{"main.py": "x", "pyproject.toml": "[tool.poetry.dependencies]\npython = \"^3.10\"\n"}, svc(core.FrameworkPython, "."),
			func(t *testing.T, tc core.Toolchain) { eq(t, "version", tc.PythonVersion, "3.13") }},
		{"overrides", files{"requirements.txt": "fastapi", "main.py": fastapi},
			core.Service{Framework: core.FrameworkFastAPI, Root: ".", Context: ".", StartCommand: "python -m x", Port: 9000},
			func(t *testing.T, tc core.Toolchain) {
				eq(t, "start", tc.StartCommand, "python -m x")
				eq(t, "port", tc.Port, 9000)
			}},
		{"service folder inside a bigger context", files{"svc/requirements.txt": "flask", "svc/app.py": "app = Flask(__name__)"},
			core.Service{Framework: core.FrameworkFlask, Root: "svc", Context: "."},
			func(t *testing.T, tc core.Toolchain) { eq(t, "root", tc.Root, "svc") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Toolchain(mapFS(tc.files), tc.svc)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, got)
		})
	}
}

func TestToolchainErrors(t *testing.T) {
	tests := []struct {
		name  string
		files files
		svc   core.Service
	}{
		{"dockerfile", files{"Dockerfile": "FROM x"}, core.Service{Framework: core.FrameworkDocker, Root: "."}},
		{"image", files{}, core.Service{Framework: core.FrameworkImage, Root: "."}},
		{"unknown framework", files{}, core.Service{Framework: "cobol", Root: "."}},
		{"no package.json", files{}, svc(core.FrameworkNext, ".")},
		{"broken package.json", files{"package.json": "{"}, svc(core.FrameworkNext, ".")},
		{"no start command", files{"package.json": `{}`}, svc(core.FrameworkNode, ".")},
		{"python without entry", files{"requirements.txt": ""}, svc(core.FrameworkPython, ".")},
		{"root outside context", files{"package.json": `{}`}, core.Service{Framework: core.FrameworkNext, Root: "a", Context: "b"}},
		{"root above context", files{"package.json": `{}`}, core.Service{Framework: core.FrameworkNext, Root: ".", Context: "b"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Toolchain(mapFS(tc.files), tc.svc); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestPickPython(t *testing.T) {
	tests := map[string]string{
		">=3.9":            "3.13",
		">=3.10,<3.13":     "3.12",
		">=3.10, <3.12":    "3.11",
		"<3.10":            "3.9",
		"==3.11.*":         "3.11",
		"==3.12.1":         "3.12",
		">=3.15":           "",
		"~=3.10":           "3.13",
		"!=3.13,>=3.12":    "3.14",
		"^3.11":            "3.13",
		"~3.11":            "3.11",
		"weird":            "3.13",
		">3.12":            "3.13",
		"<=3.12":           "3.12",
		">=3.11.4,<3.13.0": "3.12",
	}
	for in, want := range tests {
		if got := pickPython(in); got != want {
			t.Errorf("pickPython(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePyproject(t *testing.T) {
	data := `
[build-system]
requires = ["hatchling"]

[project]
name = "x"
requires-python = ">=3.11"  # comment with "quotes"
dependencies = [
  "FastAPI[standard]>=0.1",
  'uvicorn ; python_version > "3"',  # inline
  "Flask_Cors",
]

[project.optional-dependencies]
dev = ["pytest"]

[tool.poetry.dependencies]
python = "^3.12"
requests = { version = "*" }
`
	pp, err := parsePyproject([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "requires", pp.requiresPython, "^3.12") // poetry table is read last
	eq(t, "poetry", pp.poetry, true)
	if got := strings.Join(pp.deps, ","); got != "fastapi,uvicorn,flask-cors,python,requests" && got != "fastapi,uvicorn,flask-cors,requests" {
		t.Errorf("deps = %s", got)
	}
	if _, err := parsePyproject([]byte("[project\nx=1")); err == nil {
		t.Error("want an error for a bad table header")
	}
}
