// Package ci lets GitHub Actions build images and ask for a deploy.
//
// It runs in the worker, and the web process only passes requests through.
// So the worker checks the caller's identity itself, and a hacked dashboard
// cannot use these endpoints to read build-time values.
//
// Callers prove who they are with GitHub's OIDC token. Nothing has to be
// stored in the repository.
package ci

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/templates"
)

// Issuer signs the tokens of GitHub-hosted workflows.
const Issuer = "https://token.actions.githubusercontent.com"

// WorkflowPath is the only workflow file that may deploy.
const WorkflowPath = ".github/workflows/shiplet.yml"

const registry = "ghcr.io"

// Server answers the action's requests.
type Server struct {
	Engine *rollout.Engine
	Store  *store.Store
	Queue  *queue.Queue
	Wake   func()
	// DashboardURL is the token audience, so a token made for one Shiplet
	// server is useless on another.
	DashboardURL string
	TempDir      string
	Log          *slog.Logger
	// Issuer overrides the OIDC issuer in tests.
	Issuer string

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
}

// identity is what a verified token says about the running workflow.
type identity struct {
	RepositoryID string `json:"repository_id"`
	Repository   string `json:"repository"`
	Ref          string `json:"ref"`
	SHA          string `json:"sha"`
	EventName    string `json:"event_name"`
	WorkflowRef  string `json:"workflow_ref"`
}

func (i identity) repoID() int64 {
	id, _ := strconv.ParseInt(i.RepositoryID, 10, 64)
	return id
}

// Handler serves /ci/v1/.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ci/v1/plan", s.handle(s.plan))
	mux.HandleFunc("POST /ci/v1/deploy", s.handle(s.deploy))
	mux.HandleFunc("GET /ci/v1/deployments/{id}", s.handle(s.status))
	return mux
}

// problem is an error the caller may see.
type problem struct {
	code int
	msg  string
}

func (p problem) Error() string { return p.msg }

func (s *Server) handle(fn func(*http.Request, identity) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		id, err := s.identify(r)
		var out any
		if err == nil {
			out, err = fn(r, id)
		}
		if err != nil {
			p := problem{http.StatusInternalServerError, "internal error, see the worker log"}
			if !errors.As(err, &p) {
				s.Log.Error("ci request", "path", r.URL.Path, "repo", id.Repository, "err", err)
			}
			w.WriteHeader(p.code)
			out = map[string]string{"error": p.msg}
		}
		json.NewEncoder(w).Encode(out)
	}
}

// identify verifies the OIDC token and the facts that do not depend on a
// project: it must be the Shiplet workflow, started by a push or by hand, on
// a branch. Pull request workflows never qualify.
func (s *Server) identify(r *http.Request) (identity, error) {
	var id identity
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return id, problem{http.StatusUnauthorized, "missing token"}
	}
	v, err := s.tokens(r.Context())
	if err != nil {
		return id, problem{http.StatusBadGateway, "cannot reach GitHub to check the token"}
	}
	tok, err := v.Verify(r.Context(), raw)
	if err != nil {
		s.Log.Warn("ci token rejected", "err", err)
		return id, problem{http.StatusUnauthorized, "invalid token"}
	}
	if err := tok.Claims(&id); err != nil {
		return id, problem{http.StatusUnauthorized, "invalid token"}
	}
	switch {
	case id.repoID() <= 0 || !shaRe.MatchString(id.SHA):
		return id, problem{http.StatusForbidden, "unexpected token contents"}
	case id.EventName != "push" && id.EventName != "workflow_dispatch":
		return id, problem{http.StatusForbidden, "only push and manual runs can deploy"}
	case !strings.HasPrefix(id.Ref, "refs/heads/"):
		return id, problem{http.StatusForbidden, "only branches can deploy"}
	case id.WorkflowRef != id.Repository+"/"+WorkflowPath+"@"+id.Ref:
		return id, problem{http.StatusForbidden, "only " + WorkflowPath + " can deploy"}
	}
	return id, nil
}

func (s *Server) tokens(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.verifier != nil {
		return s.verifier, nil
	}
	issuer := s.Issuer
	if issuer == "" {
		issuer = Issuer
	}
	// The provider keeps this context for later key refreshes.
	ctx = oidc.ClientContext(context.WithoutCancel(ctx), &http.Client{Timeout: 15 * time.Second})
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	s.verifier = p.Verifier(&oidc.Config{ClientID: s.DashboardURL})
	return s.verifier, nil
}

