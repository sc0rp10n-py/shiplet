package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "shiplet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func webSvc(name string) core.Service {
	return core.Service{Name: name, Type: core.ServiceWeb, Framework: core.FrameworkNode, Root: ".", Context: ".",
		Port: 3000, HealthPath: "/", WatchPaths: []string{"api/"}}
}

func newProject(t *testing.T, s *Store, slug string, svcs ...string) core.Project {
	t.Helper()
	np := NewProject{Slug: slug, RepoID: 1, RepoFullName: "me/" + slug, DefaultBranch: "main", BuildMode: core.BuildServer}
	for _, n := range svcs {
		np.Services = append(np.Services, webSvc(n))
		np.Routes = append(np.Routes, NewRoute{Env: core.EnvProd, Service: n, Host: slug + "-" + n + ".example.com"})
		np.EnvVars = append(np.EnvVars, NewEnvVar{Env: core.EnvProd, Service: n, Key: "K", Ciphertext: []byte("c")})
	}
	np.EnvVars = append(np.EnvVars, NewEnvVar{Env: core.EnvProd, Key: "SHARED", Ciphertext: []byte("c")})
	p, err := s.CreateProject(context.Background(), np)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOpenSetsPragmasAndMode(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	// Check several pooled connections, not just one.
	var conns []interface{ Close() error }
	for i := 0; i < 3; i++ {
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var mode string
		var fk, busy int
		c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
		c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk)
		c.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy)
		if mode != "wal" || fk != 1 || busy != 5000 {
			t.Fatalf("conn %d: mode=%s fk=%d busy=%d", i, mode, fk, busy)
		}
	}
	for _, c := range conns {
		c.Close()
	}
	fi, err := os.Stat(s.dbPath())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
}

func (s *Store) dbPath() string {
	var f string
	s.db.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&f)
	return f
}

