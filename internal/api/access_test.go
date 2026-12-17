package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// accessEnv has two projects, a deployment, a job run and a running service
// in each.
type accessEnv struct {
	*env
	a, b       projectView
	depA, depB core.Deployment
	runA, runB int64
}

func newAccessEnv(t *testing.T) *accessEnv {
	e := newEnv(t)
	x := &accessEnv{env: e}
	x.a = e.project("alpha", false)
	x.b = e.project("beta", false)
	x.depA = e.goLive(x.a.Envs[0].ID, "img-a")
	x.depB = e.goLive(x.b.Envs[0].ID, "img-b")
	x.runA = x.jobRun(x.a)
	x.runB = x.jobRun(x.b)
	e.worker.status = worker.Status{CaddyRunning: true, Services: []worker.ServiceStatus{
		{Project: "alpha", Env: "prod", Service: "web", State: "running"},
		{Project: "beta", Env: "prod", Service: "web", State: "running"},
	}}
	return x
}

// jobRun records a run of the project's job and writes its log.
func (x *accessEnv) jobRun(p projectView) int64 {
	x.t.Helper()
	var svc core.Service
	for _, s := range p.Services {
		if s.Type == core.ServiceJob {
			svc = s
		}
	}
	run, err := x.store.StartJobRun(x.t.Context(), p.Envs[0].ID, svc.ID, core.TriggerManual)
	if err != nil {
		x.t.Fatal(err)
	}
	if err := os.WriteFile(rollout.JobLogPath(x.logDir, run.ID), []byte("done\n"), 0o600); err != nil {
		x.t.Fatal(err)
	}
	return run.ID
}

func principals(a, b projectView) map[string]core.Principal {
	return map[string]core.Principal{
		"owner":         {UserID: 1, Username: "owner", Role: core.RoleOwner},
		"admin":         {UserID: 2, Username: "ada", Role: core.RoleAdmin},
		"dev-all":       {UserID: 3, Username: "dan", Role: core.RoleDeveloper, AllProjects: true},
		"dev-alpha":     {UserID: 4, Username: "dee", Role: core.RoleDeveloper, ProjectIDs: []int64{a.ID}},
		"dev-no-access": {UserID: 5, Username: "dot", Role: core.RoleDeveloper},
	}
}

func TestAdminOnlyRoutes(t *testing.T) {
	x := newAccessEnv(t)
	routes := []struct{ method, path string }{
		{"GET", "/api/repos"},
		{"POST", "/api/repos/sync"},
		{"POST", "/api/repos/1/scan"},
		{"GET", "/api/repos/1/scan"},
		{"POST", "/api/projects"},
		{"DELETE", "/api/projects/alpha"},
		{"POST", "/api/server/cleanup"},
	}
	for who, p := range principals(x.a, x.b) {
		admin := p.CanAdmin()
		for _, rt := range routes {
			code, body := x.callAs(&p, rt.method, rt.path, nil)
			if admin && (code == http.StatusForbidden || code == http.StatusUnauthorized) {
				t.Errorf("%s %s %s: status %d, want it to pass the guard", who, rt.method, rt.path, code)
			}
			if !admin {
				if code != http.StatusForbidden {
					t.Errorf("%s %s %s: status %d, want 403", who, rt.method, rt.path, code)
				}
				var eb errorBody
				if json.Unmarshal(body, &eb); eb.Error != "admins only" {
					t.Errorf("%s %s %s: error %q", who, rt.method, rt.path, eb.Error)
				}
			}
		}
	}
	// Nothing was deleted or queued by the developers.
	if n := len(x.tasksOf(core.TaskCleanup)); n != 1 {
		t.Errorf("%d cleanup tasks, want 1 (admin and owner share one lock)", n)
	}
}

func TestProjectRoutesAreScoped(t *testing.T) {
	x := newAccessEnv(t)
	scoped := func(slug string, depID int64, runID int64) []struct{ method, path string } {
		d, r := strconv.FormatInt(depID, 10), strconv.FormatInt(runID, 10)
		return []struct{ method, path string }{
			{"GET", "/api/projects/" + slug},
			{"PATCH", "/api/projects/" + slug},
			{"GET", "/api/projects/" + slug + "/envs/prod/vars"},
			{"GET", "/api/projects/" + slug + "/envs/prod/deployments"},
			{"POST", "/api/projects/" + slug + "/envs/prod/deployments"},
			{"GET", "/api/deployments/" + d},
			{"POST", "/api/deployments/" + d + "/cancel"},
			{"GET", "/api/deployments/" + d + "/log"},
			{"GET", "/api/job-runs/" + r + "/log"},
		}
	}
	for who, p := range principals(x.a, x.b) {
		for _, rt := range scoped("beta", x.depB.ID, x.runB) {
			code, _ := x.callAs(&p, rt.method, rt.path, nil)
			sees := p.CanProject(x.b.ID)
			if sees && code == http.StatusNotFound {
				t.Errorf("%s %s %s: status 404 for a project the user can use", who, rt.method, rt.path)
			}
			if !sees && code != http.StatusNotFound {
				t.Errorf("%s %s %s: status %d, want 404", who, rt.method, rt.path, code)
			}
		}
		for _, rt := range scoped("alpha", x.depA.ID, x.runA) {
			code, _ := x.callAs(&p, rt.method, rt.path, nil)
			if p.CanProject(x.a.ID) && code == http.StatusNotFound {
				t.Errorf("%s %s %s: status 404 for a project the user can use", who, rt.method, rt.path)
			}
		}
	}
}

