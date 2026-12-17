package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

type statusJob struct {
	d core.Deployment
	e core.Environment
	p core.Project
}

// CommitStatus has the signature of rollout.Engine.OnStatus. It queues a
// GitHub commit status and returns at once. Statuses are sent one after the
// other in the order they were queued, in the background, and are best
// effort: a failure is logged and never reaches the deploy.
func (c *Client) CommitStatus(_ context.Context, d core.Deployment, e core.Environment, p core.Project) {
	// Local projects have no repo. Before the fetch the commit is unknown.
	if p.RepoID == 0 || !shaRe.MatchString(d.CommitSHA) {
		return
	}
	c.statusOnce.Do(func() {
		c.statusCh = make(chan statusJob, 64)
		go c.sendStatuses()
	})
	select {
	case c.statusCh <- statusJob{d, e, p}:
	default:
		c.log().Warn("commit status dropped, too many waiting", "deployment", d.ID)
	}
}

func (c *Client) sendStatuses() {
	for j := range c.statusCh {
		// Not the deploy's context: it is canceled when the deploy fails.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := c.postStatus(ctx, j); err != nil && !errors.Is(err, ErrNotConfigured) {
			c.log().Warn("commit status not sent", "deployment", j.d.ID, "err", err)
		}
		cancel()
	}
}

func (c *Client) postStatus(ctx context.Context, j statusJob) error {
	repo, err := c.Store.GetRepo(ctx, j.p.RepoID)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("repository is not available to the App")
	}
	if err != nil {
		return err
	}
	owner, name, err := splitName(repo.FullName)
	if err != nil {
		return err
	}
	tok, err := c.installationToken(ctx, repo.InstallationID, repo.ID, writeStatuses)
	if err != nil {
		return err
	}
	state, desc := statusFor(j.d.Status)
	body := map[string]string{
		"state":       state,
		"context":     "shiplet/" + j.p.Slug + "-" + string(j.e.Name),
		"description": desc,
		"target_url":  c.Dashboard + "/deployments/" + strconv.FormatInt(j.d.ID, 10),
	}
	return c.api(ctx, "set commit status", http.MethodPost,
		"/repos/"+owner+"/"+name+"/statuses/"+j.d.CommitSHA, tok, body, nil)
}

// statusFor maps a deployment status to a GitHub state. The description never
// includes the error text, which can hold build output.
func statusFor(s core.DeployStatus) (state, desc string) {
	switch s {
	case core.DeployLive, core.DeployReplaced:
		return "success", "Deployed"
	case core.DeployFailed:
		return "failure", "Deploy failed, see the dashboard"
	case core.DeployCanceled:
		return "error", "Deploy canceled"
	case core.DeploySuperseded:
		return "error", "Skipped for a newer commit"
	}
	step := map[core.DeployStatus]string{
		core.DeployQueued:     "waiting",
		core.DeployFetching:   "fetching code",
		core.DeployBuilding:   "building",
		core.DeployReleasing:  "running the release command",
		core.DeployRollingOut: "starting the new version",
	}[s]
	if step == "" {
		return "pending", "Deploying"
	}
	return "pending", "Deploying: " + step
}
