package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// perm says who may call a route. The login middleware has already put the
// Principal in the request context; the guard checks it against the class.
type perm int

const (
	// permAny is for every logged-in user. The handler filters what it shows.
	permAny perm = iota
	// permAdmin is for the owner and admins.
	permAdmin
	// permProject is for users who may use the project named by {slug}.
	permProject
	// permDeployment is for users who may use the project of deployment {id}.
	permDeployment
	// permJobRun is for users who may use the project of job run {id}.
	permJobRun
)

// guard runs next only when the caller is allowed by class. Whoever may not
// use a project gets the same 404 as for a project that does not exist, so a
// scoped developer cannot find out which projects exist.
func (a *API) guard(class perm, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := core.PrincipalFrom(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "log in first")
			return
		}
		switch {
		case class == permAny:
		case class == permAdmin:
			if !p.CanAdmin() {
				writeError(w, http.StatusForbidden, "admins only")
				return
			}
		case p.SeesAllProjects():
			// Nothing to check. A missing project is the handler's 404.
		default:
			projectID, err := a.projectIDOf(r, class)
			if err == nil && p.CanProject(projectID) {
				break
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				a.serverError(w, r, err)
				return
			}
			notFound(w)
			return
		}
		next(w, r)
	}
}

// projectIDOf finds the project a project-scoped request is about. It returns
// store.ErrNotFound when the path names nothing that exists.
func (a *API) projectIDOf(r *http.Request, class perm) (int64, error) {
	ctx := r.Context()
	switch class {
	case permProject:
		slug := r.PathValue("slug")
		if core.ValidSlug(slug) != nil {
			return 0, store.ErrNotFound
		}
		p, err := a.o.Store.GetProjectBySlug(ctx, slug)
		return p.ID, err
	case permDeployment:
		id, ok := pathID(r, "id")
		if !ok {
			return 0, store.ErrNotFound
		}
		d, err := a.o.Store.GetDeployment(ctx, id)
		if err != nil {
			return 0, err
		}
		return a.projectIDOfEnv(ctx, d.EnvironmentID)
	case permJobRun:
		id, ok := pathID(r, "id")
		if !ok {
			return 0, store.ErrNotFound
		}
		// The store has no single job run getter, and the run's environment
		// is all that is needed.
		var envID int64
		err := a.o.Store.DB().QueryRowContext(ctx, "SELECT environment_id FROM job_runs WHERE id = ?", id).Scan(&envID)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, store.ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		return a.projectIDOfEnv(ctx, envID)
	}
	return 0, errors.New("access: unknown permission class")
}

func (a *API) projectIDOfEnv(ctx context.Context, envID int64) (int64, error) {
	env, err := a.o.Store.GetEnvironment(ctx, envID)
	return env.ProjectID, err
}

// visibleProjects returns the projects p may see.
func (a *API) visibleProjects(ctx context.Context, p core.Principal) ([]core.Project, error) {
	all, err := a.o.Store.ListProjects(ctx)
	if err != nil || p.SeesAllProjects() {
		return all, err
	}
	var out []core.Project
	for _, pr := range all {
		if p.CanProject(pr.ID) {
			out = append(out, pr)
		}
	}
	return out, nil
}

// visibleServices keeps the running services of the projects p may see.
func (a *API) visibleServices(ctx context.Context, p core.Principal, all []worker.ServiceStatus) ([]worker.ServiceStatus, error) {
	if p.SeesAllProjects() {
		return all, nil
	}
	projects, err := a.visibleProjects(ctx, p)
	if err != nil {
		return nil, err
	}
	slugs := make(map[string]bool, len(projects))
	for _, pr := range projects {
		slugs[pr.Slug] = true
	}
	out := []worker.ServiceStatus{}
	for _, s := range all {
		if slugs[s.Project] {
			out = append(out, s)
		}
	}
	return out, nil
}

// triggeredBy is the username to record on a deployment started by this
// request, or "".
func triggeredBy(ctx context.Context) string {
	p, _ := core.PrincipalFrom(ctx)
	return p.Username
}
