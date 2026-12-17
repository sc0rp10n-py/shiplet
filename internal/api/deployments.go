package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

func (a *API) listDeployments(w http.ResponseWriter, r *http.Request) {
	_, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	errs := fieldErrors{}
	before, limit := int64(0), 20
	if s := r.URL.Query().Get("before"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			errs.add("before", "must be a deployment id")
		}
		before = n
	}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100 {
			errs.add("limit", "use 1 to 100")
		}
		limit = n
	}
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "invalid query", errs)
		return
	}
	list, err := a.o.Store.ListDeployments(r.Context(), env.ID, before, limit)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	rb := a.rollbacks(env)
	out := make([]deploymentView, 0, len(list))
	for _, d := range list {
		out = append(out, deploymentView{Deployment: d, CanRollback: rb.can(r.Context(), d)})
	}
	if rb.err != nil {
		a.serverError(w, r, rb.err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) createDeployment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	var in struct {
		RollbackTo int64 `json:"rollbackTo"`
	}
	if !decode(w, r, &in, true) {
		return
	}
	if !env.Enabled {
		writeError(w, http.StatusConflict, "this environment is turned off, enable it first")
		return
	}
	var (
		dep core.Deployment
		err error
	)
	if in.RollbackTo != 0 {
		dep, err = a.rollback(ctx, w, env, in.RollbackTo)
	} else {
		dep, err = a.deployHead(ctx, w, p, env)
	}
	if err != nil {
		if !errors.Is(err, errAnswered) {
			a.serverError(w, r, err)
		}
		return
	}
	v, err := a.deploymentView(ctx, dep)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// errAnswered means the response was written already.
var errAnswered = errors.New("answered")

func (a *API) rollback(ctx context.Context, w http.ResponseWriter, env core.Environment, id int64) (core.Deployment, error) {
	target, err := a.o.Store.GetDeployment(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return core.Deployment{}, err
	}
	if err != nil || target.EnvironmentID != env.ID {
		writeFields(w, http.StatusUnprocessableEntity, "unknown deployment", fieldErrors{"rollbackTo": "not a deployment of this environment"})
		return core.Deployment{}, errAnswered
	}
	switch {
	case target.ID == env.LiveDeploymentID:
		writeError(w, http.StatusConflict, "that version is already live")
		return core.Deployment{}, errAnswered
	case !a.rollbacks(env).can(ctx, target):
		writeError(w, http.StatusConflict, "that version can no longer be restored: it never went live, or its images were cleaned up")
		return core.Deployment{}, errAnswered
	}
	dep := core.Deployment{
		EnvironmentID: env.ID, CommitSHA: target.CommitSHA, CommitMessage: target.CommitMessage,
		CommitAuthor: target.CommitAuthor, Trigger: core.TriggerRollback, RollbackOf: target.ID,
	}
	return a.deploy(ctx, dep, nil)
}

// deployHead deploys the branch head. For projects built by GitHub Actions
// there is nothing to build here: it restarts the live version, with its
// images and commit, so that current runtime values apply.
func (a *API) deployHead(ctx context.Context, w http.ResponseWriter, p core.Project, env core.Environment) (core.Deployment, error) {
	dep := core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerManual}
	if p.BuildMode != core.BuildActions {
		return a.deploy(ctx, dep, nil)
	}
	if env.LiveDeploymentID == 0 {
		writeError(w, http.StatusConflict, "nothing is live yet: run the GitHub Actions workflow to build and deploy this environment")
		return core.Deployment{}, errAnswered
	}
	live, err := a.o.Store.GetDeployment(ctx, env.LiveDeploymentID)
	if err != nil {
		return core.Deployment{}, err
	}
	imgs, err := a.o.Store.GetDeploymentImages(ctx, live.ID)
	if err != nil {
		return core.Deployment{}, err
	}
	for i := range imgs {
		imgs[i].Reused = true
	}
	dep.CommitSHA, dep.CommitMessage, dep.CommitAuthor = live.CommitSHA, live.CommitMessage, live.CommitAuthor
	return a.deploy(ctx, dep, imgs)
}

