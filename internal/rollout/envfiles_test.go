package rollout

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/dotenv"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
)

func envSrc(path, dir, kind string, pairs ...string) scan.EnvSource {
	s := scan.EnvSource{EnvFile: core.EnvFile{Path: path, Dir: dir, Kind: kind}}
	for i := 0; i+1 < len(pairs); i += 2 {
		s.Pairs = append(s.Pairs, dotenv.Pair{Key: pairs[i], Value: pairs[i+1]})
	}
	return s
}

func TestEnvFileDrift(t *testing.T) {
	services := []core.Service{{Name: "web", Root: "apps/web"}, {Name: "api", Root: "apps/api"}, {Name: "site", Root: "."}}
	vals := values{
		shared: map[string]string{"DATABASE_URL": "", "LOG_LEVEL": "info", "MOVED": "x"},
		perSvc: map[string]map[string]string{"web": {"NEXT_PUBLIC_URL": "https://x"}, "api": {"MOVED": "y"}},
	}
	srcs := []scan.EnvSource{
		envSrc(".env", ".", core.EnvFileProd, "DATABASE_URL", "postgres://secret-pw@db/app", "LOG_LEVEL", "debug", "NEW_ONE", "", "MOVED", "z"),
		envSrc(".env.local", ".", core.EnvFileProd, "NEW_TWO", "v"),
		envSrc("apps/web/.env.production", "apps/web", core.EnvFileProd, "NEXT_PUBLIC_URL", "https://other", "WEB_ONLY", "1"),
		envSrc(".env.development", ".", core.EnvFileDev, "DEV_ONLY", "1"),
		envSrc(".env.example", ".", core.EnvFileExample, "EXAMPLE_ONLY", ""),
		envSrc("tools/.env", "tools", core.EnvFileProd, "NO_SERVICE", "1"),
	}
	got := strings.Join(envFileDrift(srcs, core.EnvProd, services, vals), "\n")
	for _, want := range []string{
		"differ from the values in Shiplet. Nothing was changed.",
		".env: 1 name with no value in Shiplet: NEW_ONE",
		".env: 1 name empty in Shiplet but filled in the file: DATABASE_URL",
		".env.local: 1 name with no value in Shiplet: NEW_TWO",
		"apps/web/.env.production: 1 name with no value in Shiplet: WEB_ONLY",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{
		"LOG_LEVEL",                              // set, and a different value is normal
		"NEXT_PUBLIC_URL",                        // set for that service
		"MOVED",                                  // kept for a service
		"DEV_ONLY", "EXAMPLE_ONLY", "NO_SERVICE", // not prod files, or no service there
		"secret-pw", // a value never reaches the log
	} {
		if strings.Contains(got, not) {
			t.Errorf("%q should not be reported:\n%s", not, got)
		}
	}

	dev := strings.Join(envFileDrift(srcs, core.EnvDev, services, vals), "\n")
	if !strings.Contains(dev, ".env.development: 1 name with no value in Shiplet: DEV_ONLY") || strings.Contains(dev, "NEW_ONE") {
		t.Errorf("dev report:\n%s", dev)
	}
}

func TestEnvFileDriftIsSilentWhenNothingDiffers(t *testing.T) {
	vals := values{shared: map[string]string{"A": "1"}}
	srcs := []scan.EnvSource{envSrc(".env", ".", core.EnvFileProd, "A", "2")}
	if got := envFileDrift(srcs, core.EnvProd, nil, vals); len(got) != 0 {
		t.Errorf("report: %v", got)
	}
}

func TestEnvFileDriftCapsTheList(t *testing.T) {
	var pairs []string
	for _, k := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L"} {
		pairs = append(pairs, k, "v")
	}
	got := strings.Join(envFileDrift([]scan.EnvSource{envSrc(".env", ".", core.EnvFileProd, pairs...)}, core.EnvProd, nil, values{}), "\n")
	if !strings.Contains(got, "12 names with no value in Shiplet: A, B, C, D, E, F, G, H, I, J and 2 more") {
		t.Errorf("report:\n%s", got)
	}
}

// The deploy writes the report to its log, for a push only.
func TestReportEnvFilesWritesToTheLog(t *testing.T) {
	run := func(t *testing.T, mod func(f configFixture)) string {
		f := newConfigRun(t, "")
		if err := os.WriteFile(filepath.Join(f.r.checkout, ".env"), []byte("DATABASE_URL=postgres://pw@db/app\nNEW_ONE=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		f.r.log = &log
		f.r.dep = core.Deployment{Trigger: core.TriggerPush}
		f.r.values = values{shared: map[string]string{"DATABASE_URL": ""}, perSvc: map[string]map[string]string{}}
		if mod != nil {
			mod(f)
		}
		if err := f.r.reportEnvFiles(context.Background()); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}

	got := run(t, nil)
	for _, want := range []string{"NEW_ONE", "DATABASE_URL", "Nothing was changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "postgres://") {
		t.Error("a value reached the log")
	}
	for name, mod := range map[string]func(f configFixture){
		"redeploy after a settings change": func(f configFixture) { f.r.dep.Trigger = core.TriggerConfig },
		"rollback":                         func(f configFixture) { f.r.dep.RollbackOf = 7 },
		"compose project":                  func(f configFixture) { f.r.project.ComposeFile = "compose.yaml" },
	} {
		if out := run(t, mod); out != "" {
			t.Errorf("%s: wrote %q", name, out)
		}
	}
}
