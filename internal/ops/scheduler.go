package ops

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const (
	// watermarkKey holds the last minute the scheduler has handled, as unix
	// milliseconds. It is what prevents double runs after a restart.
	watermarkKey = "scheduler_last_slot"
	// maxSlotAge is how late a missed run may still start.
	maxSlotAge = 2 * time.Minute
)

// Five fields, like crontab. "TZ=Europe/Berlin * * * * *" is accepted too.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Scheduler queues job services on their schedule. It reads schedules from
// the store on every tick, because they can change at any time.
//
// Each tick handles the minutes since the last one it saw (kept in the
// store). Downtime therefore never causes a burst: at most the newest missed
// slot runs, and only when it is under two minutes old.
type Scheduler struct {
	Store *store.Store
	Queue *queue.Queue
	Log   *slog.Logger
	Now   func() time.Time
	// Loc is the zone schedules are written in (the server's TZ).
	Loc *time.Location
	// Wait sleeps for d or until ctx ends. Default is a timer; tests replace it.
	Wait func(ctx context.Context, d time.Duration)

	mu      sync.Mutex
	badSpec map[string]bool // logged once per service and schedule
}

// localZone is the zone from TZ, or UTC when it is unset or unknown.
func localZone() *time.Location {
	if name := os.Getenv("TZ"); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

// Run ticks once now (to catch a slot missed while restarting) and then at
// the start of every minute.
func (s *Scheduler) Run(ctx context.Context) {
	for {
		now := s.Now()
		if err := s.Tick(ctx, now); err != nil && ctx.Err() == nil {
			s.Log.Error("scheduler tick", "err", err)
		}
		next := now.Truncate(time.Minute).Add(time.Minute)
		s.wait(ctx, next.Sub(now))
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *Scheduler) wait(ctx context.Context, d time.Duration) {
	if s.Wait != nil {
		s.Wait(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// dueJob is a job whose schedule fired.
type dueJob struct {
	envID, svcID int64
	label        string // for the log
	slot         time.Time
}

// Tick handles every schedule slot up to the minute that contains now.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	cur := now.Truncate(time.Minute)
	last, err := s.watermark(ctx)
	if err != nil {
		return err
	}
	switch {
	case last.After(cur.Add(time.Hour)):
		// The clock was far ahead once. Start over instead of standing
		// still until it catches up.
		s.Log.Warn("scheduler: clock went back by more than an hour, starting over", "last", last, "now", cur)
		return s.setWatermark(ctx, cur)
	case !cur.After(last):
		return nil // same minute again, or the clock went back a little
	}
	lower := last
	if oldest := now.Add(-maxSlotAge); oldest.After(lower) {
		lower = oldest
	}

	due, err := s.due(ctx, lower, cur)
	if err != nil {
		return err
	}
	// Save progress before queueing. A crash in between loses one run
	// instead of running it twice.
	if err := s.setWatermark(ctx, cur); err != nil {
		return err
	}
	for _, j := range due {
		s.enqueue(ctx, j)
	}
	return nil
}

// due lists the job services with a slot in (after, upTo], newest slot only.
func (s *Scheduler) due(ctx context.Context, after, upTo time.Time) ([]dueJob, error) {
	projects, err := s.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	loc := s.Loc
	if loc == nil {
		loc = time.Local
	}
	var out []dueJob
	for _, p := range projects {
		envs, err := s.Store.ListEnvironments(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		services, err := s.Store.ListServices(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			if !e.Enabled || e.LiveDeploymentID == 0 {
				continue
			}
			for _, svc := range services {
				if svc.Type != core.ServiceJob || svc.Schedule == "" {
					continue
				}
				sched, err := cronParser.Parse(svc.Schedule)
				if err != nil {
					s.warnBadSpec(p.Slug, svc, err)
					continue
				}
				if slot, ok := newestSlot(sched, after.In(loc), upTo); ok {
					out = append(out, dueJob{
						envID: e.ID, svcID: svc.ID, slot: slot,
						label: fmt.Sprintf("%s/%s/%s", p.Slug, e.Name, svc.Name),
					})
				}
			}
		}
	}
	return out, nil
}

// newestSlot returns the last slot after `after` that is not later than upTo.
func newestSlot(sched cron.Schedule, after, upTo time.Time) (time.Time, bool) {
	var found time.Time
	t := sched.Next(after)
	for i := 0; i < 10 && !t.IsZero() && !t.After(upTo); i++ {
		found = t
		t = sched.Next(t)
	}
	return found, !found.IsZero()
}

func (s *Scheduler) enqueue(ctx context.Context, j dueJob) {
	lock := JobLock(j.envID, j.svcID)
	busy, err := s.busy(ctx, lock)
	if err != nil {
		s.Log.Error("scheduler: check job", "job", j.label, "err", err)
		return
	}
	if busy {
		s.Log.Info("scheduler: skipped, the previous run is still queued or running", "job", j.label, "slot", j.slot)
		return
	}
	_, err = s.Queue.Enqueue(ctx, core.TaskRunJob, lock, core.TaskRunJobPayload{
		EnvironmentID: j.envID, ServiceID: j.svcID, Trigger: core.TriggerSchedule,
	})
	if err != nil {
		s.Log.Error("scheduler: queue job", "job", j.label, "err", err)
		return
	}
	s.Log.Info("scheduler: queued job", "job", j.label, "slot", j.slot)
}

// JobLock is the queue lock of a job. Manual runs should use the same one, so
// a scheduled and a manual run never overlap.
func JobLock(environmentID, serviceID int64) string {
	return fmt.Sprintf("job:%d:%d", environmentID, serviceID)
}

// busy reports whether a run of this job is queued or running.
func (s *Scheduler) busy(ctx context.Context, lock string) (bool, error) {
	var n int
	err := s.Store.DB().QueryRowContext(ctx,
		"SELECT count(*) FROM tasks WHERE kind = ? AND lock = ? AND state IN ('queued', 'running')",
		core.TaskRunJob, lock).Scan(&n)
	return n > 0, err
}

func (s *Scheduler) warnBadSpec(project string, svc core.Service, err error) {
	key := fmt.Sprintf("%d:%s", svc.ID, svc.Schedule)
	s.mu.Lock()
	seen := s.badSpec[key]
	if s.badSpec == nil {
		s.badSpec = map[string]bool{}
	}
	s.badSpec[key] = true
	s.mu.Unlock()
	if !seen {
		s.Log.Warn("scheduler: ignoring invalid schedule", "project", project, "service", svc.Name, "schedule", svc.Schedule, "err", err)
	}
}

func (s *Scheduler) watermark(ctx context.Context) (time.Time, error) {
	v, err := s.Store.GetSetting(ctx, watermarkKey)
	if err != nil {
		if isNotFound(err) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil {
		return time.Time{}, nil // damaged value: same as never run
	}
	return time.UnixMilli(n), nil
}

func (s *Scheduler) setWatermark(ctx context.Context, t time.Time) error {
	return s.Store.SetSetting(ctx, watermarkKey, []byte(strconv.FormatInt(t.UnixMilli(), 10)))
}
