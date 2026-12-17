package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func envPath(slug string, name core.EnvName, rest string) string {
	return "/api/projects/" + slug + "/envs/" + string(name) + rest
}

func TestEnvPassword(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.BcryptCost = 0 }) // default cost
	v := e.project("pw", false, webSvc("web"))
	var ev envView
	e.ok(200, "PATCH", envPath("pw", "prod", ""), map[string]any{"authUser": "bob", "authPassword": "correct horse"}, &ev)
	if ev.AuthUser != "bob" {
		t.Fatalf("env: %+v", ev)
	}
	got, _ := e.store.GetEnvironment(context.Background(), v.Envs[0].ID)
	if !strings.HasPrefix(got.AuthHash, "$2a$12$") || bcrypt.CompareHashAndPassword([]byte(got.AuthHash), []byte("correct horse")) != nil {
		t.Fatalf("hash %q", got.AuthHash)
	}
	raw, _ := json.Marshal(ev)
	if strings.Contains(string(raw), "$2a$") {
		t.Fatal("hash leaked")
	}
	// Nothing live yet, so no reroute.
	if len(e.tasksOf(core.TaskReroute)) != 0 {
		t.Fatal("reroute without live deployment")
	}
}

func TestEnvPasswordRules(t *testing.T) {
	e := newEnv(t)
	e.project("pw", false, webSvc("web"))
	p := envPath("pw", "prod", "")
	for name, body := range map[string]map[string]any{
		"short":       {"authUser": "bob", "authPassword": "short"},
		"long":        {"authUser": "bob", "authPassword": strings.Repeat("x", 73)},
		"bad user":    {"authUser": "bob smith", "authPassword": "longenough1"},
		"no password": {"authUser": "bob"},
		"user length": {"authUser": strings.Repeat("u", 65), "authPassword": "longenough1"},
	} {
		eb := e.fail(422, "PATCH", p, body)
		if len(eb.Fields) == 0 {
			t.Errorf("%s: no fields", name)
		}
	}
	e.ok(200, "PATCH", p, map[string]any{"authUser": "bob", "authPassword": strings.Repeat("x", 72)}, nil)
	// 72 bytes of multi-byte characters is fine; 73 is not.
	e.fail(422, "PATCH", p, map[string]any{"authPassword": strings.Repeat("é", 37)})
	// Only the password: the user stays.
	var ev envView
	e.ok(200, "PATCH", p, map[string]any{"authPassword": "another-pass"}, &ev)
	if ev.AuthUser != "bob" {
		t.Fatal("user lost")
	}
	// An empty user turns the login off.
	e.ok(200, "PATCH", p, map[string]any{"authUser": ""}, &ev)
	got, _ := e.store.GetEnvironment(context.Background(), ev.ID)
	if ev.AuthUser != "" || got.AuthHash != "" {
		t.Fatalf("not cleared: %+v", got)
	}
}

func TestEnvChangesRerouteWhenLive(t *testing.T) {
	e := newEnv(t)
	v := e.project("rr", false, webSvc("web"))
	e.goLive(v.Envs[0].ID)
	e.ok(200, "PATCH", envPath("rr", "prod", ""), map[string]any{"authUser": "bob", "authPassword": "longenough1"}, nil)
	tasks := e.tasksOf(core.TaskReroute)
	if len(tasks) != 1 || tasks[0].Lock != envLock(v.Envs[0].ID) {
		t.Fatalf("reroute tasks: %+v", tasks)
	}
}

func TestEnvBranch(t *testing.T) {
	e := newEnv(t)
	v := e.project("br", false, webSvc("web"))
	e.fail(422, "PATCH", envPath("br", "prod", ""), map[string]any{"branch": "a b"})
	e.fail(422, "PATCH", envPath("br", "prod", ""), map[string]any{"branch": ""})
	var ev envView
	e.ok(200, "PATCH", envPath("br", "dev", ""), map[string]any{"branch": "staging/next"}, &ev)
	if ev.Branch != "staging/next" || ev.Enabled {
		t.Fatalf("%+v", ev)
	}
	e.fail(404, "PATCH", envPath("br", "stage", ""), map[string]any{})
	_ = v
}

func TestBranchNames(t *testing.T) {
	good := []string{"main", "dev", "feature/x", "release-1.2", "a.b", "ünï", "x@y"}
	bad := []string{"", "@", "-x", "/x", "x/", "x.", "a..b", "a b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", `a\b`,
		"a@{b", "a//b", ".hidden", "a/.b", "a.lock", "a/b.lock/c", "a\x00b", "a\tb", strings.Repeat("a", 256)}
	for _, b := range good {
		if validBranch(b) != nil {
			t.Errorf("%q should be valid", b)
		}
	}
	for _, b := range bad {
		if validBranch(b) == nil {
			t.Errorf("%q should be invalid", b)
		}
	}
}

