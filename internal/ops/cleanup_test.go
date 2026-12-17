package ops

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

type rig struct {
	c       *Cleaner
	st      *store.Store
	cfg     config.Config
	docker  *fakeDocker
	builder *fakeBuilder
	opener  core.Opener
}

func newRig(t *testing.T) *rig {
	t.Helper()
	cfg := testConfig(t)
	if err := secrets.GenerateKeys(cfg.PrivateKey(), cfg.PublicKey()); err != nil {
		t.Fatal(err)
	}
	opener, err := secrets.LoadOpener(cfg.PrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), cfg.Database())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{st: st, cfg: cfg, docker: newFakeDocker(), builder: &fakeBuilder{}, opener: opener}
	r.c = newCleaner(Deps{Cfg: cfg, Store: st, Queue: queue.New(st.DB()), Builder: r.builder, Secrets: opener, Log: discardLog()})
	r.c.docker = r.docker
	r.c.disk = func(string) (int64, int64, error) { return 500e9, 400e9, nil }
	return r
}

type app struct {
	project  core.Project
	env      core.Environment
	services map[string]core.Service
}

func (r *rig) newApp(t *testing.T, slug string, repoID int64, services ...string) app {
	t.Helper()
	ctx := context.Background()
	np := store.NewProject{Slug: slug, RepoID: repoID, RepoFullName: "me/" + slug, DefaultBranch: "main", BuildMode: core.BuildServer}
	for _, n := range services {
		np.Services = append(np.Services, core.Service{Name: n, Type: core.ServiceWeb, Framework: core.FrameworkNode,
			Root: ".", Context: ".", Port: 3000, HealthPath: "/"})
	}
	p, err := r.st.CreateProject(ctx, np)
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := r.st.ListEnvironments(ctx, p.ID)
	svcs, _ := r.st.ListServices(ctx, p.ID)
	a := app{project: p, env: envs[0], services: map[string]core.Service{}}
	for _, s := range svcs {
		a.services[s.Name] = s
	}
	return a
}

