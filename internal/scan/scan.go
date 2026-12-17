// Package scan looks at a checked-out repo and proposes services, and finds
// the toolchain of a confirmed service again at deploy time.
package scan

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// candidate is a proposal before its name is chosen.
type candidate struct {
	svc   core.Service
	notes []string
	// weak matches (a lone .py file, a guessed app object) give way to
	// services found in sub folders.
	weak bool
}

type scanner struct {
	fsys    fs.FS
	compose []string
}

// Scan walks the repo to depth 3 and proposes services. CommitSHA is left
// for the caller.
func Scan(fsys fs.FS) (core.ScanResult, error) {
	s := &scanner{fsys: fsys}
	root, err := listFolder(fsys, ".")
	if err != nil {
		return core.ScanResult{}, fmt.Errorf("scan: read repo root: %w", err)
	}
	cands := s.walk(root)

	sortComposeFiles(s.compose)
	res := core.ScanResult{Services: []core.Proposal{}, ComposeFiles: s.compose}
	if res.ComposeFiles == nil {
		res.ComposeFiles = []string{}
	}
	names := newNamer()
	for _, c := range cands {
		c.svc.Name = names.pick(c.svc)
		notes := c.notes
		if notes == nil {
			notes = []string{}
		}
		res.Services = append(res.Services, core.Proposal{Service: c.svc, Notes: notes})
	}
	cfg, err := readConfig(fsys)
	if err != nil {
		return core.ScanResult{}, err
	}
	if cfg != nil {
		if err := s.useConfig(cfg, &res); err != nil {
			return core.ScanResult{}, err
		}
	}
	return res, nil
}

// useConfig lets shiplet.json decide: its services replace the detected ones,
// or its Compose file is the one to import.
func (s *scanner) useConfig(cfg *config, res *core.ScanResult) error {
	res.Config = &core.ConfigInfo{Path: core.ConfigFileName}
	if cfg.Compose != "" {
		file := path.Clean(cfg.Compose)
		if !slices.Contains(res.ComposeFiles, file) {
			return fmt.Errorf("%s: compose file %q was not found in the repo", core.ConfigFileName, cfg.Compose)
		}
		res.Config.Compose = file
		return nil
	}
	list, err := applyConfig(cfg, res.Services)
	if err != nil {
		return err
	}
	res.Services = list
	return nil
}

// walk handles one folder: compose files, a service match, and sub folders.
func (s *scanner) walk(f *folder) []candidate {
	for name := range f.files {
		if isComposeFile(name) {
			s.compose = append(s.compose, f.join(name))
		}
	}
	m := s.detect(f)
	if m.stop && !hasWeak(m.cands) {
		return m.cands
	}
	var below []candidate
	if f.path == "." || depth(f.path) < maxDepth {
		below = s.walkChildren(f, m.skip)
	}
	if hasStrong(below) && hasWeak(m.cands) {
		// Services in sub folders beat a weak guess about this folder.
		m.cands = dropWeak(m.cands)
	}
	return append(m.cands, below...)
}

func (s *scanner) walkChildren(f *folder, skip func(string) bool) []candidate {
	var out []candidate
	for _, d := range f.dirs {
		child := f.join(d)
		if skip != nil && skip(child) {
			continue
		}
		cf, err := listFolder(s.fsys, child)
		if err != nil {
			continue
		}
		out = append(out, s.walk(cf)...)
	}
	return out
}

func hasWeak(cs []candidate) bool {
	for _, c := range cs {
		if c.weak {
			return true
		}
	}
	return false
}

func hasStrong(cs []candidate) bool {
	for _, c := range cs {
		if !c.weak {
			return true
		}
	}
	return false
}

func dropWeak(cs []candidate) []candidate {
	var out []candidate
	for _, c := range cs {
		if !c.weak {
			out = append(out, c)
		}
	}
	return out
}

// match is the outcome of looking at one folder.
type match struct {
	cands []candidate
	// stop means the folder's sub folders are not searched, unless a
	// candidate is weak.
	stop bool
	// skip names sub folders that were already handled (workspace members).
	skip func(string) bool
}