func TestEnableDisable(t *testing.T) {
	e := newEnv(t)
	v := e.project("tog", true, webSvc("web"))
	prod, dev := v.Envs[0], v.Envs[1]

	// Enabling dev deploys its branch head.
	var ev envView
	e.ok(200, "PATCH", envPath("tog", "dev", ""), map[string]any{"enabled": true}, &ev)
	if !ev.Enabled || ev.Latest == nil || ev.Latest.Status != core.DeployQueued {
		t.Fatalf("enable: %+v", ev)
	}
	if d := e.tasksOf(core.TaskDeploy); len(d) != 2 || d[1].Lock != envLock(dev.ID) {
		t.Fatalf("deploy tasks: %+v", d)
	}

	// Prod: a live deployment with an active slot, plus a queued one.
	live := e.goLive(prod.ID)
	slots, _ := e.store.GetSlots(context.Background(), prod.ID)
	for _, s := range slots {
		e.store.SetActive(context.Background(), prod.ID, s.ServiceID, core.Blue)
	}
	queued, _ := e.store.GetDeployment(context.Background(), v.Envs[0].Latest.ID)
	if queued.Status != core.DeployQueued {
		// goLive superseded it, which is also fine; create another queued one.
		var d deploymentView
		e.ok(201, "POST", envPath("tog", "prod", "/deployments"), nil, &d)
		queued = d.Deployment
	}

	e.ok(200, "PATCH", envPath("tog", "prod", ""), map[string]any{"enabled": false}, &ev)
	if ev.Enabled || ev.LiveDeploymentID != 0 || ev.Live != nil {
		t.Fatalf("disable: %+v", ev)
	}
	rm := e.tasksOf(core.TaskRemoveEnv)
	if len(rm) != 1 || rm[0].Lock != envLock(prod.ID) {
		t.Fatalf("remove tasks: %+v", rm)
	}
	var p core.TaskRemoveEnvPayload
	json.Unmarshal([]byte(rm[0].Payload), &p)
	if p.DeleteData || p.Env != core.EnvProd || p.ProjectSlug != "tog" {
		t.Fatalf("payload: %+v", p)
	}
	ctx := context.Background()
	if d, _ := e.store.GetDeployment(ctx, queued.ID); d.Status != core.DeployCanceled {
		t.Errorf("queued deployment: %s", d.Status)
	}
	if d, _ := e.store.GetDeployment(ctx, live.ID); d.Status != core.DeployReplaced {
		t.Errorf("old live deployment: %s", d.Status)
	}
	slots, _ = e.store.GetSlots(ctx, prod.ID)
	for _, s := range slots {
		if s.Active != "" {
			t.Errorf("slot still active: %+v", s)
		}
	}
	// Deploying a disabled environment is refused; enabling deploys from scratch.
	e.fail(409, "POST", envPath("tog", "prod", "/deployments"), nil)
	before := len(e.tasksOf(core.TaskDeploy))
	e.ok(200, "PATCH", envPath("tog", "prod", ""), map[string]any{"enabled": true}, &ev)
	if len(e.tasksOf(core.TaskDeploy)) != before+1 {
		t.Fatal("enabling did not queue a deployment")
	}
}

func TestEnableActionsProjectWaitsForWorkflow(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(1, "acme/app")
	e.ok(201, "POST", "/api/projects", map[string]any{"repoId": 1, "slug": "act", "buildMode": "actions",
		"services": []map[string]any{webSvc("web")}}, nil)
	var ev envView
	e.ok(200, "PATCH", envPath("act", "dev", ""), map[string]any{"enabled": true}, &ev)
	if !ev.Enabled || len(e.tasksOf(core.TaskDeploy)) != 0 {
		t.Fatal("actions environments are deployed by the workflow")
	}
}

