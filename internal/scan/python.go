package scan

import (
	"errors"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// pyProject is the little we need from pyproject.toml.
type pyProject struct {
	requiresPython string
	deps           []string // normalized names
	poetry         bool
}

var (
	depNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*`)
	tomlStrRe  = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|'([^']*)'`)
	tomlTableR = regexp.MustCompile(`^\[+\s*([^\]]+?)\s*\]+$`)
)

func normalizeDep(spec string) string {
	name := depNameRe.FindString(strings.TrimSpace(spec))
	name = strings.ToLower(name)
	return strings.NewReplacer("_", "-", ".", "-").Replace(name)
}

// parseRequirements lists package names in a requirements file.
func parseRequirements(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, " #")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "#") {
			continue
		}
		if n := normalizeDep(line); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// parsePyproject reads the few keys needed. It is not a TOML parser: it
// follows tables, simple keys and string arrays, and reports an error for an
// unterminated array or string.
func parsePyproject(data []byte) (pyProject, error) {
	var pp pyProject
	lines := strings.Split(string(data), "\n")
	table := ""
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(stripTomlComment(lines[i]))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			m := tomlTableR.FindStringSubmatch(line)
			if m == nil {
				return pp, errors.New("bad table header")
			}
			table = strings.Trim(m[1], " \"'")
			if table == "tool.poetry" || strings.HasPrefix(table, "tool.poetry.") {
				pp.poetry = true
			}
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.Trim(strings.TrimSpace(key), `"'`)
		val = strings.TrimSpace(val)
		if strings.HasPrefix(val, "[") {
			for bracketDepth(val) > 0 {
				i++
				if i >= len(lines) {
					return pp, errors.New("unterminated array")
				}
				val += "\n" + stripTomlComment(lines[i])
			}
		}
		switch {
		case table == "project" && key == "requires-python":
			pp.requiresPython = firstString(val)
		case table == "project" && key == "dependencies":
			for _, m := range tomlStrRe.FindAllStringSubmatch(val, -1) {
				if n := normalizeDep(m[1] + m[2]); n != "" {
					pp.deps = append(pp.deps, n)
				}
			}
		case table == "tool.poetry.dependencies" && key == "python":
			pp.requiresPython = firstString(val)
		case table == "tool.poetry.dependencies":
			pp.deps = append(pp.deps, normalizeDep(key))
		}
	}
	return pp, nil
}

func firstString(val string) string {
	if m := tomlStrRe.FindStringSubmatch(val); m != nil {
		return m[1] + m[2]
	}
	return ""
}

// stripTomlComment removes a trailing # comment that is outside quotes.
func stripTomlComment(line string) string {
	var quote rune
	for i, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			return line[:i]
		}
	}
	return line
}

// bracketDepth counts unclosed [ outside quotes.
func bracketDepth(s string) int {
	depth := 0
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '[':
			depth++
		case r == ']':
			depth--
		}
	}
	return depth
}

// ---------------------------------------------------------------- python source

var (
	fastAPIRe = regexp.MustCompile(`(?m)^(\w+)\s*(?::\s*[\w.\[\]]+\s*)?=\s*(?:fastapi\.)?FastAPI\(`)
	flaskRe   = regexp.MustCompile(`(?m)^(\w+)\s*(?::\s*[\w.\[\]]+\s*)?=\s*(?:flask\.)?Flask\(`)
	factoryRe = regexp.MustCompile(`(?m)^def\s+(create_app|make_app)\s*\(`)
)

// pyApp is where an ASGI/WSGI app object was found.
type pyApp struct {
	target  string // "module:app", or "module:create_app()" for a factory
	guessed bool
}

// findPyApp looks for an app object created with the given pattern in the
// usual places. It reports a guess ("main:app") when none is found.
func findPyApp(fsys fs.FS, dir string, re *regexp.Regexp, guess string, allowFactory bool) pyApp {
	for _, file := range pyAppFiles(fsys, dir) {
		data, err := readFile(fsys, joinPath(dir, file))
		if err != nil {
			continue
		}
		mod := strings.ReplaceAll(strings.TrimSuffix(file, ".py"), "/", ".")
		mod = strings.TrimSuffix(mod, ".__init__")
		if m := re.FindSubmatch(data); m != nil {
			return pyApp{target: mod + ":" + string(m[1])}
		}
		if allowFactory {
			if m := factoryRe.FindSubmatch(data); m != nil {
				return pyApp{target: mod + ":" + string(m[1]) + "()"}
			}
		}
	}
	return pyApp{target: guess, guessed: true}
}

