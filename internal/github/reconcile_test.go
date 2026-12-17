package github

import (
	"context"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/source"
)

// history adds finished deployments to an environment, oldest first.
type step struct {
	sha     int
	status  core.DeployStatus
	trigger core.Trigger
}

func (e *env) addHistory(envID int64, steps ...step) {
	e.t.Helper()
	ctx := context.Background()
	for _, s := range steps {
		tr := s.trigger
		if tr == "" {
			tr = core.TriggerPush
		}
		d, err := e.st.CreateDeployment(ctx, core.Deployment{EnvironmentID: envID, CommitSHA: sha(s.sha), Trigger: tr})
		if err != nil {
			e.t.Fatal(err)
		}
		if err := e.st.SetDeploymentStatus(ctx, d.ID, s.status, ""); err != nil {
			e.t.Fatal(err)
		}
	}
}

func TestReconcileRules(t *testing.T) {
	const live, replaced, failed = core.DeployLive, core.DeployReplaced, core.DeployFailed
	cases := []struct {
		name    string
		history []step
		head    int // 0 = branch missing
		deploys bool
	}{
		{"new commit on a live project", []step{{1, live, ""}}, 2, true},
		{"head is already live", []step{{1, live, ""}}, 1, false},
		{"head is older than live: seen, so left alone", []step{{1, replaced, ""}, {2, live, ""}}, 1, false},
		{"head failed before", []step{{1, replaced, ""}, {2, failed, ""}}, 2, false},
		{"head was canceled", []step{{1, live, ""}, {2, core.DeployCanceled, ""}}, 2, false},
		{"head was superseded", []step{{1, live, ""}, {2, core.DeploySuperseded, ""}, {3, live, ""}}, 2, false},
		{"rolled back: newest is a rollback to 1, head is 2", []step{{1, replaced, ""}, {2, replaced, ""}, {1, live, core.TriggerRollback}}, 2, false},
		{"rolled back, then a new push 3 was missed", []step{{1, replaced, ""}, {2, replaced, ""}, {1, live, core.TriggerRollback}}, 3, true},
		{"failed commit, then a newer one arrives", []step{{1, live, ""}, {2, failed, ""}}, 3, true},
		{"never deployed: user imported without deploying", nil, 1, false},
		{"branch missing", []step{{1, live, ""}}, 0, false},
		{"a deployment is queued", []step{{1, live, ""}, {2, core.DeployQueued, ""}}, 3, false},
		{"a deployment is running", []step{{1, live, ""}, {2, core.DeployBuilding, ""}}, 3, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.seedApp()
			e.gh.installations = []installation{{ID: 11}}
			e.repo(501, 11, "me/shop")
			p := e.project("shop", 501, core.BuildServer)
			prod := e.envOf(p, core.EnvProd)
			e.addHistory(prod.ID, tc.history...)
			before := len(e.deployments(prod.ID))
			c := e.client()
			heads := map[string]string{"dev": sha(99)}
			if tc.head != 0 {
				heads["main"] = sha(tc.head)
			}
			c.Heads = func(context.Context, source.Remote) (map[string]string, error) { return heads, nil }
			woken := 0
			c.Wake = func() { woken++ }
			if err := c.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			list := e.deployments(prod.ID)
			if !tc.deploys {
				if len(list) != before || woken != 0 {
					t.Fatalf("deployed: %d new, woken %d", len(list)-before, woken)
				}
				return
			}
			if len(list) != before+1 || woken != 1 {
				t.Fatalf("%d new deployments, woken %d", len(list)-before, woken)
			}
			if d := list[0]; d.CommitSHA != sha(tc.head) || d.Status != core.DeployQueued || d.Trigger != core.TriggerPush {
				t.Errorf("deployment = %+v", d)
			}
			var queued int
			for _, tk := range e.tasks() {
				if tk.Kind == core.TaskDeploy && tk.Lock == "env:"+fmtInt(prod.ID) {
					queued++
				}
			}
			if queued == 0 {
				t.Error("no deploy task queued")
			}
		})
	}
}

func TestReconcileScope(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/shop")
	e.repo(502, 11, "me/other")
	e.repo(503, 11, "me/ci")
	a := e.project("a", 501, core.BuildServer)
	b := e.project("b", 501, core.BuildServer) // same repo as a
	other := e.project("other", 502, core.BuildServer)
	ci := e.project("ci", 503, core.BuildActions)
	devOff := e.project("devoff", 502, core.BuildServer)
	for _, p := range []core.Project{a, b, other, ci, devOff} {
		e.addHistory(e.envOf(p, core.EnvProd).ID, step{1, core.DeployLive, ""})
		e.addHistory(e.envOf(p, core.EnvDev).ID, step{1, core.DeployLive, ""})
	}
	e.enableDev(a) // dev of a is on, the others are off

	asked := map[string]int{}
	c := e.client()
	c.Heads = func(_ context.Context, r source.Remote) (map[string]string, error) {
		asked[r.Key]++
		return map[string]string{"main": sha(2), "dev": sha(3)}, nil
	}
	if err := c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"a-prod": 2, "a-dev": 2, "b-prod": 2, "b-dev": 1, "other-prod": 2, "other-dev": 1, "ci-prod": 1, "ci-dev": 1, "devoff-prod": 2, "devoff-dev": 1}
	for _, p := range []core.Project{a, b, other, ci, devOff} {
		for _, n := range []core.EnvName{core.EnvProd, core.EnvDev} {
			got := len(e.deployments(e.envOf(p, n).ID))
			if w := want[p.Slug+"-"+string(n)]; got != w {
				t.Errorf("%s-%s has %d deployments, want %d", p.Slug, n, got, w)
			}
		}
	}
	if asked["501"] != 1 || asked["502"] != 1 || asked["503"] != 0 {
		t.Errorf("heads asked per repo: %v", asked)
	}
}

func TestReconcileKeepsGoingAfterAnError(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/bad")
	e.repo(502, 11, "me/good")
	bad := e.project("bad", 501, core.BuildServer)
	good := e.project("good", 502, core.BuildServer)
	for _, p := range []core.Project{bad, good} {
		e.addHistory(e.envOf(p, core.EnvProd).ID, step{1, core.DeployLive, ""})
	}
	c := e.client()
	c.Heads = func(_ context.Context, r source.Remote) (map[string]string, error) {
		if r.Key == "501" {
			return nil, context.DeadlineExceeded
		}
		return map[string]string{"main": sha(2)}, nil
	}
	if err := c.Reconcile(context.Background()); err == nil {
		t.Error("the error was swallowed")
	}
	if n := len(e.deployments(e.envOf(good, core.EnvProd).ID)); n != 2 {
		t.Errorf("good project has %d deployments", n)
	}
}