// target is a project environment the caller's branch deploys to.
type target struct {
	project core.Project
	env     core.Environment
}

func (s *Server) targets(ctx context.Context, id identity) ([]target, error) {
	projects, err := s.Store.ListProjectsByRepo(ctx, id.repoID())
	if err != nil {
		return nil, err
	}
	var out []target
	for _, p := range projects {
		if p.BuildMode != core.BuildActions {
			continue
		}
		envs, err := s.Store.ListEnvironments(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			if e.Enabled && id.Ref == "refs/heads/"+e.Branch {
				out = append(out, target{p, e})
			}
		}
	}
	if len(out) == 0 {
		return nil, problem{http.StatusNotFound, "no Shiplet project builds this repository and branch with GitHub Actions"}
	}
	return out, nil
}

type planResponse struct {
	Platform string `json:"platform"`
	Registry string `json:"registry"`
	// Dockerignore is for contexts that have no .dockerignore of their own.
	Dockerignore string        `json:"dockerignore"`
	Projects     []planProject `json:"projects"`
}

type planProject struct {
	Project string                 `json:"project"`
	Env     core.EnvName           `json:"env"`
	Images  string                 `json:"images"` // image name prefix
	Builds  []rollout.PlannedBuild `json:"builds"`
}

func (s *Server) plan(r *http.Request, id identity) (any, error) {
	targets, err := s.targets(r.Context(), id)
	if err != nil {
		return nil, err
	}
	res := planResponse{Platform: "linux/" + runtime.GOARCH, Registry: registry, Dockerignore: string(templates.Dockerignore())}
	for _, t := range targets {
		builds, err := s.Engine.PlanBuilds(r.Context(), t.project, t.env, id.SHA)
		if err != nil {
			s.Log.Warn("ci plan", "project", t.project.Slug, "err", err)
			return nil, problem{http.StatusUnprocessableEntity, t.project.Slug + ": " + err.Error()}
		}
		res.Projects = append(res.Projects, planProject{
			Project: t.project.Slug, Env: t.env.Name, Images: imagePrefix(id, t), Builds: builds,
		})
	}
	return res, nil
}

// imagePrefix is where the workflow may push. Docker wants lower case.
func imagePrefix(id identity, t target) string {
	return strings.ToLower(registry+"/"+id.Repository) + "/" + t.project.Slug + "/" + string(t.env.Name) + "/"
}

type deployRequest struct {
	Project string                 `json:"project"`
	Env     core.EnvName           `json:"env"`
	Images  map[string]deployImage `json:"images"` // by service name
	// The job's own GITHUB_TOKEN, to pull private images. It expires with the
	// job, is used for this request only, and is never stored.
	RegistryUser  string `json:"registryUser"`
	RegistryToken string `json:"registryToken"`
}

// deployImage is either a pushed image or Reuse from the plan.
type deployImage struct {
	Reuse  string `json:"reuse,omitempty"`
	Tag    string `json:"tag,omitempty"`
	Digest string `json:"digest,omitempty"`
}

