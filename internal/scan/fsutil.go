package scan

import (
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
)

const (
	maxDepth    = 3       // repo root is depth 0
	maxFileSize = 1 << 20 // bytes read from any file
)

// skipDirs never hold services. Dot folders are skipped as well.
var skipDirs = map[string]bool{
	"node_modules": true, "dist": true, "build": true, "out": true, "venv": true,
	"__pycache__": true, "vendor": true, "target": true,
}

func skipDir(name string) bool {
	return skipDirs[name] || strings.HasPrefix(name, ".")
}

// folder is one listed directory. Only regular files and real folders are
// kept: symlinks are never followed.
type folder struct {
	path  string // "." for the repo root
	files map[string]bool
	dirs  []string // sorted names, skipped ones removed
}

func (f *folder) has(name string) bool { return f.files[name] }

func (f *folder) join(name string) string {
	if f.path == "." {
		return name
	}
	return f.path + "/" + name
}

func listFolder(fsys fs.FS, p string) (*folder, error) {
	entries, err := fs.ReadDir(fsys, p)
	if err != nil {
		return nil, err
	}
	f := &folder{path: p, files: map[string]bool{}}
	for _, e := range entries {
		switch t := e.Type(); {
		case t&fs.ModeSymlink != 0:
			continue
		case t.IsDir():
			if !skipDir(e.Name()) {
				f.dirs = append(f.dirs, e.Name())
			}
		case t.IsRegular():
			f.files[e.Name()] = true
		}
	}
	sort.Strings(f.dirs)
	return f, nil
}

// readFile reads at most maxFileSize bytes.
func readFile(fsys fs.FS, p string) ([]byte, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxFileSize))
}

func joinPath(dir, name string) string {
	if dir == "." || dir == "" {
		return name
	}
	return dir + "/" + name
}

func depth(p string) int {
	if p == "." {
		return 0
	}
	return strings.Count(p, "/") + 1
}

// relTo returns target relative to base, where target is base or inside it.
func relTo(base, target string) (string, bool) {
	base, target = path.Clean(base), path.Clean(target)
	if base == target {
		return ".", true
	}
	if base == "." {
		return target, !strings.HasPrefix(target, "../") && !path.IsAbs(target)
	}
	if strings.HasPrefix(target, base+"/") {
		return strings.TrimPrefix(target, base+"/"), true
	}
	return "", false
}

func sortStrings(s []string) { sort.Strings(s) }
