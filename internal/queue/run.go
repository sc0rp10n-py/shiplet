package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

const (
	pollInterval  = 2 * time.Second
	leaseDuration = 2 * time.Minute // renewed every third of this
)

// Handler runs one task. Its context is canceled when Run stops or when the
// task's lease is lost. A nil error completes the task; an error fails it
// (no retry; handlers that want a retry should enqueue a new task).
type Handler func(ctx context.Context, t *Task) error

// Run claims and runs tasks until ctx is canceled, with at most concurrency
// handlers at a time. It looks for work every 2 seconds and whenever wake
// receives a value (wake may be nil). It renews leases while handlers run,
// turns panics into failures, and on cancel waits for running handlers to
// return. A task interrupted by the shutdown goes back to the queue without
// using an attempt. A task of a kind without a handler fails.
func (q *Queue) Run(ctx context.Context, handlers map[string]Handler, concurrency int, wake <-chan struct{}) error {
	return q.run(ctx, handlers, concurrency, wake, pollInterval, leaseDuration)
}

func (q *Queue) run(ctx context.Context, handlers map[string]Handler, concurrency int, wake <-chan struct{}, poll, lease time.Duration) error {
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	finished := make(chan struct{}, 1)
	var wg sync.WaitGroup
	tick := time.NewTicker(poll)
	defer tick.Stop()

	for {
		q.fill(ctx, handlers, sem, finished, &wg, lease)
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-tick.C:
		case <-wake:
		case <-finished:
		}
	}
}

// fill claims tasks while there are free handler slots.
func (q *Queue) fill(ctx context.Context, handlers map[string]Handler, sem chan struct{}, finished chan struct{}, wg *sync.WaitGroup, lease time.Duration) {
	for ctx.Err() == nil {
		select {
		case sem <- struct{}{}:
		default:
			return // all slots busy
		}
		t, err := q.Claim(ctx, lease)
		if err != nil || t == nil {
			<-sem
			if err != nil && ctx.Err() == nil {
				slog.Error("queue: claim failed", "error", err)
			}
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.runTask(ctx, handlers[t.Kind], t, lease)
			<-sem
			select {
			case finished <- struct{}{}:
			default:
			}
		}()
	}
}

func (q *Queue) runTask(ctx context.Context, h Handler, t *Task, lease time.Duration) {
	// Bookkeeping must still work after ctx is canceled.
	bg := context.WithoutCancel(ctx)
	if h == nil {
		q.record(bg, t, q.Fail(bg, t.ID, fmt.Errorf("no handler for task kind %q", t.Kind), nil))
		return
	}

	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	renewerDone := make(chan struct{})
	go func() {
		defer close(renewerDone)
		tk := time.NewTicker(lease / 3)
		defer tk.Stop()
		for {
			select {
			case <-hctx.Done():
				return
			case <-tk.C:
				if err := q.Renew(bg, t.ID, lease); errors.Is(err, ErrLeaseLost) {
					cancel()
					return
				} else if err != nil {
					slog.Error("queue: renew failed", "task", t.ID, "error", err)
				}
			}
		}
	}()

	err := callHandler(hctx, h, t)
	cancel()
	<-renewerDone

	switch {
	case err == nil:
		q.record(bg, t, q.Complete(bg, t.ID))
	case ctx.Err() != nil:
		q.record(bg, t, q.release(bg, t.ID))
	default:
		q.record(bg, t, q.Fail(bg, t.ID, err, nil))
	}
}

func (q *Queue) record(ctx context.Context, t *Task, err error) {
	if err != nil {
		slog.Error("queue: update task failed", "task", t.ID, "kind", t.Kind, "error", err)
	}
}

func callHandler(ctx context.Context, h Handler, t *Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			if len(stack) > 2000 {
				stack = stack[:2000]
			}
			err = fmt.Errorf("panic: %v\n%s", r, stack)
		}
	}()
	return h(ctx, t)
}
