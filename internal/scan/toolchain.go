package scan

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/templates"
)

// Toolchain detects how to build a confirmed service. The service's own
// BuildCommand, StartCommand and Port win over detection. Services with their
// own Dockerfile or image have no toolchain.
func Toolchain(fsys fs.FS, svc core.Service) (core.Toolchain, error) {
	switch svc.Framework {
	case core.FrameworkDocker, core.FrameworkImage:
		return core.Toolchain{}, fmt.Errorf("scan: framework %q has no toolchain", svc.Framework)
	}
	root := path.Clean(svc.Root)
	ctx := root
	if svc.Context != "" {
		ctx = path.Clean(svc.Context)
	}
	rel, ok := relTo(ctx, root)
	if !ok {
		return core.Toolchain{}, fmt.Errorf("scan: service root %q is outside its context %q", svc.Root, svc.Context)
	}
	var (
		tc  core.Toolchain
		err error
	)
	switch svc.Framework {
	case core.FrameworkNext, core.FrameworkReact, core.FrameworkFastify, core.FrameworkNode:
		tc, err = nodeToolchain(fsys, svc, root, ctx)
	case core.FrameworkFlask, core.FrameworkFastAPI, core.FrameworkPython:
		tc, err = pythonToolchain(fsys, svc, root, ctx)
	default:
		return core.Toolchain{}, fmt.Errorf("scan: unknown framework %q", svc.Framework)
	}
	if err != nil {
		return core.Toolchain{}, err
	}
	tc.Framework = svc.Framework
	tc.Root = rel
	if svc.BuildCommand != "" {
		tc.BuildCommand = svc.BuildCommand
	}
	if svc.StartCommand != "" {
		tc.StartCommand = svc.StartCommand
	}
	if svc.Port != 0 {
		tc.Port = svc.Port
	}
	// The release command runs in the built image, so it needs what the
	// build had: migrations often run through tsx or another dev tool.
	tc.KeepDevDeps = svc.ReleaseCommand != ""
	// These have no useful template default for the start command.
	switch tc.Framework {
	case core.FrameworkFastify, core.FrameworkNode, core.FrameworkPython:
		if tc.StartCommand == "" {
			return core.Toolchain{}, errors.New("scan: no start command found; set one for the service")
		}
	}
	return templates.Defaults(tc), nil
}

// ---------------------------------------------------------------- Node

func nodeToolchain(fsys fs.FS, svc core.Service, root, ctx string) (core.Toolchain, error) {
	pkg, err := readPackage(fsys, joinPath(root, "package.json"))
	if err != nil {
		return core.Toolchain{}, fmt.Errorf("scan: read %s: %w", joinPath(root, "package.json"), err)
	}
	rootDir, err := listFolder(fsys, root)
	if err != nil {
		return core.Toolchain{}, fmt.Errorf("scan: read %s: %w", root, err)
	}
	ctxDir := rootDir
	if ctx != root {
		if ctxDir, err = listFolder(fsys, ctx); err != nil {
			return core.Toolchain{}, fmt.Errorf("scan: read %s: %w", ctx, err)
		}
	}
	var ctxPkg *packageJSON
	if ctx != root {
		ctxPkg, _ = readPackage(fsys, joinPath(ctx, "package.json"))
	}

	tc := core.Toolchain{}
	// The lockfile is in the context only when the service has none itself.
	tc.Workspace = ctx != root && lockfileIn(rootDir) == "" && lockfileIn(ctxDir) != ""
	lockDir := rootDir
	if tc.Workspace {
		lockDir = ctxDir
	}

	tc.PackageManager, tc.HasLockfile = detectManager(pkg, ctxPkg, lockDir)
	tc.NodeVersion = detectNode(fsys, pkg, ctxPkg, root, ctx)
	tc.InstallCommand = nodeInstallCommand(fsys, tc.PackageManager, tc.HasLockfile, pkg, ctxPkg, lockDir)
	tc.Generate = nodeGenerate(pkg, ctxPkg)

	switch svc.Framework {
	case core.FrameworkNext:
		tc.Standalone = nextStandalone(fsys, root)
		tc.BuildCommand = buildOrDefault(pkg, tc.PackageManager, "next build")
	case core.FrameworkReact:
		tc.OutputDir = viteOutDir(fsys, root)
		tc.BuildCommand = buildOrDefault(pkg, tc.PackageManager, "vite build")
	default:
		if _, ok := pkg.Scripts["build"]; ok {
			tc.BuildCommand = tc.PackageManager + " run build"
		}
		tc.StartCommand = nodeStartCommand(fsys, root, pkg)
	}
	return tc, nil
}

// nodeGenerate returns the code generation step the app needs between install
// and build. Prisma's client is generated from prisma/schema.prisma, which is
// not in the image yet when dependencies are installed (only the manifests
// are), and newer npm versions skip the install scripts that used to do it.
// It needs the prisma CLI; the client package alone cannot generate itself.
func nodeGenerate(pkgs ...*packageJSON) string {
	for _, p := range pkgs {
		if p == nil {
			continue
		}
		for _, deps := range []map[string]string{p.Dependencies, p.DevDependencies, p.OptionalDependencies} {
			if _, ok := deps["prisma"]; ok {
				return "prisma generate"
			}
		}
	}
	return ""
}

func buildOrDefault(pkg *packageJSON, pm, fallback string) string {
	if _, ok := pkg.Scripts["build"]; ok {
		return pm + " run build"
	}
	return fallback
}