func (a *API) getDeployment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	d, err := a.o.Store.GetDeployment(ctx, id)
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	env, err := a.o.Store.GetEnvironment(ctx, d.EnvironmentID)
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	p, err := a.o.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	services, err := a.o.Store.ListServices(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	names := map[int64]string{}
	for _, s := range services {
		names[s.ID] = s.Name
	}
	imgs, err := a.o.Store.GetDeploymentImages(ctx, id)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	type imageView struct {
		Service string `json:"service"`
		Image   string `json:"image"`
		Reused  bool   `json:"reused"`
	}
	images := make([]imageView, 0, len(imgs))
	for _, im := range imgs {
		name, ok := names[im.ServiceID]
		if !ok {
			name = "(deleted service " + strconv.FormatInt(im.ServiceID, 10) + ")"
		}
		images = append(images, imageView{Service: name, Image: im.Image, Reused: im.Reused})
	}
	masked := d.ComposeMasked
	d.ComposeSealed, d.ComposeMasked = nil, ""
	rb := a.rollbacks(env)
	view := struct {
		deploymentView
		ProjectSlug string       `json:"projectSlug"`
		Env         core.EnvName `json:"env"`
		Images      []imageView  `json:"images"`
		Compose     string       `json:"compose"`
	}{
		deploymentView: deploymentView{Deployment: d, CanRollback: rb.can(ctx, d)},
		ProjectSlug:    p.Slug, Env: env.Name, Images: images, Compose: masked,
	}
	if rb.err != nil {
		a.serverError(w, r, rb.err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *API) cancelDeployment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	d, err := a.o.Store.GetDeployment(ctx, id)
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	if d.Status.Done() {
		writeError(w, http.StatusConflict, "this deployment has already finished")
		return
	}
	stopped, werr := a.o.Worker.Cancel(ctx, id)
	if stopped {
		noContent(w, http.StatusAccepted)
		return
	}
	if d.Status == core.DeployQueued {
		// Not started yet, so no process has to be stopped.
		if err := a.o.Store.SetDeploymentStatus(ctx, id, core.DeployCanceled, "canceled"); err != nil {
			a.storeError(w, r, err)
			return
		}
		noContent(w, http.StatusAccepted)
		return
	}
	if werr != nil {
		a.log.Warn("cancel deployment: worker", "id", id, "err", werr)
		writeError(w, http.StatusServiceUnavailable, "the worker could not be reached, try again")
		return
	}
	writeError(w, http.StatusConflict, "it is too late to cancel: the new version is going live")
}

// ---------------------------------------------------------------- jobs

func (a *API) jobService(w http.ResponseWriter, r *http.Request) (core.Environment, core.Service, bool) {
	_, env, svc, ok := a.serviceOf(w, r)
	if !ok {
		return env, svc, false
	}
	if svc.Type != core.ServiceJob {
		writeError(w, http.StatusConflict, "this service is not a job")
		return env, svc, false
	}
	return env, svc, true
}

func (a *API) listRuns(w http.ResponseWriter, r *http.Request) {
	env, svc, ok := a.jobService(w, r)
	if !ok {
		return
	}
	runs, err := a.o.Store.ListJobRuns(r.Context(), env.ID, svc.ID, 50)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(runs))
}

func (a *API) runJob(w http.ResponseWriter, r *http.Request) {
	env, svc, ok := a.jobService(w, r)
	if !ok {
		return
	}
	if !env.Enabled || env.LiveDeploymentID == 0 {
		writeError(w, http.StatusConflict, "this environment has no live deployment yet")
		return
	}
	err := a.enqueue(r.Context(), core.TaskRunJob, jobLock(env.ID, svc.ID),
		core.TaskRunJobPayload{EnvironmentID: env.ID, ServiceID: svc.ID, Trigger: core.TriggerManual})
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	noContent(w, http.StatusAccepted)
}
