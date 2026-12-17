package ops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	logNameRe  = regexp.MustCompile(`^(deploy|job)-([0-9]{1,18})\.log$`)
	bindKeyRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	bindHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	mirrorRe   = regexp.MustCompile(`^([A-Za-z0-9_-]+)\.git$`)
)

const (
	// A log without a database row is removed once it is this old, so a log
	// that was just created for a row not committed yet is never hit.
	orphanLogAge = time.Hour
	// Logs written to in the last minutes are still open; leave them be.
	activeLogAge = 5 * time.Minute
)

// ---------------------------------------------------------------- logs

// cleanLogs removes old and orphan deployment and job logs and cuts huge ones.
// The IDs that exist and the live deployments are read first; if either read
// fails, no log is removed.
func (c *Cleaner) cleanLogs(ctx context.Context, rep *Report) error {
	deployments, err := c.idSet(ctx, "SELECT id FROM deployments")
	if err != nil {
		return fmt.Errorf("read deployments (no logs removed): %w", err)
	}
	runs, err := c.idSet(ctx, "SELECT id FROM job_runs")
	if err != nil {
		return fmt.Errorf("read job runs (no logs removed): %w", err)
	}
	live, err := c.idSet(ctx, "SELECT live_deployment_id FROM environments WHERE live_deployment_id != 0")
	if err != nil {
		return fmt.Errorf("read live deployments (no logs removed): %w", err)
	}

	root, err := openRoot(c.logDir)
	if root == nil || err != nil {
		return err
	}
	defer root.Close()
	list, err := readDir(root, ".")
	if err != nil {
		return err
	}
	now := c.now()
	var errs []error
	for _, e := range list {
		m := logNameRe.FindStringSubmatch(e.Name())
		if m == nil || !validName(e.Name()) {
			continue
		}
		id, _ := strconv.ParseInt(m[2], 10, 64)
		info, err := root.Lstat(e.Name())
		if err != nil {
			continue
		}
		exists := deployments
		if m[1] == "job" {
			exists = runs
		}
		switch {
		case isSymlink(info):
			// Not something Shiplet writes. Remove the link, never its target.
			if err := root.Remove(e.Name()); err != nil {
				errs = append(errs, err)
			} else {
				rep.Logs++
			}
		case !info.Mode().IsRegular():
		case !exists[id] && olderThan(info, now, orphanLogAge),
			m[1] == "job" && olderThan(info, now, c.LogAge),
			m[1] == "deploy" && !live[id] && olderThan(info, now, c.LogAge):
			if err := root.Remove(e.Name()); err != nil {
				errs = append(errs, err)
			} else {
				rep.Logs++
				rep.LogBytes += info.Size()
			}
		case info.Size() > c.MaxLogBytes && olderThan(info, now, activeLogAge):
			cut, err := c.cutLog(root, e.Name(), info, now)
			if err != nil {
				errs = append(errs, err)
			} else if cut {
				rep.LogsCut++
			}
		}
	}
	return errors.Join(errs...)
}

func (c *Cleaner) idSet(ctx context.Context, query string) (map[int64]bool, error) {
	rows, err := c.st.DB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = true
	}
	return set, rows.Err()
}

// cutLog keeps the end of an oversized log, with a note above it. The file is
// changed in place: the writer, if any, has it open in append mode and just
// carries on at the new end.
func (c *Cleaner) cutLog(root *os.Root, name string, lstat fs.FileInfo, now time.Time) (bool, error) {
	f, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	// The name must still be the regular file we looked at.
	if !st.Mode().IsRegular() || !os.SameFile(st, lstat) || st.Size() <= c.MaxLogBytes {
		return false, nil
	}
	tail := make([]byte, c.KeepLogBytes)
	n, err := f.ReadAt(tail, st.Size()-c.KeepLogBytes)
	if err != nil && n != len(tail) {
		return false, err
	}
	tail = tail[:n]
	if i := strings.IndexByte(string(tail), '\n'); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:] // start on a whole line
	}
	note := fmt.Sprintf("[Shiplet shortened this log on %s: it was larger than %s, so only the last part is kept]\n",
		now.UTC().Format("2006-01-02"), humanBytes(c.MaxLogBytes))
	if err := f.Truncate(0); err != nil {
		return false, err
	}
	if _, err := f.WriteAt(append([]byte(note), tail...), 0); err != nil {
		return false, err
	}
	return true, nil
}

// ---------------------------------------------------------------- binds

