package ops

import (
	"archive/tar"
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
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/sc0rp10n-py/shiplet/internal/config"
)

// A backup is a tar.gz with exactly these entries. It holds the secrets of
// the server, so it must be kept as carefully as the private key itself.
const (
	manifestName = "manifest.json"
	dbName       = "shiplet.db"
	privName     = "private.key"
	pubName      = "public.key"
	policyName   = "policy.yml"

	manifestApp    = "shiplet"
	manifestFormat = 1
)

// maxSize is the most each entry may hold, enforced on restore.
var maxSize = map[string]int64{
	manifestName: 1 << 20,
	dbName:       16 << 30,
	privName:     64 << 10,
	pubName:      64 << 10,
	policyName:   1 << 20,
}

// manifest describes the archive. The hashes only catch damage and mix-ups;
// anyone who can edit the archive can edit the manifest as well.
type manifest struct {
	App       string                `json:"app"`
	Format    int                   `json:"format"`
	Version   string                `json:"version"`
	CreatedAt time.Time             `json:"createdAt"`
	Files     map[string]fileRecord `json:"files"`
}

type fileRecord struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Backup writes a tar.gz with a consistent copy of the database (taken with
// VACUUM INTO while the worker keeps running), both keys, policy.yml when it
// exists, and a manifest. It does not include app volumes.
func Backup(ctx context.Context, cfg config.Config, w io.Writer) error {
	tmp := filepath.Join(cfg.WorkDir(), "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	dir, err := os.MkdirTemp(tmp, "backup-")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer os.RemoveAll(dir)

	dbCopy := filepath.Join(dir, dbName)
	if err := copyDatabase(ctx, cfg.Database(), dbCopy); err != nil {
		return fmt.Errorf("backup: database: %w", err)
	}
	small := map[string][]byte{}
	for name, path := range map[string]string{privName: cfg.PrivateKey(), pubName: cfg.PublicKey()} {
		if small[name], err = readSmall(path, maxSize[name]); err != nil {
			return fmt.Errorf("backup: %s: %w", name, err)
		}
	}
	if data, err := readSmall(cfg.PolicyFile(), maxSize[policyName]); err == nil {
		small[policyName] = data
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("backup: %s: %w", policyName, err)
	}

	m := manifest{App: manifestApp, Format: manifestFormat, Version: Version,
		CreatedAt: time.Now().UTC().Truncate(time.Second), Files: map[string]fileRecord{}}
	for name, data := range small {
		sum := sha256.Sum256(data)
		m.Files[name] = fileRecord{Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	}
	if m.Files[dbName], err = hashFile(dbCopy); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	put := func(name string, size int64, src io.Reader) error {
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: m.CreatedAt, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		n, err := io.Copy(tw, src)
		if err == nil && n != size {
			err = fmt.Errorf("%s changed while it was being saved", name)
		}
		return err
	}
	if err := put(manifestName, int64(len(body)), strings.NewReader(string(body))); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	dbFile, err := os.Open(dbCopy)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer dbFile.Close()
	if err := put(dbName, m.Files[dbName].Size, dbFile); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	for _, name := range []string{privName, pubName, policyName} {
		if data, ok := small[name]; ok {
			if err := put(name, int64(len(data)), strings.NewReader(string(data))); err != nil {
				return fmt.Errorf("backup: %w", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return ctx.Err()
}

// copyDatabase makes a consistent copy of a live database. It refuses to
// create an empty one when the source is missing.
func copyDatabase(ctx context.Context, src, dst string) error {
	if strings.ContainsAny(src, "?#") {
		return fmt.Errorf("bad database path %q", src)
	}
	if _, err := os.Stat(src); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", src+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return err
	}
	return nil
}

// readSmall reads a regular file of at most limit bytes.
func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

func hashFile(path string) (fileRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return fileRecord{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return fileRecord{}, err
	}
	return fileRecord{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}
