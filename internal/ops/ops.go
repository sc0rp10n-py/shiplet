// Package ops holds the housekeeping of the worker process: scheduled jobs,
// cleanup, the low-disk guard, server status, and public addresses. Backup
// and restore are CLI commands and live here too.
//
// Everything except Backup and Restore runs in the worker (Linux, root, host
// network, Docker socket). Cleanup deletes files and images, so it follows
// three rules: work out what to keep before deleting anything, treat an error
// in that step as "delete nothing", and reach files only through os.Root so a
// symlink cannot send a delete somewhere else.
package ops

import (
	"context"
	"log/slog"
	"net"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// Version is written into backups. main sets it from its build version.
var Version = "dev"

// WebGID is the group of the web process. It may use the database folder.
const WebGID = 7474

// Deps is everything the worker-side parts need.
type Deps struct {
	Cfg     config.Config
	Store   *store.Store
	Queue   *queue.Queue
	Builder core.Builder // for PruneCache
	Proxy   core.Proxy   // for the Caddy status
	Secrets core.Opener  // to read live Compose files (bind folders in use)
	Git     *source.Git  // optional: removes mirrors under the repo lock
	Docker  rollout.Docker
	// BuilderName is the dedicated buildx builder. Default "shiplet".
	BuilderName string
	Log         *slog.Logger
}

// Ops bundles the worker-side parts. Use the exported fields to change
// limits; the methods are what main wires in.
type Ops struct {
	Scheduler *Scheduler
	Cleaner   *Cleaner
	Collector *Collector

	st *store.Store
	// addrs lists interface addresses. Tests replace it.
	addrs func() ([]net.Addr, error)
}

// New builds the parts from the dependencies.
func New(d Deps) *Ops {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.BuilderName == "" {
		d.BuilderName = "shiplet"
	}
	c := newCleaner(d)
	return &Ops{
		Scheduler: &Scheduler{Store: d.Store, Queue: d.Queue, Log: d.Log, Now: time.Now, Loc: localZone()},
		Cleaner:   c,
		Collector: newCollector(d, c),
		st:        d.Store,
		addrs:     interfaceAddrs,
	}
}

// RunScheduler enqueues scheduled jobs until ctx ends. It is a worker
// Background loop.
func (o *Ops) RunScheduler(ctx context.Context) { o.Scheduler.Run(ctx) }

// RunDailyCleanup queues a cleanup once a day until ctx ends. It is a worker
// Background loop.
func (o *Ops) RunDailyCleanup(ctx context.Context) { o.Cleaner.RunDaily(ctx) }

// HandleCleanup is the handler of core.TaskCleanup (worker.Extra).
func (o *Ops) HandleCleanup(ctx context.Context, t *queue.Task) error {
	return o.Cleaner.Handle(ctx, t)
}

// Cleanup runs a cleanup now and returns a one-line summary.
func (o *Ops) Cleanup(ctx context.Context) (string, error) { return o.Cleaner.Run(ctx) }

// DiskGuard returns the check the engine calls before a build.
func (o *Ops) DiskGuard(path string, minFree int64) func(ctx context.Context) error {
	return o.Cleaner.DiskGuard(path, minFree)
}

// Status is worker.Worker.Status.
func (o *Ops) Status(ctx context.Context) (worker.Status, error) { return o.Collector.Status(ctx) }
