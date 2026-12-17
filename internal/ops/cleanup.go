package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Settings key with the time of the last finished cleanup (RFC 3339, UTC).
const lastCleanupKey = "last_cleanup"

// dockerCLI is what cleanup and status need from rollout.Docker.
type dockerCLI interface {
	Output(ctx context.Context, args ...string) (string, error)
}

// Cleaner removes what Shiplet no longer needs. It never touches volumes,
// the data/ folders, or anything it did not create, and never runs an
// unfiltered prune.
//
// The limits are fields so tests and unusual servers can change them.
type Cleaner struct {
	MinImageAge     time.Duration // a freshly tagged image may belong to a running deploy
	FileAge         time.Duration // leftover folders (binds, tmp, checkouts)
	LogAge          time.Duration // deployment and job logs
	MirrorAge       time.Duration // repo mirrors no project uses
	MaxLogBytes     int64         // larger logs are cut down
	KeepLogBytes    int64         // how much of the end survives
	DeliveryAge     time.Duration
	CacheLimit      int64 // build cache budget
	TightCacheLimit int64 // budget when the disk is nearly full
	// DailyAt is the local time of the daily cleanup, as minutes after midnight.
	DailyAt int

	st          *store.Store
	q           *queue.Queue
	builder     core.Builder
	secrets     core.Opener
	git         *source.Git
	docker      dockerCLI
	log         *slog.Logger
	workDir     string
	logDir      string
	imagePrefix string // our local images start with this
	now         func() time.Time
	// disk reports total and free bytes of the file system holding a path.
	disk func(path string) (total, free int64, err error)

	mu sync.Mutex // one cleanup at a time
}

func newCleaner(d Deps) *Cleaner {
	return &Cleaner{
		MinImageAge:     time.Hour,
		FileAge:         24 * time.Hour,
		LogAge:          30 * 24 * time.Hour,
		MirrorAge:       7 * 24 * time.Hour,
		MaxLogBytes:     20 << 20,
		KeepLogBytes:    10 << 20,
		DeliveryAge:     7 * 24 * time.Hour,
		CacheLimit:      10_000_000_000,
		TightCacheLimit: 2_000_000_000,
		DailyAt:         3*60 + 30,

		st: d.Store, q: d.Queue, builder: d.Builder, secrets: d.Secrets, git: d.Git,
		docker: d.Docker, log: d.Log,
		workDir: d.Cfg.WorkDir(), logDir: d.Cfg.LogDir(),
		imagePrefix: "shiplet/",
		now:         time.Now,
		disk:        diskUsage,
	}
}

// Report counts what one cleanup did.
type Report struct {
	Images, Logs, LogsCut, Binds, Leftovers, Mirrors int
	LogBytes                                         int64
	Sessions, Deliveries, Tasks, JobRuns             int64
	CacheLimit                                       int64
	Skipped                                          []string // areas left alone, with the reason
}

func (r Report) String() string {
	parts := []string{
		fmt.Sprintf("images removed %d", r.Images),
		fmt.Sprintf("build cache limit %s", humanBytes(r.CacheLimit)),
		fmt.Sprintf("logs removed %d (%s), cut %d", r.Logs, humanBytes(r.LogBytes), r.LogsCut),
		fmt.Sprintf("bind folders %d", r.Binds),
		fmt.Sprintf("tmp and checkouts %d", r.Leftovers),
		fmt.Sprintf("mirrors %d", r.Mirrors),
		fmt.Sprintf("database: sessions %d, deliveries %d, tasks %d, job runs %d", r.Sessions, r.Deliveries, r.Tasks, r.JobRuns),
	}
	if len(r.Skipped) > 0 {
		parts = append(parts, "skipped: "+strings.Join(r.Skipped, "; "))
	}
	return strings.Join(parts, ", ")
}

// Run does a full cleanup and returns a one-line summary. Each area is
// independent: a failure in one is reported and the others still run.
func (c *Cleaner) Run(ctx context.Context) (string, error) {
	return c.run(ctx, false)
}

