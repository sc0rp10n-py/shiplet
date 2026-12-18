// Package api is the dashboard's JSON API. It runs in the public web process,
// which has no Docker and can only encrypt: it writes to the store, enqueues
// tasks and wakes the worker.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// Worker is what the API needs from the worker process. *worker.Client
// satisfies it; tests use a fake.
type Worker interface {
	Wake(ctx context.Context)
	Cancel(ctx context.Context, deploymentID int64) (bool, error)
	Status(ctx context.Context) (worker.Status, error)
	// OpenValue decrypts one stored environment value.
	OpenValue(ctx context.Context, varID int64) (string, error)
	Logs(ctx context.Context, environmentID, serviceID int64) (io.ReadCloser, error)
}

// Options wires the API. Store, Queue, Sealer, Worker, BaseDomain,
// DashboardHost and LogDir are required.
type Options struct {
	Store  *store.Store
	Queue  *queue.Queue
	Sealer core.Sealer
	Worker Worker

	BaseDomain    string
	DashboardHost string
	Version       string
	// LogDir holds deploy-<id>.log and job-<id>.log, written by the worker.
	LogDir string

	// InstallURL is the GitHub page to add or remove repositories. Optional.
	InstallURL func(ctx context.Context) string
	// WorkflowFile builds the GitHub Actions file and the links to commit and
	// watch it. Nil means the workflow endpoint answers 404.
	WorkflowFile func(ctx context.Context, p core.Project, services []core.Service) (path, content, commitURL, runsURL string, err error)
	// ServerIPs lists the server's public addresses, for the DNS check.
	ServerIPs func(ctx context.Context) ([]string, error)
	// LookupHost resolves a host. Defaults to the system resolver.
	LookupHost func(ctx context.Context, host string) ([]string, error)

	Log *slog.Logger

	// Tunables, mostly for tests. Zero means the default.
	MaxStreams      int           // concurrent SSE streams, default 200
	EventsInterval  time.Duration // database poll, default 1s, never below it in production use
	Heartbeat       time.Duration // SSE comment interval, default 20s
	LogPollInterval time.Duration // deployment log tail, default 400ms
	WriteTimeout    time.Duration // per SSE write, default 30s
	DNSTimeout      time.Duration // default 3s
	BcryptCost      int           // default 12
}

// API is the set of handlers.
type API struct {
	o   Options
	log *slog.Logger

	streams chan struct{}
	hub     *hub

	closeOnce sync.Once
	done      chan struct{}
}

// New checks the options and returns the API.
func New(o Options) *API {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.MaxStreams <= 0 {
		o.MaxStreams = 200
	}
	if o.EventsInterval <= 0 {
		o.EventsInterval = time.Second
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = 20 * time.Second
	}
	if o.LogPollInterval <= 0 {
		o.LogPollInterval = 400 * time.Millisecond
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = 30 * time.Second
	}
	if o.DNSTimeout <= 0 {
		o.DNSTimeout = 3 * time.Second
	}
	if o.BcryptCost == 0 {
		o.BcryptCost = 12
	}
	a := &API{o: o, log: o.Log, streams: make(chan struct{}, o.MaxStreams), done: make(chan struct{})}
	a.hub = newHub(o.Store, o.EventsInterval, o.Log)
	return a
}

// Close stops background work. Open streams end.
func (a *API) Close() {
	a.closeOnce.Do(func() {
		close(a.done)
		a.hub.close()
	})
}

// Routes registers every API path on mux. protect wraps each handler (login
// and origin checks).
func (a *API) Routes(mux *http.ServeMux, protect func(http.Handler) http.Handler) {
	if protect == nil {
		protect = func(h http.Handler) http.Handler { return h }
	}
	h := func(pattern string, class perm, fn http.HandlerFunc) {
		mux.Handle(pattern, protect(a.guard(class, fn)))
	}
	// Importing is open to every logged-in user, developers included.
	h("GET /api/repos", permAny, a.listRepos)
	h("POST /api/repos/sync", permAny, a.syncRepos)
	h("POST /api/repos/{repoId}/scan", permAny, a.startScan)
	h("GET /api/repos/{repoId}/scan", permAny, a.getScan)

	h("GET /api/projects", permAny, a.listProjects)
	h("POST /api/projects", permAny, a.createProject)
	h("GET /api/projects/{slug}", permProject, a.getProject)
	h("PATCH /api/projects/{slug}", permProject, a.patchProject)
	h("DELETE /api/projects/{slug}", permAdmin, a.deleteProject)
	h("POST /api/projects/{slug}/services", permProject, a.createService)
	h("PUT /api/projects/{slug}/services/{serviceId}", permProject, a.updateService)
	h("DELETE /api/projects/{slug}/services/{serviceId}", permProject, a.deleteService)
	h("GET /api/projects/{slug}/workflow", permProject, a.getWorkflow)

	h("PATCH /api/projects/{slug}/envs/{env}", permProject, a.patchEnv)
	h("GET /api/projects/{slug}/envs/{env}/vars", permProject, a.listVars)
	h("PUT /api/projects/{slug}/envs/{env}/vars", permProject, a.putVars)
	h("DELETE /api/projects/{slug}/envs/{env}/vars/{id}", permProject, a.deleteVar)
	h("POST /api/projects/{slug}/envs/{env}/vars/{id}/reveal", permProject, a.revealVar)
	h("POST /api/projects/{slug}/envs/{env}/routes", permProject, a.createRoute)
	h("DELETE /api/projects/{slug}/envs/{env}/routes/{id}", permProject, a.deleteRoute)
	h("GET /api/dns-check", permAny, a.dnsCheck)

	h("GET /api/projects/{slug}/envs/{env}/deployments", permProject, a.listDeployments)
	h("POST /api/projects/{slug}/envs/{env}/deployments", permProject, a.createDeployment)
	h("GET /api/deployments/{id}", permDeployment, a.getDeployment)
	h("POST /api/deployments/{id}/cancel", permDeployment, a.cancelDeployment)
	h("GET /api/deployments/{id}/log", permDeployment, a.deploymentLog)
	h("GET /api/projects/{slug}/envs/{env}/services/{serviceId}/logs", permProject, a.serviceLogs)
	h("GET /api/projects/{slug}/envs/{env}/services/{serviceId}/runs", permProject, a.listRuns)
	h("POST /api/projects/{slug}/envs/{env}/services/{serviceId}/runs", permProject, a.runJob)
	h("GET /api/job-runs/{id}/log", permJobRun, a.jobRunLog)

	h("GET /api/server", permAny, a.getServer)
	h("POST /api/server/cleanup", permAdmin, a.cleanup)
	h("GET /api/events", permAny, a.events)
}

