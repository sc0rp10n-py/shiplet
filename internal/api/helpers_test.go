package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// fakeWorker stands in for the worker's socket client.
type fakeWorker struct {
	mu      sync.Mutex
	wakes   int
	cancels []int64
	// cancelResult is what Cancel reports for a deployment.
	cancelResult map[int64]bool
	status       worker.Status
	statusErr    error
	logs         func(ctx context.Context, envID, svcID int64) (io.ReadCloser, error)
	open         func(varID int64) (string, error)
}

func (f *fakeWorker) Wake(context.Context) {
	f.mu.Lock()
	f.wakes++
	f.mu.Unlock()
}

func (f *fakeWorker) Cancel(_ context.Context, id int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, id)
	return f.cancelResult[id], nil
}

func (f *fakeWorker) OpenValue(_ context.Context, id int64) (string, error) {
	if f.open == nil {
		return "", io.ErrClosedPipe
	}
	return f.open(id)
}

func (f *fakeWorker) Status(context.Context) (worker.Status, error) { return f.status, f.statusErr }

func (f *fakeWorker) Logs(ctx context.Context, e, s int64) (io.ReadCloser, error) {
	if f.logs == nil {
		return nil, io.ErrClosedPipe
	}
	return f.logs(ctx, e, s)
}

func (f *fakeWorker) wakeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wakes
}

type env struct {
	t      *testing.T
	store  *store.Store
	queue  *queue.Queue
	opener core.Opener
	worker *fakeWorker
	api    *API
	mux    *http.ServeMux
	srv    *httptest.Server
	logDir string
}

const (
	testBase      = "apps.test"
	testDashboard = "shiplet.apps.test"
)

func newEnv(t *testing.T, tune ...func(*Options)) *env {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(context.Background(), filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	priv, pub := filepath.Join(dir, "private.key"), filepath.Join(dir, "public.key")
	if err := secrets.GenerateKeys(priv, pub); err != nil {
		t.Fatal(err)
	}
	sealer, err := secrets.LoadSealer(pub)
	if err != nil {
		t.Fatal(err)
	}
	opener, err := secrets.LoadOpener(priv)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: s, queue: queue.New(s.DB()), opener: opener, worker: &fakeWorker{cancelResult: map[int64]bool{}}, logDir: filepath.Join(dir, "logs")}
	mkdir(t, e.logDir)
	o := Options{
		Store: s, Queue: e.queue, Sealer: sealer, Worker: e.worker,
		BaseDomain: testBase, DashboardHost: testDashboard, Version: "test", LogDir: e.logDir,
		BcryptCost: 4, EventsInterval: 20 * time.Millisecond, Heartbeat: time.Hour,
		LogPollInterval: 10 * time.Millisecond,
		Log:             nopLogger(),
	}
	for _, f := range tune {
		f(&o)
	}
	e.api = New(o)
	e.mux = http.NewServeMux()
	e.api.Routes(e.mux, testLogin)
	e.srv = httptest.NewServer(e.mux)
	t.Cleanup(func() {
		e.srv.CloseClientConnections()
		e.api.Close()
		e.srv.Close()
	})
	return e
}

// testOwner is who requests run as unless a test says otherwise.
var testOwner = core.Principal{UserID: 1, Username: "owner", Role: core.RoleOwner}

const anonymousHeader = "X-Test-Anonymous"

// testLogin stands in for the login middleware: it makes every request the
// owner's, unless a test already set a principal or asked to be anonymous.
func testLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := core.PrincipalFrom(r.Context()); !ok && r.Header.Get(anonymousHeader) == "" {
			r = r.WithContext(core.WithPrincipal(r.Context(), testOwner))
		}
		next.ServeHTTP(w, r)
	})
}

// call sends a request as the owner; it returns status and body.
func (e *env) call(method, path string, body any) (int, []byte) {
	e.t.Helper()
	return e.callAs(nil, method, path, body)
}

// callAnon sends a request with nobody logged in.
func (e *env) callAnon(method, path string, body any) (int, []byte) {
	e.t.Helper()
	return e.send(method, path, body, func(r *http.Request) { r.Header.Set(anonymousHeader, "1") })
}

