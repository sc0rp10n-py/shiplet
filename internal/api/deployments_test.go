package api

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
)

func depPath(slug string, name core.EnvName) string { return envPath(slug, name, "/deployments") }

func TestDeployManual(t *testing.T) {
	e := newEnv(t)
	v := e.project("dep", false, webSvc("web"))
	var d deploymentView
	e.ok(201, "POST", depPath("dep", "prod"), nil, &d)
	if d.Status != core.DeployQueued || d.Trigger != core.TriggerManual || d.EnvironmentID != v.Envs[0].ID || d.RollbackOf != 0 {
		t.Fatalf("%+v", d)
	}
	tasks := e.tasksOf(core.TaskDeploy)
	if len(tasks) != 1 || tasks[0].Lock != envLock(v.Envs[0].ID) {
		t.Fatalf("%+v", tasks)
	}
	// A second deploy supersedes the queued first one.
	var d2 deploymentView
	e.ok(201, "POST", depPath("dep", "prod"), map[string]any{}, &d2)
	first, _ := e.store.GetDeployment(context.Background(), d.ID)
	if first.Status != core.DeploySuperseded {
		t.Fatalf("first: %s", first.Status)
	}
	e.fail(422, "POST", depPath("dep", "prod"), map[string]any{"nope": 1})
	e.fail(404, "POST", depPath("dep", "qa"), nil)
}

func TestListDeployments(t *testing.T) {
	e := newEnv(t)
	v := e.project("ld", false, webSvc("web"))
	var list []deploymentView
	e.ok(200, "GET", depPath("ld", "prod"), nil, &list)
	if list == nil || len(list) != 0 {
		t.Fatalf("%v", list)
	}
	for range 5 {
		e.goLive(v.Envs[0].ID)
	}
	e.ok(200, "GET", depPath("ld", "prod"), nil, &list)
	if len(list) != 5 || list[0].ID < list[1].ID {
		t.Fatalf("order: %+v", list)
	}
	e.ok(200, "GET", depPath("ld", "prod")+"?limit=2", nil, &list)
	if len(list) != 2 {
		t.Fatalf("limit: %d", len(list))
	}
	before := list[1].ID
	e.ok(200, "GET", depPath("ld", "prod")+"?limit=2&before="+itoa(before), nil, &list)
	if len(list) != 2 || list[0].ID >= before {
		t.Fatalf("before: %+v", list)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=x", "before=-1", "before=x"} {
		e.fail(422, "GET", depPath("ld", "prod")+"?"+q, nil)
	}
	// Dev has none.
	e.ok(200, "GET", depPath("ld", "dev"), nil, &list)
	if len(list) != 0 {
		t.Fatal("dev has deployments")
	}
}

