package ops

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// Notice receives the message printed after a restore.
var Notice io.Writer = os.Stderr

// Restore replaces the database and keys with the contents of a backup.
//
// It checks the whole archive first: only the expected entry names, plain
// files only, sizes within limits, a manifest that matches every file, a
// database that passes integrity_check, and keys that belong together.
// Nothing is changed until all of that has passed. Then the current state
// moves to <DATA_DIR>/pre-restore-<time> and the new files are installed
// with the owners and modes the processes expect.
//
// It must run as root with DATA_DIR and CONFIG_DIR mounted, while the worker
// is stopped.
func Restore(ctx context.Context, cfg config.Config, r io.Reader) error {
	if err := refuseIfWorkerRuns(cfg); err != nil {
		return err
	}
	dbDir := filepath.Dir(cfg.Database())
	if err := os.MkdirAll(dbDir, 0o770); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := os.MkdirAll(cfg.ConfigDir, 0o755); err != nil {
		return fmt.Errorf("restore: %w", err)
	}

	// Files are staged next to their final place, so installing is a rename.
	stamp := time.Now().UTC().Format("20060102-150405")
	targets := map[string]string{
		dbName: cfg.Database(), privName: cfg.PrivateKey(), pubName: cfg.PublicKey(), policyName: cfg.PolicyFile(),
	}
	st := &staging{targets: targets, stamp: stamp}
	defer st.cleanup()
	if err := st.read(ctx, r); err != nil {
		return fmt.Errorf("restore: the archive is not usable, nothing was changed: %w", err)
	}
	m, err := st.validate(ctx)
	if err != nil {
		return fmt.Errorf("restore: the archive is not usable, nothing was changed: %w", err)
	}

	backupDir, err := install(ctx, cfg, st)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	fmt.Fprintf(Notice, `Restored the backup made on %s (Shiplet %s).

The state from before is in %s. It holds the old keys; delete it when you no longer need it.
Apps that were running keep running. Redeploy each project (or make a small change and push)
to bring them in line with the restored settings.
`, m.CreatedAt.Format(time.RFC3339), m.Version, backupDir)
	return nil
}

// refuseIfWorkerRuns checks the worker's socket. A stale socket file with
// nobody behind it does not count.
func refuseIfWorkerRuns(cfg config.Config) error {
	sock := worker.SocketPath(cfg.Shared())
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return nil
	}
	c.Close()
	return errors.New("restore: the worker is running. Stop Shiplet first (make down), then restore")
}

// ---------------------------------------------------------------- reading

// staging holds the files of an archive while they are checked.
type staging struct {
	targets map[string]string // entry name -> final path
	stamp   string
	paths   map[string]string // entry name -> staged path
	sums    map[string]fileRecord
}

func (s *staging) stagedPath(name string) string {
	return filepath.Join(filepath.Dir(s.targets[name]), ".restore-"+s.stamp+"-"+name)
}

// cleanup removes staged files that were not installed.
func (s *staging) cleanup() {
	for _, p := range s.paths {
		os.Remove(p)
	}
}

// read unpacks the archive into staged files. It accepts only the known
// names, once each, as regular files within the size limits.
func (s *staging) read(ctx context.Context, r io.Reader) error {
	s.paths, s.sums = map[string]string{}, map[string]fileRecord{}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a gzip file: %w", err)
	}
	defer gz.Close()
	gz.Multistream(false)
	tr := tar.NewReader(gz)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("damaged archive: %w", err)
		}
		limit, known := maxSize[hdr.Name]
		switch {
		case !known:
			return fmt.Errorf("unexpected entry %q", hdr.Name)
		case hdr.Typeflag != tar.TypeReg:
			return fmt.Errorf("entry %q is not a plain file", hdr.Name)
		case s.paths[hdr.Name] != "":
			return fmt.Errorf("entry %q appears twice", hdr.Name)
		case hdr.Size < 0 || hdr.Size > limit:
			return fmt.Errorf("entry %q is larger than allowed (%d bytes)", hdr.Name, limit)
		}
		if err := s.stage(hdr.Name, tr, hdr.Size); err != nil {
			return err
		}
	}
	// What follows the tar data must be padding only; reading it also makes
	// gzip verify its checksum.
	rest, err := io.ReadAll(io.LimitReader(gz, 1<<20))
	if err != nil {
		return fmt.Errorf("damaged archive: %w", err)
	}
	if len(bytes.Trim(rest, "\x00")) != 0 {
		return errors.New("unexpected data after the archive")
	}
	return nil
}

func (s *staging) stage(name string, src io.Reader, size int64) error {
	path := s.stagedPath(name)
	// O_EXCL: never write through something that is already there.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	s.paths[name] = path
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return fmt.Errorf("entry %q: %w", name, err)
	}
	s.sums[name] = fileRecord{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	return nil
}

// ---------------------------------------------------------------- checking