// detect applies the rules in order: own Dockerfile, Next.js, React with
// Vite, FastAPI, Flask, Fastify, plain Python, plain Node.
func (s *scanner) detect(f *folder) match {
	if f.has("Dockerfile") {
		return match{cands: []candidate{s.dockerCandidate(f)}, stop: true}
	}

	var pkg *packageJSON
	var pkgNote string
	if f.has("package.json") {
		var err error
		if pkg, err = readPackage(s.fsys, f.join("package.json")); err != nil {
			pkg = nil
			pkgNote = "package.json could not be read: " + shortErr(err) + "."
		}
	}
	if pats, isWS := workspacePatterns(s.fsys, f, pkg); isWS {
		return s.workspace(f, pkg, pats)
	}

	if pkg != nil {
		switch nodeFramework(pkg) {
		case nodeNext:
			return one(s.nodeCandidate(f, pkg, nodeNext))
		case nodeReact:
			return one(s.nodeCandidate(f, pkg, nodeReact))
		}
	}
	if c, ok := s.pythonFramework(f); ok {
		return one(c)
	}
	if pkg != nil {
		if k := nodeFramework(pkg); k == nodeFastify {
			return one(s.nodeCandidate(f, pkg, nodeFastify))
		}
	}
	if c, ok := s.pythonPlain(f); ok {
		return one(c)
	}
	if pkg != nil {
		if nodeFramework(pkg) == nodePlain {
			return one(s.nodeCandidate(f, pkg, nodePlain))
		}
		return match{}
	}
	if pkgNote != "" {
		// A manifest that does not parse still marks something the user
		// should look at.
		c := candidate{svc: core.Service{
			Type: core.ServiceWorker, Framework: core.FrameworkNode, Root: f.path, Context: f.path,
		}, notes: []string{pkgNote}}
		return match{cands: []candidate{c}, stop: true}
	}
	return match{}
}

func one(c candidate) match { return match{cands: []candidate{c}, stop: !c.weak} }

func shortErr(err error) string {
	msg := err.Error()
	if len(msg) > 80 {
		msg = msg[:80]
	}
	return msg
}

// ---------------------------------------------------------------- Dockerfile

func (s *scanner) dockerCandidate(f *folder) candidate {
	svc := core.Service{
		Type: core.ServiceWorker, Framework: core.FrameworkDocker,
		Root: f.path, Context: f.path, Dockerfile: f.join("Dockerfile"),
	}
	if data, err := readFile(s.fsys, svc.Dockerfile); err == nil {
		if port := exposedPort(string(data)); port != 0 {
			svc.Type, svc.Port, svc.HealthPath = core.ServiceWeb, port, "/"
		}
	}
	return candidate{svc: svc}
}

// ---------------------------------------------------------------- Node

func (s *scanner) nodeCandidate(f *folder, pkg *packageJSON, kind nodeKind) candidate {
	svc := core.Service{Root: f.path, Context: f.path, Type: core.ServiceWeb, HealthPath: "/", Port: 3000}
	var notes []string
	switch kind {
	case nodeNext:
		svc.Framework = core.FrameworkNext
	case nodeReact:
		svc.Framework, svc.Port = core.FrameworkReact, 8080
	case nodeFastify:
		svc.Framework = core.FrameworkFastify
		if n := fastifyHostNote(s.fsys, f.path, pkg); n != "" {
			notes = append(notes, n)
		}
	default:
		svc.Framework = core.FrameworkNode
		if !isNodeWeb(pkg) {
			svc.Type, svc.Port, svc.HealthPath = core.ServiceWorker, 0, ""
		}
		if start := nodeStartCommand(s.fsys, f.path, pkg); start != "" {
			notes = append(notes, "Starts with: "+start)
		}
	}
	if lockfileIn(f) == "" {
		notes = append(notes, "No lockfile found; installs will not be reproducible.")
	}
	return candidate{svc: svc, notes: notes}
}

// ---------------------------------------------------------------- workspaces

type member struct {
	dir  string
	name string
	pkg  *packageJSON
}

