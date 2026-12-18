package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestCreateProject(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	var v projectView
	e.ok(http.StatusCreated, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "app", "buildMode": "server", "branch": "release",
		"services": []map[string]any{apiSvc("api"), webSvc("web"), jobSvc("nightly")},
		"vars": []map[string]any{
			{"key": "DATABASE_URL", "value": "postgres://secret"},
			{"service": "web", "key": "NEXT_PUBLIC_API", "value": "https://x"},
			{"key": "DATABASE_URL", "value": "postgres://last"},
		},
	}, &v)

	if v.Slug != "app" || v.RepoFullName != "acme/app" || v.BuildMode != core.BuildServer || len(v.Services) != 3 || len(v.Envs) != 2 {
		t.Fatalf("project: %+v", v.Project)
	}
	prod, dev := v.Envs[0], v.Envs[1]
	if prod.Name != core.EnvProd || prod.Branch != "release" || !prod.Enabled || dev.Name != core.EnvDev || dev.Enabled {
		t.Fatalf("envs: %+v %+v", prod, dev)
	}
	hosts := map[string]bool{}
	for _, r := range prod.Routes {
		hosts[r.Host] = true
	}
	for _, r := range dev.Routes {
		hosts[r.Host] = true
	}
	// web (a frontend) is the main service, whatever the order.
	for _, h := range []string{"app.apps.test", "app-api.apps.test", "app-dev.apps.test", "app-api-dev.apps.test"} {
		if !hosts[h] {
			t.Errorf("missing host %s in %v", h, hosts)
		}
	}
	if len(hosts) != 4 {
		t.Errorf("hosts: %v", hosts)
	}
	if prod.Latest == nil || prod.Latest.Status != core.DeployQueued || prod.Latest.Trigger != core.TriggerManual {
		t.Fatalf("first deployment: %+v", prod.Latest)
	}
	// The deploy task holds the environment lock, and the worker was woken.
	tasks := e.tasksOf(core.TaskDeploy)
	if len(tasks) != 1 || tasks[0].Lock != envLock(prod.ID) {
		t.Fatalf("tasks: %+v", tasks)
	}
	if e.worker.wakeCount() == 0 {
		t.Error("worker not woken")
	}
	// Values are sealed, last duplicate wins, public prefixes build at build time.
	vars, _ := e.store.ListEnvVars(context.Background(), v.ID, core.EnvProd)
	if len(vars) != 2 {
		t.Fatalf("vars: %+v", vars)
	}
	for _, ev := range vars {
		plain, err := e.opener.Open(ev.Ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Key {
		case "DATABASE_URL":
			if string(plain) != "postgres://last" || ev.BuildTime {
				t.Errorf("DATABASE_URL: %q build=%v", plain, ev.BuildTime)
			}
		case "NEXT_PUBLIC_API":
			if !ev.BuildTime || ev.ServiceID == 0 {
				t.Errorf("NEXT_PUBLIC_API: %+v", ev)
			}
		}
	}
	// No value is in the response.
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "postgres") {
		t.Fatal("value leaked")
	}
}

func TestCreateProjectMainService(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	var v projectView
	e.ok(http.StatusCreated, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "shop", "buildMode": "server", "deploy": false, "mainService": "api",
		"services": []map[string]any{webSvc("web"), apiSvc("api")},
	}, &v)
	hosts := map[string]bool{}
	for _, r := range v.Envs[0].Routes {
		hosts[r.Host] = true
	}
	if !hosts["shop.apps.test"] || !hosts["shop-web.apps.test"] {
		t.Fatalf("hosts: %v", hosts)
	}
	for _, r := range v.Envs[0].Routes {
		if r.Host == "shop.apps.test" && r.ServiceID != serviceID(v, "api") {
			t.Fatal("bare host does not point at the main service")
		}
	}
	if v.Envs[0].Latest != nil || len(e.tasksOf(core.TaskDeploy)) != 0 {
		t.Fatal("deploy=false must not deploy")
	}
	e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "other", "buildMode": "server", "mainService": "nope",
		"services": []map[string]any{webSvc("web")},
	})
}

func serviceID(v projectView, name string) int64 {
	for _, s := range v.Services {
		if s.Name == name {
			return s.ID
		}
	}
	return 0
}

func TestCreateProjectActionsDoesNotDeploy(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	var v projectView
	e.ok(http.StatusCreated, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "act", "buildMode": "actions", "services": []map[string]any{webSvc("web")},
	}, &v)
	if v.Envs[0].Latest != nil || len(e.tasksOf(core.TaskDeploy)) != 0 {
		t.Fatal("actions projects wait for the workflow")
	}
}

