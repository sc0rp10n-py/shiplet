package github

import (
	"context"
	"strconv"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Deploy stores a queued deployment and queues the task that runs it. If the
// task cannot be queued the deployment is marked failed, so it does not sit
// in "queued" forever. The caller wakes the worker.
func Deploy(ctx context.Context, st *store.Store, q *queue.Queue, d core.Deployment) (core.Deployment, error) {
	d, err := st.CreateDeployment(ctx, d)
	if err != nil {
		return core.Deployment{}, err
	}
	lock := "env:" + strconv.FormatInt(d.EnvironmentID, 10)
	if _, err := q.Enqueue(ctx, core.TaskDeploy, lock, core.TaskDeployPayload{DeploymentID: d.ID}); err != nil {
		st.SetDeploymentStatus(context.WithoutCancel(ctx), d.ID, core.DeployFailed, "could not be queued")
		return core.Deployment{}, err
	}
	return d, nil
}
