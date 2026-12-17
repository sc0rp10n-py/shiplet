package ops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

// Deleting goes through os.Root: every path is relative to a folder that was
// opened once, and a symlink that points out of it is refused instead of
// followed. Names read from a folder are still checked, so a surprising name
// is skipped and never joined into a path.

// validName accepts one plain path element.
func validName(n string) bool {
	return n != "" && n != "." && n != ".." && !strings.ContainsAny(n, "/\\\x00")
}

// openRoot opens dir. A folder that does not exist yields (nil, nil).
func openRoot(dir string) (*os.Root, error) {
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	return r, nil
}

// readDir lists a folder below root.
func readDir(root *os.Root, rel string) ([]fs.DirEntry, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// olderThan reports whether the modification time is before now-age.
func olderThan(info fs.FileInfo, now time.Time, age time.Duration) bool {
	return info.ModTime().Before(now.Add(-age))
}

func isSymlink(info fs.FileInfo) bool { return info.Mode()&fs.ModeSymlink != 0 }
