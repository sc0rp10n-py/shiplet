package api

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

func TestRepos(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.InstallURL = func(context.Context) string { return "https://github.com/apps/x/installations/new" }
	})
	var out struct {
		Repos      []repoView `json:"repos"`
		Syncing    bool       `json:"syncing"`
		InstallURL string     `json:"installUrl"`
	}
	e.ok(200, "GET", "/api/repos", nil, &out)
	if out.Repos == nil || len(out.Repos) != 0 || out.Syncing || out.InstallURL == "" {
		t.Fatalf("%+v", out)
	}
	e.seedRepo(1, "acme/app")
	e.seedRepo(2, "acme/lib")
	e.project("imp", false, webSvc("web"))
	e.ok(200, "GET", "/api/repos", nil, &out)
	if len(out.Repos) != 2 {
		t.Fatalf("%+v", out)
	}
	for _, r := range out.Repos {
		if r.ID == 1 && (len(r.Projects) != 1 || r.Projects[0] != "imp") {
			t.Errorf("projects: %+v", r)
		}
		if r.ID == 2 && (r.Projects == nil || len(r.Projects) != 0) {
			t.Errorf("projects must be []: %+v", r)
		}
	}
	e.ok(202, "POST", "/api/repos/sync", nil, nil)
	e.ok(202, "POST", "/api/repos/sync", nil, nil)
	if n := len(e.tasksOf(core.TaskSyncRepos)); n != 1 {
		t.Fatalf("%d sync tasks", n)
	}
	e.ok(200, "GET", "/api/repos", nil, &out)
	if !out.Syncing {
		t.Fatal("syncing not reported")
	}
}