func TestCreateProjectValidation(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	long := strings.Repeat("x", 600)
	body := map[string]any{
		"repoId": 99, "slug": "Bad_Slug", "branch": "bad..branch", "buildMode": "docker", "composeFile": "../x",
		"services": []map[string]any{
			{"name": "web", "type": "web", "framework": "nextjs"},                           // no port
			{"name": "web", "type": "web", "framework": "nextjs", "port": 70000},            // dup + port
			{"name": "job", "type": "worker", "framework": "node", "schedule": "* * * * *"}, // schedule on non-job
			{"name": "j2", "type": "job", "framework": "node", "schedule": "not cron"},      // bad cron
			{"name": "w", "type": "wat", "framework": "cobol"},                              // enums
			{"name": "r", "type": "worker", "framework": "node", "root": "/abs", "context": "a/../b", "watchPaths": []string{"ok", "back\\slash"}},
			{"name": "c", "type": "worker", "framework": "node", "startCommand": "a\nb", "buildCommand": "x\x00y", "memoryMb": 5, "cpus": 500},
			{"name": "d", "type": "worker", "framework": "node", "dockerfile": long},
			{"name": "e", "type": "worker", "framework": "node", "healthPath": "nope", "root": "tab\there"},
		},
		"vars": []map[string]any{{"key": "1BAD", "value": "x"}, {"service": "ghost", "key": "OK", "value": "x"}},
	}
	eb := e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", body)
	for _, k := range []string{
		"repoId", "slug", "branch", "buildMode", "composeFile",
		"services[0].port", "services[1].name", "services[1].port", "services[2].schedule", "services[3].schedule",
		"services[4].type", "services[4].framework", "services[5].root", "services[5].context", "services[5].watchPaths[1]",
		"services[6].startCommand", "services[6].buildCommand", "services[6].memoryMb", "services[6].cpus",
		"services[7].dockerfile", "services[8].healthPath", "services[8].root", "vars[0].key", "vars[1].service",
	} {
		if eb.Fields[k] == "" {
			t.Errorf("no field error for %s (got %v)", k, eb.Fields)
		}
	}
}

func TestStrictBody(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	eb := e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", `{"repoId":1,"slug":"a","buildMode":"server","services":[],"extra":1}`)
	if eb.Fields["extra"] == "" {
		t.Errorf("unknown field not named: %+v", eb)
	}
	e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", `{"repoId":1} {"x":1}`)
	e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", `{"repoId":`)
	e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", ``)
	eb = e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", `{"repoId":"one"}`)
	if eb.Fields["repoId"] == "" {
		t.Errorf("type error not on the field: %+v", eb)
	}
	big := `{"slug":"` + strings.Repeat("a", 2<<20) + `"}`
	e.fail(http.StatusRequestEntityTooLarge, "POST", "/api/projects", big)
}

func TestCreateProjectConflicts(t *testing.T) {
	e := newEnv(t)
	e.project("app", false)
	// Same slug.
	eb := e.fail(http.StatusConflict, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "app", "buildMode": "server", "services": []map[string]any{webSvc("web")},
	})
	if eb.Fields["slug"] == "" {
		t.Errorf("fields: %v", eb.Fields)
	}
	// "app" with service "api" owns app-api.apps.test; this slug wants it as its bare host.
	eb = e.fail(http.StatusConflict, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "app-api", "buildMode": "server", "services": []map[string]any{webSvc("web")},
	})
	if !strings.Contains(eb.Fields["slug"], "project app") {
		t.Errorf("host collision not explained: %v", eb.Fields)
	}
	// The dashboard's own host.
	eb = e.fail(http.StatusConflict, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "shiplet", "buildMode": "server", "services": []map[string]any{webSvc("web")},
	})
	if !strings.Contains(eb.Fields["slug"], "dashboard") {
		t.Errorf("dashboard host: %v", eb.Fields)
	}
	// A name too long for a DNS label is a plain 422.
	eb = e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": strings.Repeat("a", 38), "buildMode": "server",
		"services": []map[string]any{webSvc("web"), apiSvc(strings.Repeat("b", 28))},
	})
	if eb.Fields["services[1].name"] == "" {
		t.Errorf("long host: %v", eb.Fields)
	}
}