// detectManager uses the packageManager field first, then the lockfile.
func detectManager(pkg, ctxPkg *packageJSON, lockDir *folder) (pm string, locked bool) {
	for _, p := range []*packageJSON{pkg, ctxPkg} {
		if p == nil {
			continue
		}
		if m := packageManagerRe.FindStringSubmatch(p.PackageManager); m != nil {
			pm = m[1]
			break
		}
	}
	lock := lockfileIn(lockDir)
	if pm == "" {
		pm = "npm"
		if lock != "" {
			pm = managerOfLockfile(lock)
		}
	}
	for _, n := range lockfiles {
		if lockDir.has(n) && managerOfLockfile(n) == pm {
			locked = true
		}
	}
	return pm, locked
}

func detectNode(fsys fs.FS, pkg, ctxPkg *packageJSON, root, ctx string) string {
	for _, p := range []*packageJSON{pkg, ctxPkg} {
		if p != nil {
			if v := nodeMajor(p.Engines.Node); v != "" {
				return clampNode(v)
			}
		}
	}
	for _, name := range []string{".nvmrc", ".node-version"} {
		for _, dir := range uniq(root, ctx) {
			if data, err := readFile(fsys, joinPath(dir, name)); err == nil {
				if v := nodeMajor(firstLine(data)); v != "" {
					return clampNode(v)
				}
			}
		}
	}
	return "24"
}

func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

func firstLine(data []byte) string {
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(line)
}

// nodeInstallCommand picks the strict install for the manager. Yarn 2 and
// later (Berry) use different flags from Yarn 1.
func nodeInstallCommand(fsys fs.FS, pm string, locked bool, pkg, ctxPkg *packageJSON, lockDir *folder) string {
	if pm == "yarn" && yarnBerry(fsys, pkg, ctxPkg, lockDir) {
		if locked {
			return "yarn install --immutable"
		}
		return "yarn install"
	}
	return templatesInstall(pm, locked)
}

func yarnBerry(fsys fs.FS, pkg, ctxPkg *packageJSON, lockDir *folder) bool {
	for _, p := range []*packageJSON{pkg, ctxPkg} {
		if p == nil {
			continue
		}
		if m := packageManagerRe.FindStringSubmatch(p.PackageManager); m != nil && m[1] == "yarn" {
			major, _ := strconv.Atoi(m[2])
			return major >= 2
		}
	}
	if lockDir.has("yarn.lock") {
		if data, err := readFile(fsys, lockDir.join("yarn.lock")); err == nil {
			return strings.Contains(string(data), "\n__metadata:")
		}
	}
	return false
}

// templatesInstall asks the templates for the default install command by
// leaving it empty and reading back what Defaults fills in.
func templatesInstall(pm string, locked bool) string {
	return templates.Defaults(core.Toolchain{
		Framework: core.FrameworkNode, PackageManager: pm, HasLockfile: locked,
	}).InstallCommand
}

// ---------------------------------------------------------------- Python

func pythonToolchain(fsys fs.FS, svc core.Service, root, ctx string) (core.Toolchain, error) {
	f, err := listFolder(fsys, root)
	if err != nil {
		return core.Toolchain{}, fmt.Errorf("scan: read %s: %w", root, err)
	}
	var pp pyProject
	if f.has("pyproject.toml") {
		if data, err := readFile(fsys, f.join("pyproject.toml")); err == nil {
			pp, _ = parsePyproject(data) // a broken file only loses its hints
		}
	}
	tc := core.Toolchain{PythonManager: pyManager(f, pp)}
	tc.HasLockfile = f.has("uv.lock") || f.has("poetry.lock")
	tc.PythonVersion = detectPython(fsys, pp, root, ctx)

	pyprojectOnly := tc.PythonManager == "pip" && !f.has("requirements.txt")
	if pyprojectOnly {
		// tomllib needs Python 3.11.
		if v, _ := parsePyVersion(tc.PythonVersion); v.cmp(pyVersion{3, 11}) < 0 {
			tc.PythonVersion = "3.11"
		}
		tc.InstallCommand = pyprojectInstall
	}

	switch svc.Framework {
	case core.FrameworkFastAPI:
		app := findPyApp(fsys, root, fastAPIRe, "main:app", false)
		tc.StartCommand = `uvicorn ` + app.target + ` --host 0.0.0.0 --port "${PORT:-8000}"`
	case core.FrameworkFlask:
		app := findPyApp(fsys, root, flaskRe, "app:app", true)
		tc.StartCommand = `gunicorn --bind "0.0.0.0:${PORT:-8000}" --worker-tmp-dir /dev/shm --workers 2 "` + app.target + `"`
	default:
		entry, _ := pyEntry(f)
		if entry != "" {
			tc.StartCommand = "python " + entry
		}
	}
	return tc, nil
}

// pyprojectInstall installs the dependencies listed in pyproject.toml without
// the project itself, so the layer does not depend on the source.
const pyprojectInstall = `python -c 'import tomllib;print("\n".join(tomllib.load(open("pyproject.toml","rb"))["project"].get("dependencies",[])))' > /tmp/requirements.txt && pip install -r /tmp/requirements.txt`

func detectPython(fsys fs.FS, pp pyProject, root, ctx string) string {
	for _, dir := range uniq(root, ctx) {
		if data, err := readFile(fsys, joinPath(dir, ".python-version")); err == nil {
			if v := versionFromFile(data); v != "" {
				return v
			}
		}
	}
	if pp.requiresPython != "" {
		if v := pickPython(pp.requiresPython); v != "" {
			return v
		}
	}
	return "3.13"
}
