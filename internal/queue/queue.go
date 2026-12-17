// Package queue is a small work queue on top of the store's SQLite database.
// The web process enqueues, the worker claims and runs.
//
// Every state change is one BEGIN IMMEDIATE transaction (the store opens its
// connections that way), so two claimers never get the same task.
package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	// MaxAttempts is how many times a task may be claimed before it fails
	// for good. An expired lease counts as a used attempt.
	MaxAttempts = 3
	// Retention is how long finished tasks are kept by DeleteOld.
	Retention = 7 * 24 * time.Hour
)

// ErrLeaseLost is returned by Renew when the task is no longer running, for
// example because its lease expired and it was failed or finished elsewhere.
var ErrLeaseLost = errors.New("queue: lease lost")

// Task is a claimed unit of work.
type Task struct {
	ID       int64
	Kind     string
	Lock     string
	Payload  json.RawMessage
	Attempts int // including this one
}

// Decode unmarshals the payload into v.
func (t *Task) Decode(v any) error {
	if err := json.Unmarshal(t.Payload, v); err != nil {
		return fmt.Errorf("task %d (%s): bad payload: %w", t.ID, t.Kind, err)
	}
	return nil
}

// Queue reads and writes the tasks table.
type Queue struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a queue on db, which must come from store.Store.DB so that
// transactions start with BEGIN IMMEDIATE.
func New(db *sql.DB) *Queue {
	return &Queue{db: db, now: time.Now}
}

func (q *Queue) ms() int64 { return q.now().UnixMilli() }

func (q *Queue) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Enqueue adds a task that can run right away. Tasks with the same lock never
// run at the same time ("" means no lock). If a queued task with the same
// kind, lock and payload exists already, its ID is returned and nothing is
// added. payload may be nil.
func (q *Queue) Enqueue(ctx context.Context, kind, lock string, payload any) (int64, error) {
	return q.EnqueueAfter(ctx, kind, lock, payload, time.Time{})
}

// EnqueueAfter is Enqueue with a time before which the task does not run.
func (q *Queue) EnqueueAfter(ctx context.Context, kind, lock string, payload any, runAfter time.Time) (int64, error) {
	body := []byte("{}")
	if payload != nil {
		var err error
		if body, err = json.Marshal(payload); err != nil {
			return 0, fmt.Errorf("enqueue %s: %w", kind, err)
		}
	}
	var after int64
	if !runAfter.IsZero() {
		after = runAfter.UnixMilli()
	}
	var id int64
	err := q.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT id FROM tasks WHERE state = 'queued' AND kind = ? AND lock = ? AND payload = ? ORDER BY id LIMIT 1",
			kind, lock, string(body)).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO tasks (kind, lock, payload, run_after, created_at) VALUES (?, ?, ?, ?, ?)",
			kind, lock, string(body), after, q.ms())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("enqueue %s: %w", kind, err)
	}
	return id, nil
}

// Claim takes the oldest runnable task whose lock is not held by a running
// task, and leases it for the given time. It returns nil when there is none.
// A running task whose lease has expired is runnable again; claiming it is a
// new attempt, and one that already used MaxAttempts is failed instead.
func (q *Queue) Claim(ctx context.Context, lease time.Duration) (*Task, error) {
	var t *Task
	err := q.write(ctx, func(tx *sql.Tx) error {
		now := q.ms()
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state = 'failed', error = 'lease expired too many times'
			WHERE state = 'running' AND lease_until <= ? AND attempts >= ?`, now, MaxAttempts); err != nil {
			return err
		}
		var task Task
		var payload string
		err := tx.QueryRowContext(ctx, `SELECT id, kind, lock, payload, attempts FROM tasks t
			WHERE ((t.state = 'queued' AND t.run_after <= ?1) OR (t.state = 'running' AND t.lease_until <= ?1))
			  AND (t.lock = '' OR NOT EXISTS (
			    SELECT 1 FROM tasks r WHERE r.lock = t.lock AND r.id != t.id AND r.state = 'running' AND r.lease_until > ?1))
			ORDER BY t.id LIMIT 1`, now).Scan(&task.ID, &task.Kind, &task.Lock, &payload, &task.Attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		task.Attempts++
		task.Payload = json.RawMessage(payload)
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = 'running', attempts = ?, lease_until = ? WHERE id = ?",
			task.Attempts, now+lease.Milliseconds(), task.ID); err != nil {
			return err
		}
		t = &task
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim task: %w", err)
	}
	return t, nil
}

// Renew extends the lease of a running task. It returns ErrLeaseLost when the
// task is not running any more.
func (q *Queue) Renew(ctx context.Context, id int64, lease time.Duration) error {
	return q.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE tasks SET lease_until = ? WHERE id = ? AND state = 'running'", q.ms()+lease.Milliseconds(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// Complete marks a running task done.
func (q *Queue) Complete(ctx context.Context, id int64) error {
	return q.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET state = 'done', lease_until = 0 WHERE id = ? AND state = 'running'", id)
		return err
	})
}

// Fail records an error for a running task. With retryAfter set and attempts
// left, the task is queued again to run after that delay; otherwise it fails
// for good.
func (q *Queue) Fail(ctx context.Context, id int64, cause error, retryAfter *time.Duration) error {
	msg := "unknown error"
	if cause != nil {
		msg = cause.Error()
	}
	return q.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET error = ?1, lease_until = 0,
			state = CASE WHEN ?2 >= 0 AND attempts < ?3 THEN 'queued' ELSE 'failed' END,
			run_after = CASE WHEN ?2 >= 0 AND attempts < ?3 THEN ?4 + ?2 ELSE run_after END
			WHERE id = ?5 AND state = 'running'`,
			msg, retryMS(retryAfter), MaxAttempts, q.ms(), id)
		return err
	})
}

func retryMS(d *time.Duration) int64 {
	if d == nil {
		return -1
	}
	return d.Milliseconds()
}

// release puts a running task back in the queue without counting the
// attempt. Used when the worker shuts down in the middle of a task.
func (q *Queue) release(ctx context.Context, id int64) error {
	return q.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET state = 'queued', attempts = max(attempts - 1, 0), lease_until = 0
			WHERE id = ? AND state = 'running'`, id)
		return err
	})
}

// Reclaim ends the leases of all running tasks. Call it when the only worker
// starts: whatever was running then belongs to a process that is gone.
func (q *Queue) Reclaim(ctx context.Context) error {
	return q.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET lease_until = 0 WHERE state = 'running'")
		return err
	})
}

// Pending reports whether a task with this kind and payload is queued or
// running.
func (q *Queue) Pending(ctx context.Context, kind string, payload any) (bool, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	var n int
	err = q.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE kind = ? AND payload = ? AND state IN ('queued', 'running')", kind, string(body)).Scan(&n)
	return n > 0, err
}

// DeleteOld removes done tasks older than Retention and returns how many.
func (q *Queue) DeleteOld(ctx context.Context) (int64, error) {
	var n int64
	err := q.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE state = 'done' AND created_at < ?", q.now().Add(-Retention).UnixMilli())
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}