func TestSettings(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	if _, err := s.GetSetting(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if err := s.SetSetting(ctx, "a", []byte{0, 1, 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "a", []byte{3}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.GetSetting(ctx, "a"); string(v) != "\x03" {
		t.Fatalf("v = %v", v)
	}
	s.DeleteSetting(ctx, "a")
	if _, err := s.GetSetting(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestTwoStoresOneFileWriteConcurrently(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shiplet.db")
	var wg sync.WaitGroup
	stores := make([]*Store, 2)
	errs := make([]error, 2)
	for i := range stores {
		wg.Add(1)
		go func() { // both start together, so migrations race
			defer wg.Done()
			stores[i], errs[i] = Open(ctx, path)
		}()
	}
	wg.Wait()
	for i := range stores {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		defer stores[i].Close()
	}
	var n int
	stores[0].db.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&n)
	if want, _ := fs.Glob(migrationFS, "migrations/*.sql"); n != len(want) {
		t.Fatalf("migrations recorded = %d", n)
	}

	const per = 60
	for i, st := range stores {
		for g := 0; g < 3; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < per; j++ {
					if err := st.SetSetting(ctx, fmt.Sprintf("k-%d-%d-%d", i, g, j), []byte("v")); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
	}
	wg.Wait()
	stores[0].db.QueryRow("SELECT count(*) FROM settings").Scan(&n)
	if n != 2*3*per {
		t.Fatalf("rows = %d, want %d", n, 2*3*per)
	}
}

func TestDataVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shiplet.db")
	a, _ := Open(ctx, path)
	b, _ := Open(ctx, path)
	defer a.Close()
	defer b.Close()
	v1, err := a.DataVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := a.DataVersion(ctx); v != v1 {
		t.Fatal("version changed without a write")
	}
	if err := b.SetSetting(ctx, "x", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if v2, _ := a.DataVersion(ctx); v2 == v1 {
		t.Fatal("version did not change after a write by another store")
	}
	// A write through the same store (another pooled connection) counts too.
	v2, _ := a.DataVersion(ctx)
	a.SetSetting(ctx, "y", []byte("1"))
	if v3, _ := a.DataVersion(ctx); v3 == v2 {
		t.Fatal("version did not change after a write by the same store")
	}
}

func TestRepos(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	r := func(id, inst int64, name string) core.Repo {
		return core.Repo{ID: id, InstallationID: inst, FullName: name, DefaultBranch: "main", PushedAt: now, Private: true}
	}
	if err := s.UpsertRepos(ctx, []core.Repo{r(1, 10, "a/a"), r(2, 10, "a/b"), r(3, 11, "c/c")}); err != nil {
		t.Fatal(err)
	}
	s.SetScan(ctx, 2, "main", ScanDone, &core.ScanReport{CommitSHA: "abc"}, "")
	if err := s.ReplaceInstallationRepos(ctx, 10, []core.Repo{r(1, 0, "a/a2")}); err != nil {
		t.Fatal(err)
	}
	repos, _ := s.ListRepos(ctx)
	if len(repos) != 2 {
		t.Fatalf("repos = %+v", repos)
	}
	got, err := s.GetRepo(ctx, 1)
	if err != nil || got.FullName != "a/a2" || got.InstallationID != 10 || !got.PushedAt.Equal(now) || got.PushedAt.Location() != time.UTC {
		t.Fatalf("repo = %+v, %v", got, err)
	}
	if _, err := s.GetRepo(ctx, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.GetScan(ctx, 2, "main"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scan of removed repo kept: %v", err)
	}
	if err := s.ReplaceInstallationRepos(ctx, 11, nil); err != nil {
		t.Fatal(err)
	}
	if repos, _ = s.ListRepos(ctx); len(repos) != 1 {
		t.Fatalf("repos = %+v", repos)
	}
	s.DeleteInstallation(ctx, 10)
	if repos, _ = s.ListRepos(ctx); len(repos) != 0 {
		t.Fatalf("repos = %+v", repos)
	}
}

func TestScans(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	s.SetScan(ctx, 5, "main", ScanPending, nil, "")
	sc, err := s.GetScan(ctx, 5, "main")
	if err != nil || sc.Status != ScanPending || sc.Result != nil {
		t.Fatalf("scan = %+v, %v", sc, err)
	}
	res := &core.ScanReport{CommitSHA: "abc", ComposeFiles: []core.ComposeScan{{Path: "compose.yml"}}, Services: []core.Proposal{{Service: webSvc("web"), Notes: []string{"n"}}}}
	s.SetScan(ctx, 5, "main", ScanDone, res, "")
	sc, _ = s.GetScan(ctx, 5, "main")
	if sc.Status != ScanDone || sc.Result.CommitSHA != "abc" || sc.Result.Services[0].Service.Name != "web" {
		t.Fatalf("scan = %+v", sc)
	}
	s.SetScan(ctx, 5, "main", ScanFailed, nil, "boom")
	sc, _ = s.GetScan(ctx, 5, "main")
	if sc.Status != ScanFailed || sc.Error != "boom" || sc.Result != nil {
		t.Fatalf("scan = %+v", sc)
	}
}

func TestCreateProject(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web", "api")
	if p.ID == 0 || p.Slug != "app" || p.CreatedAt.IsZero() {
		t.Fatalf("project = %+v", p)
	}
	envs, _ := s.ListEnvironments(ctx, p.ID)
	if len(envs) != 2 || envs[0].Name != core.EnvProd || !envs[0].Enabled || envs[0].Branch != "main" ||
		envs[1].Name != core.EnvDev || envs[1].Enabled || envs[1].Branch != "dev" {
		t.Fatalf("envs = %+v", envs)
	}
	svcs, _ := s.ListServices(ctx, p.ID)
	if len(svcs) != 2 || svcs[0].Name != "api" || svcs[0].UpdatedAt.IsZero() || len(svcs[0].WatchPaths) != 1 {
		t.Fatalf("services = %+v", svcs)
	}
	for _, e := range envs {
		sl, _ := s.GetSlots(ctx, e.ID)
		if len(sl) != 2 {
			t.Fatalf("slots for %s = %+v", e.Name, sl)
		}
	}
	routes, _ := s.ListRoutes(ctx, envs[0].ID)
	if len(routes) != 2 {
		t.Fatalf("routes = %+v", routes)
	}
	vars, _ := s.ListEnvVars(ctx, p.ID, core.EnvProd)
	if len(vars) != 3 || vars[0].ServiceID != 0 || vars[0].Key != "SHARED" || string(vars[0].Ciphertext) != "c" {
		t.Fatalf("vars = %+v", vars)
	}

	got, err := s.GetProjectBySlug(ctx, "app")
	if err != nil || got.ID != p.ID {
		t.Fatalf("by slug: %+v %v", got, err)
	}
	if _, err := s.GetProject(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	byRepo, _ := s.ListProjectsByRepo(ctx, 1)
	if len(byRepo) != 1 {
		t.Fatalf("by repo = %+v", byRepo)
	}

	// Duplicate slug: conflict, and nothing half-written.
	_, err = s.CreateProject(ctx, NewProject{Slug: "app", DefaultBranch: "main", BuildMode: core.BuildServer, Services: []core.Service{webSvc("x")}})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	// A bad route rolls the whole project back.
	_, err = s.CreateProject(ctx, NewProject{Slug: "bad", DefaultBranch: "main", BuildMode: core.BuildServer,
		Services: []core.Service{webSvc("x")}, Routes: []NewRoute{{Env: core.EnvProd, Service: "nope", Host: "h.example.com"}}})
	if err == nil {
		t.Fatal("expected error")
	}
	if _, err := s.GetProjectBySlug(ctx, "bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project left behind: %v", err)
	}

	p.DefaultBranch, p.ComposeFile = "trunk", "compose.yml"
	if err := s.UpdateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetProject(ctx, p.ID)
	if got.DefaultBranch != "trunk" || got.ComposeFile != "compose.yml" {
		t.Fatalf("project = %+v", got)
	}
}

func TestEnvironmentsServicesRoutes(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	other := newProject(t, s, "other", "web")
	dev, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvDev)
	dev.Enabled, dev.Branch, dev.AuthUser, dev.AuthHash = true, "staging", "u", "h"
	if err := s.UpdateEnvironment(ctx, dev); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetEnvironment(ctx, dev.ID)
	if !got.Enabled || got.Branch != "staging" || got.AuthUser != "u" || got.AuthHash != "h" {
		t.Fatalf("env = %+v", got)
	}
	s.SetLive(ctx, dev.ID, 7)
	if got, _ = s.GetEnvironment(ctx, dev.ID); got.LiveDeploymentID != 7 {
		t.Fatalf("env = %+v", got)
	}

	svc, err := s.CreateService(ctx, p.ID, core.Service{Name: "worker", Type: core.ServiceWorker, Root: ".", Context: ".", HealthPath: "/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateService(ctx, p.ID, svc); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	svc.StartCommand, svc.Type, svc.Port = "run", core.ServiceWeb, 80
	svc, err = s.UpdateService(ctx, svc)
	if err != nil || svc.StartCommand != "run" {
		t.Fatalf("svc = %+v, %v", svc, err)
	}
	if sl, _ := s.GetSlots(ctx, dev.ID); len(sl) != 2 {
		t.Fatalf("slots after becoming web = %+v", sl)
	}

	web, _ := s.ListServices(ctx, p.ID)
	envs, _ := s.ListEnvironments(ctx, p.ID)
	r, err := s.CreateRoute(ctx, core.Route{EnvironmentID: envs[0].ID, ServiceID: web[0].ID, Host: "x.example.com", Path: "/api/*", Custom: true})
	if err != nil || r.ID == 0 {
		t.Fatalf("route = %+v, %v", r, err)
	}
	if _, err := s.CreateRoute(ctx, core.Route{EnvironmentID: envs[0].ID, ServiceID: web[0].ID, Host: "x.example.com", Path: "/api/*"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	if err := s.DeleteRoute(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRoute(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	// Deleting a service removes its env values, routes and slots, not others'.
	var victim core.Service
	for _, v := range web {
		if v.Name == "web" {
			victim = v
		}
	}
	if err := s.DeleteService(ctx, victim.ID); err != nil {
		t.Fatal(err)
	}
	vars, _ := s.ListEnvVars(ctx, p.ID, core.EnvProd)
	for _, v := range vars {
		if v.ServiceID == victim.ID {
			t.Fatalf("env var of deleted service left: %+v", v)
		}
	}
	if routes, _ := s.ListRoutes(ctx, envs[0].ID); len(routes) != 0 {
		t.Fatalf("routes = %+v", routes)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM slots WHERE service_id = ?", victim.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("slots left = %d", n)
	}
	if v, _ := s.ListEnvVars(ctx, other.ID, core.EnvProd); len(v) != 2 {
		t.Fatalf("other project's vars = %+v", v)
	}
}

func TestEnvVars(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	svcs, _ := s.ListServices(ctx, p.ID)
	err := s.UpsertEnvVars(ctx, []core.EnvVar{
		{ProjectID: p.ID, Env: core.EnvProd, Key: "SHARED", Ciphertext: []byte("new"), BuildTime: true},
		{ProjectID: p.ID, Env: core.EnvDev, ServiceID: svcs[0].ID, Key: "D", Ciphertext: []byte("d")},
	})
	if err != nil {
		t.Fatal(err)
	}
	prod, _ := s.ListEnvVars(ctx, p.ID, core.EnvProd)
	if len(prod) != 2 || prod[0].Key != "SHARED" || string(prod[0].Ciphertext) != "new" || !prod[0].BuildTime || prod[0].UpdatedAt.IsZero() {
		t.Fatalf("prod = %+v", prod)
	}
	if dev, _ := s.ListEnvVars(ctx, p.ID, core.EnvDev); len(dev) != 1 {
		t.Fatalf("dev = %+v", dev)
	}
	if err := s.DeleteEnvVar(ctx, p.ID, core.EnvProd, 0, "SHARED"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEnvVar(ctx, p.ID, core.EnvProd, 0, "SHARED"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestDeleteProjectCascades(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	keep := newProject(t, s, "keep", "web")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	svcs, _ := s.ListServices(ctx, p.ID)
	d, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, CommitSHA: "a", Trigger: core.TriggerPush})
	s.SetDeploymentImages(ctx, []core.DeploymentImage{{DeploymentID: d.ID, ServiceID: svcs[0].ID, Image: "img"}})
	run, _ := s.StartJobRun(ctx, env.ID, svcs[0].ID, core.TriggerManual)
	_ = run

	if err := s.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	for _, table := range []string{"environments", "services", "routes", "slots", "env_vars", "deployments", "deployment_images", "job_runs"} {
		var n int
		s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n)
		// "keep" has 2 environments, 1 service, 1 route, 2 slots, 2 env vars.
		want := map[string]int{"environments": 2, "services": 1, "routes": 1, "slots": 2, "env_vars": 2}[table]
		if n != want {
			t.Errorf("%s: %d rows left, want %d", table, n, want)
		}
	}
	if _, err := s.GetProject(ctx, keep.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSlotsUniqueUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shiplet.db")
	a, _ := Open(ctx, path)
	b, _ := Open(ctx, path)
	defer a.Close()
	defer b.Close()
	p, err := a.CreateProject(ctx, NewProject{Slug: "app", DefaultBranch: "main", BuildMode: core.BuildServer})
	if err != nil {
		t.Fatal(err)
	}
	env, _ := a.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	const n = 40
	ids := make([]int64, n)
	for i := range ids {
		svc, err := a.CreateService(ctx, p.ID, core.Service{Name: fmt.Sprintf("s%d", i), Type: core.ServiceJob, Root: ".", Context: ".", HealthPath: "/"})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = svc.ID
	}
	var wg sync.WaitGroup
	slots := make([]core.Slots, n)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := a
			if i%2 == 1 {
				st = b
			}
			var err error
			if slots[i], err = st.EnsureSlots(ctx, env.ID, ids[i]); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for _, sl := range slots {
		for _, port := range []int{sl.BluePort, sl.GreenPort} {
			if port < 20000 || port > 21999 || seen[port] {
				t.Fatalf("bad or duplicate port %d", port)
			}
			seen[port] = true
		}
	}
	// Lowest free: the 80 ports are exactly 20000-20079.
	for port := 20000; port < 20000+2*n; port++ {
		if !seen[port] {
			t.Fatalf("port %d not used; ports are not the lowest free", port)
		}
	}
	// Idempotent.
	again, _ := a.EnsureSlots(ctx, env.ID, ids[0])
	if again != slots[0] {
		t.Fatalf("%+v != %+v", again, slots[0])
	}
}

func TestSlotsFreedAndReused(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	svcs, _ := s.ListServices(ctx, p.ID)
	if err := s.SetActive(ctx, env.ID, svcs[0].ID, core.Green); err != nil {
		t.Fatal(err)
	}
	sl, _ := s.GetSlots(ctx, env.ID)
	if sl[0].Active != core.Green || sl[0].BluePort != 20000 && sl[0].BluePort != 20002 {
		t.Fatalf("slots = %+v", sl)
	}
	s.DeleteProject(ctx, p.ID)
	p2 := newProject(t, s, "again", "web")
	env2, _ := s.GetEnvironmentByName(ctx, p2.ID, core.EnvProd)
	sl2, _ := s.GetSlots(ctx, env2.ID)
	if sl2[0].BluePort != 20000 || sl2[0].GreenPort != 20001 {
		t.Fatalf("ports not reused: %+v", sl2)
	}
}

func TestDeployments(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	dev, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvDev)

	d1, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, CommitSHA: "1", Trigger: core.TriggerPush})
	other, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: dev.ID, CommitSHA: "x", Trigger: core.TriggerPush})
	d2, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, CommitSHA: "2", Trigger: core.TriggerPush})
	if d1.Status != core.DeployQueued || d1.CreatedAt.IsZero() || d1.StartedAt != nil {
		t.Fatalf("d1 = %+v", d1)
	}
	if got, _ := s.GetDeployment(ctx, d1.ID); got.Status != core.DeploySuperseded || got.FinishedAt == nil {
		t.Fatalf("d1 = %+v", got)
	}
	if got, _ := s.GetDeployment(ctx, other.ID); got.Status != core.DeployQueued {
		t.Fatalf("other env touched: %+v", got)
	}

	// A running one is not superseded by a newer commit.
	s.SetDeploymentStatus(ctx, d2.ID, core.DeployBuilding, "")
	d3, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerManual})
	got, _ := s.GetDeployment(ctx, d2.ID)
	if got.Status != core.DeployBuilding || got.StartedAt == nil || got.FinishedAt != nil {
		t.Fatalf("d2 = %+v", got)
	}
	if err := s.SetCommit(ctx, d3.ID, "sha3", "msg", "me"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCompose(ctx, d3.ID, []byte("sealed"), "masked"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetDeployment(ctx, d3.ID)
	if got.CommitSHA != "sha3" || got.CommitMessage != "msg" || got.CommitAuthor != "me" ||
		string(got.ComposeSealed) != "sealed" || got.ComposeMasked != "masked" {
		t.Fatalf("d3 = %+v", got)
	}
	s.SetDeploymentStatus(ctx, d2.ID, core.DeployFailed, "boom")
	got, _ = s.GetDeployment(ctx, d2.ID)
	if got.Error != "boom" || got.FinishedAt == nil {
		t.Fatalf("d2 = %+v", got)
	}
	if err := s.SetDeploymentStatus(ctx, 999, core.DeployFailed, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	// Listing skips the compose columns.
	list, _ := s.ListDeployments(ctx, env.ID, 0, 2)
	if len(list) != 2 || list[0].ID != d3.ID || list[1].ID != d2.ID || list[0].ComposeSealed != nil || list[0].ComposeMasked != "" {
		t.Fatalf("list = %+v", list)
	}
	page2, _ := s.ListDeployments(ctx, env.ID, list[1].ID, 2)
	if len(page2) != 1 || page2[0].ID != d1.ID {
		t.Fatalf("page2 = %+v", page2)
	}

	unfinished, _ := s.ListUnfinishedDeployments(ctx)
	if len(unfinished) != 2 || unfinished[0].ID != other.ID || unfinished[1].ID != d3.ID {
		t.Fatalf("unfinished = %+v", unfinished)
	}
}

func TestPromote(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web", "api")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	svcs, _ := s.ListServices(ctx, p.ID) // api, web
	mk := func() core.Deployment {
		d, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerPush})
		return d
	}
	d1 := mk()
	if err := s.Promote(ctx, d1.ID, map[int64]core.Color{svcs[0].ID: core.Blue, svcs[1].ID: core.Green}); err != nil {
		t.Fatal(err)
	}
	d2 := mk()
	if err := s.Promote(ctx, d2.ID, map[int64]core.Color{svcs[0].ID: core.Green, svcs[1].ID: core.Blue}); err != nil {
		t.Fatal(err)
	}
	g1, _ := s.GetDeployment(ctx, d1.ID)
	g2, _ := s.GetDeployment(ctx, d2.ID)
	e, _ := s.GetEnvironment(ctx, env.ID)
	if g1.Status != core.DeployReplaced || g2.Status != core.DeployLive || e.LiveDeploymentID != d2.ID || g2.FinishedAt == nil {
		t.Fatalf("d1=%s d2=%s live=%d", g1.Status, g2.Status, e.LiveDeploymentID)
	}
	sl, _ := s.GetSlots(ctx, env.ID)
	for _, x := range sl {
		want := map[int64]core.Color{svcs[0].ID: core.Green, svcs[1].ID: core.Blue}[x.ServiceID]
		if x.Active != want {
			t.Fatalf("slots = %+v", sl)
		}
	}

	// A missing slot rolls everything back.
	d3 := mk()
	err := s.Promote(ctx, d3.ID, map[int64]core.Color{svcs[0].ID: core.Blue, 9999: core.Blue})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	g2, _ = s.GetDeployment(ctx, d2.ID)
	g3, _ := s.GetDeployment(ctx, d3.ID)
	e, _ = s.GetEnvironment(ctx, env.ID)
	sl, _ = s.GetSlots(ctx, env.ID)
	if g2.Status != core.DeployLive || g3.Status != core.DeployQueued || e.LiveDeploymentID != d2.ID || sl[0].Active == "" || sl[1].Active == "" {
		t.Fatalf("partial promote: d2=%s d3=%s live=%d slots=%+v", g2.Status, g3.Status, e.LiveDeploymentID, sl)
	}
	if err := s.Promote(ctx, 12345, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestImagesToKeep(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	svcs, _ := s.ListServices(ctx, p.ID)
	svc := svcs[0].ID
	deploy := func(image string, status core.DeployStatus) core.Deployment {
		d, _ := s.CreateDeployment(ctx, core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerPush})
		s.SetDeploymentImages(ctx, []core.DeploymentImage{{DeploymentID: d.ID, ServiceID: svc, Image: image}})
		switch status {
		case core.DeployLive:
			s.Promote(ctx, d.ID, map[int64]core.Color{svc: core.Blue})
		default:
			s.SetDeploymentStatus(ctx, d.ID, status, "")
		}
		return d
	}
	deploy("i1", core.DeployLive)
	deploy("i2", core.DeployLive)
	deploy("i2", core.DeployLive) // reused image must not use up a keep slot
	deploy("bad", core.DeployFailed)
	deploy("i3", core.DeployLive)
	deploy("i4", core.DeployLive)
	deploy("building", core.DeployBuilding)

	keep, err := s.ImagesToKeep(ctx, env.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"building": true, "i4": true, "i3": true, "i2": true}
	if len(keep) != len(want) {
		t.Fatalf("keep = %v", keep)
	}
	for _, k := range keep {
		if !want[k] {
			t.Fatalf("keep = %v", keep)
		}
	}
	imgs, _ := s.GetDeploymentImages(ctx, 1)
	if len(imgs) != 1 || imgs[0].Image != "i1" {
		t.Fatalf("imgs = %+v", imgs)
	}
}

func TestJobRuns(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p := newProject(t, s, "app", "web")
	env, _ := s.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	svcs, _ := s.ListServices(ctx, p.ID)
	r1, err := s.StartJobRun(ctx, env.ID, svcs[0].ID, core.TriggerSchedule)
	if err != nil {
		t.Fatal(err)
	}
	s.StartJobRun(ctx, env.ID, svcs[0].ID, core.TriggerManual)
	if err := s.FinishJobRun(ctx, r1.ID, 2); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.ListJobRuns(ctx, env.ID, svcs[0].ID, 10)
	if len(runs) != 2 || runs[0].ExitCode != nil || runs[1].ExitCode == nil || *runs[1].ExitCode != 2 || runs[1].FinishedAt == nil {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestSessionsAndDeliveries(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now()
	s.now = func() time.Time { return now }
	me, err := s.CreateUser(ctx, User{Username: "me", Role: core.RoleOwner, GitHubID: 1})
	if err != nil {
		t.Fatal(err)
	}
	live := Session{TokenHash: []byte("live"), UserID: me.ID, ExpiresAt: now.Add(time.Hour)}
	dead := Session{TokenHash: []byte("dead"), UserID: me.ID, ExpiresAt: now.Add(-time.Hour)}
	for _, sess := range []Session{live, dead} {
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateSession(ctx, live); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	got, u, err := s.GetSession(ctx, []byte("live"))
	if err != nil || got.UserID != me.ID || u.Username != "me" || u.Role != core.RoleOwner {
		t.Fatalf("session = %+v, %+v, %v", got, u, err)
	}
	if _, _, err := s.GetSession(ctx, []byte("dead")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session returned: %v", err)
	}
	if n, _ := s.DeleteExpiredSessions(ctx); n != 1 {
		t.Fatalf("deleted %d", n)
	}
	s.DeleteSession(ctx, []byte("live"))
	if _, _, err := s.GetSession(ctx, []byte("live")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}

	if isNew, err := s.RecordDelivery(ctx, "d1"); !isNew || err != nil {
		t.Fatalf("isNew=%v err=%v", isNew, err)
	}
	if isNew, _ := s.RecordDelivery(ctx, "d1"); isNew {
		t.Fatal("duplicate reported as new")
	}
	now = now.Add(48 * time.Hour)
	s.RecordDelivery(ctx, "d2")
	if n, _ := s.DeleteOldDeliveries(ctx, now.Add(-24*time.Hour)); n != 1 {
		t.Fatalf("deleted %d", n)
	}
	if isNew, _ := s.RecordDelivery(ctx, "d1"); !isNew {
		t.Fatal("old delivery should be forgotten")
	}
}
