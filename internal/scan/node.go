package scan

import (
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type packageJSON struct {
	Name                 string            `json:"name"`
	Main                 string            `json:"main"`
	Scripts              map[string]string `json:"scripts"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Bin                  json.RawMessage   `json:"bin"`
	Engines              struct {
		Node string `json:"node"`
	} `json:"engines"`
	PackageManager string          `json:"packageManager"`
	Workspaces     json.RawMessage `json:"workspaces"`
}

func readPackage(fsys fs.FS, p string) (*packageJSON, error) {
	data, err := readFile(fsys, p)
	if err != nil {
		return nil, err
	}
	var pkg packageJSON
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil, err
	}
	return &pkg, nil
}

// dep reports whether the package needs name to build or run.
func (p *packageJSON) dep(name string) bool {
	_, a := p.Dependencies[name]
	_, b := p.DevDependencies[name]
	return a || b
}

func (p *packageJSON) anyDep(names ...string) bool {
	for _, n := range names {
		if p.dep(n) {
			return true
		}
	}
	return false
}

// allDeps lists every dependency name, for matching workspace packages.
func (p *packageJSON) allDeps() []string {
	var out []string
	for _, m := range []map[string]string{p.Dependencies, p.DevDependencies, p.PeerDependencies, p.OptionalDependencies} {
		for name := range m {
			out = append(out, name)
		}
	}
	return out
}

// binPath returns the first bin file, or "".
func (p *packageJSON) binPath() string {
	var single string
	if json.Unmarshal(p.Bin, &single) == nil && single != "" {
		return single
	}
	var m map[string]string
	if json.Unmarshal(p.Bin, &m) == nil {
		best := ""
		for _, v := range m {
			if best == "" || v < best {
				best = v
			}
		}
		return best
	}
	return ""
}

func (p *packageJSON) workspacePatterns() []string {
	if len(p.Workspaces) == 0 {
		return nil
	}
	var list []string
	if json.Unmarshal(p.Workspaces, &list) == nil {
		return list
	}
	var obj struct {
		Packages []string `json:"packages"`
	}
	if json.Unmarshal(p.Workspaces, &obj) == nil {
		return obj.Packages
	}
	return nil
}

var lockfiles = []string{"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb"}

func lockfileIn(f *folder) string {
	for _, n := range lockfiles {
		if f.has(n) {
			return n
		}
	}
	return ""
}

func managerOfLockfile(name string) string {
	switch name {
	case "pnpm-lock.yaml":
		return "pnpm"
	case "yarn.lock":
		return "yarn"
	case "bun.lock", "bun.lockb":
		return "bun"
	}
	return "npm"
}

// ---------------------------------------------------------------- frameworks

type nodeKind int

const (
	nodeNone nodeKind = iota
	nodeNext
	nodeReact
	nodeFastify
	nodePlain
)

// nodeFramework classifies a package. Plain packages need a start script or a
// bin, otherwise they are libraries.
func nodeFramework(pkg *packageJSON) nodeKind {
	switch {
	case pkg.dep("next"):
		return nodeNext
	case pkg.dep("react") && pkg.anyDep("vite", "@vitejs/plugin-react", "@vitejs/plugin-react-swc"):
		return nodeReact
	case pkg.dep("fastify"):
		return nodeFastify
	case pkg.Scripts["start"] != "" || pkg.binPath() != "":
		return nodePlain
	}
	return nodeNone
}

func isNodeWeb(pkg *packageJSON) bool {
	return pkg.anyDep("express", "koa", "hono", "@nestjs/core")
}

var nodeEntryNames = []string{
	"index.js", "server.js", "app.js", "main.js", "index.mjs", "server.mjs", "index.cjs",
	"src/index.js", "src/server.js", "src/app.js", "src/main.js",
	"index.ts", "server.ts", "src/index.ts", "src/server.ts", "src/app.ts",
}

var nodeScriptFileRe = regexp.MustCompile(`\bnode\s+(?:--?[A-Za-z][\w=.:-]*\s+)*([^\s&|;<>"']+\.[cm]?[jt]s)\b`)

// nodeEntry finds the source file the app starts from, relative to dir.
func nodeEntry(fsys fs.FS, dir string, pkg *packageJSON) string {
	var cands []string
	if m := nodeScriptFileRe.FindStringSubmatch(pkg.Scripts["start"]); m != nil {
		cands = append(cands, path.Clean(m[1]))
	}
	if pkg.Main != "" {
		cands = append(cands, path.Clean(pkg.Main))
	}
	cands = append(cands, nodeEntryNames...)
	for _, c := range cands {
		if path.IsAbs(c) || strings.HasPrefix(c, "..") {
			continue
		}
		if fileExists(fsys, joinPath(dir, c)) {
			return c
		}
	}
	return ""
}

// fileExists is true for a regular file that is not a symlink.
func fileExists(fsys fs.FS, p string) bool {
	d, name := path.Split(p)
	f, err := listFolder(fsys, path.Clean(d+"."))
	if err != nil {
		return false
	}
	return f.has(name)
}

// nodeStartCommand is what runs when the service starts, or "".
func nodeStartCommand(fsys fs.FS, dir string, pkg *packageJSON) string {
	if s := strings.TrimSpace(pkg.Scripts["start"]); s != "" {
		return s
	}
	if b := pkg.binPath(); b != "" {
		return "node " + path.Clean(b)
	}
	if e := nodeEntry(fsys, dir, pkg); e != "" {
		return "node " + e
	}
	return ""
}

var (
	fastifyListenRe = regexp.MustCompile(`\.listen\s*\(`)
	hostGivenRe     = regexp.MustCompile(`0\.0\.0\.0|['"]::['"]|\bhost\b|\bHOST\b`)
)

// fastifyHostNote warns when the entry file calls listen() without a host.
func fastifyHostNote(fsys fs.FS, dir string, pkg *packageJSON) string {
	entry := nodeEntry(fsys, dir, pkg)
	if entry == "" {
		return ""
	}
	data, err := readFile(fsys, joinPath(dir, entry))
	if err != nil {
		return ""
	}
	src := string(data)
	if fastifyListenRe.MatchString(src) && !hostGivenRe.MatchString(src) {
		return `Fastify listens on localhost by default; pass host "0.0.0.0" to listen().`
	}
	return ""
}

var (
	nextStandaloneRe = regexp.MustCompile(`output\s*:\s*['"]standalone['"]`)
	viteOutDirRe     = regexp.MustCompile(`outDir\s*:\s*['"]([^'"]+)['"]`)
)

func nextStandalone(fsys fs.FS, dir string) bool {
	return configMatches(fsys, dir, "next.config", nextStandaloneRe) != nil
}

func viteOutDir(fsys fs.FS, dir string) string {
	if m := configMatches(fsys, dir, "vite.config", viteOutDirRe); m != nil {
		out := path.Clean(m[1])
		if out != "." && !path.IsAbs(out) && !strings.HasPrefix(out, "..") {
			return out
		}
	}
	return "dist"
}

func configMatches(fsys fs.FS, dir, base string, re *regexp.Regexp) []string {
	for _, ext := range []string{".js", ".mjs", ".cjs", ".ts", ".mts", ".cts"} {
		data, err := readFile(fsys, joinPath(dir, base+ext))
		if err != nil {
			continue
		}
		if m := re.FindStringSubmatch(string(data)); m != nil {
			return m
		}
	}
	return nil
}

// ---------------------------------------------------------------- versions

var firstNumberRe = regexp.MustCompile(`[0-9]+`)

// nodeMajor extracts a major version from a range or file such as ">=20.9",
// "v22.1.0" or "^24". Names like "lts/*" give "".
func nodeMajor(spec string) string {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(strings.ToLower(spec), "lts") || strings.HasPrefix(spec, "node") {
		return ""
	}
	n := firstNumberRe.FindString(spec)
	if n == "" || len(n) > 2 {
		return ""
	}
	return n
}

// clampNode applies the supported range: at least 20.
func clampNode(major string) string {
	n, err := strconv.Atoi(major)
	if err != nil || n < 20 {
		return "20"
	}
	return strconv.Itoa(n)
}

var packageManagerRe = regexp.MustCompile(`^(npm|pnpm|yarn|bun)@([0-9]+)`)

// ---------------------------------------------------------------- workspaces

// workspacePatterns returns the member globs of a workspace root, and whether
// the folder is a workspace root at all.
func workspacePatterns(fsys fs.FS, f *folder, pkg *packageJSON) ([]string, bool) {
	var pats []string
	isWS := false
	if pkg != nil {
		if p := pkg.workspacePatterns(); len(p) > 0 {
			pats, isWS = p, true
		}
	}
	if f.has("pnpm-workspace.yaml") {
		isWS = true
		if data, err := readFile(fsys, f.join("pnpm-workspace.yaml")); err == nil {
			var y struct {
				Packages []string `yaml:"packages"`
			}
			if yaml.Unmarshal(data, &y) == nil {
				pats = append(pats, y.Packages...)
			}
		}
	}
	return pats, isWS
}
