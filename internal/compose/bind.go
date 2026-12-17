package compose

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Limits on what a bind mount may copy. A repo root mounted by mistake must
// not fill the disk.
const (
	maxBindBytes   = 512 << 20
	maxBindEntries = 100000
)

var hashDirRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// treeEntry is one file, folder or symlink below a bind source.
type treeEntry struct {
	rel    string // slash separated, "." for the source itself
	mode   fs.FileMode
	size   int64
	target string // symlink target
}

// walkTree lists a file or folder without following symlinks, in a stable
// order. Sockets, devices and pipes are skipped and counted.
func walkTree(src string) (entries []treeEntry, skipped int, total int64, err error) {
	st, err := os.Lstat(src)
	if err != nil {
		return nil, 0, 0, err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return nil, 0, 0, fmt.Errorf("%s is a symlink", filepath.Base(src))
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() {
			return nil, 0, 0, fmt.Errorf("%s is not a regular file", filepath.Base(src))
		}
		return []treeEntry{{rel: ".", mode: st.Mode(), size: st.Size()}}, 0, st.Size(), nil
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		return nil, 0, 0, err
	}
	defer root.Close()
	var walk func(rel string) error
	walk = func(rel string) error {
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		list, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name() < list[j].Name() })
		for _, d := range list {
			child := path.Join(rel, d.Name())
			info, err := root.Lstat(child)
			if err != nil {
				return err
			}
			if len(entries) >= maxBindEntries {
				return fmt.Errorf("bind source has more than %d entries", maxBindEntries)
			}
			e := treeEntry{rel: child, mode: info.Mode(), size: info.Size()}
			switch {
			case info.Mode()&fs.ModeSymlink != 0:
				e.target, err = root.Readlink(child)
				if err != nil {
					return err
				}
				entries = append(entries, e)
			case info.IsDir():
				entries = append(entries, e)
				if err := walk(child); err != nil {
					return err
				}
			case info.Mode().IsRegular():
				total += info.Size()
				if total > maxBindBytes {
					return fmt.Errorf("bind source is larger than %d MiB", maxBindBytes>>20)
				}
				entries = append(entries, e)
			default:
				skipped++
			}
		}
		return nil
	}
	entries = append(entries, treeEntry{rel: ".", mode: st.Mode()})
	if err := walk("."); err != nil {
		return nil, 0, 0, err
	}
	return entries, skipped, total, nil
}

func isExec(m fs.FileMode) bool { return m&0o111 != 0 }

// digestTree hashes names, kinds, executable bits, symlink targets and file
// content. name is the last element of the mount source.
func digestTree(src, name string) (digest string, skipped int, err error) {
	entries, skipped, _, err := walkTree(src)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	fmt.Fprintf(h, "name %d:%s\n", len(name), name)
	var root *os.Root
	if len(entries) > 0 && entries[0].mode.IsDir() {
		root, err = os.OpenRoot(src)
		if err != nil {
			return "", 0, err
		}
		defer root.Close()
	}
	for _, e := range entries {
		switch {
		case e.mode&fs.ModeSymlink != 0:
			fmt.Fprintf(h, "l %d:%s %d:%s\n", len(e.rel), e.rel, len(e.target), e.target)
		case e.mode.IsDir():
			fmt.Fprintf(h, "d %d:%s\n", len(e.rel), e.rel)
		default:
			fmt.Fprintf(h, "f %d:%s %t %d\n", len(e.rel), e.rel, isExec(e.mode), e.size)
			var r io.ReadCloser
			if root != nil {
				r, err = root.Open(e.rel)
			} else {
				r, err = os.Open(src)
			}
			if err != nil {
				return "", 0, err
			}
			n, err := io.Copy(h, r)
			r.Close()
			if err != nil {
				return "", 0, err
			}
			if n != e.size {
				return "", 0, errors.New("file changed while reading")
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), skipped, nil
}

// bindDst is where a copy of src lives.
func bindDst(bindsDir, digest, name string) string {
	return filepath.Join(bindsDir, digest, name)
}

// Materialize copies the repo files that services mount and creates the data
// folders. Copies are content addressed: a folder named after the hash of its
// content is never changed, so a running container never sees an edit.
func Materialize(out core.RenderOutput) error {
	for _, d := range out.DataDirs {
		if !filepath.IsAbs(d) || filepath.Clean(d) != d {
			return fmt.Errorf("data folder %q is not a clean absolute path", d)
		}
		// A container may have planted a symlink in the path; Docker would
		// follow it. Render built the path from real folders only. Check
		// before creating anything, and again after.
		for range 2 {
			if real, err := realPath(d); err != nil || real != d {
				return fmt.Errorf("data folder %s goes through a symlink", d)
			}
			if err := os.MkdirAll(d, 0o755); err != nil {
				return fmt.Errorf("create data folder: %w", err)
			}
		}
	}
	for _, b := range out.Binds {
		if err := materializeBind(b); err != nil {
			return fmt.Errorf("copy %s: %w", filepath.Base(b.Src), err)
		}
	}
	return nil
}

func materializeBind(b core.BindCopy) error {
	if !filepath.IsAbs(b.Src) || !filepath.IsAbs(b.Dst) {
		return errors.New("paths must be absolute")
	}
	hashDir := filepath.Dir(b.Dst)
	digest := filepath.Base(hashDir)
	bindsDir := filepath.Dir(hashDir)
	name := filepath.Base(b.Dst)
	if filepath.Clean(b.Dst) != b.Dst || !hashDirRe.MatchString(digest) || name == "." || name == ".." || name == string(filepath.Separator) {
		return errors.New("destination is not a content addressed path")
	}
	if _, err := os.Lstat(b.Dst); err == nil {
		return nil // already there; content addressed, so identical
	}
	if err := os.MkdirAll(bindsDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(bindsDir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := copyTree(b.Src, filepath.Join(tmp, name)); err != nil {
		return err
	}
	got, _, err := digestTree(filepath.Join(tmp, name), name)
	if err != nil {
		return err
	}
	if got != digest {
		return errors.New("repo content changed since the file was rendered")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, hashDir); err != nil {
		if _, serr := os.Lstat(b.Dst); serr == nil {
			return nil // another deploy won the race
		}
		return err
	}
	return nil
}

// copyTree copies src to dst without following symlinks. Files become
// read-only, executable ones keep their executable bit.
func copyTree(src, dst string) error {
	entries, _, _, err := walkTree(src)
	if err != nil {
		return err
	}
	var root *os.Root
	if entries[0].mode.IsDir() {
		root, err = os.OpenRoot(src)
		if err != nil {
			return err
		}
		defer root.Close()
	}
	for _, e := range entries {
		target := filepath.Join(dst, filepath.FromSlash(e.rel))
		switch {
		case e.mode&fs.ModeSymlink != 0:
			if err := os.Symlink(e.target, target); err != nil {
				return err
			}
		case e.mode.IsDir():
			if err := os.Mkdir(target, 0o755); err != nil {
				return err
			}
		default:
			var r io.ReadCloser
			if root != nil {
				r, err = root.Open(e.rel)
			} else {
				r, err = os.Open(src)
			}
			if err != nil {
				return err
			}
			mode := os.FileMode(0o444)
			if isExec(e.mode) {
				mode = 0o555
			}
			w, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				r.Close()
				return err
			}
			_, cerr := io.Copy(w, r)
			r.Close()
			if werr := w.Close(); cerr == nil {
				cerr = werr
			}
			if cerr != nil {
				return cerr
			}
			if err := os.Chmod(target, mode); err != nil { // umask may have cut it
				return err
			}
		}
	}
	return nil
}
