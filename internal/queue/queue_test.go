package queue

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/store"
)

func newQueue(t *testing.T) (*Queue, *store.Store) {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return New(s.DB()), s
}

func state(t *testing.T, q *Queue, id int64) (st string, attempts int, errText string) {
	t.Helper()
	err := q.db.QueryRow("SELECT state, attempts, error FROM tasks WHERE id = ?", id).Scan(&st, &attempts, &errText)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestEnqueueDedupe(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	type p struct{ A, B int }
	a, _ := q.Enqueue(ctx, "deploy", "env:1", p{1, 2})
	b, _ := q.Enqueue(ctx, "deploy", "env:1", p{1, 2})
	c, _ := q.Enqueue(ctx, "deploy", "env:1", p{1, 3})
	d, _ := q.Enqueue(ctx, "deploy", "env:2", p{1, 2})
	e, _ := q.Enqueue(ctx, "cleanup", "", nil)
	f, _ := q.Enqueue(ctx, "cleanup", "", nil)
	if a != b || a == c || a == d || e != f {
		t.Fatalf("ids: %d %d %d %d %d %d", a, b, c, d, e, f)
	}
	// Once claimed, the same task can be queued again.
	task, _ := q.Claim(ctx, time.Minute)
	if task.ID != a {
		t.Fatalf("claimed %d", task.ID)
	}
	if g, _ := q.Enqueue(ctx, "deploy", "env:1", p{1, 2}); g == a {
		t.Fatal("running task returned as duplicate")
	}
	var got p
	if err := task.Decode(&got); err != nil || got != (p{1, 2}) {
		t.Fatalf("payload = %+v, %v", got, err)
	}
}

func TestClaimOrderLockAndRunAfter(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	if task, err := q.Claim(ctx, time.Minute); task != nil || err != nil {
		t.Fatalf("empty queue: %v %v", task, err)
	}
	a, _ := q.Enqueue(ctx, "k", "L", 1)
	b, _ := q.Enqueue(ctx, "k", "L", 2)
	c, _ := q.Enqueue(ctx, "k", "", 3)
	later, _ := q.EnqueueAfter(ctx, "k", "", 4, time.Now().Add(time.Hour))

	t1, _ := q.Claim(ctx, time.Minute)
	t2, _ := q.Claim(ctx, time.Minute) // b is blocked by a's lock, so c
	t3, _ := q.Claim(ctx, time.Minute)
	if t1.ID != a || t2.ID != c || t3 != nil {
		t.Fatalf("claimed %v %v %v (a=%d b=%d c=%d later=%d)", t1, t2, t3, a, b, c, later)
	}
	if err := q.Complete(ctx, a); err != nil {
		t.Fatal(err)
	}
	t4, _ := q.Claim(ctx, time.Minute)
	if t4 == nil || t4.ID != b {
		t.Fatalf("after complete: %v", t4)
	}
	if st, _, _ := state(t, q, later); st != "queued" {
		t.Fatalf("later task state = %s", st)
	}
}

func TestConcurrentClaimNeverDoubleClaims(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "q.db")
	s1, _ := store.Open(ctx, path)
	s2, _ := store.Open(ctx, path)
	defer s1.Close()
	defer s2.Close()
	q1, q2 := New(s1.DB()), New(s2.DB())
	const tasks = 100
	for i := 0; i < tasks; i++ {
		if _, err := q1.Enqueue(ctx, "k", "", i); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for w := 0; w < 12; w++ {
		q := q1
		if w%2 == 1 {
			q = q2
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				task, err := q.Claim(ctx, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if task == nil {
					return
				}
				mu.Lock()
				seen[task.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != tasks {
		t.Fatalf("claimed %d distinct tasks, want %d", len(seen), tasks)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("task %d claimed %d times", id, n)
		}
	}
}

func TestLockExclusivityUnderConcurrency(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		q.Enqueue(ctx, "k", fmt.Sprintf("env:%d", i%3), i)
	}
	var mu sync.Mutex
	held := map[string]bool{}
	var done atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for done.Load() < 30 {
				task, err := q.Claim(ctx, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if task == nil {
					time.Sleep(time.Millisecond)
					continue
				}
				mu.Lock()
				if held[task.Lock] {
					t.Errorf("lock %s held twice", task.Lock)
				}
				held[task.Lock] = true
				mu.Unlock()
				time.Sleep(2 * time.Millisecond)
				mu.Lock()
				held[task.Lock] = false
				mu.Unlock()
				q.Complete(ctx, task.ID)
				done.Add(1)
			}
		}()
	}
	wg.Wait()
}

func TestLeaseExpiryAndAttempts(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	now := time.Now()
	q.now = func() time.Time { return now }
	id, _ := q.Enqueue(ctx, "k", "L", nil)
	other, _ := q.Enqueue(ctx, "k", "L", 2)

	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		task, _ := q.Claim(ctx, time.Minute)
		if task == nil || task.ID != id || task.Attempts != attempt {
			t.Fatalf("attempt %d: %+v", attempt, task)
		}
		// While the lease is valid the lock is held and the task is not reclaimable.
		if again, _ := q.Claim(ctx, time.Minute); again != nil {
			t.Fatalf("claimed during lease: %+v", again)
		}
		now = now.Add(2 * time.Minute)
	}
	// Lease expired a third time: the task fails and the next one runs.
	task, _ := q.Claim(ctx, time.Minute)
	if task == nil || task.ID != other {
		t.Fatalf("claimed %+v, want task %d", task, other)
	}
	if st, n, msg := state(t, q, id); st != "failed" || n != MaxAttempts || msg == "" {
		t.Fatalf("state=%s attempts=%d err=%q", st, n, msg)
	}
}

func TestRenewCompleteFail(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	now := time.Now()
	q.now = func() time.Time { return now }
	id, _ := q.Enqueue(ctx, "k", "", nil)
	q.Claim(ctx, time.Minute)
	now = now.Add(50 * time.Second)
	if err := q.Renew(ctx, id, time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(50 * time.Second) // past the first lease, inside the renewed one
	if task, _ := q.Claim(ctx, time.Minute); task != nil {
		t.Fatal("renewed task was claimed")
	}

	retry := 10 * time.Second
	if err := q.Fail(ctx, id, errors.New("boom"), &retry); err != nil {
		t.Fatal(err)
	}
	if st, _, msg := state(t, q, id); st != "queued" || msg != "boom" {
		t.Fatalf("state=%s err=%q", st, msg)
	}
	if task, _ := q.Claim(ctx, time.Minute); task != nil {
		t.Fatal("claimed before retry delay")
	}
	now = now.Add(11 * time.Second)
	task, _ := q.Claim(ctx, time.Minute)
	if task == nil || task.Attempts != 2 {
		t.Fatalf("task = %+v", task)
	}
	q.Fail(ctx, id, errors.New("final"), nil)
	if st, _, _ := state(t, q, id); st != "failed" {
		t.Fatalf("state = %s", st)
	}
	if err := q.Renew(ctx, id, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err = %v", err)
	}

	// Retry stops after MaxAttempts.
	id2, _ := q.Enqueue(ctx, "k", "", 2)
	for i := 0; i < MaxAttempts; i++ {
		task, _ := q.Claim(ctx, time.Minute)
		if task == nil {
			t.Fatalf("attempt %d: nothing claimed", i+1)
		}
		q.Fail(ctx, id2, errors.New("again"), &retry)
		now = now.Add(time.Minute)
	}
	if st, n, _ := state(t, q, id2); st != "failed" || n != MaxAttempts {
		t.Fatalf("state=%s attempts=%d", st, n)
	}

	id3, _ := q.Enqueue(ctx, "k", "", 3)
	q.Claim(ctx, time.Minute)
	q.Complete(ctx, id3)
	if st, _, _ := state(t, q, id3); st != "done" {
		t.Fatalf("state = %s", st)
	}
}

func TestDeleteOld(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	now := time.Now()
	q.now = func() time.Time { return now }
	old, _ := q.Enqueue(ctx, "k", "", 1)
	failed, _ := q.Enqueue(ctx, "k", "", 2)
	q.Claim(ctx, time.Minute)
	q.Complete(ctx, old)
	q.Claim(ctx, time.Minute)
	q.Fail(ctx, failed, errors.New("x"), nil)
	now = now.Add(8 * 24 * time.Hour)
	fresh, _ := q.Enqueue(ctx, "k", "", 3)
	q.Claim(ctx, time.Minute)
	q.Complete(ctx, fresh)
	if n, err := q.DeleteOld(ctx); n != 1 || err != nil {
		t.Fatalf("deleted %d, %v", n, err)
	}
	var n int
	q.db.QueryRow("SELECT count(*) FROM tasks").Scan(&n)
	if n != 2 {
		t.Fatalf("rows = %d", n)
	}
}

func runInBackground(q *Queue, ctx context.Context, h map[string]Handler, conc int, wake <-chan struct{}, poll, lease time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.run(ctx, h, conc, wake, poll, lease)
	}()
	return done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunHandlersPanicAndWake(t *testing.T) {
	q, _ := newQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran atomic.Int32
	handlers := map[string]Handler{
		"ok":    func(ctx context.Context, t *Task) error { ran.Add(1); return nil },
		"boom":  func(ctx context.Context, t *Task) error { panic("kaboom") },
		"error": func(ctx context.Context, t *Task) error { return errors.New("bad") },
	}
	wake := make(chan struct{}, 1)
	// Poll every minute so that only wake can start work.
	done := runInBackground(q, ctx, handlers, 2, wake, time.Minute, time.Minute)
	time.Sleep(50 * time.Millisecond)

	ok, _ := q.Enqueue(ctx, "ok", "", nil)
	boom, _ := q.Enqueue(ctx, "boom", "", nil)
	bad, _ := q.Enqueue(ctx, "error", "", nil)
	none, _ := q.Enqueue(ctx, "nope", "", nil)
	wake <- struct{}{}
	waitFor(t, "tasks to finish", func() bool {
		for _, id := range []int64{ok, boom, bad, none} {
			if st, _, _ := state(t, q, id); st == "queued" || st == "running" {
				return false
			}
		}
		return true
	})
	if st, _, _ := state(t, q, ok); st != "done" {
		t.Fatalf("ok: %s", st)
	}
	if st, _, msg := state(t, q, boom); st != "failed" || !strings.Contains(msg, "panic: kaboom") {
		t.Fatalf("boom: %s %q", st, msg)
	}
	if st, _, msg := state(t, q, bad); st != "failed" || msg != "bad" {
		t.Fatalf("error: %s %q", st, msg)
	}
	if st, _, msg := state(t, q, none); st != "failed" || !strings.Contains(msg, "no handler") {
		t.Fatalf("none: %s %q", st, msg)
	}
	cancel()
	<-done
}

func TestRunConcurrencyAndLocks(t *testing.T) {
	q, _ := newQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cur, peak atomic.Int32
	var lockHeld atomic.Int32
	handlers := map[string]Handler{
		"work": func(ctx context.Context, t *Task) error {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			if t.Lock == "same" && lockHeld.Add(1) > 1 {
				return errors.New("lock violated")
			}
			time.Sleep(20 * time.Millisecond)
			if t.Lock == "same" {
				lockHeld.Add(-1)
			}
			cur.Add(-1)
			return nil
		},
	}
	for i := 0; i < 6; i++ {
		q.Enqueue(ctx, "work", "", i)
	}
	for i := 0; i < 4; i++ {
		q.Enqueue(ctx, "work", "same", i)
	}
	done := runInBackground(q, ctx, handlers, 3, nil, 10*time.Millisecond, time.Minute)
	waitFor(t, "all tasks", func() bool {
		var n int
		q.db.QueryRow("SELECT count(*) FROM tasks WHERE state IN ('queued','running')").Scan(&n)
		return n == 0
	})
	cancel()
	<-done
	if peak.Load() != 3 {
		t.Fatalf("peak concurrency = %d, want 3", peak.Load())
	}
	var failed int
	q.db.QueryRow("SELECT count(*) FROM tasks WHERE state = 'failed'").Scan(&failed)
	if failed != 0 {
		t.Fatalf("%d tasks failed", failed)
	}
}

func TestRunRenewsLeaseAndStopsCleanly(t *testing.T) {
	q, _ := newQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	var handlerSawCancel atomic.Bool
	handlers := map[string]Handler{
		"slow": func(ctx context.Context, t *Task) error {
			close(started)
			// Longer than the 300ms lease: only renewal keeps it ours.
			select {
			case <-time.After(900 * time.Millisecond):
				return nil
			case <-ctx.Done():
				handlerSawCancel.Store(true)
				time.Sleep(50 * time.Millisecond)
				return ctx.Err()
			}
		},
	}
	handlers2 := map[string]Handler{}
	handlers["slow2"] = func(ctx context.Context, t *Task) error { return handlers2["slow2"](ctx, t) }
	id, _ := q.Enqueue(ctx, "slow", "", nil)
	done := runInBackground(q, ctx, handlers, 1, nil, 20*time.Millisecond, 300*time.Millisecond)
	<-started
	// A second claimer must not take it while the runner renews.
	time.Sleep(700 * time.Millisecond)
	if task, _ := q.Claim(context.Background(), time.Minute); task != nil {
		t.Fatalf("task claimed during renewal: %+v", task)
	}
	waitFor(t, "slow task", func() bool { st, _, _ := state(t, q, id); return st == "done" })
	if _, n, _ := state(t, q, id); n != 1 {
		t.Fatalf("attempts = %d", n)
	}

	// Cancel mid-task: Run waits for the handler, then requeues without penalty.
	started2 := make(chan struct{})
	handlers2["slow2"] = func(ctx context.Context, t *Task) error {
		close(started2)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		return ctx.Err()
	}
	id2, _ := q.Enqueue(context.Background(), "slow2", "", 2)
	<-started2
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	if st, n, _ := state(t, q, id2); st != "queued" || n != 0 {
		t.Fatalf("interrupted task: state=%s attempts=%d", st, n)
	}
}

func TestReclaimAndPending(t *testing.T) {
	q, _ := newQueue(t)
	ctx := context.Background()
	payload := map[string]int{"n": 1}
	if _, err := q.Enqueue(ctx, "k", "l", payload); err != nil {
		t.Fatal(err)
	}
	first, err := q.Claim(ctx, time.Hour)
	if err != nil || first == nil {
		t.Fatal(first, err)
	}
	if again, _ := q.Claim(ctx, time.Hour); again != nil {
		t.Fatal("claimed a leased task")
	}
	if ok, err := q.Pending(ctx, "k", payload); err != nil || !ok {
		t.Fatal("running task is not pending", err)
	}
	if err := q.Reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := q.Claim(ctx, time.Hour)
	if err != nil || again == nil || again.ID != first.ID || again.Attempts != 2 {
		t.Fatalf("after Reclaim got %+v, %v", again, err)
	}
	if err := q.Complete(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := q.Pending(ctx, "k", payload); ok {
		t.Fatal("done task is pending")
	}
}
