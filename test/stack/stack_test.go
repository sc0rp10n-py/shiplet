//go:build stack

// Package stack installs the real containers in a sandbox and walks through
// everything an owner does, with a fake GitHub. See test/stack/run.sh.
package stack

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	domain    = "apps.localhost"
	dashboard = "http://shiplet." + domain
	install   = "/work/stack/shiplet" // docker-compose.yml and .env
)

type owner struct {
	*testing.T
	http *http.Client
}

func (o *owner) request(method, path string, body any) (int, []byte, http.Header) {
	o.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, dashboard+path, r)
	must(o.T, err)
	req.Header.Set("Origin", dashboard)
	res, err := o.http.Do(req)
	must(o.T, err)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header
}

// api calls the API and fails the test on any other status.
func (o *owner) api(method, path string, body any, want int, out any) {
	o.Helper()
	code, b, _ := o.request(method, "/api"+path, body)
	if code != want {
		o.Fatalf("%s %s: %d %s", method, path, code, b)
	}
	if out != nil {
		must(o.T, json.Unmarshal(b, out))
	}
}

func (o *owner) redirect(path string) string {
	o.Helper()
	code, b, h := o.request("GET", path, nil)
	if code != http.StatusFound {
		o.Fatalf("GET %s: %d %s", path, code, b)
	}
	return h.Get("Location")
}

type deployment struct {
	ID                                int64
	CommitSha, Status, Error, Trigger string
	CanRollback                       bool
}

func (o *owner) deployments(env string) []deployment {
	o.Helper()
	var list []deployment
	o.api("GET", "/projects/shop/envs/"+env+"/deployments", nil, 200, &list)
	return list
}

func (o *owner) waitDeploy(env, sha, status string) deployment {
	o.Helper()
	var last []deployment
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		last = o.deployments(env)
		for _, d := range last {
			if d.CommitSha != sha {
				continue
			}
			if d.Status == status {
				return d
			}
			if d.Status == "failed" {
				_, log, _ := o.request("GET", fmt.Sprintf("/api/deployments/%d/log", d.ID), nil)
				o.Fatalf("deployment failed: %s\n%s", d.Error, log)
			}
		}
	}
	o.Fatalf("%s never became %s: %+v", sha, status, last)
	return deployment{}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := client(nil).Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if fn() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

func compose(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, install, append([]string{"docker", "compose"}, args...)...)
}

