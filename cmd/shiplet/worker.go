package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/caddy"
	"github.com/sc0rp10n-py/shiplet/internal/ci"
	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/ops"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

func runWorker(ctx context.Context, cfg config.Config) error {
	log := slog.Default()
	st, err := store.Open(ctx, cfg.Database())
	if err != nil {
		return err
	}
	defer st.Close()
	engine, proxy, err := newEngine(ctx, cfg, st)
	if err != nil {
		return err
	}
	q := queue.New(st.DB())
	w := &worker.Worker{Engine: engine, Store: st, Queue: q, Shared: cfg.Shared(), Log: log}

	gh := &github.Client{
		Store: st, Queue: q, Opener: engine.Secrets, Dashboard: cfg.DashboardURL(),
		HTTP: &http.Client{Timeout: 30 * time.Second}, Log: log, Heads: engine.Git.Heads, Wake: w.Wake,
	}
	engine.Remote = gh.Remote
	engine.OnStatus = gh.CommitStatus

	house := ops.New(ops.Deps{
		Cfg: cfg, Store: st, Queue: q, Builder: engine.Builder, Proxy: proxy,
		Secrets: engine.Secrets, Git: engine.Git, Docker: engine.Docker, Log: log,
	})
	engine.Guard = house.DiskGuard(cfg.WorkDir(), 0)
	if err := house.RecordAddresses(ctx); err != nil {
		log.Warn("server addresses", "err", err)
	}

	w.CI = (&ci.Server{
		Engine: engine, Store: st, Queue: q, Wake: w.Wake, DashboardURL: cfg.DashboardURL(),
		TempDir: filepath.Join(cfg.WorkDir(), "tmp"), Log: log,
	}).Handler()
	// Repositories may have changed while the worker was down.
	if _, err := q.Enqueue(ctx, core.TaskSyncRepos, core.TaskSyncRepos, nil); err != nil {
		return err
	}
	w.Status = house.Status
	w.Extra = map[string]queue.Handler{core.TaskSyncRepos: gh.SyncTask, core.TaskCleanup: house.HandleCleanup}
	w.Background = []func(context.Context){
		gh.RunReconciler, house.RunScheduler, house.RunDailyCleanup,
		func(ctx context.Context) { publishDashboard(ctx, cfg, proxy) },
	}
	return w.Run(ctx)
}

// publishDashboard puts the dashboard itself behind Caddy. It keeps trying,
// because Caddy may start after Shiplet.
func publishDashboard(ctx context.Context, cfg config.Config, proxy *caddy.Manager) {
	site := core.Site{Name: "dashboard", Hosts: []core.SiteHost{{
		Host: cfg.DashboardHost, Routes: []core.SiteRoute{{Port: cfg.WebPort}},
	}}}
	for last := ""; ; {
		err := proxy.Apply(ctx, site)
		if err == nil {
			slog.Info("dashboard is online", "url", cfg.DashboardURL())
			return
		}
		if msg := fmt.Sprint(err); msg != last && ctx.Err() == nil {
			slog.Error("cannot publish the dashboard, will keep trying", "err", err)
			last = msg
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}