// ---------------------------------------------------------------- responses

type errorBody struct {
	Error  string            `json:"error"`
	Fields map[string]string `json:"fields,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

func writeFields(w http.ResponseWriter, status int, msg string, f fieldErrors) {
	writeJSON(w, status, errorBody{Error: msg, Fields: f})
}

func notFound(w http.ResponseWriter) { writeError(w, http.StatusNotFound, "not found") }

func noContent(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
}

// serverError logs the cause and answers with a generic message.
func (a *API) serverError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the client went away
	}
	a.log.Error("api request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "something went wrong on the server")
}

// storeError maps a store error to a response: not found is 404, everything
// else is a 500.
func (a *API) storeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return
	}
	a.serverError(w, r, err)
}

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func parseEnvName(s string) (core.EnvName, bool) {
	switch core.EnvName(s) {
	case core.EnvProd:
		return core.EnvProd, true
	case core.EnvDev:
		return core.EnvDev, true
	}
	return "", false
}

// ---------------------------------------------------------------- tasks

// enqueue adds a task and wakes the worker.
func (a *API) enqueue(ctx context.Context, kind, lock string, payload any) error {
	if _, err := a.o.Queue.Enqueue(ctx, kind, lock, payload); err != nil {
		return err
	}
	a.o.Worker.Wake(ctx)
	return nil
}

func envLock(envID int64) string { return "env:" + strconv.FormatInt(envID, 10) }

func jobLock(envID, serviceID int64) string {
	return "job:" + strconv.FormatInt(envID, 10) + ":" + strconv.FormatInt(serviceID, 10)
}

func scanLock(repoID int64) string { return "scan:" + strconv.FormatInt(repoID, 10) }

const lockCleanup = "cleanup"

func (a *API) reroute(ctx context.Context, envID int64) error {
	return a.enqueue(ctx, core.TaskReroute, envLock(envID), core.TaskReroutePayload{EnvironmentID: envID})
}

// deploy creates a queued deployment and enqueues it. images, when given, are
// stored before the task exists, so the worker never sees the deployment
// without them. The store has no call that creates a deployment together
// with its images; if storing them fails the deployment is canceled and no
// task is enqueued.
func (a *API) deploy(ctx context.Context, d core.Deployment, images []core.DeploymentImage) (core.Deployment, error) {
	if d.TriggeredBy == "" {
		d.TriggeredBy = triggeredBy(ctx)
	}
	dep, err := a.o.Store.CreateDeployment(ctx, d)
	if err != nil {
		return core.Deployment{}, err
	}
	if len(images) > 0 {
		for i := range images {
			images[i].DeploymentID = dep.ID
		}
		if err := a.o.Store.SetDeploymentImages(ctx, images); err != nil {
			a.cancelQuietly(dep.ID, "could not store images")
			return core.Deployment{}, err
		}
	}
	err = a.enqueue(ctx, core.TaskDeploy, envLock(dep.EnvironmentID), core.TaskDeployPayload{DeploymentID: dep.ID})
	if err != nil {
		a.cancelQuietly(dep.ID, "could not queue the deployment")
		return core.Deployment{}, err
	}
	return dep, nil
}

func (a *API) cancelQuietly(id int64, msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.o.Store.SetDeploymentStatus(ctx, id, core.DeployCanceled, msg); err != nil {
		a.log.Error("cancel deployment", "id", id, "err", err)
	}
}

// ---------------------------------------------------------------- change markers

// The schema has no tombstones, so a deleted value or service leaves no
// trace. Instead, every change that a running deployment cannot know about
// (values, services, branch, build mode) stores the time in the setting
// "changed:<environment id>". An environment has pending changes when that
// time is after its live deployment started.
func changedKey(envID int64) string { return "changed:" + strconv.FormatInt(envID, 10) }

func (a *API) touch(ctx context.Context, envIDs ...int64) error {
	now := []byte(strconv.FormatInt(time.Now().UnixMilli(), 10))
	for _, id := range envIDs {
		if err := a.o.Store.SetSetting(ctx, changedKey(id), now); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) touchProject(ctx context.Context, projectID int64) error {
	envs, err := a.o.Store.ListEnvironments(ctx, projectID)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(envs))
	for _, e := range envs {
		ids = append(ids, e.ID)
	}
	return a.touch(ctx, ids...)
}

func (a *API) changedAt(ctx context.Context, envID int64) time.Time {
	b, err := a.o.Store.GetSetting(ctx, changedKey(envID))
	if err != nil {
		return time.Time{}
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
