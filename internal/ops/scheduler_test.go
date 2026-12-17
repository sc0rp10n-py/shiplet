package ops

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

var t0 = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(shortDir(t), "shiplet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

type jobEnv struct {
	st       *store.Store
	project  core.Project
	env      core.Environment
	service  core.Service
	deployID int64
}

// newJob creates a project with one job service and a live prod environment.
func newJob(t *testing.T, st *store.Store, slug, schedule string) jobEnv {
	t.Helper()
	ctx := context.Background()
	p, err := st.CreateProject(ctx, store.NewProject{
		Slug: slug, RepoID: 1, RepoFullName: "me/" + slug, DefaultBranch: "main", BuildMode: core.BuildServer,
		Services: []core.Service{{Name: "cron", Type: core.ServiceJob, Framework: core.FrameworkNode, Root: ".", Context: ".", HealthPath: "/", Schedule: schedule}},
	})
	if err != nil {
		t.Fatal(err)
	}
	envs, err := st.ListEnvironments(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	svcs, err := st.ListServices(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(ctx, core.Deployment{EnvironmentID: envs[0].ID, CommitSHA: "abc", Trigger: core.TriggerManual})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetLive(ctx, envs[0].ID, dep.ID); err != nil {
		t.Fatal(err)
	}
	envs[0].LiveDeploymentID = dep.ID
	return jobEnv{st: st, project: p, env: envs[0], service: svcs[0], deployID: dep.ID}
}

func newScheduler(st *store.Store) *Scheduler {
	return &Scheduler{Store: st, Queue: queue.New(st.DB()), Log: discardLog(), Now: time.Now, Loc: time.UTC}
}

type queued struct {
	Kind, Lock, State string
	Payload           core.TaskRunJobPayload
}

func tasks(t *testing.T, st *store.Store) []queued {
	t.Helper()
	rows, err := st.DB().Query("SELECT kind, lock, state, payload FROM tasks WHERE kind = 'run_job' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []queued
	for rows.Next() {
		var q queued
		var payload string
		if err := rows.Scan(&q.Kind, &q.Lock, &q.State, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(payload), &q.Payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, q)
	}
	return out
}

func tick(t *testing.T, s *Scheduler, at time.Time) {
	t.Helper()
	if err := s.Tick(context.Background(), at); err != nil {
		t.Fatal(err)
	}
}

// drain marks every queued run as done, like a worker that finished them.
func drain(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.DB().Exec("UPDATE tasks SET state = 'done' WHERE kind = 'run_job'"); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerQueuesJobOnItsSlot(t *testing.T) {
	st := openStore(t)
	j := newJob(t, st, "app", "*/5 * * * *")
	s := newScheduler(st)

	tick(t, s, t0.Add(-time.Minute)) // 09:59, nothing due
	tick(t, s, t0.Add(time.Second))  // 10:00
	got := tasks(t, st)
	if len(got) != 1 {
		t.Fatalf("tasks = %+v", got)
	}
	want := core.TaskRunJobPayload{EnvironmentID: j.env.ID, ServiceID: j.service.ID, Trigger: core.TriggerSchedule}
	if got[0].Payload != want || got[0].Lock != JobLock(j.env.ID, j.service.ID) {
		t.Fatalf("task = %+v", got[0])
	}
	for _, m := range []int{1, 2, 3, 4} {
		tick(t, s, t0.Add(time.Duration(m)*time.Minute))
	}
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("tasks = %d", n)
	}
	drain(t, st)
	tick(t, s, t0.Add(5*time.Minute)) // 10:05
	if n := len(tasks(t, st)); n != 2 {
		t.Fatalf("tasks = %d", n)
	}
}

func TestSchedulerNeverRunsASlotTwice(t *testing.T) {
	st := openStore(t)
	newJob(t, st, "app", "* * * * *")
	at := t0.Add(30 * time.Second)

	s1 := newScheduler(st)
	tick(t, s1, at)
	tick(t, s1, at.Add(10*time.Second)) // same minute
	drain(t, st)
	// A restart in the same minute: a new Scheduler on the same store.
	s2 := newScheduler(st)
	tick(t, s2, at.Add(20*time.Second))
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("tasks = %d", n)
	}
}

func TestSchedulerNoCatchUpStorm(t *testing.T) {
	cases := []struct {
		name     string
		schedule string
		now      time.Duration // after the last handled minute (10:00)
		want     int
	}{
		{"every minute after 8 minutes down", "* * * * *", 8*time.Minute + 20*time.Second, 1},
		{"newest slot, 1m50s old", "*/5 * * * *", 6*time.Minute + 50*time.Second, 1},
		{"slot 2m10s old is dropped", "*/5 * * * *", 7*time.Minute + 10*time.Second, 0},
		{"a day of downtime, every minute", "* * * * *", 24*time.Hour + 20*time.Second, 1},
		{"a day of downtime, hourly", "0 * * * *", 24*time.Hour + 10*time.Minute, 0},
		{"a day of downtime, slot just passed", "0 * * * *", 24*time.Hour + 30*time.Second, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := openStore(t)
			newJob(t, st, "app", c.schedule)
			s := newScheduler(st)
			tick(t, s, t0) // handled up to 10:00; 10:00 itself runs here
			drain(t, st)
			st.DB().Exec("DELETE FROM tasks")
			tick(t, s, t0.Add(c.now))
			if n := len(tasks(t, st)); n != c.want {
				t.Fatalf("tasks = %d, want %d", n, c.want)
			}
		})
	}
}

func TestSchedulerClockJumps(t *testing.T) {
	st := openStore(t)
	newJob(t, st, "app", "* * * * *")
	s := newScheduler(st)
	tick(t, s, t0.Add(30*time.Second))
	drain(t, st)

	// A few minutes back: nothing runs again for minutes already handled.
	tick(t, s, t0.Add(-5*time.Minute))
	tick(t, s, t0.Add(-1*time.Minute))
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("after a small jump back: tasks = %d", n)
	}
	// Far back (a bad clock that was fixed): start over, do not stall.
	tick(t, s, t0.Add(-5*time.Hour))
	tick(t, s, t0.Add(-5*time.Hour+time.Minute+time.Second))
	if n := len(tasks(t, st)); n != 2 {
		t.Fatalf("after a big jump back: tasks = %d", n)
	}
}

func TestSchedulerSkipsWhileThePreviousRunIsActive(t *testing.T) {
	for _, state := range []string{"queued", "running"} {
		t.Run(state, func(t *testing.T) {
			st := openStore(t)
			j := newJob(t, st, "app", "* * * * *")
			s := newScheduler(st)
			// A manual run holds the lock.
			q := queue.New(st.DB())
			if _, err := q.Enqueue(context.Background(), core.TaskRunJob, JobLock(j.env.ID, j.service.ID),
				core.TaskRunJobPayload{EnvironmentID: j.env.ID, ServiceID: j.service.ID, Trigger: core.TriggerManual}); err != nil {
				t.Fatal(err)
			}
			if state == "running" {
				if _, err := q.Claim(context.Background(), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			tick(t, s, t0.Add(10*time.Second))
			tick(t, s, t0.Add(70*time.Second))
			if n := len(tasks(t, st)); n != 1 {
				t.Fatalf("tasks = %d", n)
			}
			// Once it is done, the next slot runs.
			drain(t, st)
			tick(t, s, t0.Add(130*time.Second))
			if n := len(tasks(t, st)); n != 2 {
				t.Fatalf("tasks = %d", n)
			}
		})
	}
}

func TestSchedulerOnlyRunsWhatIsDue(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	off := newJob(t, st, "off", "* * * * *")
	off.env.Enabled = false
	if err := st.UpdateEnvironment(ctx, off.env); err != nil {
		t.Fatal(err)
	}
	notLive := newJob(t, st, "notlive", "* * * * *")
	st.SetLive(ctx, notLive.env.ID, 0)
	newJob(t, st, "noschedule", "")
	newJob(t, st, "broken", "every day please")
	newJob(t, st, "sixfields", "0 * * * * *")
	// A worker service with a schedule value does not count.
	w := newJob(t, st, "worker", "* * * * *")
	w.service.Type = core.ServiceWorker
	if _, err := st.UpdateService(ctx, w.service); err != nil {
		t.Fatal(err)
	}
	good := newJob(t, st, "good", "* * * * *")

	s := newScheduler(st)
	tick(t, s, t0.Add(time.Second))
	got := tasks(t, st)
	if len(got) != 1 || got[0].Payload.EnvironmentID != good.env.ID {
		t.Fatalf("tasks = %+v", got)
	}
}

func TestSchedulerReadsScheduleEveryTick(t *testing.T) {
	st := openStore(t)
	j := newJob(t, st, "app", "0 12 * * *") // noon: never due below
	s := newScheduler(st)
	tick(t, s, t0.Add(time.Second))
	if n := len(tasks(t, st)); n != 0 {
		t.Fatalf("tasks = %d", n)
	}
	j.service.Schedule = "* * * * *"
	if _, err := st.UpdateService(context.Background(), j.service); err != nil {
		t.Fatal(err)
	}
	tick(t, s, t0.Add(time.Minute+time.Second))
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("tasks = %d", n)
	}
}

func TestSchedulerUsesTheServerTimeZone(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	st := openStore(t)
	newJob(t, st, "app", "0 9 * * *") // 09:00 Berlin = 08:00 UTC in January
	s := newScheduler(st)
	s.Loc = berlin
	tick(t, s, time.Date(2026, 1, 15, 7, 59, 30, 0, time.UTC))
	tick(t, s, time.Date(2026, 1, 15, 8, 0, 10, 0, time.UTC))
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("at 08:00 UTC: tasks = %d", n)
	}
	drain(t, st)
	tick(t, s, time.Date(2026, 1, 15, 9, 0, 10, 0, time.UTC))
	if n := len(tasks(t, st)); n != 1 {
		t.Fatalf("at 09:00 UTC: tasks = %d", n)
	}
}

// TestSchedulerLoopWithFakeClock drives Run with a clock that only moves when
// the loop waits.
func TestSchedulerLoopWithFakeClock(t *testing.T) {
	st := openStore(t)
	newJob(t, st, "app", "*/2 * * * *")
	s := newScheduler(st)
	now := t0.Add(25 * time.Second)
	waits := 0
	ctx, cancel := context.WithCancel(context.Background())
	s.Now = func() time.Time { return now }
	s.Wait = func(_ context.Context, d time.Duration) {
		if d <= 0 || d > time.Minute {
			t.Errorf("wait = %v", d)
		}
		now = now.Add(d)
		drain(t, st) // the worker finishes what was queued
		if waits++; waits == 6 {
			cancel()
		}
	}
	s.Run(ctx)
	// Ticks at 10:00:25, 10:01:00 ... 10:05:00; the sixth wait ends the loop.
	// Slots 10:00, 10:02 and 10:04 run.
	got := tasks(t, st)
	if len(got) != 3 {
		t.Fatalf("tasks = %d, want 3", len(got))
	}
	if now.Second() != 0 {
		t.Fatalf("loop woke at %v, not at a minute start", now)
	}
}