func TestCreateProjectSameSlugRace(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	var wg sync.WaitGroup
	var created, conflicts atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.call("POST", "/api/projects", map[string]any{
				"repoId": 1, "slug": "race", "buildMode": "server", "services": []map[string]any{webSvc("web")},
			})
			switch code {
			case http.StatusCreated:
				created.Add(1)
			case http.StatusConflict:
				conflicts.Add(1)
			default:
				t.Errorf("status %d", code)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 || conflicts.Load() != 7 {
		t.Fatalf("created %d conflicts %d", created.Load(), conflicts.Load())
	}
	if n := len(e.tasksOf(core.TaskDeploy)); n != 1 {
		t.Fatalf("%d deploy tasks", n)
	}
}

func TestListGetPatchProject(t *testing.T) {
	e := newEnv(t)
	var list []projectView
	e.ok(200, "GET", "/api/projects", nil, &list)
	if list == nil || len(list) != 0 {
		t.Fatalf("empty list must be [] not null: %v", list)
	}
	e.project("one", false)
	e.project("two", false, webSvc("web"))
	e.ok(200, "GET", "/api/projects", nil, &list)
	if len(list) != 2 || list[0].Slug != "one" {
		t.Fatalf("list: %+v", list)
	}
	var v projectView
	e.ok(200, "GET", "/api/projects/one", nil, &v)
	if len(v.Services) != 3 || v.Envs[0].Routes == nil {
		t.Fatalf("get: %+v", v)
	}
	e.fail(404, "GET", "/api/projects/missing", nil)
	e.fail(404, "GET", "/api/projects/Bad_Slug", nil)

	e.ok(200, "PATCH", "/api/projects/one", map[string]any{"buildMode": "actions"}, &v)
	if v.BuildMode != core.BuildActions {
		t.Fatal("build mode not changed")
	}
	e.fail(422, "PATCH", "/api/projects/one", map[string]any{"buildMode": "magic"})
	e.fail(422, "PATCH", "/api/projects/one", map[string]any{"slug": "other"})
}

func TestDeleteProject(t *testing.T) {
	e := newEnv(t)
	v := e.project("gone", true)
	e.fail(422, "DELETE", "/api/projects/gone", map[string]any{"confirm": "nope"})
	e.fail(422, "DELETE", "/api/projects/gone", nil)
	e.ok(202, "DELETE", "/api/projects/gone", map[string]any{"confirm": "gone", "deleteData": true}, nil)
	e.fail(404, "GET", "/api/projects/gone", nil)

	tasks := e.tasksOf(core.TaskRemoveEnv)
	if len(tasks) != 2 {
		t.Fatalf("remove_env tasks: %+v", tasks)
	}
	locks := map[string]bool{}
	for _, tk := range tasks {
		locks[tk.Lock] = true
		var p core.TaskRemoveEnvPayload
		if err := json.Unmarshal([]byte(tk.Payload), &p); err != nil || p.ProjectSlug != "gone" || !p.DeleteData {
			t.Errorf("payload %s", tk.Payload)
		}
	}
	if !locks[envLock(v.Envs[0].ID)] || !locks[envLock(v.Envs[1].ID)] {
		t.Errorf("locks: %v", locks)
	}
	// The first deployment was still queued: the worker was asked to stop it.
	if len(e.worker.cancels) != 1 || e.worker.cancels[0] != v.Envs[0].Latest.ID {
		t.Errorf("cancel calls: %v", e.worker.cancels)
	}
}

func TestServices(t *testing.T) {
	e := newEnv(t)
	v := e.project("svc", false, webSvc("web"))
	var s core.Service
	e.ok(201, "POST", "/api/projects/svc/services", apiSvc("api"), &s)
	if s.ID == 0 || s.ProjectID != v.ID || s.HealthPath != "/" || s.Root != "." {
		t.Fatalf("service: %+v", s)
	}
	var p projectView
	e.ok(200, "GET", "/api/projects/svc", nil, &p)
	hosts := map[string]bool{}
	for _, en := range p.Envs {
		for _, r := range en.Routes {
			hosts[r.Host] = true
		}
	}
	if !hosts["svc-api.apps.test"] || !hosts["svc-api-dev.apps.test"] {
		t.Fatalf("new web service has no default routes: %v", hosts)
	}
	e.fail(409, "POST", "/api/projects/svc/services", apiSvc("api"))
	eb := e.fail(422, "POST", "/api/projects/svc/services", map[string]any{"name": "x", "type": "web", "framework": "node"})
	if eb.Fields["port"] == "" {
		t.Errorf("fields: %v", eb.Fields)
	}

	upd := apiSvc("api")
	upd["port"] = 9000
	upd["watchPaths"] = []string{"services/api"}
	var u core.Service
	e.ok(200, "PUT", "/api/projects/svc/services/"+itoa(s.ID), upd, &u)
	if u.Port != 9000 || len(u.WatchPaths) != 1 {
		t.Fatalf("updated: %+v", u)
	}
	upd["name"] = "web" // taken
	e.fail(409, "PUT", "/api/projects/svc/services/"+itoa(s.ID), upd)
	upd["name"] = "api"
	upd["id"] = 5 // not part of ServiceInput
	e.fail(422, "PUT", "/api/projects/svc/services/"+itoa(s.ID), upd)
	e.fail(404, "PUT", "/api/projects/svc/services/99999", apiSvc("zz"))

	// A type change needs no immediate action: no task.
	n := len(e.tasks())
	w := webSvc("api")
	w["type"] = "worker"
	delete(w, "port")
	e.ok(200, "PUT", "/api/projects/svc/services/"+itoa(s.ID), w, &u)
	if u.Type != core.ServiceWorker || len(e.tasks()) != n {
		t.Fatalf("type change: %+v, tasks %d->%d", u, n, len(e.tasks()))
	}

	e.ok(204, "DELETE", "/api/projects/svc/services/"+itoa(s.ID), nil, nil)
	e.fail(404, "DELETE", "/api/projects/svc/services/"+itoa(s.ID), nil)
	e.fail(409, "DELETE", "/api/projects/svc/services/"+itoa(serviceID(v, "web")), nil) // the last one
	// A service of another project is invisible.
	other := e.project("other", false, webSvc("web"))
	e.fail(404, "PUT", "/api/projects/svc/services/"+itoa(serviceID(other, "web")), webSvc("web"))
	e.fail(404, "DELETE", "/api/projects/svc/services/"+itoa(serviceID(other, "web")), nil)
}

func itoa(n int64) string { return strconvFormat(n) }

func TestWorkflow(t *testing.T) {
	calls := 0
	e := newEnv(t, func(o *Options) {
		o.WorkflowFile = func(_ context.Context, p core.Project, s []core.Service) (string, string, string, string, error) {
			calls++
			return ".github/workflows/shiplet.yml", "name: x\n", "https://github.com/commit", "https://github.com/runs", nil
		}
	})
	e.project("wf", false, webSvc("web"))
	e.fail(409, "GET", "/api/projects/wf/workflow", nil) // server mode
	e.ok(200, "PATCH", "/api/projects/wf", map[string]any{"buildMode": "actions"}, nil)
	var out map[string]string
	e.ok(200, "GET", "/api/projects/wf/workflow", nil, &out)
	if out["path"] == "" || out["content"] == "" || out["commitUrl"] == "" || out["runsUrl"] == "" || calls != 1 {
		t.Fatalf("%v", out)
	}
	none := newEnv(t)
	none.project("wf", false, webSvc("web"))
	none.fail(404, "GET", "/api/projects/wf/workflow", nil)
}

// Values can be given for dev as well as prod, and a value sealed by a scan
// is stored as it is, without ever being in clear here.
func TestCreateProjectEnvAndSealedVars(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	sealedSecret, err := e.opener.Seal([]byte("from-the-file"))
	if err != nil {
		t.Fatal(err)
	}
	sealed := base64.StdEncoding.EncodeToString(sealedSecret)
	var v projectView
	e.ok(http.StatusCreated, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": "app", "buildMode": "server", "deploy": false,
		"services": []map[string]any{webSvc("web"), apiSvc("api")},
		"vars": []map[string]any{
			{"key": "MODE", "value": "prod-mode"},
			{"key": "MODE", "env": "dev", "value": "dev-mode"},
			{"service": "api", "env": "dev", "key": "TOKEN", "sealed": sealed},
			{"service": "api", "env": "prod", "key": "TOKEN", "sealed": sealed},
			{"key": "NEXT_PUBLIC_URL", "env": "dev", "value": "https://dev"},
		},
	}, &v)

	open := func(env core.EnvName) map[string]string {
		vars, err := e.store.ListEnvVars(context.Background(), v.ID, env)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, ev := range vars {
			plain, err := e.opener.Open(ev.Ciphertext)
			if err != nil {
				t.Fatal(err)
			}
			k := ev.Key
			if ev.ServiceID != 0 {
				k = "api." + k
			}
			out[k] = string(plain)
			if ev.Key == "NEXT_PUBLIC_URL" && !ev.BuildTime {
				t.Errorf("public key is not a build value in %s", env)
			}
		}
		return out
	}
	prod, dev := open(core.EnvProd), open(core.EnvDev)
	if len(prod) != 2 || prod["MODE"] != "prod-mode" || prod["api.TOKEN"] != "from-the-file" {
		t.Errorf("prod: %v", prod)
	}
	if len(dev) != 3 || dev["MODE"] != "dev-mode" || dev["api.TOKEN"] != "from-the-file" || dev["NEXT_PUBLIC_URL"] != "https://dev" {
		t.Errorf("dev: %v", dev)
	}
}