// workspace handles a workspace root. Its members are services unless they
// are libraries; the root only counts when it is clearly an app itself.
func (s *scanner) workspace(f *folder, pkg *packageJSON, pats []string) match {
	members := s.members(f, pats)
	byName := map[string]*member{}
	for i := range members {
		if members[i].name != "" {
			byName[members[i].name] = &members[i]
		}
	}
	rootLock := lockfileIn(f)

	var cands []candidate
	if pkg != nil {
		switch k := nodeFramework(pkg); k {
		case nodeNext, nodeReact, nodeFastify:
			cands = append(cands, s.nodeCandidate(f, pkg, k))
		}
	}
	memberDirs := map[string]bool{}
	for _, m := range members {
		memberDirs[m.dir] = true
		mf, err := listFolder(s.fsys, m.dir)
		if err != nil {
			continue
		}
		var c candidate
		if mf.has("Dockerfile") {
			c = s.dockerCandidate(mf)
		} else if k := nodeFramework(m.pkg); k != nodeNone {
			c = s.nodeCandidate(mf, m.pkg, k)
		} else {
			continue
		}
		if rootLock != "" && c.svc.Framework != core.FrameworkDocker {
			c.svc.Context = f.path
			c.svc.WatchPaths = watchPaths(f.path, rootLock, m, byName)
			// The root lockfile is the one that counts.
			c.notes = dropLockNote(c.notes)
		}
		cands = append(cands, c)
	}
	skip := func(p string) bool {
		for d := range memberDirs {
			if d == p || strings.HasPrefix(d, p+"/") || strings.HasPrefix(p, d+"/") {
				return true
			}
		}
		return false
	}
	return match{cands: cands, skip: skip}
}

func dropLockNote(notes []string) []string {
	var out []string
	for _, n := range notes {
		if !strings.HasPrefix(n, "No lockfile") {
			out = append(out, n)
		}
	}
	return out
}

// members resolves the workspace globs to folders with a package.json.
func (s *scanner) members(f *folder, pats []string) []member {
	var include []string
	exclude := map[string]bool{}
	for _, p := range pats {
		p = strings.TrimSpace(strings.TrimPrefix(p, "./"))
		if strings.HasPrefix(p, "!") {
			for _, d := range s.expand(f, strings.Split(strings.Trim(p[1:], "/"), "/")) {
				exclude[d] = true
			}
			continue
		}
		if p != "" {
			include = append(include, p)
		}
	}
	var out []member
	seen := map[string]bool{}
	for _, p := range include {
		for _, dir := range s.expand(f, strings.Split(strings.Trim(p, "/"), "/")) {
			if seen[dir] || exclude[dir] || dir == f.path || depth(dir) > maxDepth {
				continue
			}
			seen[dir] = true
			pkg, err := readPackage(s.fsys, joinPath(dir, "package.json"))
			if err != nil {
				continue
			}
			out = append(out, member{dir: dir, name: pkg.Name, pkg: pkg})
		}
	}
	return out
}

// expand matches path segments against folders, one level per segment. "**"
// matches any number of levels.
func (s *scanner) expand(base *folder, segs []string) []string {
	if len(segs) == 0 {
		return []string{base.path}
	}
	seg, rest := segs[0], segs[1:]
	var out []string
	if seg == "**" {
		out = append(out, s.expand(base, rest)...)
		if depth(base.path) >= maxDepth {
			return out
		}
		for _, d := range base.dirs {
			if cf, err := listFolder(s.fsys, base.join(d)); err == nil {
				out = append(out, s.expand(cf, segs)...)
			}
		}
		return out
	}
	for _, d := range base.dirs {
		if ok, _ := path.Match(seg, d); !ok {
			continue
		}
		cf, err := listFolder(s.fsys, base.join(d))
		if err != nil {
			continue
		}
		out = append(out, s.expand(cf, rest)...)
	}
	return out
}

// watchPaths is the member's folder, the workspace packages it depends on
// (transitively), and the root lockfile and package.json.
func watchPaths(wsDir, lock string, m member, byName map[string]*member) []string {
	paths := []string{m.dir}
	seen := map[string]bool{m.name: true}
	queue := []*packageJSON{m.pkg}
	var libs []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dep := range cur.allDeps() {
			lib, ok := byName[dep]
			if !ok || seen[dep] {
				continue
			}
			seen[dep] = true
			libs = append(libs, lib.dir)
			queue = append(queue, lib.pkg)
		}
	}
	sortStrings(libs)
	paths = append(paths, libs...)
	return append(paths, joinPath(wsDir, lock), joinPath(wsDir, "package.json"))
}

// ---------------------------------------------------------------- Python

// pythonDeps lists dependency names from requirements.txt and pyproject.toml.
func (s *scanner) pythonDeps(f *folder) (deps []string, pp pyProject, note string) {
	if f.has("requirements.txt") {
		if data, err := readFile(s.fsys, f.join("requirements.txt")); err == nil {
			deps = append(deps, parseRequirements(data)...)
		}
	}
	if f.has("pyproject.toml") {
		data, err := readFile(s.fsys, f.join("pyproject.toml"))
		if err == nil {
			pp, err = parsePyproject(data)
		}
		if err != nil {
			note = "pyproject.toml could not be read: " + shortErr(err) + "."
		}
		deps = append(deps, pp.deps...)
	}
	return deps, pp, note
}