// A scoped developer cannot tell a hidden project from one that is missing.
func TestHiddenProjectLooksMissing(t *testing.T) {
	x := newAccessEnv(t)
	dev := principals(x.a, x.b)["dev-alpha"]
	for _, path := range []string{
		"/api/projects/beta", "/api/projects/nope", "/api/projects/Bad_Slug",
		"/api/deployments/" + strconv.FormatInt(x.depB.ID, 10), "/api/deployments/99999", "/api/deployments/x",
		"/api/job-runs/" + strconv.FormatInt(x.runB, 10) + "/log", "/api/job-runs/99999/log",
	} {
		code, body := x.callAs(&dev, "GET", path, nil)
		if code != http.StatusNotFound || string(body) != `{"error":"not found"}`+"\n" {
			t.Errorf("GET %s: %d %q", path, code, body)
		}
	}
}

func TestListsAreFiltered(t *testing.T) {
	x := newAccessEnv(t)
	for who, p := range principals(x.a, x.b) {
		var projects []projectView
		code, raw := x.callAs(&p, "GET", "/api/projects", nil)
		if code != http.StatusOK || json.Unmarshal(raw, &projects) != nil {
			t.Fatalf("%s: GET /api/projects: %d %s", who, code, raw)
		}
		var srv struct {
			CaddyRunning bool                   `json:"caddyRunning"`
			Services     []worker.ServiceStatus `json:"services"`
		}
		code, raw = x.callAs(&p, "GET", "/api/server", nil)
		if code != http.StatusOK || json.Unmarshal(raw, &srv) != nil {
			t.Fatalf("%s: GET /api/server: %d %s", who, code, raw)
		}
		want := 0
		for _, id := range []int64{x.a.ID, x.b.ID} {
			if p.CanProject(id) {
				want++
			}
		}
		if len(projects) != want || len(srv.Services) != want {
			t.Errorf("%s: %d projects and %d services, want %d", who, len(projects), len(srv.Services), want)
		}
		if who == "dev-alpha" && (projects[0].Slug != "alpha" || srv.Services[0].Project != "alpha") {
			t.Errorf("dev-alpha sees %q / %q", projects[0].Slug, srv.Services[0].Project)
		}
		if !srv.CaddyRunning {
			t.Errorf("%s: caddy status is hidden", who)
		}
		if code, _ := x.callAs(&p, "GET", "/api/dns-check?host=a.example.com", nil); code == http.StatusForbidden || code == http.StatusUnauthorized {
			t.Errorf("%s: dns-check status %d", who, code)
		}
	}
}

func TestDeveloperDeploysAndIsRecorded(t *testing.T) {
	x := newAccessEnv(t)
	dev := principals(x.a, x.b)["dev-alpha"]

	var dep deploymentView
	code, raw := x.callAs(&dev, "POST", "/api/projects/alpha/envs/prod/deployments", nil)
	if code != http.StatusCreated || json.Unmarshal(raw, &dep) != nil {
		t.Fatalf("deploy: %d %s", code, raw)
	}
	if dep.TriggeredBy != "dee" {
		t.Errorf("triggeredBy %q, want dee", dep.TriggeredBy)
	}
	var got struct {
		TriggeredBy string `json:"triggeredBy"`
	}
	code, raw = x.callAs(&dev, "GET", "/api/deployments/"+strconv.FormatInt(dep.ID, 10), nil)
	if code != http.StatusOK || json.Unmarshal(raw, &got) != nil || got.TriggeredBy != "dee" {
		t.Errorf("GET deployment: %d %s", code, raw)
	}

	// A rollback is recorded too: depA is replaced once another goes live.
	x.goLive(x.a.Envs[0].ID, "img-a2")
	var rb deploymentView
	code, raw = x.callAs(&dev, "POST", "/api/projects/alpha/envs/prod/deployments", map[string]any{"rollbackTo": x.depA.ID})
	if code != http.StatusCreated || json.Unmarshal(raw, &rb) != nil || rb.TriggeredBy != "dee" {
		t.Errorf("rollback: %d %s", code, raw)
	}

	// Not on a project outside the assignment.
	if code, _ := x.callAs(&dev, "POST", "/api/projects/beta/envs/prod/deployments", nil); code != http.StatusNotFound {
		t.Errorf("deploy beta: %d, want 404", code)
	}
}

func TestOwnerImportsAndDeploysWithName(t *testing.T) {
	e := newEnv(t)
	v := e.project("gamma", true)
	deps, err := e.store.ListDeployments(t.Context(), v.Envs[0].ID, 0, 10)
	if err != nil || len(deps) != 1 {
		t.Fatalf("deployments %v, err %v", deps, err)
	}
	if deps[0].TriggeredBy != "owner" {
		t.Errorf("triggeredBy %q, want owner", deps[0].TriggeredBy)
	}
}

func TestNobodyLoggedIn(t *testing.T) {
	x := newAccessEnv(t)
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/projects"},
		{"GET", "/api/projects/alpha"},
		{"GET", "/api/repos"},
		{"GET", "/api/server"},
		{"GET", "/api/deployments/1"},
		{"GET", "/api/job-runs/1/log"},
		{"GET", "/api/events"},
	} {
		code, body := x.callAnon(rt.method, rt.path, nil)
		var eb errorBody
		json.Unmarshal(body, &eb)
		if code != http.StatusUnauthorized || eb.Error != "log in first" {
			t.Errorf("%s %s: %d %s", rt.method, rt.path, code, body)
		}
	}
}