func TestCreateProjectRejectsBadVars(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	sealedSecret, _ := e.opener.Seal([]byte("x"))
	sealed := base64.StdEncoding.EncodeToString(sealedSecret)
	for name, c := range map[string]struct {
		v     map[string]any
		field string
	}{
		"test environment": {map[string]any{"key": "A", "value": "1", "env": "test"}, "vars[0].env"},
		"unknown":          {map[string]any{"key": "A", "value": "1", "env": "staging"}, "vars[0].env"},
		"not base64":       {map[string]any{"key": "A", "sealed": "%%%"}, "vars[0].sealed"},
		"not sealed":       {map[string]any{"key": "A", "sealed": base64.StdEncoding.EncodeToString([]byte("plain"))}, "vars[0].sealed"},
		"value and sealed": {map[string]any{"key": "A", "value": "1", "sealed": sealed}, "vars[0].sealed"},
		"too large":        {map[string]any{"key": "A", "sealed": base64.StdEncoding.EncodeToString([]byte(ageHeader + strings.Repeat("x", maxValueBytes+2048)))}, "vars[0].sealed"},
	} {
		eb := e.fail(http.StatusUnprocessableEntity, "POST", "/api/projects", map[string]any{
			"repoId": 1, "slug": "app", "buildMode": "server",
			"services": []map[string]any{webSvc("web")}, "vars": []map[string]any{c.v},
		})
		if eb.Fields[c.field] == "" {
			t.Errorf("%s: fields %v", name, eb.Fields)
		}
	}
}

