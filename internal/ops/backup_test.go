package ops

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// shortDir returns a short temp folder: unix socket paths are limited to
// about 100 bytes, and t.TempDir() can be longer than that.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	root := shortDir(t)
	cfg := config.Config{DataDir: filepath.Join(root, "data"), ConfigDir: filepath.Join(root, "etc")}
	for _, d := range []string{filepath.Dir(cfg.Database()), cfg.ConfigDir, cfg.LogDir(), cfg.WorkDir(), filepath.Join(cfg.Shared(), "run")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

// seed creates keys, a policy file and a database with one setting.
func seed(t *testing.T, cfg config.Config, marker string) {
	t.Helper()
	if err := secrets.GenerateKeys(cfg.PrivateKey(), cfg.PublicKey()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.PolicyFile(), []byte("policy: "+marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), cfg.Database())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting(context.Background(), "marker", []byte(marker)); err != nil {
		t.Fatal(err)
	}
}

func marker(t *testing.T, cfg config.Config) string {
	t.Helper()
	st, err := store.Open(context.Background(), cfg.Database())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v, err := st.GetSetting(context.Background(), "marker")
	if err != nil {
		t.Fatal(err)
	}
	return string(v)
}

func makeBackup(t *testing.T, cfg config.Config) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := Backup(context.Background(), cfg, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// snapshot hashes every file below the folders, to prove nothing changed.
func snapshot(t *testing.T, cfg config.Config) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, root := range []string{cfg.DataDir, cfg.ConfigDir} {
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() && !strings.Contains(p, "/run/") {
				b, _ := os.ReadFile(p)
				sum := sha256.Sum256(b)
				out[p] = hex.EncodeToString(sum[:])
			}
			return nil
		})
	}
	return out
}

func quietNotice(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := Notice
	Notice = &buf
	t.Cleanup(func() { Notice = old })
	return &buf
}

func TestBackupRestoreRoundTrip(t *testing.T) {
	notice := quietNotice(t)
	cfg := testConfig(t)
	seed(t, cfg, "one")
	oldPriv, oldPub := readFile(t, cfg.PrivateKey()), readFile(t, cfg.PublicKey())

	// The backup is taken while the database is open, like in the worker.
	live, err := store.Open(context.Background(), cfg.Database())
	if err != nil {
		t.Fatal(err)
	}
	archive := makeBackup(t, cfg)
	live.Close()

	// The state moves on after the backup: new keys, new data, WAL leftovers.
	os.Remove(cfg.PrivateKey())
	os.Remove(cfg.PublicKey())
	if err := secrets.GenerateKeys(cfg.PrivateKey(), cfg.PublicKey()); err != nil {
		t.Fatal(err)
	}
	newPriv := readFile(t, cfg.PrivateKey())
	st, _ := store.Open(context.Background(), cfg.Database())
	st.SetSetting(context.Background(), "marker", []byte("two"))
	st.Close()
	db := cfg.Database()
	os.WriteFile(db+"-wal", []byte("old wal"), 0o660)
	os.WriteFile(db+"-shm", []byte("old shm"), 0o660)
	os.Remove(cfg.PolicyFile())

	if err := Restore(context.Background(), cfg, bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if got := marker(t, cfg); got != "one" {
		t.Fatalf("marker = %q", got)
	}
	if readFile(t, cfg.PrivateKey()) != oldPriv || readFile(t, cfg.PublicKey()) != oldPub {
		t.Fatal("keys were not restored")
	}
	if readFile(t, cfg.PolicyFile()) != "policy: one\n" {
		t.Fatal("policy.yml was not restored")
	}
	// The WAL and SHM files of the old database are gone (Open above creates
	// fresh ones for the new database, so check before it ran: content).
	if b, err := os.ReadFile(db + "-wal"); err == nil && string(b) == "old wal" {
		t.Fatal("old WAL file is still next to the new database")
	}
	if b, err := os.ReadFile(db + "-shm"); err == nil && string(b) == "old shm" {
		t.Fatal("old SHM file is still next to the new database")
	}

	// Modes and the pre-restore folder.
	for path, want := range map[string]os.FileMode{cfg.Database(): 0o660, cfg.PrivateKey(): 0o600, cfg.PublicKey(): 0o644} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", path, fi, err)
		}
	}
	if fi, _ := os.Stat(filepath.Dir(cfg.Database())); fi.Mode().Perm() != 0o770 || (os.Geteuid() == 0 && fi.Mode()&os.ModeSetgid == 0) {
		t.Fatalf("db folder mode = %v", fi.Mode())
	}
	matches, _ := filepath.Glob(filepath.Join(cfg.DataDir, "pre-restore-*"))
	if len(matches) != 1 {
		t.Fatalf("pre-restore folders: %v", matches)
	}
	if readFile(t, filepath.Join(matches[0], "private.key")) != newPriv {
		t.Fatal("old private key is not in the pre-restore folder")
	}
	if readFile(t, filepath.Join(matches[0], "db", "shiplet.db-wal")) != "old wal" {
		t.Fatal("old WAL file was not moved aside")
	}
	if fi, _ := os.Stat(matches[0]); fi.Mode().Perm() != 0o700 {
		t.Fatalf("pre-restore mode = %v", fi.Mode().Perm())
	}
	if !strings.Contains(notice.String(), "Redeploy") {
		t.Fatalf("notice = %q", notice)
	}
	if left, _ := filepath.Glob(filepath.Join(cfg.ConfigDir, ".restore-*")); len(left) > 0 {
		t.Fatalf("staged files left: %v", left)
	}
}

