package scan

import (
	"slices"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestClassifyEnvFile(t *testing.T) {
	cases := []struct {
		name string
		kind string
		rank int
		ok   bool
	}{
		{".env", core.EnvFileProd, 0, true},
		{".env.local", core.EnvFileProd, 1, true},
		{".env.production", core.EnvFileProd, 2, true},
		{".env.prod", core.EnvFileProd, 2, true},
		{".env.production.local", core.EnvFileProd, 3, true},
		{".env.prod.local", core.EnvFileProd, 3, true},
		{".env.development", core.EnvFileDev, 2, true},
		{".env.dev", core.EnvFileDev, 2, true},
		{".env.development.local", core.EnvFileDev, 3, true},
		{".env.dev.local", core.EnvFileDev, 3, true},
		{".env.test", core.EnvFileTest, 2, true},
		{".env.test.local", core.EnvFileTest, 3, true},
		{".env.example", core.EnvFileExample, 0, true},
		{".env.sample", core.EnvFileExample, 0, true},
		{".env.template", core.EnvFileExample, 0, true},
		{".env.staging", "", 0, false},
		{".env.", "", 0, false},
		{".envrc", "", 0, false},
		{"env", "", 0, false},
		{"app.env", "", 0, false},
		{".env.production.bak", "", 0, false},
		{".ENV", "", 0, false},
	}
	for _, c := range cases {
		kind, rank, ok := ClassifyEnvFile(c.name)
		if kind != c.kind || rank != c.rank || ok != c.ok {
			t.Errorf("%s: got %q %d %v, want %q %d %v", c.name, kind, rank, ok, c.kind, c.rank, c.ok)
		}
	}
}

func envPaths(srcs []EnvSource) []string {
	var out []string
	for _, s := range srcs {
		out = append(out, s.Path+":"+s.Kind)
	}
	return out
}

func TestFindEnvFiles(t *testing.T) {
	fsys := mapFS(files{
		".env.production":           "B=2\nA=1",
		".env":                      "A=0\nSECRET=hush",
		".env.local":                "A=local",
		".env.dev":                  "D=1",
		".env.test":                 "T=1",
		".env.example":              "A=your-value-here",
		".env.staging":              "S=1",
		"apps/web/.env":             "W=1",
		"apps/web/.env.development": "W=dev",
		"apps/web/src/lib/x/.env":   "TOO_DEEP=1",
		"node_modules/pkg/.env":     "SKIPPED=1",
		"apps/api/.env.production":  "API=1",
		"apps/api/.env.broken":      "X=1",
		"apps/api/main.py":          "",
		"README.md":                 "",
	})
	got, err := FindEnvFiles(fsys)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		// Root: load order, the example last of the rank-0 pair.
		".env:prod", ".env.example:example", ".env.local:prod", ".env.dev:dev", ".env.production:prod", ".env.test:test",
		"apps/api/.env.production:prod",
		"apps/web/.env:prod", "apps/web/.env.development:dev",
	}
	if !slices.Equal(envPaths(got), want) {
		t.Fatalf("files:\n got %v\nwant %v", envPaths(got), want)
	}
	if got[0].Dir != "." || got[0].Name != ".env" || got[6].Dir != "apps/api" {
		t.Errorf("dir/name: %+v %+v", got[0].EnvFile, got[6].EnvFile)
	}
	if len(got[0].Pairs) != 2 || got[0].Pairs[1].Value != "hush" {
		t.Errorf("pairs: %+v", got[0].Pairs)
	}
}

func TestFindEnvFilesReportsProblemsWithoutValues(t *testing.T) {
	fsys := mapFS(files{".env": "OK=1\nnot a pair\nKEY=\"never closed hunter2"})
	got, err := FindEnvFiles(fsys)
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if len(got[0].Pairs) != 1 || len(got[0].Problems) != 2 {
		t.Fatalf("pairs %v problems %v", got[0].Pairs, got[0].Problems)
	}
	for _, p := range got[0].Problems {
		if strings.Contains(p, "hunter2") {
			t.Errorf("problem repeats a value: %q", p)
		}
	}
}

func TestFindEnvFilesLimits(t *testing.T) {
	f := files{}
	var b strings.Builder
	for i := 0; i < maxEnvVarsPerFile+50; i++ {
		b.WriteString("K" + strings.Repeat("x", i%7) + string(rune('A'+i%26)) + string(rune('a'+i/26)) + "=1\n")
	}
	f[".env"] = b.String()
	for i := 0; i < maxEnvFiles+10; i++ {
		f["d"+string(rune('a'+i%26))+string(rune('a'+i/26))+"/.env"] = "A=1"
	}
	got, err := FindEnvFiles(mapFS(f))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxEnvFiles {
		t.Errorf("%d files, want %d", len(got), maxEnvFiles)
	}
	if len(got[0].Pairs) != maxEnvVarsPerFile || len(got[0].Problems) != 1 {
		t.Errorf("root file: %d pairs, problems %v", len(got[0].Pairs), got[0].Problems)
	}
}