// pyAppFiles lists candidate source files, most likely first: well known
// names, other top-level files, then one level of packages.
func pyAppFiles(fsys fs.FS, dir string) []string {
	f, err := listFolder(fsys, dir)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, n := range []string{"main.py", "app.py", "api.py", "server.py", "wsgi.py", "asgi.py", "__init__.py"} {
		if f.has(n) {
			add(n)
		}
	}
	var top []string
	for n := range f.files {
		if strings.HasSuffix(n, ".py") {
			top = append(top, n)
		}
	}
	sort.Strings(top)
	for _, n := range top {
		add(n)
	}
	for _, d := range f.dirs {
		sub, err := listFolder(fsys, joinPath(dir, d))
		if err != nil || hasManifest(sub) {
			continue // a folder with its own manifest is a service of its own
		}
		for _, n := range []string{"main.py", "app.py", "__init__.py", "api.py"} {
			if sub.has(n) {
				add(d + "/" + n)
			}
		}
	}
	return out
}

// entryFiles that identify a runnable script, in order.
var pyEntryNames = []string{"main.py", "app.py", "__main__.py", "run.py", "server.py", "worker.py"}

// notEntry are single files that are never the program.
var notEntry = map[string]bool{"setup.py": true, "conftest.py": true, "noxfile.py": true, "fabfile.py": true, "tasks.py": true}

// pyEntry finds the file `python` should run. weak means it was only the
// single .py file in the folder.
func pyEntry(f *folder) (file string, weak bool) {
	for _, n := range pyEntryNames {
		if f.has(n) {
			return n, false
		}
	}
	var only []string
	for n := range f.files {
		if strings.HasSuffix(n, ".py") && !notEntry[n] {
			only = append(only, n)
		}
	}
	if len(only) == 1 {
		return only[0], true
	}
	return "", false
}

// ---------------------------------------------------------------- versions

type pyVersion struct{ major, minor int }

var pyCandidates = []pyVersion{{3, 13}, {3, 14}, {3, 12}, {3, 11}, {3, 10}, {3, 9}}

func parsePyVersion(s string) (pyVersion, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(s, ".*"), "*"))
	parts := strings.Split(s, ".")
	if len(parts) == 0 {
		return pyVersion{}, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil {
		return pyVersion{}, false
	}
	v := pyVersion{major: maj}
	if len(parts) > 1 {
		v.minor, err = strconv.Atoi(parts[1])
		if err != nil {
			return pyVersion{}, false
		}
	}
	return v, true
}

func (a pyVersion) cmp(b pyVersion) int {
	switch {
	case a.major != b.major:
		return a.major - b.major
	default:
		return a.minor - b.minor
	}
}

// satisfies checks one specifier at minor-version precision.
func (v pyVersion) satisfies(spec string) bool {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return true
	}
	op := ""
	for _, o := range []string{"~=", ">=", "<=", "==", "!=", ">", "<", "^", "~"} {
		if strings.HasPrefix(spec, o) {
			op = o
			break
		}
	}
	rest := strings.TrimSpace(strings.TrimPrefix(spec, op))
	want, ok := parsePyVersion(rest)
	if !ok {
		return true // unknown syntax must not rule out every version
	}
	parts := len(strings.Split(strings.TrimSuffix(rest, ".*"), "."))
	switch op {
	case ">=":
		return v.cmp(want) >= 0
	case ">":
		return v.cmp(want) > 0
	case "<=":
		return v.cmp(want) <= 0
	case "<":
		return v.cmp(want) < 0
	case "!=":
		return v.cmp(want) != 0
	case "^":
		return v.cmp(want) >= 0 && v.major == want.major
	case "~":
		if parts == 1 {
			return v.major == want.major
		}
		return v.cmp(want) == 0
	case "~=":
		if v.cmp(want) < 0 {
			return false
		}
		if parts <= 2 {
			return v.major == want.major
		}
		return v.cmp(want) == 0
	default: // "==" or a bare version
		if parts == 1 {
			return v.major == want.major
		}
		return v.cmp(want) == 0
	}
}

// pickPython chooses the newest sensible version that satisfies a
// requires-python string, preferring the default.
func pickPython(requires string) string {
	for _, c := range pyCandidates {
		ok := true
		for _, spec := range strings.Split(requires, ",") {
			if !c.satisfies(spec) {
				ok = false
				break
			}
		}
		if ok {
			return strconv.Itoa(c.major) + "." + strconv.Itoa(c.minor)
		}
	}
	return ""
}

var pythonVersionFileRe = regexp.MustCompile(`^(?:cpython-)?(3)\.([0-9]{1,2})`)

// versionFromFile reads a .python-version line such as "3.12.4".
func versionFromFile(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := pythonVersionFileRe.FindStringSubmatch(line); m != nil {
			return m[1] + "." + m[2]
		}
		return ""
	}
	return ""
}

// pyManager decides which tool installs dependencies.
func pyManager(f *folder, pp pyProject) string {
	switch {
	case f.has("uv.lock") && f.has("pyproject.toml"):
		return "uv"
	case f.has("pyproject.toml") && (f.has("poetry.lock") || pp.poetry):
		return "poetry"
	case f.has("requirements.txt"), f.has("pyproject.toml"):
		return "pip"
	}
	return "none"
}

func hasManifest(f *folder) bool {
	return f.has("requirements.txt") || f.has("pyproject.toml") || f.has("package.json") || f.has("Dockerfile")
}
