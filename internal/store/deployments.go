package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Columns without the two Compose columns, which can be large.
const deployCols = `id, environment_id, commit_sha, commit_message, commit_author, trigger, status, error,
  rollback_of, created_at, started_at, finished_at, triggered_by`

func scanDeployment(r scanner, withCompose bool) (core.Deployment, error) {
	var d core.Deployment
	var created int64
	var started, finished sql.NullInt64
	dest := ([]any{&d.ID, &d.EnvironmentID, &d.CommitSHA, &d.CommitMessage, &d.CommitAuthor, &d.Trigger,
		&d.Status, &d.Error, &d.RollbackOf, &created, &started, &finished, &d.TriggeredBy})
	if withCompose {
		dest = append(dest, &d.ComposeSealed, &d.ComposeMasked)
	}
	err := r.Scan(dest...)
	d.CreatedAt, d.StartedAt, d.FinishedAt = fromMS(created), msPtr(started), msPtr(finished)
	return d, err
}

// CreateDeployment stores a queued deployment and, in the same transaction,
// marks older deployments of that environment that are still queued as
// superseded. Only EnvironmentID, CommitSHA, CommitMessage, CommitAuthor,
// Trigger, TriggeredBy and RollbackOf are used.
func (s *Store) CreateDeployment(ctx context.Context, d core.Deployment) (core.Deployment, error) {
	var out core.Deployment
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := ms(s.now())
		res, err := tx.ExecContext(ctx, `INSERT INTO deployments (environment_id, commit_sha, commit_message, commit_author,
			trigger, triggered_by, status, rollback_of, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			d.EnvironmentID, d.CommitSHA, d.CommitMessage, d.CommitAuthor, d.Trigger, d.TriggeredBy, core.DeployQueued, d.RollbackOf, now)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status = ?, finished_at = ?
			WHERE environment_id = ? AND status = ? AND id < ?`,
			core.DeploySuperseded, now, d.EnvironmentID, core.DeployQueued, id); err != nil {
			return err
		}
		out, err = scanDeployment(tx.QueryRowContext(ctx, "SELECT "+deployCols+" FROM deployments WHERE id = ?", id), false)
		return err
	})
	if err != nil {
		return core.Deployment{}, fmt.Errorf("create deployment: %w", err)
	}
	return out, nil
}

// GetDeployment returns a deployment including its Compose columns, or
// ErrNotFound.
func (s *Store) GetDeployment(ctx context.Context, id int64) (core.Deployment, error) {
	d, err := scanDeployment(s.db.QueryRowContext(ctx,
		"SELECT "+deployCols+", compose_sealed, compose_masked FROM deployments WHERE id = ?", id), true)
	if err != nil {
		return core.Deployment{}, fmt.Errorf("get deployment %d: %w", id, mapErr(err))
	}
	return d, nil
}

func (s *Store) queryDeployments(ctx context.Context, where string, args ...any) ([]core.Deployment, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+deployCols+" FROM deployments "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}
	defer rows.Close()
	var out []core.Deployment
	for rows.Next() {
		d, err := scanDeployment(rows, false)
		if err != nil {
			return nil, fmt.Errorf("list deployments: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListDeployments returns deployments of an environment, newest first,
// without the Compose columns. Pass beforeID 0 for the first page, then the
// last ID of the previous page. limit is capped at 200 and defaults to 50.
func (s *Store) ListDeployments(ctx context.Context, environmentID, beforeID int64, limit int) ([]core.Deployment, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	if beforeID <= 0 {
		return s.queryDeployments(ctx, "WHERE environment_id = ? ORDER BY id DESC LIMIT ?", environmentID, limit)
	}
	return s.queryDeployments(ctx, "WHERE environment_id = ? AND id < ? ORDER BY id DESC LIMIT ?", environmentID, beforeID, limit)
}

// ListUnfinishedDeployments returns deployments that are not in a final
// state, oldest first, for recovery after a restart. Compose columns are
// not loaded; use GetDeployment for those.
func (s *Store) ListUnfinishedDeployments(ctx context.Context) ([]core.Deployment, error) {
	return s.queryDeployments(ctx, "WHERE status NOT IN (?, ?, ?, ?, ?) ORDER BY id",
		core.DeployLive, core.DeployReplaced, core.DeployFailed, core.DeploySuperseded, core.DeployCanceled)
}

// SetDeploymentStatus changes the status and error text. started_at is set
// the first time the status becomes an active one (not queued, not final),
// finished_at when it becomes final.
func (s *Store) SetDeploymentStatus(ctx context.Context, id int64, status core.DeployStatus, errMsg string) error {
	active := status != core.DeployQueued && !status.Done()
	now := ms(s.now())
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, `UPDATE deployments SET status = ?, error = ?,
			started_at = CASE WHEN ? AND started_at IS NULL THEN ? ELSE started_at END,
			finished_at = CASE WHEN ? THEN ? ELSE finished_at END WHERE id = ?`,
			status, errMsg, boolInt(active), now, boolInt(status.Done()), now, id))
	})
}