func TestScan(t *testing.T) {
	e := newEnv(t)
	e.seedRepo(5, "acme/scan")
	e.fail(404, "GET", "/api/repos/5/scan", nil) // never scanned
	e.ok(202, "POST", "/api/repos/5/scan", nil, nil)
	tasks := e.tasksOf(core.TaskScan)
	if len(tasks) != 1 || tasks[0].Lock != "scan:5" {
		t.Fatalf("%+v", tasks)
	}
	var p core.TaskScanPayload
	json.Unmarshal([]byte(tasks[0].Payload), &p)
	if p.RepoID != 5 || p.Branch != "main" {
		t.Fatalf("%+v", p)
	}
	var sc map[string]any
	e.ok(200, "GET", "/api/repos/5/scan", nil, &sc)
	if sc["status"] != "pending" || sc["result"] != nil {
		t.Fatalf("%v", sc)
	}

	report := &core.ScanReport{CommitSHA: "c0ffee", Services: []core.Proposal{{
		Service: core.Service{ID: 9, ProjectID: 9, Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkNext, Root: ".", Context: ".", Port: 3000},
	}}, ComposeFiles: []core.ComposeScan{{Path: "docker-compose.yml"}}}
	if err := e.store.SetScan(context.Background(), 5, "main", store.ScanDone, report, ""); err != nil {
		t.Fatal(err)
	}
	e.ok(200, "GET", "/api/repos/5/scan", nil, &sc)
	raw, _ := json.Marshal(sc)
	var got struct {
		Status string
		Result struct {
			CommitSha string
			Services  []struct {
				Service map[string]any
				Notes   []string
			}
			ComposeFiles []struct {
				Path     string
				Services []any
				Problems []string
			}
		}
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	r := got.Result
	if got.Status != "done" || r.CommitSha != "c0ffee" || len(r.Services) != 1 || r.Services[0].Notes == nil ||
		len(r.ComposeFiles) != 1 || r.ComposeFiles[0].Services == nil || r.ComposeFiles[0].Problems == nil {
		t.Fatalf("%s", raw)
	}
	// A proposal goes back into POST /projects as it is: no id fields.
	if _, has := r.Services[0].Service["id"]; has {
		t.Fatalf("proposal carries an id: %v", r.Services[0].Service)
	}

	e.ok(202, "POST", "/api/repos/5/scan", map[string]any{"branch": "dev"}, nil)
	e.ok(200, "GET", "/api/repos/5/scan?branch=dev", nil, &sc)
	e.fail(422, "POST", "/api/repos/5/scan", map[string]any{"branch": "bad..name"})
	e.fail(422, "GET", "/api/repos/5/scan?branch=a%20b", nil)
	e.fail(404, "POST", "/api/repos/77/scan", nil)
	e.fail(404, "GET", "/api/repos/x/scan", nil)
}

func TestServerStatus(t *testing.T) {
	e := newEnv(t)
	e.worker.status = worker.Status{CaddyRunning: true, MemoryTotal: 8, MemoryUsed: 3, DiskTotal: 100, DiskUsed: 40, ImagesBytes: 5, BuildCacheBytes: 6,
		Services: []worker.ServiceStatus{{Project: "p", Env: "prod", Service: "web", State: "running", Memory: 10, CPUPercent: 1.5}}}
	var out map[string]any
	e.ok(200, "GET", "/api/server", nil, &out)
	if out["workerOnline"] != true || out["caddyRunning"] != true || out["lastCleanup"] != nil || len(out["services"].([]any)) != 1 {
		t.Fatalf("%v", out)
	}
	e.store.SetSetting(context.Background(), LastCleanupSetting, []byte("2026-12-01T10:00:00Z"))
	e.ok(200, "GET", "/api/server", nil, &out)
	if out["lastCleanup"] != "2026-12-01T10:00:00Z" {
		t.Fatalf("%v", out["lastCleanup"])
	}
	e.worker.statusErr = net.ErrClosed
	e.ok(200, "GET", "/api/server", nil, &out)
	if out["workerOnline"] != false || out["services"] == nil {
		t.Fatalf("%v", out)
	}

	e.ok(202, "POST", "/api/server/cleanup", nil, nil)
	e.ok(202, "POST", "/api/server/cleanup", nil, nil)
	tasks := e.tasksOf(core.TaskCleanup)
	if len(tasks) != 1 || tasks[0].Lock != lockCleanup {
		t.Fatalf("%+v", tasks)
	}
}

func TestDNSCheck(t *testing.T) {
	hosts := map[string][]string{
		"good.example.com":  {"203.0.113.10"},
		"wrong.example.com": {"198.51.100.1"},
		"mixed.example.com": {"203.0.113.10", "198.51.100.1"},
		"cf.example.com":    {"104.16.1.1", "2606:4700::1"},
		"v6.example.com":    {"2001:db8::1"},
	}
	e := newEnv(t, func(o *Options) {
		o.ServerIPs = func(context.Context) ([]string, error) { return []string{"203.0.113.10", "2001:db8::1"}, nil }
		o.LookupHost = func(_ context.Context, h string) ([]string, error) {
			if ips, ok := hosts[h]; ok {
				return ips, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: h, IsNotFound: true}
		}
	})
	type res struct {
		OK       bool     `json:"ok"`
		Expected []string `json:"expected"`
		Found    []string `json:"found"`
		Proxied  bool     `json:"proxied"`
	}
	check := func(host string) res {
		var r res
		e.ok(200, "GET", "/api/dns-check?host="+host, nil, &r)
		if r.Expected == nil || r.Found == nil {
			t.Fatalf("%s: lists must not be null: %+v", host, r)
		}
		return r
	}
	if r := check("good.example.com"); !r.OK || r.Proxied {
		t.Errorf("good: %+v", r)
	}
	if r := check("V6.example.com"); !r.OK {
		t.Errorf("v6: %+v", r)
	}
	if r := check("wrong.example.com"); r.OK || r.Proxied {
		t.Errorf("wrong: %+v", r)
	}
	if r := check("mixed.example.com"); r.OK {
		t.Errorf("mixed: %+v", r)
	}
	if r := check("cf.example.com"); r.OK || !r.Proxied {
		t.Errorf("cloudflare: %+v", r)
	}
	if r := check("missing.example.com"); r.OK || len(r.Found) != 0 || len(r.Expected) != 2 {
		t.Errorf("missing: %+v", r)
	}
	for _, h := range []string{"", "not%20a%20host", "a.com%7B", "localhost", "-x.com", "http://a.com"} {
		e.fail(422, "GET", "/api/dns-check?host="+h, nil)
	}
}

func TestCloudflareRanges(t *testing.T) {
	if len(cloudflareRanges) != 22 {
		t.Fatalf("%d ranges", len(cloudflareRanges))
	}
	for ip, want := range map[string]bool{"104.16.0.1": true, "172.67.1.1": true, "2606:4700:3030::1": true, "1.1.1.1": false, "8.8.8.8": false, "::ffff:104.16.0.1": true} {
		a := mustAddr(ip)
		if isCloudflare(a) != want {
			t.Errorf("%s: want %v", ip, want)
		}
	}
}
