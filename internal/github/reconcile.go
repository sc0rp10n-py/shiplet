package github

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// historyDepth is how many past deployments Reconcile looks at.
const historyDepth = 100

// Reconcile catches pushes whose webhook never arrived. For every project in
// server build mode and every enabled environment it compares the branch head
// with the deployment history and queues a deployment when the head is new.
//
// "New" means: the head commit appears in none of the last 100 deployments
// of that environment, whatever their status. That one rule covers the
// cases that must not deploy:
//   - the head is what runs now, or was just deployed
//   - the head failed before: it is in the history as failed, so it is not
//     retried every hour (use Redeploy in the dashboard)
//   - the head was canceled or superseded: same
//   - the newest deployment is a rollback: the commit that was rolled back
//     from is still the head and is in the history, so the rollback stays.
//     A later push is a commit nobody has seen, so it deploys as usual.
//
// Nothing happens while any deployment of the environment is queued or
// running, or when it has no deployments at all (the user imported without
// deploying; the first push or a manual deploy starts it).
func (c *Client) Reconcile(ctx context.Context) error {
	if _, err := LoadApp(ctx, c.Store); err != nil {
		if errors.Is(err, ErrNotConfigured) {
			return nil
		}
		return err
	}
	projects, err := c.Store.ListProjects(ctx)
	if err != nil {
		return err
	}
	type heads struct {
		m   map[string]string
		err error
	}
	byRepo := map[int64]heads{} // each repo is asked once per run
	var errs []error
	for _, p := range projects {
		if p.BuildMode != core.BuildServer || p.RepoID == 0 {
			continue
		}
		envs, err := c.Store.ListEnvironments(ctx, p.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range envs {
			if !e.Enabled {
				continue
			}
			h, ok := byRepo[p.RepoID]
			if !ok {
				h.m, h.err = c.repoHeads(ctx, p)
				byRepo[p.RepoID] = h
			}
			if h.err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p.Slug, h.err))
				break
			}
			if err := c.reconcileEnv(ctx, e, h.m[e.Branch]); err != nil {
				errs = append(errs, fmt.Errorf("%s-%s: %w", p.Slug, e.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (c *Client) repoHeads(ctx context.Context, p core.Project) (map[string]string, error) {
	remote, err := c.Remote(ctx, p.RepoID, p.RepoFullName)
	if err != nil {
		return nil, err
	}
	return c.Heads(ctx, remote)
}

func (c *Client) reconcileEnv(ctx context.Context, e core.Environment, head string) error {
	if !shaRe.MatchString(head) {
		return nil // branch does not exist
	}
	history, err := c.Store.ListDeployments(ctx, e.ID, 0, historyDepth)
	if err != nil || len(history) == 0 {
		return err
	}
	for _, d := range history {
		if !d.Status.Done() || d.CommitSHA == head {
			return nil
		}
	}
	d, err := Deploy(ctx, c.Store, c.Queue, core.Deployment{
		EnvironmentID: e.ID, CommitSHA: head, Trigger: core.TriggerPush,
	})
	if err != nil {
		return err
	}
	c.log().Info("reconcile: missed push found", "environment", e.ID, "commit", head, "deployment", d.ID)
	c.wake()
	return nil
}

// RunReconciler runs Reconcile shortly after start and then about every hour,
// until ctx ends. It matches worker.Worker.Background.
func (c *Client) RunReconciler(ctx context.Context) {
	wait := 15 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if err := c.Reconcile(ctx); err != nil && ctx.Err() == nil {
			c.log().Warn("reconcile", "err", err)
		}
		wait = time.Hour + rand.N(6*time.Minute) // jitter, so installs do not line up
	}
}