func TestRollback(t *testing.T) {
	e := newEnv(t)
	v := e.project("rb", false, webSvc("web"))
	envID := v.Envs[0].ID
	first := e.goLive(envID, "img:1")
	e.goLive(envID, "img:2")
	cur := e.goLive(envID, "img:3")

	var list []deploymentView
	e.ok(200, "GET", depPath("rb", "prod"), nil, &list)
	can := map[int64]bool{}
	for _, d := range list {
		can[d.ID] = d.CanRollback
	}
	if can[cur.ID] || !can[first.ID] || len(list) != 3 {
		t.Fatalf("canRollback: %v", can)
	}

	var d deploymentView
	e.ok(201, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": first.ID}, &d)
	if d.Trigger != core.TriggerRollback || d.RollbackOf != first.ID || d.CommitSHA != first.CommitSHA || d.Status != core.DeployQueued {
		t.Fatalf("%+v", d)
	}
	if n := len(e.tasksOf(core.TaskDeploy)); n != 1 {
		t.Fatalf("%d deploy tasks", n)
	}

	e.fail(409, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": cur.ID}) // already live
	e.fail(409, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": d.ID})   // queued, never went live
	e.fail(422, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": 424242}) // unknown
	other := e.project("rb2", false, webSvc("web"))
	foreign := e.goLive(other.Envs[0].ID, "img:x")
	e.fail(422, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": foreign.ID}) // other environment

	// A deployment that failed cannot be restored.
	f, _ := e.store.CreateDeployment(context.Background(), core.Deployment{EnvironmentID: envID, Trigger: core.TriggerPush})
	e.store.SetDeploymentStatus(context.Background(), f.ID, core.DeployFailed, "boom")
	e.fail(409, "POST", depPath("rb", "prod"), map[string]any{"rollbackTo": f.ID})
}

func TestRollbackNeedsKeptImages(t *testing.T) {
	e := newEnv(t)
	v := e.project("keep", false, webSvc("web"))
	envID := v.Envs[0].ID
	oldest := e.goLive(envID, "img:0")
	for i := 1; i <= rollout.KeepImages+1; i++ {
		e.goLive(envID, "img:"+itoa(int64(i)))
	}
	// The oldest version's image is beyond the kept five.
	var list []deploymentView
	e.ok(200, "GET", depPath("keep", "prod")+"?limit=100", nil, &list)
	for _, d := range list {
		if d.ID == oldest.ID && d.CanRollback {
			t.Fatal("oldest version offered although its image is not kept")
		}
	}
	e.fail(409, "POST", depPath("keep", "prod"), map[string]any{"rollbackTo": oldest.ID})
	var n int
	for _, d := range list {
		if d.CanRollback {
			n++
		}
	}
	// The live version is one of the kept five, so four are left to go back to.
	if n != rollout.KeepImages-1 {
		t.Fatalf("%d rollback targets, want %d", n, rollout.KeepImages-1)
	}
}

func TestActionsManualDeploy(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	var v projectView
	e.ok(201, "POST", "/api/projects", map[string]any{"repoId": 1, "slug": "act", "buildMode": "actions",
		"services": []map[string]any{webSvc("web")}}, &v)
	// Nothing live: tell the user to run the workflow.
	eb := e.fail(409, "POST", depPath("act", "prod"), nil)
	if !strings.Contains(eb.Error, "workflow") {
		t.Fatalf("message: %q", eb.Error)
	}
	live := e.goLive(v.Envs[0].ID, "ghcr.io/acme/app/web:sha")
	var d deploymentView
	e.ok(201, "POST", depPath("act", "prod"), nil, &d)
	if d.CommitSHA != live.CommitSHA || d.Trigger != core.TriggerManual {
		t.Fatalf("%+v", d)
	}
	imgs, _ := e.store.GetDeploymentImages(context.Background(), d.ID)
	if len(imgs) != 1 || imgs[0].Image != "ghcr.io/acme/app/web:sha" || !imgs[0].Reused {
		t.Fatalf("images: %+v", imgs)
	}
	if len(e.tasksOf(core.TaskDeploy)) != 1 {
		t.Fatal("not queued")
	}
}

func TestGetDeployment(t *testing.T) {
	e := newEnv(t)
	v := e.project("gd", false, webSvc("web"))
	d := e.goLive(v.Envs[0].ID, "img:1")
	e.store.SetCompose(context.Background(), d.ID, []byte("sealed"), "services: {}\n")
	var out struct {
		deploymentView
		ProjectSlug string `json:"projectSlug"`
		Env         string `json:"env"`
		Compose     string `json:"compose"`
		Images      []struct {
			Service, Image string
			Reused         bool
		} `json:"images"`
	}
	e.ok(200, "GET", "/api/deployments/"+itoa(d.ID), nil, &out)
	if out.ProjectSlug != "gd" || out.Env != "prod" || out.Compose != "services: {}\n" || len(out.Images) != 1 || out.Images[0].Service != "web" {
		t.Fatalf("%+v", out)
	}
	e.fail(404, "GET", "/api/deployments/99999", nil)
	e.fail(404, "GET", "/api/deployments/zero", nil)
}

func TestCancelDeployment(t *testing.T) {
	e := newEnv(t)
	v := e.project("cn", false, webSvc("web"))
	ctx := context.Background()

	var q deploymentView
	e.ok(201, "POST", depPath("cn", "prod"), nil, &q)
	e.ok(202, "POST", "/api/deployments/"+itoa(q.ID)+"/cancel", nil, nil)
	if d, _ := e.store.GetDeployment(ctx, q.ID); d.Status != core.DeployCanceled {
		t.Fatalf("queued: %s", d.Status)
	}
	e.fail(409, "POST", "/api/deployments/"+itoa(q.ID)+"/cancel", nil) // finished
	done := e.goLive(v.Envs[0].ID)
	e.fail(409, "POST", "/api/deployments/"+itoa(done.ID)+"/cancel", nil)

	// Running in the worker: it stops it.
	var r deploymentView
	e.ok(201, "POST", depPath("cn", "prod"), nil, &r)
	e.store.SetDeploymentStatus(ctx, r.ID, core.DeployBuilding, "")
	e.worker.cancelResult[r.ID] = true
	e.ok(202, "POST", "/api/deployments/"+itoa(r.ID)+"/cancel", nil, nil)
	// Running but too late.
	e.worker.cancelResult[r.ID] = false
	e.fail(409, "POST", "/api/deployments/"+itoa(r.ID)+"/cancel", nil)
	e.fail(404, "POST", "/api/deployments/99999/cancel", nil)
}

func TestJobs(t *testing.T) {
	e := newEnv(t)
	v := e.project("jb", false, webSvc("web"), jobSvc("nightly"))
	job, web := serviceID(v, "nightly"), serviceID(v, "web")
	p := envPath("jb", "prod", "/services/"+itoa(job)+"/runs")

	var runs []core.JobRun
	e.ok(200, "GET", p, nil, &runs)
	if runs == nil || len(runs) != 0 {
		t.Fatalf("%v", runs)
	}
	e.fail(409, "POST", p, nil) // nothing live
	e.goLive(v.Envs[0].ID)
	e.ok(202, "POST", p, nil, nil)
	e.ok(202, "POST", p, nil, nil) // double click: one task
	tasks := e.tasksOf(core.TaskRunJob)
	if len(tasks) != 1 || tasks[0].Lock != jobLock(v.Envs[0].ID, job) || e.worker.wakeCount() == 0 {
		t.Fatalf("%+v", tasks)
	}
	run, _ := e.store.StartJobRun(context.Background(), v.Envs[0].ID, job, core.TriggerManual)
	e.store.FinishJobRun(context.Background(), run.ID, 3)
	e.ok(200, "GET", p, nil, &runs)
	if len(runs) != 1 || runs[0].ExitCode == nil || *runs[0].ExitCode != 3 {
		t.Fatalf("%+v", runs)
	}
	e.fail(409, "POST", envPath("jb", "prod", "/services/"+itoa(web)+"/runs"), nil)
	e.fail(404, "GET", envPath("jb", "prod", "/services/99999/runs"), nil)
}

func TestJobRunLog(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(rollout.JobLogPath(e.logDir, 7), []byte("hello\nwörld\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body := e.call("GET", "/api/job-runs/7/log", nil)
	if code != 200 || string(body) != "hello\nwörld\n" {
		t.Fatalf("%d %q", code, body)
	}
	for _, p := range []string{"/api/job-runs/8/log", "/api/job-runs/abc/log", "/api/job-runs/0/log", "/api/job-runs/-1/log", "/api/job-runs/..%2f..%2fetc%2fpasswd/log"} {
		if code, _ := e.call("GET", p, nil); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
	// Content type is plain text with nosniff from SecurityHeaders.
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/job-runs/7/log", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatal(resp.Header.Get("Content-Type"))
	}
}

func TestConcurrentDeploys(t *testing.T) {
	e := newEnv(t)
	e.project("cc", false, webSvc("web"))
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 3 {
			case 0:
				e.call("POST", depPath("cc", "prod"), nil)
			case 1:
				e.call("GET", depPath("cc", "prod"), nil)
			default:
				e.call("PUT", envPath("cc", "prod", "/vars"), map[string]any{"vars": []map[string]any{{"key": "K" + itoa(int64(i)), "value": "v"}}})
			}
		}()
	}
	wg.Wait()
	var list []deploymentView
	e.ok(200, "GET", depPath("cc", "prod"), nil, &list)
	queued := 0
	for _, d := range list {
		if d.Status == core.DeployQueued {
			queued++
		}
	}
	if len(list) != 4 || queued != 1 {
		t.Fatalf("%d deployments, %d queued (newest only should stay queued)", len(list), queued)
	}
}
