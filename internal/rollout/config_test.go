package rollout

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

type configFixture struct {
	r     *run
	store *store.Store
}

// newConfigRun makes a run for a stored project whose checkout holds config.
func newConfigRun(t *testing.T, config string) configFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "shiplet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := st.CreateProject(ctx, store.NewProject{
		Slug: "app", RepoID: 1, RepoFullName: "me/app", DefaultBranch: "main", BuildMode: core.BuildServer,
		Services: []core.Service{{Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkNode, Root: ".", Context: ".", Port: 3000, HealthPath: "/"}},
		Routes:   []store.NewRoute{{Env: core.EnvProd, Service: "web", Host: "app.example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := st.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if config != "" {
		if err := os.WriteFile(filepath.Join(dir, "shiplet.json"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svcs, err := st.ListServices(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := &run{Engine: &Engine{Store: st}, project: p, env: env, checkout: dir, log: io.Discard,
		services: svcs, byName: map[string]core.Service{"web": svcs[0]}}
	return configFixture{r: r, store: st}
}

func (f configFixture) saved(t *testing.T) core.Service {
	t.Helper()
	list, err := f.store.ListServices(context.Background(), f.r.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	return list[0]
}

func TestSyncConfigSavesChanges(t *testing.T) {
	f := newConfigRun(t, `{"services":[{"name":"web","port":4000,"startCommand":"node s.js"}]}`)
	f.r.dep = core.Deployment{Trigger: core.TriggerPush}
	if err := f.r.syncConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.saved(t)
	if got.Port != 4000 || got.StartCommand != "node s.js" || got.HealthPath != "/" {
		t.Errorf("saved %+v", got)
	}
	if f.r.services[0].Port != 4000 || f.r.byName["web"].Port != 4000 {
		t.Error("the run still has the old settings")
	}
}

func TestSyncConfigRefusesBadSettings(t *testing.T) {
	f := newConfigRun(t, `{"services":[{"name":"web","root":"../x"}]}`)
	f.r.dep = core.Deployment{Trigger: core.TriggerPush}
	err := f.r.syncConfig(context.Background())
	if err == nil || !strings.Contains(err.Error(), "shiplet.json: web: context") {
		t.Fatalf("err = %v", err)
	}
	if f.saved(t).Root != "." || f.saved(t).Context != "." {
		t.Error("a bad setting was saved")
	}
}

func TestSyncConfigSkips(t *testing.T) {
	const cfg = `{"services":[{"name":"web","port":4000}]}`
	for name, mod := range map[string]func(f configFixture){
		"redeploy after a settings change": func(f configFixture) { f.r.dep.Trigger = core.TriggerConfig },
		"rollback":                         func(f configFixture) { f.r.dep.RollbackOf = 7 },
		"dev":                              func(f configFixture) { f.r.env.Name = core.EnvDev },
		"compose project":                  func(f configFixture) { f.r.project.ComposeFile = "compose.yaml" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newConfigRun(t, cfg)
			f.r.dep = core.Deployment{Trigger: core.TriggerPush}
			mod(f)
			if err := f.r.syncConfig(context.Background()); err != nil {
				t.Fatal(err)
			}
			if f.saved(t).Port != 3000 {
				t.Error("settings were applied")
			}
		})
	}
	// No file: nothing changes and nothing fails.
	f := newConfigRun(t, "")
	f.r.dep = core.Deployment{Trigger: core.TriggerPush}
	if err := f.r.syncConfig(context.Background()); err != nil || f.saved(t).Port != 3000 {
		t.Errorf("without a file: %v", err)
	}
}

func TestPlanApplyDoesNotSave(t *testing.T) {
	f := newConfigRun(t, `{"services":[{"name":"web","port":4000}]}`)
	if err := f.r.applyConfig(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if f.r.services[0].Port != 4000 || f.saved(t).Port != 3000 {
		t.Error("plan must change the run only")
	}
}