func contains(list []string, name string) bool {
	for _, v := range list {
		if v == name {
			return true
		}
	}
	return false
}

func (s *scanner) pythonFramework(f *folder) (candidate, bool) {
	if !f.has("requirements.txt") && !f.has("pyproject.toml") {
		return candidate{}, false
	}
	deps, _, note := s.pythonDeps(f)
	var (
		fw   core.Framework
		app  pyApp
		hint string
	)
	switch {
	case contains(deps, "fastapi"):
		fw = core.FrameworkFastAPI
		app = findPyApp(s.fsys, f.path, fastAPIRe, "main:app", false)
		hint = "FastAPI app object not found; guessing main:app."
	case contains(deps, "flask"):
		fw = core.FrameworkFlask
		app = findPyApp(s.fsys, f.path, flaskRe, "app:app", true)
		hint = "Flask app object not found; guessing app:app."
	default:
		return candidate{}, false
	}
	c := candidate{svc: core.Service{
		Type: core.ServiceWeb, Framework: fw, Root: f.path, Context: f.path, Port: 8000, HealthPath: "/",
	}}
	if note != "" {
		c.notes = append(c.notes, note)
	}
	if app.guessed {
		c.notes = append(c.notes, hint)
		c.weak = true
	}
	if n := pythonLockNote(f); n != "" {
		c.notes = append(c.notes, n)
	}
	return c, true
}

func pythonLockNote(f *folder) string {
	if f.has("pyproject.toml") && !f.has("requirements.txt") && !f.has("uv.lock") && !f.has("poetry.lock") {
		return "No lockfile found; installs will not be reproducible."
	}
	return ""
}

func (s *scanner) pythonPlain(f *folder) (candidate, bool) {
	entry, weak := pyEntry(f)
	if entry == "" {
		return candidate{}, false
	}
	hasDeps := f.has("requirements.txt") || f.has("pyproject.toml")
	if !hasDeps && depth(f.path) == 0 && len(f.dirs) > 0 {
		// Loose scripts at the root of a repo with folders are not a service.
		weak = true
	}
	_, _, note := s.pythonDeps(f)
	c := candidate{svc: core.Service{
		Type: core.ServiceWorker, Framework: core.FrameworkPython, Root: f.path, Context: f.path,
	}, weak: weak}
	if note != "" {
		c.notes = append(c.notes, note)
	}
	if n := pythonLockNote(f); n != "" {
		c.notes = append(c.notes, n)
	}
	c.notes = append(c.notes, "Starts with: python "+entry)
	return c, true
}

// ---------------------------------------------------------------- names

type namer struct{ used map[string]bool }

func newNamer() *namer { return &namer{used: map[string]bool{}} }

var nonNameRe = regexp.MustCompile(`[^a-z0-9]+`)

func sanitizeName(s string) string {
	s = strings.Trim(nonNameRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 30 {
		s = strings.Trim(s[:30], "-")
	}
	if strings.HasSuffix(s, "-blue") || strings.HasSuffix(s, "-green") {
		s += "-app"
		if len(s) > 30 {
			s = strings.TrimSuffix(s, "-app")[:20] + "-app"
		}
	}
	if core.ValidServiceName(s) != nil {
		return ""
	}
	return s
}

// pick chooses a valid, unused name from the service folder.
func (n *namer) pick(svc core.Service) string {
	var options []string
	if svc.Root == "." {
		if svc.Type == core.ServiceWeb {
			options = []string{"web", "app"}
		} else {
			options = []string{"app", "web"}
		}
	} else {
		base := path.Base(svc.Root)
		options = append(options, sanitizeName(base))
		if parent := path.Base(path.Dir(svc.Root)); parent != "." {
			options = append(options, sanitizeName(parent+"-"+base))
		}
	}
	base := ""
	for _, o := range options {
		if o == "" {
			continue
		}
		if base == "" {
			base = o
		}
		if !n.used[o] {
			n.used[o] = true
			return o
		}
	}
	if base == "" {
		base = "service"
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf("-%d", i)
		name := base
		if len(name)+len(suffix) > 30 {
			name = strings.Trim(name[:30-len(suffix)], "-")
		}
		name += suffix
		if !n.used[name] && core.ValidServiceName(name) == nil {
			n.used[name] = true
			return name
		}
	}
}