func TestPatchProjectComposeFile(t *testing.T) {
	e := newEnv(t)
	v := e.project("cf", false, webSvc("web"))
	e.goLive(v.Envs[0].ID)
	pending := func() bool {
		var p projectView
		e.ok(200, "GET", "/api/projects/cf", nil, &p)
		return p.Envs[0].PendingChanges
	}
	if pending() {
		t.Fatal("pending right after going live")
	}

	// Saving the value it already has changes nothing.
	e.ok(200, "PATCH", "/api/projects/cf", map[string]any{"composeFile": ""}, nil)
	if pending() {
		t.Fatal("an unchanged source is not a pending change")
	}

	var p projectView
	e.ok(200, "PATCH", "/api/projects/cf", map[string]any{"composeFile": " deploy/compose.yaml "}, &p)
	if p.ComposeFile != "deploy/compose.yaml" || !pending() {
		t.Fatalf("compose file %q, pending %v", p.ComposeFile, pending())
	}
	e.ok(200, "GET", "/api/projects/cf", nil, &p)
	if p.ComposeFile != "deploy/compose.yaml" {
		t.Fatalf("not saved: %q", p.ComposeFile)
	}

	// An absent field leaves it alone, and "" goes back to the services Shiplet keeps.
	e.ok(200, "PATCH", "/api/projects/cf", map[string]any{}, &p)
	if p.ComposeFile != "deploy/compose.yaml" {
		t.Fatalf("an empty patch changed it: %q", p.ComposeFile)
	}
	e.ok(200, "PATCH", "/api/projects/cf", map[string]any{"composeFile": ""}, &p)
	if p.ComposeFile != "" {
		t.Fatalf("not cleared: %q", p.ComposeFile)
	}

	for _, bad := range []string{"../compose.yaml", "/etc/compose.yaml", `a\b.yaml`} {
		eb := e.fail(http.StatusUnprocessableEntity, "PATCH", "/api/projects/cf", map[string]any{"composeFile": bad})
		if eb.Fields["composeFile"] == "" {
			t.Errorf("%q accepted: %+v", bad, eb)
		}
	}
}