func TestStack(t *testing.T) {
	gh := startGitHub(t, "10.99.0.1:443", filepath.Join(install, "ca.pem"))
	repo := gh.create(t, os.Getenv("SHIPLET_EXAMPLES")+"/fastify-single")
	first := repo.push("main", "first")

	compose(t, "run", "--rm", "init")
	compose(t, "up", "-d", "--wait")
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("sh", "-c", "cd "+install+" && docker compose logs --tail 60").CombinedOutput()
			t.Logf("%s", out)
		}
	})
	printed := compose(t, "exec", "-T", "worker", "shiplet", "setup-code")
	_, code, _ := strings.Cut(printed, "Code   ")
	code, _, _ = strings.Cut(code, "\n")

	jar, _ := cookiejar.New(nil)
	me := &owner{t, client(jar)}
	waitFor(t, "dashboard behind Caddy", func() bool { c, _ := get(t, dashboard+"/api/state"); return c == 200 })

	ok := t.Run("Setup", func(t *testing.T) {
		me := &owner{t, me.http}
		me.api("GET", "/projects", nil, 401, nil)
		me.api("POST", "/setup/manifest", map[string]any{}, 403, nil)
		me.api("POST", "/setup/unlock", map[string]string{"code": "0000-0000"}, 403, nil)
		me.api("POST", "/setup/unlock", map[string]string{"code": code}, 204, nil)

		var form struct{ Action, Manifest string }
		me.api("POST", "/setup/manifest", map[string]any{}, 200, &form)
		me.redirect("/auth/app-created?code=abc&state=" + query(t, form.Action, "state"))
		login := me.redirect("/auth/installed?installation_id=99")
		authorize := me.redirect(login)
		state := query(t, authorize, "state")
		// Someone else cannot become the owner, even in this browser.
		if c, b, _ := me.request("GET", "/auth/callback?code=stranger&state="+state, nil); c != 403 {
			t.Fatalf("stranger: %d %s", c, b)
		}
		state = query(t, me.redirect("/auth/login"), "state")
		me.redirect("/auth/callback?code=owner&state=" + state)
		var s struct{ Phase string }
		me.api("GET", "/state", nil, 200, &s)
		if s.Phase != "ready" {
			t.Fatalf("phase %q", s.Phase)
		}
	})
	if !ok {
		return
	}

	ok = t.Run("ImportAndDeploy", func(t *testing.T) {
		me := &owner{t, me.http}
		waitFor(t, "repository list", func() bool {
			var r struct{ Repos []struct{ ID int64 } }
			me.api("GET", "/repos", nil, 200, &r)
			return len(r.Repos) == 1 && r.Repos[0].ID == repoID
		})
		scanPath := fmt.Sprintf("/repos/%d/scan", repoID)
		me.api("POST", scanPath, map[string]any{}, 202, nil)
		var scan struct {
			Status, Error string
			Result        struct {
				Services []struct{ Service map[string]any }
			}
		}
		waitFor(t, "scan", func() bool { me.api("GET", scanPath, nil, 200, &scan); return scan.Status != "pending" })
		if scan.Status != "done" || len(scan.Result.Services) != 1 || scan.Result.Services[0].Service["framework"] != "fastify" {
			t.Fatalf("scan: %+v", scan)
		}
		me.api("POST", "/projects", map[string]any{
			"repoId": repoID, "slug": "shop", "buildMode": "server",
			"services": []any{scan.Result.Services[0].Service},
			"vars":     []any{map[string]any{"key": "GREETING", "value": "top-secret-greeting"}},
		}, 201, nil)
		d := me.waitDeploy("prod", first, "live")
		if c, b := get(t, "http://shop."+domain); c != 200 || !strings.Contains(b, "top-secret-greeting (fastify-single 1.0.0)") {
			t.Fatalf("site: %d %s", c, b)
		}
		_, log, _ := me.request("GET", fmt.Sprintf("/api/deployments/%d/log", d.ID), nil)
		if !bytes.Contains(log, []byte("event: done")) {
			t.Errorf("log stream did not finish:\n%s", log)
		}
		_, detail, _ := me.request("GET", fmt.Sprintf("/api/deployments/%d", d.ID), nil)
		_, vars, _ := me.request("GET", "/api/projects/shop/envs/prod/vars", nil)
		for name, b := range map[string][]byte{"log": log, "detail": detail, "vars": vars} {
			if bytes.Contains(b, []byte("top-secret-greeting")) {
				t.Errorf("%s shows a value:\n%s", name, b)
			}
		}
		waitFor(t, "commit status", func() bool {
			gh.mu.Lock()
			defer gh.mu.Unlock()
			return len(gh.statuses) > 0 && gh.statuses[len(gh.statuses)-1] == first+" success"
		})
	})
	if !ok {
		return
	}

	hook := func(t *testing.T, id, branch, sha, secret string) int {
		body := pushEvent(branch, sha, "msg")
		req, _ := http.NewRequest("POST", dashboard+"/hooks/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("X-Hub-Signature-256", sign(body, secret))
		res, err := client(nil).Do(req)
		must(t, err)
		res.Body.Close()
		return res.StatusCode
	}

	t.Run("PushDeploys", func(t *testing.T) {
		me := &owner{t, me.http}
		repo.edit("version.js", "1.0.0", "2.0.0")
		sha := repo.push("main", "second")
		if c := hook(t, "forged", "main", sha, "wrong"); c != 401 {
			t.Fatalf("forged webhook: %d", c)
		}
		if c := hook(t, "d-1", "main", sha, hookSecret); c != 202 {
			t.Fatalf("webhook: %d", c)
		}
		me.waitDeploy("prod", sha, "live")
		if _, b := get(t, "http://shop."+domain); !strings.Contains(b, "2.0.0") {
			t.Fatalf("old version: %s", b)
		}
		n := len(me.deployments("prod"))
		hook(t, "d-1", "main", sha, hookSecret)
		time.Sleep(2 * time.Second)
		if got := len(me.deployments("prod")); got != n {
			t.Errorf("a repeated delivery deployed again: %d, was %d", got, n)
		}
	})

	t.Run("QuickPushesDeployTheNewest", func(t *testing.T) {
		me := &owner{t, me.http}
		var shas []string
		for i := range 4 {
			repo.edit("version.js", fmt.Sprintf("%d.0.0", i+2), fmt.Sprintf("%d.0.0", i+3))
			shas = append(shas, repo.push("main", fmt.Sprint("quick ", i)))
			hook(t, fmt.Sprint("q-", i), "main", shas[i], hookSecret)
		}
		me.waitDeploy("prod", shas[3], "live")
		skipped := 0
		for _, d := range me.deployments("prod") {
			if d.Status == "superseded" {
				skipped++
			}
		}
		if skipped == 0 {
			t.Errorf("nothing was skipped: %+v", me.deployments("prod"))
		}
		if _, b := get(t, "http://shop."+domain); !strings.Contains(b, "6.0.0") {
			t.Fatalf("not the newest: %s", b)
		}
	})

	t.Run("Rollback", func(t *testing.T) {
		me := &owner{t, me.http}
		for _, d := range me.deployments("prod") {
			if d.CommitSha == first && d.CanRollback {
				me.api("POST", "/projects/shop/envs/prod/deployments", map[string]any{"rollbackTo": d.ID}, 201, nil)
				waitFor(t, "rollback", func() bool { _, b := get(t, "http://shop."+domain); return strings.Contains(b, "1.0.0") })
				return
			}
		}
		t.Fatalf("first version cannot be rolled back to: %+v", me.deployments("prod"))
	})

	t.Run("DevWithPassword", func(t *testing.T) {
		me := &owner{t, me.http}
		repo.edit("version.js", "6.0.0", "7.0.0-dev")
		sha := repo.push("dev", "dev work")
		me.api("PATCH", "/projects/shop/envs/dev", map[string]any{"enabled": true, "authUser": "me", "authPassword": "correct horse battery"}, 200, nil)
		me.waitDeploy("dev", sha, "live")
		if c, _ := get(t, "http://shop-dev."+domain); c != 401 {
			t.Errorf("no password: %d", c)
		}
		req, _ := http.NewRequest("GET", "http://shop-dev."+domain, nil)
		req.SetBasicAuth("me", "correct horse battery")
		res, err := client(nil).Do(req)
		must(t, err)
		defer res.Body.Close()
		if b, _ := io.ReadAll(res.Body); !strings.Contains(string(b), "hello (fastify-single 7.0.0-dev)") {
			t.Errorf("dev site: %d %s", res.StatusCode, b)
		}
		if _, b := get(t, "http://shop."+domain); !strings.Contains(b, "1.0.0") {
			t.Errorf("dev changed production: %s", b)
		}
	})

	// STACK_PAUSE=file keeps everything running for a look in a browser. The
	// file holds the session cookie; delete it to go on.
	if file := os.Getenv("STACK_PAUSE"); file != "" {
		req, _ := http.NewRequest("GET", dashboard, nil)
		for _, c := range jar.Cookies(req.URL) {
			if c.Name == "shiplet" {
				must(t, os.WriteFile(file, []byte(c.Value), 0o600))
			}
		}
		for _, err := os.Stat(file); err == nil; _, err = os.Stat(file) {
			time.Sleep(time.Second)
		}
	}

	t.Run("LiveLogs", func(t *testing.T) {
		me := &owner{t, me.http}
		var p struct{ Services []struct{ ID int64 } }
		me.api("GET", "/projects/shop", nil, 200, &p)
		res, err := me.http.Get(fmt.Sprintf("%s/api/projects/shop/envs/prod/services/%d/logs", dashboard, p.Services[0].ID))
		must(t, err)
		defer res.Body.Close()
		s := bufio.NewScanner(res.Body)
		for s.Scan() {
			if strings.Contains(s.Text(), "Server listening") {
				return
			}
		}
		t.Errorf("no log lines: %v", s.Err())
	})

	t.Run("Server", func(t *testing.T) {
		me := &owner{t, me.http}
		var s struct {
			WorkerOnline, CaddyRunning bool
			MemoryTotal, DiskTotal     int64
			Services                   []struct{ Project, State string }
		}
		// Old containers stay for a few seconds after a deploy.
		waitFor(t, "one container per environment", func() bool {
			s.Services = nil
			me.api("GET", "/server", nil, 200, &s)
			return len(s.Services) == 2
		})
		if !s.WorkerOnline || !s.CaddyRunning || s.MemoryTotal == 0 || s.DiskTotal == 0 {
			t.Errorf("%+v", s)
		}
		me.api("POST", "/server/cleanup", nil, 202, nil)
		waitFor(t, "cleanup", func() bool {
			var s struct{ LastCleanup *string }
			me.api("GET", "/server", nil, 200, &s)
			return s.LastCleanup != nil
		})
		if c, _ := get(t, "http://shop."+domain); c != 200 {
			t.Errorf("cleanup broke the site: %d", c)
		}
	})

	t.Run("WebIsIsolated", func(t *testing.T) {
		web := func(script string) string {
			out, _ := exec.Command("docker", "compose", "--project-directory", install, "exec", "-T", "web", "sh", "-c", script).CombinedOutput()
			return string(out)
		}
		if out := web("id -u"); strings.TrimSpace(out) != "7474" {
			t.Errorf("uid: %s", out)
		}
		for what, script := range map[string]string{
			"Docker socket":       "test -e /var/run/docker.sock && echo BAD",
			"private key":         "cat /etc/shiplet/private.key && echo BAD",
			"worker files":        "ls /var/lib/shiplet/worker && echo BAD",
			"write to logs":       "touch /var/lib/shiplet/shared/logs/x && echo BAD",
			"replace the socket":  "rm -f /var/lib/shiplet/shared/run/worker.sock && test ! -e /var/lib/shiplet/shared/run/worker.sock && echo BAD",
			"write to the image":  "touch /usr/local/bin/x && echo BAD",
			"replace shared/logs": "mv /var/lib/shiplet/shared/logs /var/lib/shiplet/shared/l2 && echo BAD",
			"read deploy Compose": "grep -rl top-secret-greeting /var/lib/shiplet && echo BAD",
		} {
			if out := web(script); strings.Contains(out, "BAD") {
				t.Errorf("web process can: %s\n%s", what, out)
			}
		}
	})

	t.Run("BackupAndRestore", func(t *testing.T) {
		me := &owner{t, me.http}
		file := filepath.Join(t.TempDir(), "b.tar.gz")
		run(t, install, "sh", "-c", "docker compose exec -T worker shiplet backup > "+file)
		compose(t, "down")
		if c, _ := get(t, "http://shop."+domain); c != 200 {
			t.Errorf("apps must outlive Shiplet: %d", c)
		}
		run(t, install, "sh", "-c", "rm -rf /var/lib/shiplet/shared/db /etc/shiplet/private.key /etc/shiplet/public.key")
		compose(t, "run", "--rm", "init")
		run(t, install, "sh", "-c", "docker compose run --rm -T init restore < "+file)
		compose(t, "run", "--rm", "init")
		compose(t, "up", "-d", "--wait")
		waitFor(t, "dashboard", func() bool { c, _ := get(t, dashboard+"/healthz"); return c == 200 })
		me.api("GET", "/projects/shop", nil, 200, nil)
		// Needs the old key to read the values.
		me.api("POST", "/projects/shop/envs/prod/deployments", map[string]any{}, 201, nil)
		waitFor(t, "deploy after restore", func() bool {
			_, b := get(t, "http://shop."+domain)
			return strings.Contains(b, "top-secret-greeting (fastify-single 6.0.0)")
		})
	})

	t.Run("DeleteProject", func(t *testing.T) {
		me := &owner{t, me.http}
		me.api("DELETE", "/projects/shop", map[string]any{"confirm": "shop", "deleteData": true}, 202, nil)
		waitFor(t, "containers gone", func() bool {
			return run(t, "", "docker", "ps", "-aq", "--filter", "label=shiplet.project=shop") == ""
		})
		// Caddy answers unknown hosts with an empty page.
		waitFor(t, "site gone", func() bool { _, b := get(t, "http://shop."+domain); return b == "" })
	})
	gh.mu.Lock()
	defer gh.mu.Unlock()
	t.Logf("git requests without a token: %d, commit statuses: %d", gh.denied, len(gh.statuses))
}
