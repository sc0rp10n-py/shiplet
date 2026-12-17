package compose

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// maxFileSize caps every file the loader reads from a repo.
const maxFileSize = 1 << 20

// within reports whether p is root or below it. Both must be clean and
// absolute. It is a lexical check; use realPath first for symlinks.
func within(root, p string) bool {
	if p == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(p, root)
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// realPath resolves symlinks in p. The part of p that does not exist yet is
// appended as written, so a future folder can be judged too. A dangling
// symlink is an error, because Docker would follow it and create its target.
func realPath(p string) (string, error) {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q is not absolute", p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err == nil {
		return real, nil
	}
	if _, lerr := os.Lstat(p); lerr == nil {
		return "", fmt.Errorf("cannot resolve %s: %w", p, err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	dir, base := filepath.Split(p)
	if dir == "" || filepath.Clean(dir) == p {
		return "", err
	}
	parent, err := realPath(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, base), nil
}

// confine resolves symlinks in p and fails when the result is outside root.
// root must already be a real path. It returns the real path.
func confine(root, p string) (string, error) {
	real, err := realPath(p)
	if err != nil {
		return "", err
	}
	if !within(root, real) {
		return "", fmt.Errorf("%s leaves the repository", relForError(root, p))
	}
	return real, nil
}

// relForError shows a path relative to the checkout so messages do not
// carry the server's folder layout.
func relForError(root, p string) string {
	if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return p
}

// readConfined reads a regular file that must stay inside root after symlink
// resolution.
func readConfined(root, p string) ([]byte, error) {
	real, err := confine(root, p)
	if err != nil {
		return nil, err
	}
	// Check before opening: opening a FIFO would block.
	if st, err := os.Stat(real); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", relForError(root, p))
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", relForError(root, p), maxFileSize)
	}
	return b, nil
}

// repoRel turns an absolute path inside root into a slash separated path
// relative to root, "." for root itself.
func repoRel(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}