// SetCommit fills in the commit of a deployment created before the branch
// head was known (manual deploys).
func (s *Store) SetCommit(ctx context.Context, deploymentID int64, sha, message, author string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE deployments SET commit_sha = ?, commit_message = ?, commit_author = ? WHERE id = ?",
			sha, message, author, deploymentID))
	})
}

// SetCompose stores the rendered Compose file: sealed for the worker, masked
// for the dashboard.
func (s *Store) SetCompose(ctx context.Context, deploymentID int64, sealed []byte, masked string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE deployments SET compose_sealed = ?, compose_masked = ? WHERE id = ?",
			sealed, masked, deploymentID))
	})
}

// Promote switches an environment to a deployment in one transaction: the
// old live deployment becomes replaced, this one becomes live, the
// environment points at it, and the slot colors in activeColors (by service
// ID) are saved. A missing slot rolls everything back with ErrNotFound.
func (s *Store) Promote(ctx context.Context, deploymentID int64, activeColors map[int64]core.Color) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := ms(s.now())
		var envID, oldLive int64
		err := tx.QueryRowContext(ctx, `SELECT d.environment_id, e.live_deployment_id FROM deployments d
			JOIN environments e ON e.id = d.environment_id WHERE d.id = ?`, deploymentID).Scan(&envID, &oldLive)
		if err != nil {
			return err
		}
		if oldLive != 0 && oldLive != deploymentID {
			if _, err := tx.ExecContext(ctx, "UPDATE deployments SET status = ? WHERE id = ? AND status = ?",
				core.DeployReplaced, oldLive, core.DeployLive); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status = ?, error = '', finished_at = ?,
			started_at = COALESCE(started_at, ?) WHERE id = ?`, core.DeployLive, now, now, deploymentID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE environments SET live_deployment_id = ? WHERE id = ?", deploymentID, envID); err != nil {
			return err
		}
		for svcID, color := range activeColors {
			if err := mustAffect(tx.ExecContext(ctx, "UPDATE slots SET active = ? WHERE environment_id = ? AND service_id = ?",
				color, envID, svcID)); err != nil {
				return fmt.Errorf("slot of service %d: %w", svcID, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("promote deployment %d: %w", deploymentID, err)
	}
	return nil
}

// ---------------------------------------------------------------- images

// SetDeploymentImages stores the images of a deployment, replacing any
// earlier entry for the same service.
func (s *Store) SetDeploymentImages(ctx context.Context, images []core.DeploymentImage) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, im := range images {
			if _, err := tx.ExecContext(ctx, `INSERT INTO deployment_images (deployment_id, service_id, image, reused)
				VALUES (?, ?, ?, ?) ON CONFLICT(deployment_id, service_id)
				DO UPDATE SET image = excluded.image, reused = excluded.reused`,
				im.DeploymentID, im.ServiceID, im.Image, boolInt(im.Reused)); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetDeploymentImages returns the images of a deployment by service.
func (s *Store) GetDeploymentImages(ctx context.Context, deploymentID int64) ([]core.DeploymentImage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT deployment_id, service_id, image, reused FROM deployment_images
		WHERE deployment_id = ? ORDER BY service_id`, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("get deployment images: %w", err)
	}
	defer rows.Close()
	var out []core.DeploymentImage
	for rows.Next() {
		var im core.DeploymentImage
		var reused int
		if err := rows.Scan(&im.DeploymentID, &im.ServiceID, &im.Image, &reused); err != nil {
			return nil, fmt.Errorf("get deployment images: %w", err)
		}
		im.Reused = reused != 0
		out = append(out, im)
	}
	return out, rows.Err()
}

