package templates

import (
	"path"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// nodeView is the data for the Node based templates. Paths are inside the
// image, where the build context is copied to /app.
type nodeView struct {
	TC         core.Toolchain
	Workspace  bool
	InstallDir string // /app or /app/<root>: where install runs
	AppDir     string // /app/<root>: where the app lives and starts
	RunDir     string // working directory at runtime
	Manifests  string // COPY sources for the dependency layer
	CacheEnv   string
	CacheDir   string
	CacheMount string
	PMSetup    string // installs pnpm, yarn or bun in the build stage
	PMRuntime  string // same for the runtime stage, empty when not needed
	Prune      string
	NodePath   string
	StaticDir  string // Next.js: app folder inside .next/standalone
	Start      string
}

func newNodeView(tc core.Toolchain) nodeView {
	v := nodeView{TC: tc, Workspace: tc.Workspace}
	v.AppDir = absIn("/app", tc.Root)
	v.InstallDir = v.AppDir
	if tc.Workspace {
		v.InstallDir = "/app"
	}
	v.RunDir = v.AppDir
	v.NodePath = v.AppDir + "/node_modules/.bin"
	if v.InstallDir != v.AppDir {
		v.NodePath += ":" + v.InstallDir + "/node_modules/.bin"
	}
	v.Manifests = nodeManifests(tc.PackageManager, tc.Root)
	v.CacheEnv, v.CacheDir = nodeCache(tc.PackageManager)
	v.CacheMount = "--mount=type=cache,target=" + v.CacheDir
	v.PMSetup = pmSetup(tc.PackageManager, "")
	if tc.PackageManager != "npm" && firstWord(tc.StartCommand) == tc.PackageManager {
		v.PMRuntime = pmSetup(tc.PackageManager, v.InstallDir)
	}
	// Without a build step the app runs from source and may need dev tools
	// (tsx, ts-node), so only pruned after a build.
	if !tc.KeepDevDeps && tc.BuildCommand != "" && (tc.Framework == core.FrameworkFastify || tc.Framework == core.FrameworkNode) {
		if p := pruneCommand(tc); p != "" {
			v.Prune = "cd " + v.InstallDir + " && " + p
		}
	}
	if tc.Framework == core.FrameworkNext && tc.Standalone {
		// server.js sits where the tracing root puts it: under the app folder
		// in a workspace, at the top otherwise.
		v.StaticDir = "/app"
		if tc.Workspace {
			v.StaticDir = v.AppDir
		}
		v.RunDir = v.StaticDir
	}
	v.Start = startLine(tc.StartCommand)
	return v
}

func absIn(base, rel string) string {
	if rel == "." {
		return base
	}
	return path.Join(base, rel)
}

// nodeManifests lists the files that decide dependencies, relative to the
// build context. Globs that match nothing are fine for COPY.
func nodeManifests(pm, root string) string {
	names := []string{"package.json", ".npmrc*"}
	switch pm {
	case "pnpm":
		names = append(names, "pnpm-lock.yaml*", "pnpm-workspace.yaml*", ".pnpmfile.cjs*")
	case "yarn":
		names = append(names, "yarn.lock*", ".yarnrc*")
	case "bun":
		names = append(names, "bun.lock*", "bun.lockb*", "bunfig.toml*")
	default:
		names = append(names, "package-lock.json*", "npm-shrinkwrap.json*")
	}
	if root != "." {
		for i, n := range names {
			names[i] = root + "/" + n
		}
	}
	return strings.Join(names, " ")
}

// nodeCache returns the env var and folder that make the package manager use
// a BuildKit cache mount.
func nodeCache(pm string) (env, dir string) {
	switch pm {
	case "pnpm":
		return "npm_config_store_dir", "/pnpm-store"
	case "yarn":
		return "YARN_CACHE_FOLDER", "/yarn-cache"
	case "bun":
		return "BUN_INSTALL_CACHE_DIR", "/bun-cache"
	}
	return "npm_config_cache", "/npm-cache"
}

// pmSetup installs the package manager at the version named by the
// packageManager field, because newer Node images do not ship Corepack.
// dir is where package.json is, "" for the current directory.
func pmSetup(pm, dir string) string {
	cd := ""
	if dir != "" {
		cd = "cd " + dir + " && "
	}
	field := func(name string) string {
		return `v=$(node -p 'const m=/^` + name + `@([0-9]+[.][0-9]+[.][0-9]+)/.exec(require("./package.json").packageManager||"");m?m[1]:""' 2>/dev/null)`
	}
	switch pm {
	case "pnpm":
		return cd + field("pnpm") + `; npm install -g --no-fund --no-audit "pnpm@${v:-latest}"`
	case "bun":
		return cd + field("bun") + `; npm install -g --no-fund --no-audit "bun@${v:-latest}"`
	case "yarn":
		// Node images ship Yarn 1. Berry has to be installed, from the field
		// or, without one, when the lockfile is a Berry lockfile.
		return cd + field("yarn") + `; ` +
			`if [ -z "$v" ] && [ -f yarn.lock ] && grep -q '^__metadata:' yarn.lock; then v=4; fi; ` +
			`case "$v" in 1.*|"") ;; *) npm install -g --force --no-fund --no-audit "@yarnpkg/cli-dist@$v" ;; esac`
	}
	return ""
}

// pruneCommand removes dev dependencies after the build. pnpm has no reliable
// prune for workspaces, so it installs again with --prod; CI=true keeps it
// from asking before it replaces node_modules.
func pruneCommand(tc core.Toolchain) string {
	switch tc.PackageManager {
	case "npm":
		return "npm prune --omit=dev --ignore-scripts"
	case "pnpm":
		return "CI=true " + tc.InstallCommand + " --prod"
	}
	return "" // yarn and bun keep dev dependencies
}

// pyView is the data for the Python templates.
type pyView struct {
	TC        core.Toolchain
	Manifests string // COPY sources for the dependency layer, empty for none
	Tools     string // pip install line for uv or poetry, empty for none
	NeedsPkg  string // module that must import, e.g. uvicorn
	PkgName   string // pip package to install when it does not
	Start     string
}

func newPyView(tc core.Toolchain) pyView {
	v := pyView{TC: tc, Start: startLine(tc.StartCommand)}
	root := tc.Root
	if root == "." {
		root = ""
	} else {
		root += "/"
	}
	var names []string
	switch tc.PythonManager {
	case "pip":
		names = []string{"requirements*.txt", "pyproject.toml*"}
	case "uv":
		names = []string{"pyproject.toml", "uv.lock*", "README*"}
		v.Tools = "uv"
	case "poetry":
		names = []string{"pyproject.toml", "poetry.lock*", "README*"}
		v.Tools = "poetry"
	}
	for _, n := range names {
		v.Manifests += " " + root + n
	}
	v.Manifests = strings.TrimSpace(v.Manifests)
	switch tc.Framework {
	case core.FrameworkFastAPI:
		v.NeedsPkg, v.PkgName = "uvicorn", "uvicorn"
	case core.FrameworkFlask:
		v.NeedsPkg, v.PkgName = "gunicorn", "gunicorn"
	}
	return v
}