func TestBackupWithoutPolicyAndRestoreKeepsCurrentPolicy(t *testing.T) {
	quietNotice(t)
	cfg := testConfig(t)
	seed(t, cfg, "one")
	os.Remove(cfg.PolicyFile())
	archive := makeBackup(t, cfg)
	os.WriteFile(cfg.PolicyFile(), []byte("local policy\n"), 0o644)
	if err := Restore(context.Background(), cfg, bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if readFile(t, cfg.PolicyFile()) != "local policy\n" {
		t.Fatal("restore replaced a policy.yml that the backup does not have")
	}
}

func TestBackupContents(t *testing.T) {
	cfg := testConfig(t)
	seed(t, cfg, "one")
	files := unpack(t, makeBackup(t, cfg))
	for _, name := range []string{manifestName, dbName, privName, pubName, policyName} {
		if _, ok := files[name]; !ok {
			t.Fatalf("%s missing", name)
		}
	}
	var m manifest
	if err := json.Unmarshal(files[manifestName], &m); err != nil || m.App != "shiplet" || m.Version == "" || m.CreatedAt.IsZero() {
		t.Fatalf("manifest = %+v %v", m, err)
	}
	if left, _ := filepath.Glob(filepath.Join(cfg.WorkDir(), "tmp", "backup-*")); len(left) > 0 {
		t.Fatalf("temp copy left behind: %v", left)
	}
}

func TestBackupMissingDatabaseDoesNotCreateOne(t *testing.T) {
	cfg := testConfig(t)
	if err := secrets.GenerateKeys(cfg.PrivateKey(), cfg.PublicKey()); err != nil {
		t.Fatal(err)
	}
	if err := Backup(context.Background(), cfg, io.Discard); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(cfg.Database()); err == nil {
		t.Fatal("a database was created")
	}
}

// ---------------------------------------------------------------- tampering

func unpack(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name], _ = io.ReadAll(tr)
	}
}

type entry struct {
	name string
	data []byte
	typ  byte
	size int64 // header size; 0 means len(data)
}

