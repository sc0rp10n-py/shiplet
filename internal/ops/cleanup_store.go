package ops

import (
	"context"
	"fmt"
)

// jobRunsKept is how many runs of each job stay in the database.
const jobRunsKept = 200

// pruneStore removes expired sessions, old webhook deliveries, finished tasks
// and job runs beyond the latest 200 per job. It runs first, so the logs of
// pruned job runs count as orphans in the same pass.
func (c *Cleaner) pruneStore(ctx context.Context, rep *Report) error {
	var err error
	if rep.Sessions, err = c.st.DeleteExpiredSessions(ctx); err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	if rep.Deliveries, err = c.st.DeleteOldDeliveries(ctx, c.now().Add(-c.DeliveryAge)); err != nil {
		return fmt.Errorf("webhook deliveries: %w", err)
	}
	if rep.Tasks, err = c.q.DeleteOld(ctx); err != nil {
		return fmt.Errorf("tasks: %w", err)
	}
	if rep.JobRuns, err = c.pruneJobRuns(ctx); err != nil {
		return fmt.Errorf("job runs: %w", err)
	}
	return nil
}

func (c *Cleaner) pruneJobRuns(ctx context.Context) (int64, error) {
	// DB() transactions start with BEGIN IMMEDIATE, like every other write.
	tx, err := c.st.DB().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM job_runs WHERE id IN (
		SELECT id FROM (
			SELECT id, row_number() OVER (PARTITION BY environment_id, service_id ORDER BY id DESC) AS n FROM job_runs
		) WHERE n > ?)`, jobRunsKept)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