// callAs sends a request as p.
func (e *env) callAs(p *core.Principal, method, path string, body any) (int, []byte) {
	e.t.Helper()
	return e.send(method, path, body, func(r *http.Request) {
		if p != nil {
			*r = *r.WithContext(core.WithPrincipal(r.Context(), *p))
		}
	})
}

func (e *env) send(method, path string, body any, setup func(*http.Request)) (int, []byte) {
	e.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	setup(req)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// ok calls and requires the status, decoding the answer into out if given.
func (e *env) ok(want int, method, path string, body any, out any) {
	e.t.Helper()
	code, raw := e.call(method, path, body)
	if code != want {
		e.t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("%s %s: bad JSON %q: %v", method, path, raw, err)
		}
	}
}

// fail calls, requires the status and returns the error body.
func (e *env) fail(want int, method, path string, body any) errorBody {
	e.t.Helper()
	var eb errorBody
	e.ok(want, method, path, body, &eb)
	if eb.Error == "" {
		e.t.Fatalf("%s %s: no error message", method, path)
	}
	return eb
}

func (e *env) seedRepo(id int64, name string) core.Repo {
	e.t.Helper()
	r := core.Repo{ID: id, InstallationID: 1, FullName: name, DefaultBranch: "main", PushedAt: time.Now()}
	if err := e.store.UpsertRepos(context.Background(), []core.Repo{r}); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func webSvc(name string) map[string]any {
	return map[string]any{"name": name, "type": "web", "framework": "nextjs", "port": 3000}
}

func apiSvc(name string) map[string]any {
	return map[string]any{"name": name, "type": "web", "framework": "fastapi", "port": 8000}
}

func jobSvc(name string) map[string]any {
	return map[string]any{"name": name, "type": "job", "framework": "python", "schedule": "0 3 * * *"}
}

// project imports a project from repo 1 and returns its view.
func (e *env) project(slug string, deploy bool, services ...map[string]any) projectView {
	e.t.Helper()
	if _, err := e.store.GetRepo(context.Background(), 1); err != nil {
		e.seedRepo(1, "acme/app")
	}
	if len(services) == 0 {
		services = []map[string]any{webSvc("web"), apiSvc("api"), jobSvc("nightly")}
	}
	var v projectView
	e.ok(http.StatusCreated, "POST", "/api/projects", map[string]any{
		"repoId": 1, "slug": slug, "buildMode": "server", "services": services, "deploy": deploy,
	}, &v)
	return v
}

func (e *env) tasks() []taskRow {
	e.t.Helper()
	rows, err := e.store.DB().Query("SELECT id, kind, lock, payload, state FROM tasks ORDER BY id")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []taskRow
	for rows.Next() {
		var r taskRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.Lock, &r.Payload, &r.State); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

type taskRow struct {
	ID                         int64
	Kind, Lock, Payload, State string
}

func (e *env) tasksOf(kind string) []taskRow {
	var out []taskRow
	for _, r := range e.tasks() {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// goLive makes a deployment live the way the worker would.
func (e *env) goLive(envID int64, images ...string) core.Deployment {
	e.t.Helper()
	ctx := context.Background()
	d, err := e.store.CreateDeployment(ctx, core.Deployment{EnvironmentID: envID, CommitSHA: "abc123abc123", CommitMessage: "m", CommitAuthor: "a", Trigger: core.TriggerPush})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.SetDeploymentStatus(ctx, d.ID, core.DeployFetching, ""); err != nil {
		e.t.Fatal(err)
	}
	var imgs []core.DeploymentImage
	for i, img := range images {
		imgs = append(imgs, core.DeploymentImage{DeploymentID: d.ID, ServiceID: int64(i + 1), Image: img})
	}
	if err := e.store.SetDeploymentImages(ctx, imgs); err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.Promote(ctx, d.ID, nil); err != nil {
		e.t.Fatal(err)
	}
	time.Sleep(3 * time.Millisecond) // later changes must have a later millisecond
	d, _ = e.store.GetDeployment(ctx, d.ID)
	return d
}