// pack builds an archive from entries, in the given order.
func pack(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		size := e.size
		if size == 0 {
			size = int64(len(e.data))
		}
		h := &tar.Header{Name: e.name, Mode: 0o600, Size: size, Typeflag: typ, ModTime: time.Now()}
		if typ == tar.TypeSymlink || typ == tar.TypeLink {
			h.Linkname, h.Size = "/etc/passwd", 0
		}
		if typ == tar.TypeDir {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
			if pad := h.Size - int64(len(e.data)); pad > 0 {
				tw.Write(make([]byte, pad))
			}
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// rebuild writes files with a manifest that matches them.
func rebuild(t *testing.T, files map[string][]byte, extra ...entry) []byte {
	t.Helper()
	m := manifest{App: "shiplet", Format: 1, Version: "test", CreatedAt: time.Now().UTC(), Files: map[string]fileRecord{}}
	var entries []entry
	for _, name := range []string{dbName, privName, pubName, policyName} {
		if data, ok := files[name]; ok {
			sum := sha256.Sum256(data)
			m.Files[name] = fileRecord{Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
			entries = append(entries, entry{name: name, data: data})
		}
	}
	body, _ := json.Marshal(m)
	entries = append([]entry{{name: manifestName, data: body}}, entries...)
	return pack(t, append(entries, extra...))
}

func TestRestoreRefusesBadArchives(t *testing.T) {
	quietNotice(t)
	cfg := testConfig(t)
	seed(t, cfg, "one")
	good := unpack(t, makeBackup(t, cfg))
	otherCfg := testConfig(t)
	seed(t, otherCfg, "other")
	other := unpack(t, makeBackup(t, otherCfg))

	with := func(name string, data []byte) map[string][]byte {
		m := map[string][]byte{}
		for k, v := range good {
			m[k] = v
		}
		if data == nil {
			delete(m, name)
		} else {
			m[name] = data
		}
		return m
	}
	garbageDB := append([]byte("this is not a database "), bytes.Repeat([]byte{7}, 5000)...)
	flipped := append([]byte(nil), good[dbName]...)
	flipped[len(flipped)/2] ^= 0xff
	valid := rebuild(t, good)
	m := unpack(t, valid)[manifestName]

	cases := map[string][]byte{
		"extra entry":        rebuild(t, good, entry{name: "evil.sh", data: []byte("x")}),
		"dotted name":        pack(t, []entry{{name: "./" + dbName, data: good[dbName]}}),
		"traversal":          rebuild(t, good, entry{name: "../../etc/cron.d/x", data: []byte("x")}),
		"absolute":           rebuild(t, good, entry{name: "/etc/shiplet/private.key", data: []byte("x")}),
		"symlink":            pack(t, []entry{{name: manifestName, data: m}, {name: privName, typ: tar.TypeSymlink}}),
		"hardlink":           pack(t, []entry{{name: manifestName, data: m}, {name: privName, typ: tar.TypeLink}}),
		"directory":          rebuild(t, good, entry{name: "sub/", typ: tar.TypeDir}),
		"duplicate":          rebuild(t, good, entry{name: privName, data: good[privName]}),
		"oversize header":    rebuild(t, with(policyName, nil), entry{name: policyName, data: []byte("x"), size: 2 << 20}),
		"truncated database": rebuild(t, with(dbName, good[dbName][:len(good[dbName])/2])),
		"no manifest":        pack(t, []entry{{name: dbName, data: good[dbName]}, {name: privName, data: good[privName]}, {name: pubName, data: good[pubName]}}),
		"no private key":     rebuild(t, with(privName, nil)),
		"no database":        rebuild(t, with(dbName, nil)),
		"hash mismatch": pack(t, []entry{{name: manifestName, data: m}, {name: dbName, data: flipped},
			{name: privName, data: good[privName]}, {name: pubName, data: good[pubName]}, {name: policyName, data: good[policyName]}}),
		"damaged database":  rebuild(t, with(dbName, garbageDB)),
		"foreign keys":      rebuild(t, with(pubName, other[pubName])),
		"garbage key":       rebuild(t, with(privName, []byte("nonsense\n"))),
		"wrong app":         pack(t, []entry{{name: manifestName, data: []byte(`{"app":"other","format":1,"createdAt":"2026-01-01T00:00:00Z","files":{}}`)}, {name: dbName, data: good[dbName]}, {name: privName, data: good[privName]}, {name: pubName, data: good[pubName]}}),
		"unknown field":     pack(t, []entry{{name: manifestName, data: []byte(`{"app":"shiplet","format":1,"createdAt":"2026-01-01T00:00:00Z","files":{},"x":1}`)}}),
		"truncated gzip":    valid[:len(valid)/2],
		"not gzip":          []byte("hello"),
		"empty":             nil,
		"policy not listed": rebuildWithoutPolicyInManifest(t, good),
	}
	before := snapshot(t, cfg)
	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			err := Restore(context.Background(), cfg, bytes.NewReader(archive))
			if err == nil {
				t.Fatal("expected an error")
			}
			t.Logf("refused: %v", err)
			if after := snapshot(t, cfg); !equalMaps(before, after) {
				t.Fatalf("files changed after a refused restore: %v", err)
			}
			if m, _ := filepath.Glob(filepath.Join(cfg.DataDir, "pre-restore-*")); len(m) > 0 {
				t.Fatalf("pre-restore folder created: %v", m)
			}
			for _, dir := range []string{cfg.ConfigDir, filepath.Dir(cfg.Database())} {
				if left, _ := filepath.Glob(filepath.Join(dir, ".restore-*")); len(left) > 0 {
					t.Fatalf("staged files left: %v", left)
				}
			}
		})
	}
	// The same helpers produce a good archive.
	if err := Restore(context.Background(), cfg, bytes.NewReader(valid)); err != nil {
		t.Fatalf("valid archive refused: %v", err)
	}
}

