package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/compose"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Worker drains the queue and serves the socket.
type Worker struct {
	Engine *rollout.Engine
	Store  *store.Store
	Queue  *queue.Queue
	Shared string
	Log    *slog.Logger
	// Extra adds or replaces task handlers.
	Extra map[string]queue.Handler
	// Background loops, started with the worker and stopped with it.
	Background []func(ctx context.Context)
	// CI answers GitHub Actions, below /ci/. Optional.
	CI http.Handler
	// Status collects server numbers. Optional.
	Status func(ctx context.Context) (Status, error)

	wakeOnce sync.Once
	wakeCh   chan struct{}
}

func (w *Worker) wake() chan struct{} {
	w.wakeOnce.Do(func() { w.wakeCh = make(chan struct{}, 1) })
	return w.wakeCh
}

// Wake makes the worker look at the queue now.
func (w *Worker) Wake() {
	select {
	case w.wake() <- struct{}{}:
	default: // already awake
	}
}

// concurrency allows a slow build in one environment and jobs or route
// changes in others. The builder still builds one image at a time.
const concurrency = 4

// Run blocks until ctx ends and running tasks have stopped.
func (w *Worker) Run(ctx context.Context) error {
	if err := w.Engine.Recover(ctx); err != nil {
		return err
	}
	if err := w.resume(ctx); err != nil {
		return err
	}
	l, err := listen(SocketPath(w.Shared))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	srv := &http.Server{Handler: w.routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
			w.Log.Error("worker socket", "err", err)
		}
	}()
	defer srv.Close()
	for _, fn := range w.Background {
		go fn(ctx)
	}
	handlers := map[string]queue.Handler{
		core.TaskDeploy:    w.deploy,
		core.TaskRunJob:    w.runJob,
		core.TaskRemoveEnv: w.removeEnv,
		core.TaskReroute:   w.reroute,
		core.TaskScan:      w.scan,
	}
	for k, h := range w.Extra {
		handlers[k] = h
	}
	w.Log.Info("worker ready")
	return w.Queue.Run(ctx, handlers, concurrency, w.wake())
}

func (w *Worker) deploy(ctx context.Context, t *queue.Task) error {
	var p core.TaskDeployPayload
	if err := t.Decode(&p); err != nil {
		return err
	}
	err := w.Engine.Deploy(ctx, p.DeploymentID)
	if err != nil && ctx.Err() == nil {
		// Not a problem with the app, but the user still needs an answer.
		msg := "internal error: " + err.Error()
		return errors.Join(err, w.Store.SetDeploymentStatus(ctx, p.DeploymentID, core.DeployFailed, msg))
	}
	return err
}

