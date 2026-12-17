package compose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestMaterialize(t *testing.T) {
	out := outsideDir(t)
	dir := repo(t, map[string]string{
		"compose.yml":    "services:\n  svc:\n    image: x\n    volumes:\n      - ./conf:/etc/conf:ro\n      - ./run.sh:/run.sh:ro\n      - ./state/db:/var/db\n",
		"conf/a.txt":     "a",
		"conf/sub/b.txt": "b",
		"run.sh":         "#!/bin/sh\n",
	})
	must(t, os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
	link(t, filepath.Join(out, "secret.txt"), filepath.Join(dir, "conf", "escape"))
	link(t, "a.txt", filepath.Join(dir, "conf", "inner"))
	in := baseInput(t, dir, workerSvc("svc"))
	res := renderOK(t, in)
	must(t, Materialize(res))

	for _, b := range res.Binds {
		st, err := os.Lstat(b.Dst)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(b.Dst) == "conf" {
			if !st.IsDir() {
				t.Fatal("conf is not a folder")
			}
			if got, _ := os.ReadFile(filepath.Join(b.Dst, "sub", "b.txt")); string(got) != "b" {
				t.Errorf("content %q", got)
			}
			// Symlinks are copied as symlinks, never followed.
			target, err := os.Readlink(filepath.Join(b.Dst, "escape"))
			if err != nil || target != filepath.Join(out, "secret.txt") {
				t.Errorf("escape link: %q %v", target, err)
			}
			if st, _ := os.Lstat(filepath.Join(b.Dst, "escape")); st.Mode()&os.ModeSymlink == 0 {
				t.Error("symlink was followed")
			}
			fi, _ := os.Stat(filepath.Join(b.Dst, "a.txt"))
			if fi.Mode().Perm() != 0o444 {
				t.Errorf("mode %v", fi.Mode())
			}
		} else {
			fi, err := os.Stat(b.Dst)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o555 {
				t.Errorf("run.sh mode %v, want executable and read-only", fi.Mode().Perm())
			}
		}
	}
	for _, d := range res.DataDirs {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			t.Errorf("data dir %s: %v", d, err)
		}
	}
	// Running again changes nothing and fails nothing.
	must(t, Materialize(res))
	// No temp folders are left behind.
	entries, _ := os.ReadDir(in.BindsDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("left over %s", e.Name())
		}
	}
}

func TestMaterializeRefusesChangedContent(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  svc:\n    image: x\n    volumes: ['./conf:/c:ro']\n",
		"conf/a.txt":  "a",
	})
	res := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	must(t, os.WriteFile(filepath.Join(dir, "conf", "a.txt"), []byte("tampered"), 0o644))
	if err := Materialize(res); err == nil {
		t.Fatal("content changed after render; copy must fail")
	}
	if _, err := os.Lstat(res.Binds[0].Dst); err == nil {
		t.Error("destination was created anyway")
	}
}

func TestMaterializeRefusesBadPaths(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src.txt")
	must(t, os.WriteFile(src, []byte("x"), 0o644))
	l := filepath.Join(base, "l")
	must(t, os.Symlink(src, l))
	good := strings.Repeat("a", 64)
	cases := map[string]core.RenderOutput{
		"not a hash dir":      {Binds: []core.BindCopy{{Src: src, Dst: filepath.Join(base, "binds", "notahash", "src.txt")}}},
		"relative":            {Binds: []core.BindCopy{{Src: "src.txt", Dst: filepath.Join(base, "binds", good, "src.txt")}}},
		"source is a symlink": {Binds: []core.BindCopy{{Src: l, Dst: filepath.Join(base, "binds", good, "l")}}},
		"data dir relative":   {DataDirs: []string{"data/x"}},
		"data dir dotdot":     {DataDirs: []string{base + "/data/../../x"}},
		"wrong hash":          {Binds: []core.BindCopy{{Src: src, Dst: filepath.Join(base, "binds", good, "src.txt")}}},
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Materialize(out); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