// rebuildWithoutPolicyInManifest lists the policy file in the archive but not in the manifest.
func rebuildWithoutPolicyInManifest(t *testing.T, good map[string][]byte) []byte {
	t.Helper()
	noPolicy := map[string][]byte{}
	for k, v := range good {
		if k != policyName && k != manifestName {
			noPolicy[k] = v
		}
	}
	return rebuild(t, noPolicy, entry{name: policyName, data: good[policyName]})
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRestoreRefusesWhileWorkerRuns(t *testing.T) {
	quietNotice(t)
	cfg := testConfig(t)
	seed(t, cfg, "one")
	archive := makeBackup(t, cfg)

	l, err := net.Listen("unix", worker.SocketPath(cfg.Shared()))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	before := snapshot(t, cfg)
	err = Restore(context.Background(), cfg, bytes.NewReader(archive))
	if err == nil || !strings.Contains(err.Error(), "worker is running") {
		t.Fatalf("err = %v", err)
	}
	if !equalMaps(before, snapshot(t, cfg)) {
		t.Fatal("files changed")
	}

	// A stale socket file with nobody listening does not block a restore.
	l.Close()
	os.WriteFile(worker.SocketPath(cfg.Shared()), nil, 0o600)
	if err := Restore(context.Background(), cfg, bytes.NewReader(archive)); err != nil {
		t.Fatalf("stale socket blocked the restore: %v", err)
	}
}

func TestRestoreIntoEmptyServer(t *testing.T) {
	quietNotice(t)
	src := testConfig(t)
	seed(t, src, "fresh")
	archive := makeBackup(t, src)

	dst := testConfig(t) // nothing installed yet
	if err := Restore(context.Background(), dst, bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if marker(t, dst) != "fresh" {
		t.Fatal("database not restored")
	}
	if m, _ := filepath.Glob(filepath.Join(dst.DataDir, "pre-restore-*", "*")); len(m) != 0 {
		t.Fatalf("nothing existed, but the pre-restore folder has %v", m)
	}
}