func (c *Cleaner) run(ctx context.Context, urgent bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var rep Report
	var errs []error
	step := func(name string, fn func() error) {
		if ctx.Err() != nil {
			return
		}
		if err := fn(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	step("database", func() error { return c.pruneStore(ctx, &rep) })
	step("images", func() error { return c.cleanImages(ctx, &rep) })
	step("build cache", func() error { return c.pruneCache(ctx, urgent, &rep) })
	step("logs", func() error { return c.cleanLogs(ctx, &rep) })
	step("bind folders", func() error { return c.cleanBinds(ctx, &rep) })
	step("tmp and checkouts", func() error { return c.cleanLeftovers(ctx, &rep) })
	step("mirrors", func() error { return c.cleanMirrors(ctx, &rep) })
	if ctx.Err() != nil {
		return rep.String(), ctx.Err()
	}
	stamp := c.now().UTC().Format(time.RFC3339)
	if err := c.st.SetSetting(ctx, lastCleanupKey, []byte(stamp)); err != nil {
		errs = append(errs, fmt.Errorf("record time: %w", err))
	}
	return rep.String(), errors.Join(errs...)
}

// Handle is the queue handler of core.TaskCleanup.
func (c *Cleaner) Handle(ctx context.Context, _ *queue.Task) error {
	summary, err := c.Run(ctx)
	if err != nil {
		c.log.Error("cleanup finished with problems", "summary", summary, "err", err)
		return err
	}
	c.log.Info("cleanup done", "summary", summary)
	return nil
}

// RunDaily queues a cleanup every day at DailyAt, and one right away when the
// last one is more than a day old (the server may have been off at night).
func (c *Cleaner) RunDaily(ctx context.Context) {
	if c.overdue(ctx) {
		c.enqueue(ctx)
	}
	for {
		wait := time.Until(c.nextRun(c.now()))
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		c.enqueue(ctx)
	}
}

func (c *Cleaner) enqueue(ctx context.Context) {
	if _, err := c.q.Enqueue(ctx, core.TaskCleanup, "cleanup", nil); err != nil && ctx.Err() == nil {
		c.log.Error("queue cleanup", "err", err)
	}
}

func (c *Cleaner) overdue(ctx context.Context) bool {
	v, err := c.st.GetSetting(ctx, lastCleanupKey)
	if err != nil {
		return isNotFound(err)
	}
	t, err := time.Parse(time.RFC3339, string(v))
	return err != nil || c.now().Sub(t) > 25*time.Hour
}

// nextRun is the next DailyAt after now, in the server's zone.
func (c *Cleaner) nextRun(now time.Time) time.Time {
	y, m, d := now.Date()
	t := time.Date(y, m, d, c.DailyAt/60, c.DailyAt%60, 0, 0, now.Location())
	if !t.After(now) {
		t = time.Date(y, m, d+1, c.DailyAt/60, c.DailyAt%60, 0, 0, now.Location())
	}
	return t
}

// pruneCache trims the BuildKit cache. The budget shrinks when the disk is
// tight, and more so when a build is waiting for space.
func (c *Cleaner) pruneCache(ctx context.Context, urgent bool, rep *Report) error {
	limit := c.CacheLimit
	if total, free, err := c.disk(c.workDir); err == nil && total > 0 {
		if free < 4<<30 || free*10 < total {
			limit = min(limit, c.TightCacheLimit)
		}
	}
	if urgent {
		limit = min(limit, c.TightCacheLimit/2)
	}
	rep.CacheLimit = limit
	if c.builder == nil {
		return nil
	}
	return c.builder.PruneCache(ctx, limit)
}

// ---------------------------------------------------------------- disk guard

// DefaultMinFree is the free space a build needs, unless the caller says
// otherwise. Less than 5% free counts as low as well.
const DefaultMinFree = 2_000_000_000

// DiskGuard returns the check to run before a build. When the disk that holds
// path (and Docker's data, when this process can see it) is low, it runs one
// cleanup and checks again; if the disk is still low it returns an error the
// user can act on. minFree 0 means DefaultMinFree.
func (c *Cleaner) DiskGuard(path string, minFree int64) func(ctx context.Context) error {
	if minFree <= 0 {
		minFree = DefaultMinFree
	}
	return func(ctx context.Context) error {
		paths := c.guardPaths(ctx, path)
		if _, low := c.lowestDisk(paths, minFree); !low {
			return nil
		}
		c.log.Warn("disk is low, cleaning up before the build", "path", path)
		summary, err := c.run(ctx, true)
		if err != nil {
			c.log.Warn("cleanup before build had problems", "err", err)
		}
		c.log.Info("cleanup before build", "summary", summary)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d, low := c.lowestDisk(paths, minFree); low {
			return fmt.Errorf("not enough disk space to build: %s free of %s (%.0f%%) on %s. "+
				"Shiplet removed what it could, but it needs at least %s and 5%% free. "+
				"Free some space on the server and deploy again",
				humanBytes(d.free), humanBytes(d.total), d.percent(), d.path, humanBytes(minFree))
		}
		return nil
	}
}

type diskState struct {
	path        string
	total, free int64
}

func (d diskState) percent() float64 {
	if d.total == 0 {
		return 0
	}
	return float64(d.free) / float64(d.total) * 100
}

// guardPaths is the build folder plus Docker's data folder, when it exists in
// this container. A path that cannot be read is left out, not treated as low.
func (c *Cleaner) guardPaths(ctx context.Context, path string) []string {
	paths := []string{path}
	if root, err := c.docker.Output(ctx, "info", "--format", "{{.DockerRootDir}}"); err == nil && strings.HasPrefix(root, "/") {
		paths = append(paths, root)
	}
	return paths
}

// lowestDisk returns the readable disk with the least free space among those
// below the limits, and whether there is one.
func (c *Cleaner) lowestDisk(paths []string, minFree int64) (diskState, bool) {
	var worst diskState
	low := false
	for _, p := range paths {
		total, free, err := c.disk(p)
		if err != nil || total == 0 {
			continue
		}
		d := diskState{p, total, free}
		if (free < minFree || d.percent() < 5) && (!low || free < worst.free) {
			worst, low = d, true
		}
	}
	return worst, low
}
