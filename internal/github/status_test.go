package github

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestCommitStatus(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/shop")
	p := e.project("shop", 501, core.BuildServer)
	prod := e.envOf(p, core.EnvProd)
	c := e.client()
	head := sha(1)

	send := func(id int64, s core.DeployStatus) {
		c.CommitStatus(context.Background(), core.Deployment{ID: id, CommitSHA: head, Status: s}, prod, p)
	}
	send(9, core.DeployBuilding)
	send(9, core.DeployRollingOut)
	send(9, core.DeployLive)
	waitFor(t, "3 statuses", func() bool { return len(e.gh.calls("POST", "/repos/me/shop/statuses/"+head)) == 3 })

	calls := e.gh.calls("POST", "/repos/me/shop/statuses/"+head)
	var states []string
	for _, r := range calls {
		b := jsonBody(t, r)
		states = append(states, b["state"].(string))
		if b["context"] != "shiplet/shop-prod" || b["target_url"] != "https://shiplet.example.com/projects/shop/deployments/9" {
			t.Errorf("body = %s", r.Body)
		}
	}
	if want := []string{"pending", "pending", "success"}; states[0] != want[0] || states[1] != want[1] || states[2] != want[2] {
		t.Errorf("states in order = %v", states)
	}
	// The token can write statuses on this one repository only.
	tokens := e.gh.calls("POST", "/app/installations/11/access_tokens")
	if len(tokens) != 1 || tokens[0].Body != `{"permissions":{"statuses":"write"},"repository_ids":[501]}` {
		t.Errorf("token requests = %v", tokens)
	}

	// States.
	for status, want := range map[core.DeployStatus]string{
		core.DeployFailed: "failure", core.DeployCanceled: "error", core.DeploySuperseded: "error",
		core.DeployReplaced: "success", core.DeployQueued: "pending",
	} {
		if got, _ := statusFor(status); got != want {
			t.Errorf("%s -> %s, want %s", status, got, want)
		}
	}
}

func TestCommitStatusNeverBlocksAndSkipsLocalProjects(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/shop")
	p := e.project("shop", 501, core.BuildServer)
	prod := e.envOf(p, core.EnvProd)
	c := e.client()

	e.gh.mu.Lock()
	e.gh.statusCode = 502
	e.gh.mu.Unlock()
	start := time.Now()
	for i := 0; i < 20; i++ {
		c.CommitStatus(context.Background(), core.Deployment{ID: 1, CommitSHA: sha(1), Status: core.DeployFailed, Error: "secret build output"}, prod, p)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Errorf("CommitStatus blocked for %v", time.Since(start))
	}
	waitFor(t, "failing calls", func() bool { return len(e.gh.calls("POST", "/repos/me/shop/statuses/")) == 20 })
	// And it still works afterwards.
	e.gh.mu.Lock()
	e.gh.statusCode = 0
	e.gh.mu.Unlock()
	c.CommitStatus(context.Background(), core.Deployment{ID: 2, CommitSHA: sha(2), Status: core.DeployLive}, prod, p)
	waitFor(t, "recovery", func() bool { return len(e.gh.calls("POST", "/repos/me/shop/statuses/"+sha(2))) == 1 })

	// The error text of a deployment never goes to GitHub.
	for _, r := range e.gh.calls("POST", "/repos/me/shop/statuses/"+sha(1)) {
		if b := jsonBody(t, r); b["description"] != "Deploy failed, see the dashboard" {
			t.Errorf("description = %v", b["description"])
		}
	}

	// A local project (no repo) and a deployment with no commit yet.
	before := len(e.gh.calls("POST", "/repos/"))
	local := p
	local.RepoID = 0
	c.CommitStatus(context.Background(), core.Deployment{ID: 3, CommitSHA: sha(3), Status: core.DeployLive}, prod, local)
	c.CommitStatus(context.Background(), core.Deployment{ID: 4, CommitSHA: "", Status: core.DeployFetching}, prod, p)
	c.CommitStatus(context.Background(), core.Deployment{ID: 5, CommitSHA: "main", Status: core.DeployFetching}, prod, p)
	// A repo the App cannot see.
	gone := p
	gone.RepoID = 12345
	c.CommitStatus(context.Background(), core.Deployment{ID: 6, CommitSHA: sha(6), Status: core.DeployLive}, prod, gone)
	time.Sleep(100 * time.Millisecond)
	if n := len(e.gh.calls("POST", "/repos/")); n != before {
		t.Errorf("%d unexpected status calls", n-before)
	}
}

func TestDeploy(t *testing.T) {
	e := newEnv(t)
	p := e.project("shop", 501, core.BuildServer)
	prod := e.envOf(p, core.EnvProd)
	ctx := context.Background()

	d1, err := Deploy(ctx, e.st, e.q, core.Deployment{EnvironmentID: prod.ID, CommitSHA: sha(1), Trigger: core.TriggerPush})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Deploy(ctx, e.st, e.q, core.Deployment{EnvironmentID: prod.ID, CommitSHA: sha(2), Trigger: core.TriggerPush})
	if err != nil {
		t.Fatal(err)
	}
	if d1.Status != core.DeployQueued || d2.ID <= d1.ID {
		t.Errorf("%+v %+v", d1, d2)
	}
	if got, _ := e.st.GetDeployment(ctx, d1.ID); got.Status != core.DeploySuperseded {
		t.Errorf("older queued deployment is %s", got.Status)
	}
	tasks := e.tasks()
	if len(tasks) != 2 || tasks[0].Kind != core.TaskDeploy || tasks[0].Lock != "env:"+fmtInt(prod.ID) {
		t.Errorf("tasks = %+v", tasks)
	}

	// A queue that cannot be written to leaves no deployment stuck in queued.
	dead, err := store.Open(ctx, filepath.Join(t.TempDir(), "dead.db"))
	if err != nil {
		t.Fatal(err)
	}
	broken := queue.New(dead.DB())
	dead.Close()
	if _, err := Deploy(ctx, e.st, broken, core.Deployment{EnvironmentID: prod.ID, CommitSHA: sha(3), Trigger: core.TriggerPush}); err == nil {
		t.Fatal("no error from a broken queue")
	}
	if list := e.deployments(prod.ID); list[0].Status != core.DeployFailed {
		t.Errorf("newest deployment is %s", list[0].Status)
	}
}