func TestVars(t *testing.T) {
	e := newEnv(t)
	v := e.project("vars", false, webSvc("web"), apiSvc("api"))
	p := envPath("vars", "prod", "/vars")
	var list []varView
	e.ok(200, "GET", p, nil, &list)
	if list == nil || len(list) != 0 {
		t.Fatalf("%v", list)
	}
	e.ok(200, "PUT", p, map[string]any{
		"dotenv": "# c\nexport A=1\nB=\"two words\"\nVITE_X=pub\n",
		"vars":   []map[string]any{{"key": "A", "value": "override"}, {"key": "C", "value": "3", "buildTime": true}},
	}, &list)
	got := map[string]varView{}
	for _, x := range list {
		got[x.Key] = x
	}
	if len(got) != 4 || !got["VITE_X"].Public || !got["VITE_X"].BuildTime || got["A"].BuildTime || !got["C"].BuildTime {
		t.Fatalf("list: %+v", list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "override") || strings.Contains(string(raw), "two words") {
		t.Fatal("value leaked")
	}
	vars, _ := e.store.ListEnvVars(context.Background(), v.ID, core.EnvProd)
	for _, ev := range vars {
		plain, _ := e.opener.Open(ev.Ciphertext)
		if ev.Key == "A" && string(plain) != "override" {
			t.Errorf("A = %q", plain)
		}
		if ev.Key == "B" && string(plain) != "two words" {
			t.Errorf("B = %q", plain)
		}
	}
	// Replacing a value keeps its build-time flag unless told otherwise.
	e.ok(200, "PUT", p, map[string]any{"vars": []map[string]any{{"key": "C", "value": "x"}}}, &list)
	for _, x := range list {
		if x.Key == "C" && !x.BuildTime {
			t.Error("build-time flag was reset")
		}
	}
	// Per service, separate from shared.
	svc := serviceID(v, "api")
	e.ok(200, "PUT", p, map[string]any{"serviceId": svc, "vars": []map[string]any{{"key": "A", "value": "own"}}}, &list)
	count := 0
	for _, x := range list {
		if x.Key == "A" {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("A should exist shared and per service: %+v", list)
	}
	// dev is separate.
	e.ok(200, "GET", envPath("vars", "dev", "/vars"), nil, &list)
	if len(list) != 0 {
		t.Fatal("dev values appeared")
	}

	for name, body := range map[string]any{
		"empty":        map[string]any{},
		"bad key":      map[string]any{"vars": []map[string]any{{"key": "1x", "value": "v"}}},
		"nul":          map[string]any{"vars": []map[string]any{{"key": "K", "value": "a\x00b"}}},
		"huge":         map[string]any{"vars": []map[string]any{{"key": "K", "value": strings.Repeat("v", 64<<10+1)}}},
		"dotenv error": map[string]any{"dotenv": "OK=1\nthis is not valid\nBAD KEY=1\n"},
		"service":      map[string]any{"serviceId": 99999, "vars": []map[string]any{{"key": "K", "value": "v"}}},
	} {
		eb := e.fail(422, "PUT", p, body)
		if len(eb.Fields) == 0 {
			t.Errorf("%s: no fields", name)
		}
	}
	// The dotenv error names lines, never values.
	eb := e.fail(422, "PUT", p, map[string]any{"dotenv": "SECRET_TOKEN_VALUE\nA=\"unterminated"})
	if !strings.Contains(eb.Fields["dotenv"], "line 1") || strings.Contains(eb.Fields["dotenv"], "SECRET") || strings.Contains(eb.Fields["dotenv"], "unterminated") {
		t.Fatalf("dotenv error: %q", eb.Fields["dotenv"])
	}
	// At most 500 per request.
	var many []map[string]any
	for i := range 501 {
		many = append(many, map[string]any{"key": "K" + itoa(int64(i)), "value": "v"})
	}
	e.fail(422, "PUT", p, map[string]any{"vars": many})
	e.ok(200, "PUT", p, map[string]any{"vars": many[:500]}, nil)
}

func TestDeleteVar(t *testing.T) {
	e := newEnv(t)
	e.project("dv", false, webSvc("web"))
	var list []varView
	e.ok(200, "PUT", envPath("dv", "prod", "/vars"), map[string]any{"vars": []map[string]any{{"key": "A", "value": "1"}, {"key": "B", "value": "2"}}}, &list)
	e.ok(204, "DELETE", envPath("dv", "prod", "/vars/"+itoa(list[0].ID)), nil, nil)
	e.fail(404, "DELETE", envPath("dv", "prod", "/vars/"+itoa(list[0].ID)), nil)
	e.fail(404, "DELETE", envPath("dv", "dev", "/vars/"+itoa(list[1].ID)), nil) // wrong environment
	e.fail(404, "DELETE", envPath("dv", "prod", "/vars/abc"), nil)
	e.ok(200, "GET", envPath("dv", "prod", "/vars"), nil, &list)
	if len(list) != 1 || list[0].Key != "B" {
		t.Fatalf("%+v", list)
	}
}

func TestPendingChanges(t *testing.T) {
	e := newEnv(t)
	v := e.project("pend", false, webSvc("web"), apiSvc("api"))
	prod := v.Envs[0]
	pending := func() bool {
		var ev envView
		var p projectView
		e.ok(200, "GET", "/api/projects/pend", nil, &p)
		ev = p.Envs[0]
		return ev.PendingChanges
	}
	if pending() {
		t.Fatal("pending with no live deployment")
	}
	e.goLive(prod.ID)
	if pending() {
		t.Fatal("pending right after going live")
	}
	var list []varView
	e.ok(200, "PUT", envPath("pend", "prod", "/vars"), map[string]any{"vars": []map[string]any{{"key": "A", "value": "1"}}}, &list)
	if !pending() {
		t.Fatal("a new value is a pending change")
	}
	// A new deployment that starts later clears it.
	e.goLive(prod.ID)
	if pending() {
		t.Fatal("still pending after a newer deployment")
	}
	// A deleted value leaves no row, but must count.
	e.ok(204, "DELETE", envPath("pend", "prod", "/vars/"+itoa(list[0].ID)), nil, nil)
	if !pending() {
		t.Fatal("deleting a value is a pending change")
	}
	e.goLive(prod.ID)
	e.ok(204, "DELETE", "/api/projects/pend/services/"+itoa(serviceID(v, "api")), nil, nil)
	if !pending() {
		t.Fatal("deleting a service is a pending change")
	}
	e.goLive(prod.ID)
	e.ok(200, "PATCH", envPath("pend", "prod", ""), map[string]any{"branch": "other"}, nil)
	if !pending() {
		t.Fatal("changing the branch is a pending change")
	}
	// The other environment is not affected.
	var p projectView
	e.ok(200, "GET", "/api/projects/pend", nil, &p)
	if p.Envs[1].PendingChanges {
		t.Fatal("dev has no live deployment")
	}
	time.Sleep(time.Millisecond)
}

func TestRoutes(t *testing.T) {
	e := newEnv(t)
	v := e.project("rt", false, webSvc("web"), apiSvc("api"), jobSvc("job"))
	other := e.project("zz", false, webSvc("web"))
	_ = other
	p := envPath("rt", "prod", "/routes")
	web, api, job := serviceID(v, "web"), serviceID(v, "api"), serviceID(v, "job")

	var r core.Route
	e.ok(201, "POST", p, map[string]any{"serviceId": web, "host": "Example.COM "}, &r)
	if r.Host != "example.com" || !r.Custom || r.Path != "" || r.EnvironmentID != v.Envs[0].ID {
		t.Fatalf("route: %+v", r)
	}
	e.ok(201, "POST", p, map[string]any{"serviceId": api, "host": "example.com", "path": "/api/*"}, nil)
	e.ok(201, "POST", p, map[string]any{"serviceId": api, "host": "api.example.com"}, nil)
	e.fail(409, "POST", p, map[string]any{"serviceId": web, "host": "example.com"})

	// A path route on this environment's own default host is fine.
	e.ok(201, "POST", p, map[string]any{"serviceId": api, "host": "rt.apps.test", "path": "/v2/*"}, nil)
	// One level and unused below the base domain is fine.
	e.ok(201, "POST", p, map[string]any{"serviceId": web, "host": "fancy.apps.test"}, nil)

	for name, c := range map[string]struct {
		code int
		body map[string]any
	}{
		"dashboard":       {422, map[string]any{"serviceId": web, "host": testDashboard}},
		"two levels":      {422, map[string]any{"serviceId": web, "host": "a.b.apps.test"}},
		"other project":   {409, map[string]any{"serviceId": web, "host": "zz.apps.test"}},
		"other env":       {409, map[string]any{"serviceId": web, "host": "rt-dev.apps.test"}},
		"not a host":      {422, map[string]any{"serviceId": web, "host": "not a host!"}},
		"caddy injection": {422, map[string]any{"serviceId": web, "host": "a.com { respond 200 }"}},
		"bad path":        {422, map[string]any{"serviceId": web, "host": "p.example.com", "path": "/x"}},
		"job service":     {422, map[string]any{"serviceId": job, "host": "j.example.com"}},
		"no service":      {422, map[string]any{"host": "n.example.com"}},
	} {
		eb := e.fail(c.code, "POST", p, c.body)
		if name != "other project" && name != "other env" && len(eb.Fields) == 0 {
			t.Errorf("%s: no fields", name)
		}
	}

	// Not live: nothing to apply. Live: a reroute is queued.
	if len(e.tasksOf(core.TaskReroute)) != 0 {
		t.Fatal("reroute for an environment that is not live")
	}
	e.goLive(v.Envs[0].ID)
	e.ok(201, "POST", p, map[string]any{"serviceId": web, "host": "live.example.com"}, &r)
	if n := len(e.tasksOf(core.TaskReroute)); n != 1 {
		t.Fatalf("%d reroute tasks", n)
	}
	e.ok(204, "DELETE", p+"/"+itoa(r.ID), nil, nil)
	e.fail(404, "DELETE", p+"/"+itoa(r.ID), nil)
	e.fail(404, "DELETE", envPath("rt", "dev", "/routes/"+itoa(v.Envs[0].Routes[0].ID)), nil) // other env's route
	// Two reroutes in a row collapse into one queued task.
	if n := len(e.tasksOf(core.TaskReroute)); n != 1 {
		t.Fatalf("%d reroute tasks", n)
	}
}