// cleanBinds removes binds/<env key>/<hash> folders that no container mounts
// and that the live deployments do not use. A deploy that is between copying
// its files and starting containers would look unused, so nothing is removed
// while a deployment is in progress.
func (c *Cleaner) cleanBinds(ctx context.Context, rep *Report) error {
	busy, err := c.activeDeployments(ctx)
	if err != nil {
		return fmt.Errorf("check deployments (nothing removed): %w", err)
	}
	if len(busy) > 0 {
		rep.Skipped = append(rep.Skipped, "bind folders (a deployment is running)")
		return nil
	}
	live, err := c.liveComposeText(ctx)
	if err != nil {
		return fmt.Errorf("read live Compose files (nothing removed): %w", err)
	}
	facts, err := c.containerFacts(ctx)
	if err != nil {
		return fmt.Errorf("list containers (nothing removed): %w", err)
	}

	bindsDir := filepath.Join(c.workDir, "binds")
	root, err := openRoot(bindsDir)
	if root == nil || err != nil {
		return err
	}
	defer root.Close()
	keys, err := readDir(root, ".")
	if err != nil {
		return err
	}
	now := c.now()
	var errs []error
	for _, k := range keys {
		key := k.Name()
		if !bindKeyRe.MatchString(key) {
			continue
		}
		if info, err := root.Lstat(key); err != nil || !info.IsDir() { // IsDir is false for symlinks
			continue
		}
		hashes, err := readDir(root, key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		left := 0
		for _, h := range hashes {
			rel := path.Join(key, h.Name())
			info, err := root.Lstat(rel)
			if err != nil || !info.IsDir() {
				left++
				continue
			}
			abs := filepath.Join(bindsDir, key, h.Name())
			unused := (bindHashRe.MatchString(h.Name()) && !strings.Contains(live, abs) && !mounted(facts.mounts, abs)) ||
				strings.HasPrefix(h.Name(), ".tmp-")
			if !unused || !olderThan(info, now, c.FileAge) {
				left++
				continue
			}
			if err := root.RemoveAll(rel); err != nil {
				errs = append(errs, err)
				left++
				continue
			}
			rep.Binds++
		}
		if left == 0 {
			root.Remove(key) // empty folder; fails harmlessly if not
		}
	}
	return errors.Join(errs...)
}

// mounted reports whether any container mounts abs or something inside it.
func mounted(sources []string, abs string) bool {
	for _, s := range sources {
		if s == abs || strings.HasPrefix(s, abs+"/") {
			return true
		}
	}
	return false
}

// liveComposeText joins the rendered Compose files of all live deployments.
func (c *Cleaner) liveComposeText(ctx context.Context) (string, error) {
	rows, err := c.st.DB().QueryContext(ctx, `SELECT d.id, d.compose_sealed FROM deployments d
		JOIN environments e ON e.live_deployment_id = d.id`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id int64
		var sealed []byte
		if err := rows.Scan(&id, &sealed); err != nil {
			return "", err
		}
		if len(sealed) == 0 {
			return "", fmt.Errorf("live deployment %d has no stored Compose file", id)
		}
		if c.secrets == nil {
			return "", errors.New("no key to open Compose files")
		}
		plain, err := c.secrets.Open(sealed)
		if err != nil {
			return "", fmt.Errorf("open Compose file of deployment %d: %w", id, err)
		}
		b.Write(plain)
		b.WriteByte('\n')
	}
	return b.String(), rows.Err()
}

// activeDeployments returns the IDs of deployments that have started working
// (fetching, building, releasing, rolling out). Queued ones use no files.
func (c *Cleaner) activeDeployments(ctx context.Context) (map[int64]bool, error) {
	return c.idSet(ctx, "SELECT id FROM deployments WHERE status IN ('fetching', 'building', 'releasing', 'rolling_out')")
}

// ---------------------------------------------------------------- tmp, checkouts

// cleanLeftovers removes entries of tmp and checkouts older than a day that
// no running deployment uses. Checkouts are named after their deployment ID.
func (c *Cleaner) cleanLeftovers(ctx context.Context, rep *Report) error {
	busy, err := c.activeDeployments(ctx)
	if err != nil {
		return fmt.Errorf("check deployments (nothing removed): %w", err)
	}
	var errs []error
	for _, dir := range []string{"tmp", "checkouts"} {
		n, err := c.removeOld(filepath.Join(c.workDir, dir), func(name string) bool {
			id, err := strconv.ParseInt(name, 10, 64)
			return dir != "checkouts" || err != nil || !busy[id]
		})
		rep.Leftovers += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeOld removes direct children of dir older than FileAge when allow says
// so. Symlinks are removed as links.
func (c *Cleaner) removeOld(dir string, allow func(name string) bool) (int, error) {
	root, err := openRoot(dir)
	if root == nil || err != nil {
		return 0, err
	}
	defer root.Close()
	list, err := readDir(root, ".")
	if err != nil {
		return 0, err
	}
	now := c.now()
	var errs []error
	n := 0
	for _, e := range list {
		name := e.Name()
		if !validName(name) || !allow(name) {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !olderThan(info, now, c.FileAge) {
			continue
		}
		var rerr error
		if isSymlink(info) {
			rerr = root.Remove(name)
		} else {
			rerr = root.RemoveAll(name)
		}
		if rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// ---------------------------------------------------------------- mirrors

// cleanMirrors removes bare mirrors of repos that no project uses and that
// nobody fetched for MirrorAge.
func (c *Cleaner) cleanMirrors(ctx context.Context, rep *Report) error {
	projects, err := c.st.ListProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects (nothing removed): %w", err)
	}
	used := map[string]bool{}
	for _, p := range projects {
		used[strconv.FormatInt(p.RepoID, 10)] = true
	}
	root, err := openRoot(filepath.Join(c.workDir, "mirrors"))
	if root == nil || err != nil {
		return err
	}
	defer root.Close()
	list, err := readDir(root, ".")
	if err != nil {
		return err
	}
	now := c.now()
	var errs []error
	for _, e := range list {
		m := mirrorRe.FindStringSubmatch(e.Name())
		if m == nil || used[m[1]] {
			continue
		}
		info, err := root.Lstat(e.Name())
		if err != nil || !info.IsDir() { // a symlink is not a mirror
			continue
		}
		// A fetch rewrites FETCH_HEAD but may not change the folder's own time.
		last := info.ModTime()
		if fh, err := root.Lstat(path.Join(e.Name(), "FETCH_HEAD")); err == nil && fh.ModTime().After(last) {
			last = fh.ModTime()
		}
		if last.After(now.Add(-c.MirrorAge)) {
			continue
		}
		if c.git != nil {
			err = c.git.Forget(m[1]) // takes the same lock a fetch does
		} else {
			err = root.RemoveAll(e.Name())
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rep.Mirrors++
	}
	return errors.Join(errs...)
}
