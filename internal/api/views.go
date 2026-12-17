package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
)

type deploymentView struct {
	core.Deployment
	CanRollback bool `json:"canRollback"`
}

type envView struct {
	ID               int64           `json:"id"`
	Name             core.EnvName    `json:"name"`
	Branch           string          `json:"branch"`
	Enabled          bool            `json:"enabled"`
	AuthUser         string          `json:"authUser"`
	LiveDeploymentID int64           `json:"liveDeploymentId"`
	Live             *deploymentView `json:"live,omitempty"`
	Latest           *deploymentView `json:"latest,omitempty"`
	Routes           []core.Route    `json:"routes"`
	PendingChanges   bool            `json:"pendingChanges"`
}

type projectView struct {
	core.Project
	Services []core.Service `json:"services"`
	Envs     []envView      `json:"envs"`
}

// rollbacks answers canRollback for the deployments of one environment with
// two queries in total, however many deployments are asked about. The queries
// run on first use, and not at all when no deployment can be rolled back to.
type rollbacks struct {
	a      *API
	env    core.Environment
	loaded bool
	keep   map[string]bool
	images map[int64][]string
	err    error
}

func (a *API) rollbacks(env core.Environment) *rollbacks { return &rollbacks{a: a, env: env} }

// can reports whether the deployment is a rollback target: it succeeded, is
// not the live one, and every image it used is still kept on the server.
func (r *rollbacks) can(ctx context.Context, d core.Deployment) bool {
	candidate := d.Status == core.DeployReplaced || (d.Status == core.DeployLive && d.ID != r.env.LiveDeploymentID)
	if !candidate {
		return false
	}
	if !r.loaded {
		r.loaded = true
		keep, err := r.a.o.Store.ImagesToKeep(ctx, r.env.ID, rollout.KeepImages)
		if err != nil {
			r.err = err
			return false
		}
		r.keep = map[string]bool{}
		for _, k := range keep {
			r.keep[k] = true
		}
		r.images, r.err = r.a.envImages(ctx, r.env.ID)
	}
	if r.err != nil {
		return false
	}
	for _, img := range r.images[d.ID] {
		if !r.keep[img] {
			return false
		}
	}
	return true
}

// envImages returns the images of every deployment of an environment.
func (a *API) envImages(ctx context.Context, envID int64) (map[int64][]string, error) {
	rows, err := a.o.Store.DB().QueryContext(ctx, `SELECT di.deployment_id, di.image FROM deployment_images di
		JOIN deployments d ON d.id = di.deployment_id WHERE d.environment_id = ?`, envID)
	if err != nil {
		return nil, fmt.Errorf("list images of environment %d: %w", envID, err)
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var img string
		if err := rows.Scan(&id, &img); err != nil {
			return nil, err
		}
		out[id] = append(out[id], img)
	}
	return out, rows.Err()
}

func (a *API) deploymentView(ctx context.Context, d core.Deployment) (deploymentView, error) {
	env, err := a.o.Store.GetEnvironment(ctx, d.EnvironmentID)
	if err != nil {
		return deploymentView{}, err
	}
	d.ComposeSealed, d.ComposeMasked = nil, ""
	return deploymentView{Deployment: d, CanRollback: a.rollbacks(env).can(ctx, d)}, nil
}

func (a *API) envView(ctx context.Context, env core.Environment) (envView, error) {
	routes, err := a.o.Store.ListRoutes(ctx, env.ID)
	if err != nil {
		return envView{}, err
	}
	v := envView{
		ID: env.ID, Name: env.Name, Branch: env.Branch, Enabled: env.Enabled, AuthUser: env.AuthUser,
		LiveDeploymentID: env.LiveDeploymentID, Routes: nonNil(routes),
	}
	rb := a.rollbacks(env)
	latest, err := a.o.Store.ListDeployments(ctx, env.ID, 0, 1)
	if err != nil {
		return envView{}, err
	}
	var live *core.Deployment
	if len(latest) > 0 {
		d := latest[0]
		v.Latest = &deploymentView{Deployment: d, CanRollback: rb.can(ctx, d)}
		if d.ID == env.LiveDeploymentID {
			live = &d
		}
	}
	if live == nil && env.LiveDeploymentID != 0 {
		d, err := a.o.Store.GetDeployment(ctx, env.LiveDeploymentID)
		if err == nil {
			d.ComposeSealed, d.ComposeMasked = nil, ""
			live = &d
		}
	}
	if live != nil {
		v.Live = &deploymentView{Deployment: *live, CanRollback: rb.can(ctx, *live)}
		v.PendingChanges = a.changedAt(ctx, env.ID).After(startedOr(*live))
	}
	return v, nil
}

func startedOr(d core.Deployment) time.Time {
	if d.StartedAt != nil {
		return *d.StartedAt
	}
	return d.CreatedAt
}

func (a *API) projectView(ctx context.Context, p core.Project) (projectView, error) {
	services, err := a.o.Store.ListServices(ctx, p.ID)
	if err != nil {
		return projectView{}, err
	}
	envs, err := a.o.Store.ListEnvironments(ctx, p.ID)
	if err != nil {
		return projectView{}, err
	}
	v := projectView{Project: p, Services: nonNil(services), Envs: make([]envView, 0, len(envs))}
	for _, e := range envs {
		ev, err := a.envView(ctx, e)
		if err != nil {
			return projectView{}, err
		}
		v.Envs = append(v.Envs, ev)
	}
	return v, nil
}