// deploy records a deployment of the app with the given images (service name
// to image) and status. A live one also becomes the environment's live one.
func (r *rig) deploy(t *testing.T, a app, status core.DeployStatus, images map[string]string) core.Deployment {
	t.Helper()
	ctx := context.Background()
	d, err := r.st.CreateDeployment(ctx, core.Deployment{EnvironmentID: a.env.ID, CommitSHA: "abc", Trigger: core.TriggerManual})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetDeploymentStatus(ctx, d.ID, status, ""); err != nil {
		t.Fatal(err)
	}
	var list []core.DeploymentImage
	for name, img := range images {
		list = append(list, core.DeploymentImage{DeploymentID: d.ID, ServiceID: a.services[name].ID, Image: img})
	}
	if err := r.st.SetDeploymentImages(ctx, list); err != nil {
		t.Fatal(err)
	}
	if status == core.DeployLive {
		if err := r.st.SetLive(ctx, a.env.ID, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (r *rig) clean(t *testing.T) Report {
	t.Helper()
	var rep Report
	if err := r.c.cleanImages(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func age(t *testing.T, path string, d time.Duration) {
	t.Helper()
	ts := time.Now().Add(-d)
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string, old time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	age(t, path, old)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

const day = 24 * time.Hour

// ---------------------------------------------------------------- images

func TestCleanImagesKeepRules(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "app", 1, "api", "web")
	old := 3 * time.Hour

	// Eight successful versions of api; the last one is live.
	for i := 1; i <= 8; i++ {
		ref := fmt.Sprintf("shiplet/app/prod/api:v%d", i)
		r.docker.add(ref, fmt.Sprintf("api%d", i), old)
		status := core.DeployReplaced
		if i == 8 {
			status = core.DeployLive
		}
		r.deploy(t, a, status, map[string]string{"api": ref})
	}
	// A failed one, a canceled one, and one still building.
	for name, status := range map[string]core.DeployStatus{"failed": core.DeployFailed, "canceled": core.DeployCanceled, "building": core.DeployBuilding} {
		ref := "shiplet/app/prod/api:" + name
		r.docker.add(ref, name, old)
		r.deploy(t, a, status, map[string]string{"api": ref})
	}
	// An image built but never recorded, old and young.
	r.docker.add("shiplet/app/prod/api:unrecorded-old", "uo", old)
	r.docker.add("shiplet/app/prod/api:unrecorded-new", "un", 2*time.Minute)
	// A project that no longer exists.
	r.docker.add("shiplet/gone/prod/api:v1", "gone", old)
	// Never removed: the database names them, but they are not ours by name.
	for i := 1; i <= 7; i++ {
		ref := fmt.Sprintf("ghcr.io/me/app@sha256:g%d", i)
		r.docker.add(ref, fmt.Sprintf("g%d", i), old)
		status := core.DeployReplaced
		if i == 7 {
			status = core.DeployLive
		}
		r.deploy(t, a, status, map[string]string{"web": ref})
	}
	// A kept-by-history image that is in use is not touched either way; an
	// old one that a container uses must stay.
	r.docker.containers = []fakeContainer{{id: "c1", imageID: "sha256:api2"}}
	// Things that are not ours.
	for ref, id := range map[string]string{"shiplet-test-other:1": "o1", "shiplet-test-other/app:latest": "o2", "postgres:17": "o3", "ghcr.io/me/unrelated@sha256:x": "o4"} {
		r.docker.add(ref, id, 100*day)
	}

	rep := r.clean(t)

	wantGone := []string{
		"shiplet/app/prod/api:canceled", "shiplet/app/prod/api:failed",
		"shiplet/app/prod/api:unrecorded-old",
		"shiplet/app/prod/api:v1", "shiplet/app/prod/api:v3",
		"shiplet/gone/prod/api:v1",
	}
	if got := r.docker.removedRefs(); !slices.Equal(got, wantGone) {
		t.Fatalf("removed:\n got %v\nwant %v", got, wantGone)
	}
	if rep.Images != len(wantGone) {
		t.Fatalf("report says %d", rep.Images)
	}
	for _, keep := range []string{
		"shiplet/app/prod/api:v2", // in use by a container
		"shiplet/app/prod/api:v4", "shiplet/app/prod/api:v5", "shiplet/app/prod/api:v6", "shiplet/app/prod/api:v7", "shiplet/app/prod/api:v8",
		"shiplet/app/prod/api:building", "shiplet/app/prod/api:unrecorded-new",
		"ghcr.io/me/app@sha256:g1", "ghcr.io/me/app@sha256:g3", "ghcr.io/me/app@sha256:g7",
		"shiplet-test-other:1", "shiplet-test-other/app:latest", "postgres:17", "ghcr.io/me/unrelated@sha256:x",
	} {
		if !r.docker.has(keep) {
			t.Errorf("%s was removed", keep)
		}
	}
}

func TestCleanImagesKeepsImagesOfOtherEnvironments(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "one", 1, "api")
	b := r.newApp(t, "two", 2, "api")
	for _, x := range []app{a, b} {
		ref := "shiplet/" + x.project.Slug + "/prod/api:live"
		r.docker.add(ref, x.project.Slug, 5*time.Hour)
		r.deploy(t, x, core.DeployLive, map[string]string{"api": ref})
	}
	r.docker.add("shiplet/one/prod/api:stale", "stale", 5*time.Hour)
	r.clean(t)
	if got := r.docker.removedRefs(); !slices.Equal(got, []string{"shiplet/one/prod/api:stale"}) {
		t.Fatalf("removed %v", got)
	}
}

func TestCleanImagesDeletesNothingWhenAnythingCannotBeComputed(t *testing.T) {
	setup := func(t *testing.T) *rig {
		r := newRig(t)
		a := r.newApp(t, "app", 1, "api")
		r.docker.add("shiplet/app/prod/api:live", "live", 5*time.Hour)
		r.docker.add("shiplet/app/prod/api:stale", "stale", 5*time.Hour)
		r.deploy(t, a, core.DeployLive, map[string]string{"api": "shiplet/app/prod/api:live"})
		r.docker.containers = []fakeContainer{{id: "c1", imageID: "sha256:other"}}
		return r
	}
	cases := map[string]func(r *rig){
		"keep list fails":      func(r *rig) { r.st.DB().Exec("DROP TABLE deployment_images") },
		"store is closed":      func(r *rig) { r.st.Close() },
		"container list fails": func(r *rig) { r.docker.failOn = "ps" },
		"inspect fails":        func(r *rig) { r.docker.failOn = "container" },
		"image list fails":     func(r *rig) { r.docker.failOn = "image" },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			r := setup(t)
			breakIt(r)
			var rep Report
			err := r.c.cleanImages(context.Background(), &rep)
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := r.docker.removedRefs(); len(got) != 0 {
				t.Fatalf("removed %v although %v", got, err)
			}
		})
	}
}

func TestCleanImagesRefusesOddReferences(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "app", 1, "api")
	// A tampered record that would read as an option to the Docker CLI.
	r.deploy(t, a, core.DeployReplaced, map[string]string{"api": "--force"})
	r.docker.add("--force", "x", 5*time.Hour)
	r.clean(t)
	if got := r.docker.removedRefs(); len(got) != 0 {
		t.Fatalf("removed %v", got)
	}
}

// ---------------------------------------------------------------- logs

func TestCleanLogs(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "app", 1, "api")
	var ids []int64
	for i := 0; i < 4; i++ {
		status := core.DeployReplaced
		if i == 3 {
			status = core.DeployLive
		}
		ids = append(ids, r.deploy(t, a, status, nil).ID)
	}
	ctx := context.Background()
	run1, _ := r.st.StartJobRun(ctx, a.env.ID, a.services["api"].ID, core.TriggerManual)
	run2, _ := r.st.StartJobRun(ctx, a.env.ID, a.services["api"].ID, core.TriggerManual)

	dir := r.cfg.LogDir()
	log := func(name string, old time.Duration) string {
		p := filepath.Join(dir, name)
		write(t, p, "line\n", old)
		return p
	}
	oldDeploy := log(fmt.Sprintf("deploy-%d.log", ids[0]), 40*day)
	oldLive := log(fmt.Sprintf("deploy-%d.log", ids[3]), 40*day) // live: stays
	newDeploy := log(fmt.Sprintf("deploy-%d.log", ids[1]), 2*day)
	oldJob := log(fmt.Sprintf("job-%d.log", run1.ID), 40*day)
	newJob := log(fmt.Sprintf("job-%d.log", run2.ID), 2*day)
	orphan := log("deploy-9999.log", 3*time.Hour)
	youngOrphan := log("job-9999.log", 5*time.Minute)
	other := log("notes.txt", 400*day)
	weird := log("deploy-1.log.bak", 400*day)
	dirNamedLikeLog := filepath.Join(dir, "deploy-8888.log")
	os.MkdirAll(dirNamedLikeLog, 0o755)
	age(t, dirNamedLikeLog, 400*day)

	// A symlink planted with a log name, pointing at a file outside.
	outside := filepath.Join(shortDir(t), "precious")
	write(t, outside, "do not touch", 0)
	link := filepath.Join(dir, "deploy-7777.log")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	outsideDir := shortDir(t)
	write(t, filepath.Join(outsideDir, "keep"), "x", 0)
	linkDir := filepath.Join(dir, "job-7777.log")
	os.Symlink(outsideDir, linkDir)

	var rep Report
	if err := r.c.cleanLogs(ctx, &rep); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{oldDeploy, oldJob, orphan, link, linkDir} {
		if exists(p) {
			t.Errorf("%s should be removed", filepath.Base(p))
		}
	}
	for _, p := range []string{oldLive, newDeploy, newJob, youngOrphan, other, weird, dirNamedLikeLog, outside, filepath.Join(outsideDir, "keep")} {
		if !exists(p) {
			t.Errorf("%s should be kept", filepath.Base(p))
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "do not touch" {
		t.Fatal("a symlink target was changed")
	}
	if rep.Logs != 5 {
		t.Fatalf("report: %+v", rep)
	}
}

func TestCleanLogsCutsHugeFiles(t *testing.T) {
	r := newRig(t)
	r.c.MaxLogBytes, r.c.KeepLogBytes = 1000, 400
	a := r.newApp(t, "app", 1, "api")
	d := r.deploy(t, a, core.DeployLive, nil)
	dir := r.cfg.LogDir()

	var body bytes.Buffer
	for i := 0; body.Len() < 3000; i++ {
		fmt.Fprintf(&body, "line number %04d\n", i)
	}
	big := filepath.Join(dir, fmt.Sprintf("deploy-%d.log", d.ID))
	write(t, big, body.String(), time.Hour)
	active := filepath.Join(dir, fmt.Sprintf("job-%d.log", 1))
	r.st.StartJobRun(context.Background(), a.env.ID, a.services["api"].ID, core.TriggerManual)
	write(t, active, body.String(), time.Second)
	// A huge file reached through a symlink is never cut.
	target := filepath.Join(shortDir(t), "target.log")
	write(t, target, body.String(), time.Hour)
	os.Symlink(target, filepath.Join(dir, "deploy-5555.log"))

	var rep Report
	if err := r.c.cleanLogs(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(big)
	if len(got) >= 1000 || !strings.HasPrefix(string(got), "[Shiplet shortened this log") {
		t.Fatalf("cut log = %q", got)
	}
	if !strings.HasSuffix(string(got), "line number 0"+fmt.Sprint(strings.Count(body.String(), "\n")-1)+"\n") {
		t.Fatalf("the end of the log was lost: %q", got[len(got)-30:])
	}
	if !strings.Contains(string(got), "\nline number ") || strings.Contains(string(got), "line number 0000") {
		t.Fatalf("cut log = %q", got)
	}
	if b, _ := os.ReadFile(active); !bytes.Equal(b, body.Bytes()) {
		t.Fatal("a log that is still being written was cut")
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, body.Bytes()) {
		t.Fatal("the target of a symlink was cut")
	}
	if rep.LogsCut != 1 {
		t.Fatalf("report: %+v", rep)
	}
	// A second run leaves the cut log alone.
	rep = Report{}
	r.c.cleanLogs(context.Background(), &rep)
	if rep.LogsCut != 0 {
		t.Fatal("cut twice")
	}
}

func TestCleanLogsDeletesNothingWhenTheDatabaseCannotBeRead(t *testing.T) {
	for _, table := range []string{"deployments", "job_runs", "environments"} {
		t.Run(table, func(t *testing.T) {
			r := newRig(t)
			p := filepath.Join(r.cfg.LogDir(), "deploy-1.log")
			write(t, p, "old", 400*day)
			orphan := filepath.Join(r.cfg.LogDir(), "job-5.log")
			write(t, orphan, "orphan", 5*day)
			if _, err := r.st.DB().Exec("ALTER TABLE " + table + " RENAME TO gone"); err != nil {
				t.Skip("cannot break the table:", err)
			}
			var rep Report
			if err := r.c.cleanLogs(context.Background(), &rep); err == nil {
				t.Fatal("expected an error")
			}
			if !exists(p) || !exists(orphan) {
				t.Fatal("logs were removed")
			}
		})
	}
}

// ---------------------------------------------------------------- binds

const (
	h1 = "1111111111111111111111111111111111111111111111111111111111111111"
	h2 = "2222222222222222222222222222222222222222222222222222222222222222"
	h3 = "3333333333333333333333333333333333333333333333333333333333333333"
	h4 = "4444444444444444444444444444444444444444444444444444444444444444"
	h5 = "5555555555555555555555555555555555555555555555555555555555555555"
)

func (r *rig) bindDir(key, hash string) string {
	return filepath.Join(r.cfg.WorkDir(), "binds", key, hash)
}

func mkBind(t *testing.T, dir string, old time.Duration) {
	t.Helper()
	write(t, filepath.Join(dir, "conf", "app.conf"), "x", old)
	age(t, filepath.Join(dir, "conf"), old)
	age(t, dir, old)
}

func (r *rig) sealCompose(t *testing.T, d core.Deployment, yaml string) {
	t.Helper()
	sealed, err := r.opener.Seal([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetCompose(context.Background(), d.ID, sealed, ""); err != nil {
		t.Fatal(err)
	}
}

func TestCleanBinds(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "app", 1, "api")
	live := r.deploy(t, a, core.DeployLive, nil)
	r.sealCompose(t, live, "services:\n  api:\n    volumes:\n      - "+r.bindDir("app-prod", h3)+"/conf:/etc/conf:ro\n")

	mkBind(t, r.bindDir("app-prod", h1), 3*day)         // unused, old: removed
	mkBind(t, r.bindDir("app-prod", h2), 3*day)         // mounted by a container: kept
	mkBind(t, r.bindDir("app-prod", h3), 3*day)         // in the live Compose file: kept
	mkBind(t, r.bindDir("app-prod", h4), time.Hour)     // unused but young: kept
	mkBind(t, r.bindDir("app-prod", ".tmp-abc"), 3*day) // abandoned copy: removed
	mkBind(t, r.bindDir("app-prod", "notahash"), 3*day) // not ours by name: kept
	mkBind(t, r.bindDir("gone-prod", h1), 3*day)        // environment is gone: removed
	r.docker.containers = []fakeContainer{{id: "c1", imageID: "x", mounts: []string{r.bindDir("app-prod", h2) + "/conf/app.conf"}}}

	// Symlinks planted in the binds folder lead nowhere.
	outside := shortDir(t)
	write(t, filepath.Join(outside, "precious"), "x", 3*day)
	os.Symlink(outside, filepath.Join(r.cfg.WorkDir(), "binds", "evil-key"))
	os.Symlink(outside, r.bindDir("app-prod", h5))

	// data/ is never touched.
	dataFile := filepath.Join(r.cfg.WorkDir(), "data", "app-prod", "db", "pg")
	write(t, dataFile, "data", 900*day)

	var rep Report
	if err := r.c.cleanBinds(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{r.bindDir("app-prod", h1), r.bindDir("app-prod", ".tmp-abc"), r.bindDir("gone-prod", h1)} {
		if exists(p) {
			t.Errorf("%s should be removed", p)
		}
	}
	for _, p := range []string{r.bindDir("app-prod", h2), r.bindDir("app-prod", h3), r.bindDir("app-prod", h4),
		r.bindDir("app-prod", "notahash"), filepath.Join(outside, "precious"), dataFile} {
		if !exists(p) {
			t.Errorf("%s should be kept", p)
		}
	}
	if !exists(filepath.Join(r.cfg.WorkDir(), "binds", "evil-key")) || !exists(r.bindDir("app-prod", h5)) {
		t.Error("planted symlinks were removed or followed")
	}
	if rep.Binds != 3 {
		t.Fatalf("report: %+v", rep)
	}
	// The empty key folder of the gone environment is tidied up.
	if exists(filepath.Join(r.cfg.WorkDir(), "binds", "gone-prod")) {
		t.Error("empty environment folder was left")
	}
}

func TestCleanBindsDeletesNothingWhenUnsure(t *testing.T) {
	cases := map[string]func(t *testing.T, r *rig, a app){
		"live Compose file missing": func(t *testing.T, r *rig, a app) {
			r.st.DB().Exec("UPDATE deployments SET compose_sealed = NULL")
		},
		"live Compose file unreadable": func(t *testing.T, r *rig, a app) {
			r.st.DB().Exec("UPDATE deployments SET compose_sealed = x'0102'")
		},
		"containers cannot be listed": func(t *testing.T, r *rig, a app) { r.docker.failOn = "ps" },
		"deployment in progress": func(t *testing.T, r *rig, a app) {
			r.deploy(t, a, core.DeployBuilding, nil)
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			a := r.newApp(t, "app", 1, "api")
			live := r.deploy(t, a, core.DeployLive, nil)
			r.sealCompose(t, live, "services: {}\n")
			mkBind(t, r.bindDir("app-prod", h1), 3*day)
			breakIt(t, r, a)
			var rep Report
			r.c.cleanBinds(context.Background(), &rep)
			if !exists(r.bindDir("app-prod", h1)) {
				t.Fatal("a bind folder was removed")
			}
		})
	}
}

// ---------------------------------------------------------------- tmp, checkouts, mirrors

func TestCleanLeftovers(t *testing.T) {
	r := newRig(t)
	a := r.newApp(t, "app", 1, "api")
	building := r.deploy(t, a, core.DeployBuilding, nil)
	w := r.cfg.WorkDir()

	write(t, filepath.Join(w, "tmp", "old-file"), "x", 3*day)
	write(t, filepath.Join(w, "tmp", "old-dir", "inner"), "x", 3*day)
	age(t, filepath.Join(w, "tmp", "old-dir"), 3*day)
	write(t, filepath.Join(w, "tmp", "fresh"), "x", time.Hour)
	write(t, filepath.Join(w, "checkouts", fmt.Sprint(building.ID), "src"), "x", 3*day)
	age(t, filepath.Join(w, "checkouts", fmt.Sprint(building.ID)), 3*day)
	write(t, filepath.Join(w, "checkouts", "scan-123", "src"), "x", 3*day)
	age(t, filepath.Join(w, "checkouts", "scan-123"), 3*day)
	write(t, filepath.Join(w, "checkouts", "77", "src"), "x", 3*day) // a finished deployment's leftover
	age(t, filepath.Join(w, "checkouts", "77"), 3*day)

	var rep Report
	if err := r.c.cleanLeftovers(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"tmp/old-file", "tmp/old-dir", "checkouts/scan-123", "checkouts/77"} {
		if exists(filepath.Join(w, p)) {
			t.Errorf("%s should be removed", p)
		}
	}
	for _, p := range []string{"tmp/fresh", "checkouts/" + fmt.Sprint(building.ID)} {
		if !exists(filepath.Join(w, p)) {
			t.Errorf("%s should be kept", p)
		}
	}
}

func TestCleanLeftoversRemovesSymlinksNotTargets(t *testing.T) {
	r := newRig(t)
	outside := shortDir(t)
	write(t, filepath.Join(outside, "precious"), "x", 3*day)
	link := filepath.Join(r.cfg.WorkDir(), "tmp", "link")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Symlink(outside, link)
	r.c.now = func() time.Time { return time.Now().Add(3 * day) } // the link itself cannot be aged
	var rep Report
	if err := r.c.cleanLeftovers(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	if exists(link) {
		t.Error("link kept")
	}
	if !exists(filepath.Join(outside, "precious")) {
		t.Fatal("the target of a symlink was removed")
	}
}

func TestCleanMirrors(t *testing.T) {
	for _, withGit := range []bool{false, true} {
		t.Run(fmt.Sprint("git=", withGit), func(t *testing.T) {
			r := newRig(t)
			r.newApp(t, "app", 11, "api")
			dir := filepath.Join(r.cfg.WorkDir(), "mirrors")
			if withGit {
				r.c.git = &source.Git{Dir: dir}
			}
			mk := func(name string, old time.Duration) string {
				p := filepath.Join(dir, name)
				write(t, filepath.Join(p, "HEAD"), "ref", old)
				age(t, p, old)
				return p
			}
			used := mk("11.git", 30*day)    // a project uses it
			stale := mk("22.git", 30*day)   // nobody does
			young := mk("33.git", 2*day)    // nobody, but recent
			fetched := mk("44.git", 30*day) // folder is old, fetch is new
			write(t, filepath.Join(fetched, "FETCH_HEAD"), "x", time.Hour)
			noise := filepath.Join(dir, "readme.txt")
			write(t, noise, "x", 30*day)
			outside := shortDir(t)
			write(t, filepath.Join(outside, "precious"), "x", 30*day)
			os.Symlink(outside, filepath.Join(dir, "55.git"))

			var rep Report
			if err := r.c.cleanMirrors(context.Background(), &rep); err != nil {
				t.Fatal(err)
			}
			if exists(stale) {
				t.Error("stale mirror kept")
			}
			for _, p := range []string{used, young, fetched, noise, filepath.Join(outside, "precious"), filepath.Join(dir, "55.git")} {
				if !exists(p) {
					t.Errorf("%s was removed", filepath.Base(p))
				}
			}
			if rep.Mirrors != 1 {
				t.Fatalf("report: %+v", rep)
			}
		})
	}
}

// ---------------------------------------------------------------- store

func TestPruneStore(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	a := r.newApp(t, "app", 1, "api")
	svc := a.services["api"].ID

	// Sessions.
	now := time.Now()
	me, err := r.st.CreateUser(ctx, store.User{Username: "me", Role: core.RoleOwner, GitHubID: 1})
	if err != nil {
		t.Fatal(err)
	}
	r.st.CreateSession(ctx, store.Session{TokenHash: []byte("old"), UserID: me.ID, ExpiresAt: now.Add(-time.Hour)})
	r.st.CreateSession(ctx, store.Session{TokenHash: []byte("new"), UserID: me.ID, ExpiresAt: now.Add(time.Hour)})
	// Webhook deliveries.
	r.st.RecordDelivery(ctx, "old")
	r.st.RecordDelivery(ctx, "new")
	r.st.DB().Exec("UPDATE webhook_deliveries SET received_at = ? WHERE id = 'old'", now.Add(-30*day).UnixMilli())
	// Tasks.
	q := queue.New(r.st.DB())
	q.Enqueue(ctx, core.TaskSyncRepos, "", nil)
	q.Enqueue(ctx, core.TaskCleanup, "", nil)
	r.st.DB().Exec("UPDATE tasks SET state = 'done', created_at = ? WHERE kind = 'sync_repos'", now.Add(-30*day).UnixMilli())
	r.st.DB().Exec("INSERT INTO tasks (kind, state, created_at) VALUES ('deploy', 'failed', ?)", now.Add(-30*day).UnixMilli())
	// Job runs: 205 for one job, 3 for another.
	for i := 0; i < 205; i++ {
		r.st.StartJobRun(ctx, a.env.ID, svc, core.TriggerSchedule)
	}
	other := r.newApp(t, "other", 2, "api")
	for i := 0; i < 3; i++ {
		r.st.StartJobRun(ctx, other.env.ID, other.services["api"].ID, core.TriggerSchedule)
	}

	var rep Report
	if err := r.c.pruneStore(ctx, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Sessions != 1 || rep.Deliveries != 1 || rep.Tasks != 1 || rep.JobRuns != 5 {
		t.Fatalf("report: %+v", rep)
	}
	count := func(q string, args ...any) (n int) {
		r.st.DB().QueryRow(q, args...).Scan(&n)
		return
	}
	if n := count("SELECT count(*) FROM job_runs WHERE service_id = ?", svc); n != 200 {
		t.Fatalf("runs = %d", n)
	}
	if n := count("SELECT min(id) FROM job_runs WHERE service_id = ?", svc); n != 6 {
		t.Fatalf("oldest kept run = %d; the newest must stay", n)
	}
	if n := count("SELECT count(*) FROM job_runs WHERE service_id = ?", other.services["api"].ID); n != 3 {
		t.Fatalf("other job lost runs: %d", n)
	}
	if n := count("SELECT count(*) FROM tasks WHERE state = 'failed'"); n != 1 {
		t.Fatal("a failed task was removed")
	}
	if n := count("SELECT count(*) FROM sessions"); n != 1 {
		t.Fatalf("sessions = %d", n)
	}
}

// ---------------------------------------------------------------- whole run

func TestRunRecordsTimeAndReturnsSummary(t *testing.T) {
	r := newRig(t)
	r.docker.infoRoot = ""
	summary, err := r.c.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "images removed 0") || !strings.Contains(summary, "build cache limit 10.0 GB") {
		t.Fatalf("summary = %q", summary)
	}
	v, err := r.st.GetSetting(context.Background(), "last_cleanup")
	if err != nil {
		t.Fatal(err)
	}
	ts, err := time.Parse(time.RFC3339, string(v))
	if err != nil || time.Since(ts) > time.Minute {
		t.Fatalf("last_cleanup = %q (%v)", v, err)
	}
	if len(r.builder.calls) != 1 || r.builder.calls[0] != 10_000_000_000 {
		t.Fatalf("prune calls = %v", r.builder.calls)
	}
}

func TestRunKeepsGoingAfterOneAreaFails(t *testing.T) {
	r := newRig(t)
	r.docker.failOn = "ps" // images and bind folders cannot work
	old := filepath.Join(r.cfg.LogDir(), "deploy-9999.log")
	write(t, old, "x", 5*day)
	summary, err := r.c.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "images") {
		t.Fatalf("err = %v", err)
	}
	if exists(old) {
		t.Fatalf("the log step did not run: %s", summary)
	}
	if _, err := r.st.GetSetting(context.Background(), "last_cleanup"); err != nil {
		t.Fatal("time not recorded")
	}
}

func TestCacheLimitShrinksWhenTheDiskIsTight(t *testing.T) {
	cases := []struct {
		name        string
		total, free int64
		urgent      bool
		want        int64
	}{
		{"plenty", 500e9, 400e9, false, 10_000_000_000},
		{"under 10 percent", 100e9, 8e9, false, 2_000_000_000},
		{"under 4 GB", 20e9, 3e9, false, 2_000_000_000},
		{"urgent", 500e9, 400e9, true, 1_000_000_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.c.disk = func(string) (int64, int64, error) { return c.total, c.free, nil }
			var rep Report
			if err := r.c.pruneCache(context.Background(), c.urgent, &rep); err != nil {
				t.Fatal(err)
			}
			if got := r.builder.calls; len(got) != 1 || got[0] != c.want {
				t.Fatalf("calls = %v, want %d", got, c.want)
			}
		})
	}
}

func TestNextRun(t *testing.T) {
	c := newCleaner(Deps{Cfg: testConfig(t)})
	at := func(h, m int) time.Time { return time.Date(2026, 3, 1, h, m, 0, 0, time.UTC) }
	if got := c.nextRun(at(1, 0)); !got.Equal(at(3, 30)) {
		t.Fatalf("got %v", got)
	}
	if got := c.nextRun(at(3, 30)); !got.Equal(at(3, 30).Add(24 * time.Hour)) {
		t.Fatalf("got %v", got)
	}
	if got := c.nextRun(at(20, 0)); !got.Equal(at(3, 30).Add(24 * time.Hour)) {
		t.Fatalf("got %v", got)
	}
}

func TestDailyCleanupQueuesWhenOverdue(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	// No cleanup recorded yet: one is queued at once. The loop then sleeps
	// until the night, so cancel it.
	done := make(chan struct{})
	go func() { r.c.RunDaily(ctx); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		r.st.DB().QueryRow("SELECT count(*) FROM tasks WHERE kind = 'cleanup' AND state = 'queued'").Scan(&n)
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no cleanup task was queued")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	// A recent cleanup is not overdue.
	r.st.SetSetting(context.Background(), "last_cleanup", []byte(time.Now().UTC().Format(time.RFC3339)))
	if r.c.overdue(context.Background()) {
		t.Fatal("overdue right after a cleanup")
	}
	r.st.SetSetting(context.Background(), "last_cleanup", []byte(time.Now().Add(-30*time.Hour).UTC().Format(time.RFC3339)))
	if !r.c.overdue(context.Background()) {
		t.Fatal("not overdue after 30 hours")
	}
}

// ---------------------------------------------------------------- disk guard

func TestDiskGuard(t *testing.T) {
	const gb = 1_000_000_000
	type disk struct{ total, free int64 }
	setup := func(t *testing.T, state map[string]disk) (*rig, func(ctx context.Context) error) {
		r := newRig(t)
		r.c.disk = func(p string) (int64, int64, error) {
			d, ok := state[p]
			if !ok {
				return 0, 0, fmt.Errorf("no such path %s", p)
			}
			return d.total, d.free, nil
		}
		return r, r.c.DiskGuard("/work", 0)
	}

	t.Run("enough space does nothing", func(t *testing.T) {
		r, guard := setup(t, map[string]disk{"/work": {100 * gb, 50 * gb}})
		if err := guard(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(r.builder.calls) != 0 || len(r.docker.calls) > 1 { // one call for "docker info"
			t.Fatalf("cleanup ran: %v %v", r.builder.calls, r.docker.calls)
		}
	})
	t.Run("cleanup frees enough", func(t *testing.T) {
		state := map[string]disk{"/work": {100 * gb, 1 * gb}}
		r, guard := setup(t, state)
		r.builder.after = func() { state["/work"] = disk{100 * gb, 30 * gb} }
		if err := guard(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(r.builder.calls) != 1 || r.builder.calls[0] != 1_000_000_000 {
			t.Fatalf("prune calls = %v", r.builder.calls)
		}
	})
	t.Run("still low after cleanup", func(t *testing.T) {
		r, guard := setup(t, map[string]disk{"/work": {100 * gb, 1 * gb}})
		err := guard(context.Background())
		if err == nil || !strings.Contains(err.Error(), "not enough disk space") || !strings.Contains(err.Error(), "1.0 GB free of 100.0 GB") {
			t.Fatalf("err = %v", err)
		}
		if len(r.builder.calls) != 1 {
			t.Fatalf("cleanup should run exactly once, ran %d times", len(r.builder.calls))
		}
	})
	t.Run("under 5 percent counts as low", func(t *testing.T) {
		_, guard := setup(t, map[string]disk{"/work": {1000 * gb, 40 * gb}})
		if err := guard(context.Background()); err == nil {
			t.Fatal("expected an error: 4% free")
		}
	})
	t.Run("docker data on another disk", func(t *testing.T) {
		r, guard := setup(t, map[string]disk{"/work": {100 * gb, 50 * gb}, "/var/lib/docker": {100 * gb, gb / 2}})
		r.docker.infoRoot = "/var/lib/docker"
		err := guard(context.Background())
		if err == nil || !strings.Contains(err.Error(), "/var/lib/docker") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("docker data not visible here is ignored", func(t *testing.T) {
		r, guard := setup(t, map[string]disk{"/work": {100 * gb, 50 * gb}})
		r.docker.infoRoot = "/var/lib/docker"
		if err := guard(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
