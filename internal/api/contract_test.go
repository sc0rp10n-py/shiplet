package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

type spec struct {
	Paths      map[string]map[string]any `yaml:"paths"`
	Components struct {
		Schemas map[string]any `yaml:"schemas"`
	} `yaml:"components"`
}

func loadSpec(t *testing.T) spec {
	t.Helper()
	raw, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var s spec
	if err := yaml.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// ownedByAuth reports whether the auth package serves the contract path.
func ownedByAuth(path string) bool {
	switch path {
	case "/state", "/logout", "/login", "/me", "/me/password":
		return true
	}
	for _, prefix := range []string{"/setup/", "/invite/", "/users"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// operations lists "METHOD /path" for everything this package owns.
func (s spec) operations() []string {
	var ops []string
	for path, item := range s.Paths {
		if ownedByAuth(path) {
			continue
		}
		for method := range item {
			switch method {
			case "get", "post", "put", "patch", "delete":
				ops = append(ops, strings.ToUpper(method)+" "+path)
			}
		}
	}
	sort.Strings(ops)
	return ops
}

func TestEveryDocumentedOperationIsRegistered(t *testing.T) {
	s := loadSpec(t)
	e := newEnv(t)
	ops := s.operations()
	if len(ops) < 30 {
		t.Fatalf("only %d operations found in the contract", len(ops))
	}
	for _, op := range ops {
		method, path, _ := strings.Cut(op, " ")
		concrete := path
		for strings.Contains(concrete, "{") {
			i, j := strings.Index(concrete, "{"), strings.Index(concrete, "}")
			concrete = concrete[:i] + "1" + concrete[j+1:]
		}
		req := httptest.NewRequest(method, "/api"+concrete, nil)
		_, pattern := e.mux.Handler(req)
		if pattern != method+" /api"+path {
			t.Errorf("%s: registered as %q", op, pattern)
		}
	}
	// Nothing outside the contract answers under /api.
	for _, p := range []string{"/api/state", "/api/logout", "/api/login", "/api/me", "/api/me/password", "/api/invite/x", "/api/users", "/api/users/1", "/api/setup/unlock", "/api/setup/manifest"} {
		if _, pattern := e.mux.Handler(httptest.NewRequest("POST", p, nil)); pattern != "" {
			t.Errorf("%s is owned by auth but registered here as %q", p, pattern)
		}
	}
}

// ---------------------------------------------------------------- schema check

type checker struct {
	t     *testing.T
	spec  spec
	extra map[string]bool
}

func (c *checker) resolve(schema map[string]any) map[string]any {
	for {
		ref, ok := schema["$ref"].(string)
		if !ok {
			return schema
		}
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		next, ok := c.spec.Components.Schemas[name].(map[string]any)
		if !ok {
			c.t.Fatalf("unknown schema %s", ref)
		}
		schema = next
	}
}

func typeNames(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
		return out
	}
	return nil
}

// check reports every way value differs from schema: missing required
// properties, wrong types, null lists, unknown properties, bad enums.
func (c *checker) check(schema map[string]any, value any, path string) {
	schema = c.resolve(schema)
	types := typeNames(schema["type"])
	if value == nil {
		if !slices.Contains(types, "null") {
			c.t.Errorf("%s: null where %v is expected", path, types)
		}
		return
	}
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			found = found || e == value
		}
		if !found {
			c.t.Errorf("%s: %v is not one of %v", path, value, enum)
		}
	}
	switch v := value.(type) {
	case map[string]any:
		if !slices.Contains(types, "object") && schema["properties"] == nil {
			c.t.Errorf("%s: object where %v is expected", path, types)
			return
		}
		props, _ := schema["properties"].(map[string]any)
		for _, r := range anyStrings(schema["required"]) {
			if _, ok := v[r]; !ok {
				c.t.Errorf("%s: required property %q is missing", path, r)
			}
		}
		for k, sub := range v {
			ps, ok := props[k].(map[string]any)
			if !ok {
				if props != nil {
					// Extra fields are additive; list them for the contract owner.
					c.extra[strings.TrimSuffix(path[:strings.IndexAny(path+"[", "[")], "")+" has "+k] = true
				}
				continue
			}
			c.check(ps, sub, path+"."+k)
		}
	case []any:
		if !slices.Contains(types, "array") {
			c.t.Errorf("%s: array where %v is expected", path, types)
			return
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, it := range v {
				c.check(items, it, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	case string:
		if !slices.Contains(types, "string") {
			c.t.Errorf("%s: string where %v is expected", path, types)
		}
	case bool:
		if !slices.Contains(types, "boolean") {
			c.t.Errorf("%s: boolean where %v is expected", path, types)
		}
	case float64:
		if !slices.Contains(types, "number") && !(slices.Contains(types, "integer") && v == float64(int64(v))) {
			c.t.Errorf("%s: number %v where %v is expected", path, v, types)
		}
	}
}

func anyStrings(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, e := range l {
			out = append(out, fmt.Sprint(e))
		}
	}
	return out
}

// responseSchema returns the JSON schema of the first 2xx response, and the
// documented success codes.
func responseSchema(op any) (map[string]any, []int) {
	var codes []int
	var schema map[string]any
	responses, _ := op.(map[string]any)["responses"].(map[string]any)
	for code, r := range responses {
		var n int
		fmt.Sscan(code, &n)
		if n < 200 || n > 299 {
			continue
		}
		codes = append(codes, n)
		content, _ := r.(map[string]any)["content"].(map[string]any)
		if js, ok := content["application/json"].(map[string]any); ok {
			schema, _ = js["schema"].(map[string]any)
		}
	}
	return schema, codes
}

// ---------------------------------------------------------------- scenario

// TestResponsesMatchContract runs every documented operation once, in an order
// that makes each succeed, and checks status codes and response shapes.
func TestResponsesMatchContract(t *testing.T) {
	s := loadSpec(t)
	c := &checker{t: t, spec: s, extra: map[string]bool{}}
	defer func() {
		for k := range c.extra {
			t.Logf("not in the contract: %s", k)
		}
	}()
	e := newEnv(t, func(o *Options) {
		o.InstallURL = func(_ context_) string { return "https://github.com/apps/x" }
		o.ServerIPs = func(_ context_) ([]string, error) { return []string{"203.0.113.10"}, nil }
		o.LookupHost = func(_ context_, h string) ([]string, error) { return []string{"203.0.113.10"}, nil }
		o.WorkflowFile = func(_ context_, p core.Project, _ []core.Service) (string, string, string, string, error) {
			return ".github/workflows/shiplet.yml", "name: Shiplet\n", "https://github.com/a/b/new/main", "https://github.com/a/b/actions", nil
		}
	})
	e.worker.status = worker.Status{CaddyRunning: true, Services: []worker.ServiceStatus{{Project: "demo", Env: "prod", Service: "web", State: "running"}}}
	e.seedRepo(1, "acme/app")
	e.store.SetScan(bg(), 1, "main", "done", &core.ScanReport{CommitSHA: "abc", Services: []core.Proposal{{Service: core.Service{Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkNext, Port: 3000}}}, EnvFiles: []core.EnvFile{
		{Path: ".env", Dir: ".", Name: ".env", Kind: core.EnvFileProd, Vars: []core.EnvFileVar{{Key: "A", Sealed: "c2VhbGVk"}}},
		{Path: "apps/web/.env.example", Dir: "apps/web", Name: ".env.example", Kind: core.EnvFileExample, Vars: []core.EnvFileVar{{Key: "B"}}, Problems: []string{"line 2: expected KEY=value"}},
	}}, "")

	var (
		proj             projectView
		prodID           int64
		webID, jobID, db int64
		depID, runID     int64
		varID, routeID   int64
		extra            core.Service
	)
	steps := map[string]func() (int, []byte){}
	call := func(method, path string, body any) func() (int, []byte) {
		return func() (int, []byte) { return e.call(method, path, body) }
	}
	_ = db
	// Steps that need data from earlier steps are closures over the variables.
	steps["POST /projects"] = func() (int, []byte) {
		code, raw := e.call("POST", "/api/projects", map[string]any{
			"repoId": 1, "slug": "demo", "buildMode": "server", "deploy": false,
			"services": []map[string]any{webSvc("web"), apiSvc("api"), jobSvc("nightly")},
			"vars":     []map[string]any{{"key": "A", "value": "1"}},
		})
		json.Unmarshal(raw, &proj)
		prodID, webID, jobID = proj.Envs[0].ID, serviceID(proj, "web"), serviceID(proj, "nightly")
		return code, raw
	}
	steps["GET /repos"] = call("GET", "/api/repos", nil)
	steps["POST /repos/sync"] = call("POST", "/api/repos/sync", nil)
	steps["POST /repos/{repoId}/scan"] = call("POST", "/api/repos/1/scan", nil)
	steps["GET /repos/{repoId}/scan"] = call("GET", "/api/repos/1/scan", nil)
	steps["GET /projects"] = call("GET", "/api/projects", nil)
	steps["GET /projects/{slug}"] = call("GET", "/api/projects/demo", nil)
	steps["PATCH /projects/{slug}"] = call("PATCH", "/api/projects/demo", map[string]any{"buildMode": "actions"})
	steps["GET /projects/{slug}/workflow"] = call("GET", "/api/projects/demo/workflow", nil)
	steps["POST /projects/{slug}/services"] = func() (int, []byte) {
		code, raw := e.call("POST", "/api/projects/demo/services", map[string]any{"name": "extra", "type": "worker", "framework": "node"})
		json.Unmarshal(raw, &extra)
		return code, raw
	}
	steps["PUT /projects/{slug}/services/{serviceId}"] = func() (int, []byte) {
		return e.call("PUT", "/api/projects/demo/services/"+itoa(extra.ID), map[string]any{"name": "extra", "type": "worker", "framework": "node", "startCommand": "node x.js"})
	}
	steps["DELETE /projects/{slug}/services/{serviceId}"] = func() (int, []byte) {
		return e.call("DELETE", "/api/projects/demo/services/"+itoa(extra.ID), nil)
	}
	steps["PATCH /projects/{slug}/envs/{env}"] = call("PATCH", "/api/projects/demo/envs/prod", map[string]any{"branch": "main"})
	steps["PUT /projects/{slug}/envs/{env}/vars"] = call("PUT", "/api/projects/demo/envs/prod/vars", map[string]any{"vars": []map[string]any{{"key": "VITE_B", "value": "2"}}})
	steps["GET /projects/{slug}/envs/{env}/vars"] = func() (int, []byte) {
		code, raw := e.call("GET", "/api/projects/demo/envs/prod/vars", nil)
		var l []varView
		json.Unmarshal(raw, &l)
		varID = l[0].ID
		return code, raw
	}
	steps["POST /projects/{slug}/envs/{env}/vars/{id}/reveal"] = func() (int, []byte) {
		e.worker.open = func(int64) (string, error) { return "2", nil }
		return e.call("POST", "/api/projects/demo/envs/prod/vars/"+itoa(varID)+"/reveal", nil)
	}
	steps["DELETE /projects/{slug}/envs/{env}/vars/{id}"] = func() (int, []byte) {
		return e.call("DELETE", "/api/projects/demo/envs/prod/vars/"+itoa(varID), nil)
	}
	steps["POST /projects/{slug}/envs/{env}/routes"] = func() (int, []byte) {
		code, raw := e.call("POST", "/api/projects/demo/envs/prod/routes", map[string]any{"serviceId": webID, "host": "demo.example.com"})
		var r core.Route
		json.Unmarshal(raw, &r)
		routeID = r.ID
		return code, raw
	}
	steps["DELETE /projects/{slug}/envs/{env}/routes/{id}"] = func() (int, []byte) {
		return e.call("DELETE", "/api/projects/demo/envs/prod/routes/"+itoa(routeID), nil)
	}
	steps["GET /dns-check"] = call("GET", "/api/dns-check?host=demo.example.com", nil)
	steps["GET /projects/{slug}/envs/{env}/deployments"] = call("GET", "/api/projects/demo/envs/prod/deployments", nil)
	steps["POST /projects/{slug}/envs/{env}/deployments"] = func() (int, []byte) {
		// The project is in actions mode now, so give it something live first.
		e.goLive(prodID, "ghcr.io/acme/app/web:1")
		code, raw := e.call("POST", "/api/projects/demo/envs/prod/deployments", nil)
		var d deploymentView
		json.Unmarshal(raw, &d)
		depID = d.ID
		return code, raw
	}
	steps["GET /deployments/{id}"] = func() (int, []byte) { return e.call("GET", "/api/deployments/"+itoa(depID), nil) }
	steps["POST /deployments/{id}/cancel"] = func() (int, []byte) {
		return e.call("POST", "/api/deployments/"+itoa(depID)+"/cancel", nil)
	}
	steps["GET /projects/{slug}/envs/{env}/services/{serviceId}/runs"] = func() (int, []byte) {
		run, _ := e.store.StartJobRun(bg(), prodID, jobID, core.TriggerManual)
		e.store.FinishJobRun(bg(), run.ID, 0)
		runID = run.ID
		return e.call("GET", "/api/projects/demo/envs/prod/services/"+itoa(jobID)+"/runs", nil)
	}
	steps["POST /projects/{slug}/envs/{env}/services/{serviceId}/runs"] = func() (int, []byte) {
		return e.call("POST", "/api/projects/demo/envs/prod/services/"+itoa(jobID)+"/runs", nil)
	}
	steps["GET /job-runs/{id}/log"] = func() (int, []byte) {
		os.WriteFile(logPathJob(e, runID), []byte("done\n"), 0o600)
		return e.call("GET", "/api/job-runs/"+itoa(runID)+"/log", nil)
	}
	steps["GET /server"] = call("GET", "/api/server", nil)
	steps["POST /server/cleanup"] = call("POST", "/api/server/cleanup", nil)
	// Streams are covered by the SSE tests; here they only need to exist.
	for _, k := range []string{"GET /deployments/{id}/log", "GET /projects/{slug}/envs/{env}/services/{serviceId}/logs", "GET /events"} {
		steps[k] = nil
	}
	steps["DELETE /projects/{slug}"] = call("DELETE", "/api/projects/demo", map[string]any{"confirm": "demo"})

	order := []string{
		"POST /projects", "GET /repos", "POST /repos/sync", "POST /repos/{repoId}/scan", "GET /repos/{repoId}/scan",
		"GET /projects", "GET /projects/{slug}", "PATCH /projects/{slug}", "GET /projects/{slug}/workflow",
		"POST /projects/{slug}/services", "PUT /projects/{slug}/services/{serviceId}", "DELETE /projects/{slug}/services/{serviceId}",
		"PATCH /projects/{slug}/envs/{env}", "PUT /projects/{slug}/envs/{env}/vars", "GET /projects/{slug}/envs/{env}/vars",
		"POST /projects/{slug}/envs/{env}/vars/{id}/reveal",
		"DELETE /projects/{slug}/envs/{env}/vars/{id}", "POST /projects/{slug}/envs/{env}/routes",
		"DELETE /projects/{slug}/envs/{env}/routes/{id}", "GET /dns-check",
		"GET /projects/{slug}/envs/{env}/deployments", "POST /projects/{slug}/envs/{env}/deployments",
		"GET /deployments/{id}", "POST /deployments/{id}/cancel",
		"GET /projects/{slug}/envs/{env}/services/{serviceId}/runs", "POST /projects/{slug}/envs/{env}/services/{serviceId}/runs",
		"GET /job-runs/{id}/log", "GET /server", "POST /server/cleanup", "DELETE /projects/{slug}",
	}
	ops := s.operations()
	covered := map[string]bool{}
	for _, k := range order {
		covered[k] = true
	}
	for k, fn := range steps {
		if fn == nil {
			covered[k] = true
		}
	}
	for _, op := range ops {
		if !covered[op] {
			t.Errorf("the contract has %q but this test does not exercise it", op)
		}
	}
	for _, op := range ops {
		if _, ok := steps[op]; !ok && covered[op] {
			t.Errorf("no step for %q", op)
		}
	}

	for _, op := range order {
		method, path, _ := strings.Cut(op, " ")
		schema, codes := responseSchema(s.Paths[path][strings.ToLower(method)])
		code, raw := steps[op]()
		if !slices.Contains(codes, code) {
			t.Errorf("%s: status %d, contract says %v (%s)", op, code, codes, raw)
			continue
		}
		if schema == nil {
			continue
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Errorf("%s: not JSON: %v", op, err)
			continue
		}
		before := t.Failed()
		c.check(schema, value, op)
		if t.Failed() && !before {
			t.Logf("%s answered: %s", op, raw)
		}
	}

	// A non-trivial error also has the documented shape.
	code, raw := e.call("POST", "/api/projects", map[string]any{"repoId": 1})
	var eb errorBody
	if code != http.StatusUnprocessableEntity || json.Unmarshal(raw, &eb) != nil || eb.Error == "" || len(eb.Fields) == 0 {
		t.Errorf("error shape: %d %s", code, raw)
	}
}