var (
	shaRe    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	tagRe    = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{8}$`)
)

type deployResponse struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

func (s *Server) deploy(r *http.Request, id identity) (any, error) {
	ctx := r.Context()
	var req deployRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, problem{http.StatusBadRequest, "invalid request body"}
	}
	targets, err := s.targets(ctx, id)
	if err != nil {
		return nil, err
	}
	var t target
	for _, c := range targets {
		if c.project.Slug == req.Project && c.env.Name == req.Env {
			t = c
		}
	}
	if t.project.ID == 0 {
		return nil, problem{http.StatusForbidden, "this workflow cannot deploy that project"}
	}
	images, err := s.resolve(ctx, id, t, req)
	if err != nil {
		return nil, err
	}

	d, err := s.Store.CreateDeployment(ctx, core.Deployment{
		EnvironmentID: t.env.ID, CommitSHA: id.SHA, Trigger: core.TriggerActions,
	})
	if err != nil {
		return nil, err
	}
	for i := range images {
		images[i].DeploymentID = d.ID
	}
	if err := s.Store.SetDeploymentImages(ctx, images); err != nil {
		return nil, err
	}
	// Only now may the worker pick it up.
	if _, err := s.Queue.Enqueue(ctx, core.TaskDeploy, fmt.Sprintf("env:%d", t.env.ID), core.TaskDeployPayload{DeploymentID: d.ID}); err != nil {
		return nil, err
	}
	if s.Wake != nil {
		s.Wake()
	}
	return deployResponse{d.ID, fmt.Sprintf("%s/projects/%s/deployments/%d", s.DashboardURL, t.project.Slug, d.ID)}, nil
}

// resolve pulls what the workflow pushed and gives it the same local name a
// server build would have, so rollback, reuse and cleanup treat both alike.
func (s *Server) resolve(ctx context.Context, id identity, t target, req deployRequest) ([]core.DeploymentImage, error) {
	services, err := s.Store.ListServices(ctx, t.project.ID)
	if err != nil {
		return nil, err
	}
	live := map[int64]string{}
	if t.env.LiveDeploymentID != 0 {
		list, err := s.Store.GetDeploymentImages(ctx, t.env.LiveDeploymentID)
		if err != nil {
			return nil, err
		}
		for _, i := range list {
			live[i.ServiceID] = i.Image
		}
	}

	type pull struct{ from, to string }
	var pulls []pull
	var out []core.DeploymentImage
	for _, svc := range services {
		if svc.Framework == core.FrameworkImage {
			continue
		}
		img, ok := req.Images[svc.Name]
		if !ok {
			return nil, problem{http.StatusUnprocessableEntity, "no image for service " + svc.Name}
		}
		if img.Reuse != "" {
			if img.Reuse != live[svc.ID] {
				return nil, problem{http.StatusConflict, "the live version changed while building; run the workflow again"}
			}
			out = append(out, core.DeploymentImage{ServiceID: svc.ID, Image: img.Reuse, Reused: true})
			continue
		}
		if !digestRe.MatchString(img.Digest) || !tagRe.MatchString(img.Tag) || img.Tag[:12] != id.SHA[:12] {
			return nil, problem{http.StatusUnprocessableEntity, "invalid image for service " + svc.Name}
		}
		local := fmt.Sprintf("shiplet/%s/%s/%s:%s", t.project.Slug, t.env.Name, svc.Name, img.Tag)
		pulls = append(pulls, pull{imagePrefix(id, t) + svc.Name + "@" + img.Digest, local})
		out = append(out, core.DeploymentImage{ServiceID: svc.ID, Image: local})
	}
	if len(pulls) == 0 {
		return out, nil
	}

	if s.Engine.Guard != nil {
		if err := s.Engine.Guard(ctx); err != nil {
			return nil, problem{http.StatusInsufficientStorage, err.Error()}
		}
	}
	cfg, err := s.dockerConfig(req.RegistryUser, req.RegistryToken)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cfg)
	for _, p := range pulls {
		if _, err := s.Engine.Docker.Output(ctx, "--config", cfg, "pull", "--quiet", p.from); err != nil {
			s.Log.Warn("ci pull", "image", p.from, "err", err)
			return nil, problem{http.StatusBadGateway, "the server could not pull " + p.from}
		}
		if _, err := s.Engine.Docker.Output(ctx, "tag", p.from, p.to); err != nil {
			return nil, err
		}
		// Drops only the registry name; the local tag keeps the image.
		if _, err := s.Engine.Docker.Output(ctx, "image", "rm", p.from); err != nil {
			s.Log.Warn("ci untag", "image", p.from, "err", err)
		}
	}
	return out, nil
}

// dockerConfig writes registry credentials to a private folder, so they end
// up in no command line and not in root's Docker config.
func (s *Server) dockerConfig(user, token string) (string, error) {
	dir, err := os.MkdirTemp(s.TempDir, "registry-")
	if err != nil {
		return "", err
	}
	auths := map[string]any{}
	if token != "" {
		auths[registry] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + token))}
	}
	b, err := json.Marshal(map[string]any{"auths": auths})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

type statusResponse struct {
	Status core.DeployStatus `json:"status"`
	Done   bool              `json:"done"`
	Error  string            `json:"error"`
}

func (s *Server) status(r *http.Request, id identity) (any, error) {
	n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	notFound := problem{http.StatusNotFound, "no such deployment"}
	d, err := s.Store.GetDeployment(r.Context(), n)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound
	} else if err != nil {
		return nil, err
	}
	env, err := s.Store.GetEnvironment(r.Context(), d.EnvironmentID)
	if err != nil {
		return nil, err
	}
	p, err := s.Store.GetProject(r.Context(), env.ProjectID)
	if err != nil {
		return nil, err
	}
	if p.RepoID != id.repoID() {
		return nil, notFound
	}
	return statusResponse{d.Status, d.Status.Done(), d.Error}, nil
}