// resume takes over after an unclean stop. Interrupted tasks run again; a
// deployment whose task is gone can never finish, so it is marked failed.
func (w *Worker) resume(ctx context.Context) error {
	if err := w.Queue.Reclaim(ctx); err != nil {
		return err
	}
	list, err := w.Store.ListUnfinishedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		ok, err := w.Queue.Pending(ctx, core.TaskDeploy, core.TaskDeployPayload{DeploymentID: d.ID})
		if err != nil {
			return err
		}
		if !ok {
			if err := w.Store.SetDeploymentStatus(ctx, d.ID, core.DeployFailed, "interrupted by a restart"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) runJob(ctx context.Context, t *queue.Task) error {
	var p core.TaskRunJobPayload
	if err := t.Decode(&p); err != nil {
		return err
	}
	return w.Engine.RunJob(ctx, p.EnvironmentID, p.ServiceID, p.Trigger)
}

func (w *Worker) removeEnv(ctx context.Context, t *queue.Task) error {
	var p core.TaskRemoveEnvPayload
	if err := t.Decode(&p); err != nil {
		return err
	}
	return w.Engine.RemoveEnv(ctx, p.ProjectSlug, p.Env, p.DeleteData)
}

func (w *Worker) reroute(ctx context.Context, t *queue.Task) error {
	var p core.TaskReroutePayload
	if err := t.Decode(&p); err != nil {
		return err
	}
	return w.Engine.Reroute(ctx, p.EnvironmentID)
}

// scan records its outcome on the scan itself, so the user sees it.
func (w *Worker) scan(ctx context.Context, t *queue.Task) error {
	var p core.TaskScanPayload
	if err := t.Decode(&p); err != nil {
		return err
	}
	report, err := w.scanRepo(ctx, p)
	if err != nil {
		return w.Store.SetScan(ctx, p.RepoID, p.Branch, "failed", nil, err.Error())
	}
	return w.Store.SetScan(ctx, p.RepoID, p.Branch, "done", report, "")
}

func (w *Worker) scanRepo(ctx context.Context, p core.TaskScanPayload) (*core.ScanReport, error) {
	repo, err := w.Store.GetRepo(ctx, p.RepoID)
	if err != nil {
		return nil, err
	}
	remote, err := w.Engine.Remote(ctx, repo.ID, repo.FullName)
	if err != nil {
		return nil, err
	}
	c, err := w.Engine.Git.Fetch(ctx, remote, p.Branch)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(w.Engine.WorkDir, "checkouts", fmt.Sprintf("scan-%d", time.Now().UnixNano()))
	defer os.RemoveAll(dir)
	if err := w.Engine.Git.Checkout(ctx, remote, c.SHA, dir); err != nil {
		return nil, err
	}
	return ScanDir(ctx, dir, c.SHA, w.Engine.Secrets)
}

// ScanDir looks at a checkout: folders first, then each Compose file, then the
// .env files. Their values are sealed with seal; with a nil seal the .env
// files are left out, because a value must never be stored in clear.
func ScanDir(ctx context.Context, dir, sha string, seal core.Sealer) (*core.ScanReport, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	res, err := scan.Scan(root.FS())
	if err != nil {
		return nil, err
	}
	report := &core.ScanReport{CommitSHA: sha, Services: res.Services, ComposeFiles: []core.ComposeScan{}, Config: res.Config}
	if report.Services == nil {
		report.Services = []core.Proposal{}
	}
	if seal != nil {
		if report.EnvFiles, err = sealedEnvFiles(root.FS(), seal); err != nil {
			return nil, err
		}
	}
	for _, file := range res.ComposeFiles {
		cs := core.ComposeScan{Path: file, Services: []core.Proposal{}, Problems: []string{}}
		services, blocked, err := compose.Inspect(ctx, dir, file)
		if err != nil {
			cs.Problems = append(cs.Problems, strings.ReplaceAll(err.Error(), dir+"/", ""))
		} else if services != nil {
			cs.Services = services
		}
		for _, v := range blocked {
			cs.Problems = append(cs.Problems, fmt.Sprintf("%s: %s: %s", v.Service, v.Option, v.Reason))
		}
		report.ComposeFiles = append(report.ComposeFiles, cs)
	}
	return report, nil
}

// ---------------------------------------------------------------- socket

func (w *Worker) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /wake", func(rw http.ResponseWriter, _ *http.Request) {
		w.Wake()
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /deployments/{id}/cancel", func(rw http.ResponseWriter, req *http.Request) {
		id, _ := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if !w.Engine.Cancel(id) {
			http.Error(rw, "too late", http.StatusConflict)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /vars/{id}/value", w.openValue)
	mux.HandleFunc("GET /status", func(rw http.ResponseWriter, req *http.Request) {
		var s Status
		if w.Status != nil {
			var err error
			if s, err = w.Status(req.Context()); err != nil {
				w.Log.Warn("status", "err", err)
			}
		}
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(s)
	})
	if w.CI != nil {
		mux.Handle("/ci/", w.CI)
	}
	mux.HandleFunc("GET /envs/{env}/services/{service}/logs", w.logs)
	return mux
}

// openValue decrypts one stored value. Only this process holds the private
// key. The API decides who may ask, and records that it did.
func (w *Worker) openValue(rw http.ResponseWriter, req *http.Request) {
	id, _ := strconv.ParseInt(req.PathValue("id"), 10, 64)
	v, err := w.Store.GetEnvVar(req.Context(), id)
	if err != nil {
		http.Error(rw, "unknown value", http.StatusNotFound)
		return
	}
	plain, err := w.Engine.Secrets.Open(v.Ciphertext)
	if err != nil {
		w.Log.Warn("open value", "id", id, "err", err)
		http.Error(rw, "cannot decrypt: was the server's key replaced?", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(rw).Encode(map[string]string{"value": string(plain)})
}

func (w *Worker) logs(rw http.ResponseWriter, req *http.Request) {
	envID, _ := strconv.ParseInt(req.PathValue("env"), 10, 64)
	serviceID, _ := strconv.ParseInt(req.PathValue("service"), 10, 64)
	out := &flushWriter{w: bufio.NewWriter(rw), f: http.NewResponseController(rw)}
	if err := w.Engine.FollowLogs(req.Context(), envID, serviceID, out); err != nil && req.Context().Err() == nil {
		if !out.wrote {
			http.Error(rw, err.Error(), http.StatusNotFound)
		}
		w.Log.Warn("follow logs", "env", envID, "service", serviceID, "err", err)
	}
}

// flushWriter sends every write on at once.
type flushWriter struct {
	w     *bufio.Writer
	f     *http.ResponseController
	wrote bool
}

func (f *flushWriter) Write(p []byte) (int, error) {
	f.wrote = true
	n, err := f.w.Write(p)
	if err == nil {
		err = f.w.Flush()
	}
	if err == nil {
		err = f.f.Flush()
	}
	return n, err
}
