package worker

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// reverseSealer is a stand-in that is easy to undo and never leaves the
// plaintext in the output.
type reverseSealer struct{}

func (reverseSealer) Seal(p []byte) ([]byte, error) {
	out := []byte("age-encryption.org/v1\n")
	for i := len(p) - 1; i >= 0; i-- {
		out = append(out, p[i]^0x55)
	}
	return out, nil
}

func TestSealedEnvFilesNeverHoldValues(t *testing.T) {
	fsys := fstest.MapFS{
		".env":                      {Data: []byte("TOKEN=s3cr3t-value\nEMPTY=")},
		".env.example":              {Data: []byte("TOKEN=placeholder-value")},
		"apps/web/.env.development": {Data: []byte("WEB=web-secret")},
	}
	files, err := sealedEnvFiles(fsys, reverseSealer{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(files)
	for _, leak := range []string{"s3cr3t-value", "placeholder-value", "web-secret"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("report holds %q", leak)
		}
	}
	if len(files) != 3 {
		t.Fatalf("%d files: %s", len(files), raw)
	}
	by := map[string]core.EnvFile{}
	for _, f := range files {
		by[f.Path] = f
	}
	if v := by[".env"].Vars; len(v) != 2 || v[0].Key != "TOKEN" || v[0].Sealed == "" || v[1].Key != "EMPTY" || v[1].Sealed == "" {
		t.Errorf(".env vars: %+v", v)
	}
	if v := by[".env"].Vars; v[0].Empty || !v[1].Empty {
		t.Errorf("empty flags: TOKEN %v, EMPTY %v", v[0].Empty, v[1].Empty)
	}
	if v := by[".env.example"].Vars; v[0].Empty {
		t.Error("example values are placeholders and are never flagged")
	}
	ct, err := base64.StdEncoding.DecodeString(by[".env"].Vars[0].Sealed)
	if err != nil || !strings.HasPrefix(string(ct), "age-encryption.org/v1\n") {
		t.Errorf("sealed value: %v %q", err, ct)
	}
	if v := by[".env.example"].Vars; len(v) != 1 || v[0].Key != "TOKEN" || v[0].Sealed != "" {
		t.Errorf("example vars: %+v", v)
	}
	if f := by["apps/web/.env.development"]; f.Kind != core.EnvFileDev || f.Dir != "apps/web" {
		t.Errorf("web file: %+v", f)
	}
}

func TestScanDirLeavesEnvFilesOutWithoutSealer(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, ".env", "A=1")
	report, err := ScanDir(t.Context(), dir, "abc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.EnvFiles) != 0 {
		t.Errorf("env files without a sealer: %+v", report.EnvFiles)
	}
	report, err = ScanDir(t.Context(), dir, "abc", reverseSealer{})
	if err != nil || len(report.EnvFiles) != 1 {
		t.Fatalf("env files with a sealer: %+v, %v", report, err)
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