// ImagesToKeep returns the image references of an environment that cleanup
// must not remove: per service, the n most recent distinct images of
// successful deployments (live or replaced), plus the images of the live
// deployment and of every deployment still in progress. Images of failed,
// superseded and canceled deployments are not kept unless another kept
// deployment uses the same image.
func (s *Store) ImagesToKeep(ctx context.Context, environmentID int64, n int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT di.service_id, di.image, d.status, d.id = e.live_deployment_id
		FROM deployment_images di
		JOIN deployments d ON d.id = di.deployment_id
		JOIN environments e ON e.id = d.environment_id
		WHERE d.environment_id = ? ORDER BY d.id DESC`, environmentID)
	if err != nil {
		return nil, fmt.Errorf("images to keep: %w", err)
	}
	defer rows.Close()

	keep := map[string]bool{}
	var order []string
	add := func(image string) {
		if !keep[image] {
			keep[image] = true
			order = append(order, image)
		}
	}
	recent := map[int64]map[string]bool{} // service -> distinct recent images
	for rows.Next() {
		var svcID int64
		var image string
		var status core.DeployStatus
		var live bool
		if err := rows.Scan(&svcID, &image, &status, &live); err != nil {
			return nil, fmt.Errorf("images to keep: %w", err)
		}
		if live || !status.Done() {
			add(image)
		}
		if status == core.DeployLive || status == core.DeployReplaced {
			if recent[svcID] == nil {
				recent[svcID] = map[string]bool{}
			}
			if !recent[svcID][image] && len(recent[svcID]) < n {
				recent[svcID][image] = true
				add(image)
			}
		}
	}
	return order, rows.Err()
}

// ---------------------------------------------------------------- job runs

// StartJobRun records the start of a job run.
func (s *Store) StartJobRun(ctx context.Context, environmentID, serviceID int64, trigger core.Trigger) (core.JobRun, error) {
	run := core.JobRun{EnvironmentID: environmentID, ServiceID: serviceID, Trigger: trigger}
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := s.now()
		res, err := tx.ExecContext(ctx, "INSERT INTO job_runs (environment_id, service_id, trigger, started_at) VALUES (?, ?, ?, ?)",
			environmentID, serviceID, trigger, ms(now))
		if err != nil {
			return err
		}
		run.ID, _ = res.LastInsertId()
		run.StartedAt = fromMS(ms(now))
		return nil
	})
	if err != nil {
		return core.JobRun{}, fmt.Errorf("start job run: %w", err)
	}
	return run, nil
}

// FinishJobRun records the exit code and end time of a job run.
func (s *Store) FinishJobRun(ctx context.Context, id int64, exitCode int) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE job_runs SET exit_code = ?, finished_at = ? WHERE id = ?",
			exitCode, ms(s.now()), id))
	})
}

// ListJobRuns returns the latest runs of a job, newest first.
func (s *Store) ListJobRuns(ctx context.Context, environmentID, serviceID int64, limit int) ([]core.JobRun, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, environment_id, service_id, trigger, exit_code, started_at, finished_at
		FROM job_runs WHERE environment_id = ? AND service_id = ? ORDER BY id DESC LIMIT ?`, environmentID, serviceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list job runs: %w", err)
	}
	defer rows.Close()
	var out []core.JobRun
	for rows.Next() {
		var r core.JobRun
		var exit, finished sql.NullInt64
		var started int64
		if err := rows.Scan(&r.ID, &r.EnvironmentID, &r.ServiceID, &r.Trigger, &exit, &started, &finished); err != nil {
			return nil, fmt.Errorf("list job runs: %w", err)
		}
		r.StartedAt, r.FinishedAt = fromMS(started), msPtr(finished)
		if exit.Valid {
			code := int(exit.Int64)
			r.ExitCode = &code
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- sessions

// Session is a login session. TokenHash is the SHA-256 of the cookie value.
type Session struct {
	TokenHash []byte
	UserID    int64
	CreatedAt time.Time
	ExpiresAt time.Time
}

// CreateSession stores a session. CreatedAt defaults to now.
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = s.now()
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
			sess.TokenHash, sess.UserID, ms(sess.CreatedAt), ms(sess.ExpiresAt))
		return err
	})
}

// GetSession returns a session that has not expired, together with its user,
// or ErrNotFound. Sessions of disabled users are not found.
func (s *Store) GetSession(ctx context.Context, tokenHash []byte) (Session, User, error) {
	sess := Session{TokenHash: tokenHash}
	var created, expires int64
	u, err := scanUser(s.db.QueryRowContext(ctx, "SELECT s.created_at, s.expires_at, "+userColsU+` FROM sessions s
		JOIN users u ON u.id = s.user_id WHERE s.token_hash = ? AND s.expires_at > ? AND u.disabled = 0`,
		tokenHash, ms(s.now())), &created, &expires)
	if err != nil {
		return Session{}, User{}, fmt.Errorf("get session: %w", mapErr(err))
	}
	if u.ProjectIDs, err = s.userProjects(ctx, s.db, u.ID); err != nil {
		return Session{}, User{}, fmt.Errorf("get session: %w", err)
	}
	sess.UserID, sess.CreatedAt, sess.ExpiresAt = u.ID, fromMS(created), fromMS(expires)
	return sess, u, nil
}

// DeleteUserSessions logs a user out everywhere, except the session whose
// hash is keep (nil keeps none).
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64, keep []byte) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND token_hash IS NOT ?", userID, keep)
		return err
	})
}

// DeleteSession removes a session. A missing one is not an error.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
		return err
	})
}

// DeleteExpiredSessions removes expired sessions and returns how many.
func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	var n int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", ms(s.now()))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

// ---------------------------------------------------------------- webhooks

// RecordDelivery stores a webhook delivery ID. isNew is false when the ID was
// seen before.
func (s *Store) RecordDelivery(ctx context.Context, id string) (isNew bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO webhook_deliveries (id, received_at) VALUES (?, ?)", id, ms(s.now()))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		isNew = n > 0
		return err
	})
	return isNew, err
}

// DeleteOldDeliveries removes deliveries received before the given time.
func (s *Store) DeleteOldDeliveries(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM webhook_deliveries WHERE received_at < ?", ms(before))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

// ForgetDelivery lets a delivery that could not be handled be sent again.
func (s *Store) ForgetDelivery(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM webhook_deliveries WHERE id = ?", id)
		return err
	})
}