// validate checks everything about the staged files and returns the manifest.
func (s *staging) validate(ctx context.Context) (manifest, error) {
	var m manifest
	for _, name := range []string{manifestName, dbName, privName, pubName} {
		if s.paths[name] == "" {
			return m, fmt.Errorf("%s is missing", name)
		}
	}
	raw, err := os.ReadFile(s.paths[manifestName])
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("bad manifest: %w", err)
	}
	if m.App != manifestApp || m.Format != manifestFormat || m.CreatedAt.IsZero() {
		return m, errors.New("the manifest is not from a Shiplet backup of this format")
	}
	for name := range m.Files {
		if name == manifestName || maxSize[name] == 0 {
			return m, fmt.Errorf("the manifest lists an unknown file %q", name)
		}
	}
	for name := range s.paths {
		if name == manifestName {
			continue
		}
		want, ok := m.Files[name]
		if !ok {
			return m, fmt.Errorf("%s is not listed in the manifest", name)
		}
		if got := s.sums[name]; got != want {
			return m, fmt.Errorf("%s does not match the manifest (damaged or edited)", name)
		}
	}
	for name := range m.Files {
		if s.paths[name] == "" {
			return m, fmt.Errorf("%s is listed in the manifest but missing", name)
		}
	}
	if err := checkKeys(s.paths[privName], s.paths[pubName]); err != nil {
		return m, err
	}
	if err := checkDatabase(ctx, s.paths[dbName]); err != nil {
		return m, err
	}
	return m, nil
}

// checkKeys makes sure the two keys belong together: what the public key
// seals, the private key opens.
func checkKeys(privPath, pubPath string) error {
	opener, err := secrets.LoadOpener(privPath)
	if err != nil {
		return fmt.Errorf("private key: %w", err)
	}
	sealer, err := secrets.LoadSealer(pubPath)
	if err != nil {
		return fmt.Errorf("public key: %w", err)
	}
	probe := []byte("shiplet restore check")
	sealed, err := sealer.Seal(probe)
	if err != nil {
		return fmt.Errorf("public key: %w", err)
	}
	got, err := opener.Open(sealed)
	if err != nil || !bytes.Equal(got, probe) {
		return errors.New("the public key does not match the private key")
	}
	return nil
}

// checkDatabase opens the staged database read-only and runs SQLite's
// integrity check. immutable=1 keeps SQLite from creating WAL files next to it.
func checkDatabase(ctx context.Context, path string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("the database is damaged: %w", err)
	}
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			return err
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("the database is damaged: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("the database is damaged: %s", problems[0])
	}
	var n int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table'
		AND name IN ('settings', 'schema_migrations', 'projects', 'environments', 'tasks')`).Scan(&n)
	if err != nil || n != 5 {
		return errors.New("the database is not a Shiplet database")
	}
	return nil
}

// ---------------------------------------------------------------- installing

// move records a file that was moved aside, so a failure can put it back.
type move struct{ from, to string }

// install moves the current state aside and puts the staged files in place.
// On failure it puts the old state back as far as it can.
func install(ctx context.Context, cfg config.Config, s *staging) (backupDir string, err error) {
	backupDir = filepath.Join(cfg.DataDir, "pre-restore-"+s.stamp)
	for i := 2; ; i++ {
		if err = os.Mkdir(backupDir, 0o700); err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		backupDir = filepath.Join(cfg.DataDir, fmt.Sprintf("pre-restore-%s-%d", s.stamp, i))
	}

	var moved []move
	var installed []string
	defer func() {
		if err == nil {
			return
		}
		for _, p := range installed {
			os.Remove(p)
		}
		for i := len(moved) - 1; i >= 0; i-- {
			if rerr := moveFile(moved[i].to, moved[i].from); rerr != nil {
				err = fmt.Errorf("%w (and %s could not be put back from %s: %v)", err, moved[i].from, backupDir, rerr)
			}
		}
	}()

	aside := func(path, sub string) error {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		dst := filepath.Join(backupDir, sub)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		err := moveFile(path, dst)
		if err == nil {
			moved = append(moved, move{path, dst})
		}
		return err
	}
	// The old database goes with its WAL and SHM files, so none of them can
	// end up next to the new one.
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err = aside(cfg.Database()+suffix, filepath.Join("db", filepath.Base(cfg.Database())+suffix)); err != nil {
			return backupDir, err
		}
	}
	for _, name := range []string{privName, pubName} {
		if err = aside(s.targets[name], name); err != nil {
			return backupDir, err
		}
	}
	if s.paths[policyName] != "" {
		if err = aside(s.targets[policyName], policyName); err != nil {
			return backupDir, err
		}
	}
	if err = ctx.Err(); err != nil {
		return backupDir, err
	}

	// Owners and modes: web (group 7474) may use the db folder, nothing else.
	dbDir := filepath.Dir(cfg.Database())
	if err = setOwner(dbDir, 0, WebGID, 0o770|fs.ModeSetgid); err != nil {
		return backupDir, err
	}
	for _, f := range []struct {
		name string
		gid  int
		mode fs.FileMode
	}{
		{dbName, WebGID, 0o660},
		{privName, 0, 0o600},
		{pubName, 0, 0o644},
		{policyName, 0, 0o644},
	} {
		staged := s.paths[f.name]
		if staged == "" {
			continue
		}
		if err = setOwner(staged, 0, f.gid, f.mode); err != nil {
			return backupDir, err
		}
		if err = os.Rename(staged, s.targets[f.name]); err != nil {
			return backupDir, err
		}
		delete(s.paths, f.name) // no longer staged
		installed = append(installed, s.targets[f.name])
	}
	return backupDir, nil
}

// setOwner sets mode, and owner and group when running as root.
func setOwner(path string, uid, gid int, mode fs.FileMode) error {
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return os.Chmod(path, mode)
}

// moveFile renames, or copies and deletes when src and dst are on different
// file systems (DATA_DIR and CONFIG_DIR are separate mounts).
func moveFile(src, dst string) error {
	err := os.Rename(src, dst)
	var le *os.LinkError
	if !errors.As(err, &le) || !errors.Is(le.Err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Remove(src)
}
