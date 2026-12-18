package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// project loads the project of the request, or answers 404.
func (a *API) project(w http.ResponseWriter, r *http.Request) (core.Project, bool) {
	slug := r.PathValue("slug")
	if core.ValidSlug(slug) != nil {
		notFound(w)
		return core.Project{}, false
	}
	p, err := a.o.Store.GetProjectBySlug(r.Context(), slug)
	if err != nil {
		a.storeError(w, r, err)
		return core.Project{}, false
	}
	return p, true
}

// projectEnv loads the project and environment of the request.
func (a *API) projectEnv(w http.ResponseWriter, r *http.Request) (core.Project, core.Environment, bool) {
	p, ok := a.project(w, r)
	if !ok {
		return core.Project{}, core.Environment{}, false
	}
	name, ok := parseEnvName(r.PathValue("env"))
	if !ok {
		notFound(w)
		return core.Project{}, core.Environment{}, false
	}
	env, err := a.o.Store.GetEnvironmentByName(r.Context(), p.ID, name)
	if err != nil {
		a.storeError(w, r, err)
		return core.Project{}, core.Environment{}, false
	}
	return p, env, true
}

// serviceOf loads project, environment and the service named in the path.
func (a *API) serviceOf(w http.ResponseWriter, r *http.Request) (core.Project, core.Environment, core.Service, bool) {
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return p, env, core.Service{}, false
	}
	id, ok := pathID(r, "serviceId")
	if !ok {
		notFound(w)
		return p, env, core.Service{}, false
	}
	svc, err := a.o.Store.GetService(r.Context(), id)
	if err != nil || svc.ProjectID != p.ID {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.serverError(w, r, err)
		} else {
			notFound(w)
		}
		return p, env, svc, false
	}
	return p, env, svc, true
}

func (a *API) listProjects(w http.ResponseWriter, r *http.Request) {
	me, _ := core.PrincipalFrom(r.Context())
	projects, err := a.visibleProjects(r.Context(), me)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	out := make([]projectView, 0, len(projects))
	for _, p := range projects {
		v, err := a.projectView(r.Context(), p)
		if err != nil {
			a.serverError(w, r, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) getProject(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	a.writeProject(w, r, http.StatusOK, p)
}

func (a *API) writeProject(w http.ResponseWriter, r *http.Request, status int, p core.Project) {
	v, err := a.projectView(r.Context(), p)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, status, v)
}

// ---------------------------------------------------------------- create

type createVar struct {
	Service string `json:"service"`
	Key     string `json:"key"`
	Value   string `json:"value"`
	// Sealed replaces Value for a value the scan of a .env file already
	// sealed (base64). The value is never in clear on its way here.
	Sealed string `json:"sealed"`
	// Env is "prod" (the default) or "dev".
	Env       string `json:"env"`
	BuildTime *bool  `json:"buildTime"`

	env        core.EnvName // set by checkCreateVars
	ciphertext []byte       // set by checkCreateVars for a Sealed value
}

type projectCreate struct {
	RepoID      int64          `json:"repoId"`
	Slug        string         `json:"slug"`
	Branch      string         `json:"branch"`
	BuildMode   string         `json:"buildMode"`
	ComposeFile string         `json:"composeFile"`
	Services    []serviceInput `json:"services"`
	MainService string         `json:"mainService"`
	Vars        []createVar    `json:"vars"`
	Deploy      *bool          `json:"deploy"`
}

func parseBuildMode(s string) (core.BuildMode, bool) {
	switch core.BuildMode(s) {
	case core.BuildServer, core.BuildActions:
		return core.BuildMode(s), true
	}
	return "", false
}

func (a *API) createProject(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in projectCreate
	if !decode(w, r, &in, false) {
		return
	}
	errs := fieldErrors{}

	repo, err := a.o.Store.GetRepo(ctx, in.RepoID)
	if errors.Is(err, store.ErrNotFound) {
		errs.add("repoId", "unknown repository")
	} else if err != nil {
		a.serverError(w, r, err)
		return
	}
	if err := core.ValidSlug(in.Slug); err != nil {
		errs.add("slug", "%s", err)
	}
	branch := in.Branch
	if branch == "" {
		branch = repo.DefaultBranch
	} else if err := validBranch(branch); err != nil {
		errs.add("branch", "%s", err)
	}
	mode, ok := parseBuildMode(in.BuildMode)
	if !ok {
		errs.add("buildMode", "use server or actions")
	}
	if in.ComposeFile != "" {
		if err := core.ValidRepoPath(in.ComposeFile); err != nil {
			errs.add("composeFile", "%s", err)
		}
	}

	services := make([]core.Service, 0, len(in.Services))
	names := map[string]int{}
	switch {
	case len(in.Services) == 0:
		errs.add("services", "add at least one service")
	case len(in.Services) > maxServices:
		errs.add("services", "at most %d services", maxServices)
	default:
		for i, si := range in.Services {
			services = append(services, si.validate(fmt.Sprintf("services[%d].", i), errs))
			if _, dup := names[si.Name]; dup {
				errs.add(fmt.Sprintf("services[%d].name", i), "already used by another service")
			}
			names[si.Name] = i
		}
	}

	main := in.MainService
	if main == "" {
		main = core.MainService(services)
	} else if i, ok := names[main]; !ok || services[i].Type != core.ServiceWeb {
		errs.add("mainService", "must be the name of a web service")
	}

	vars, varErrs := a.checkCreateVars(in.Vars, names)
	for k, v := range varErrs {
		errs.add(k, "%s", v)
	}

	hosts := a.defaultHosts(in.Slug, main, services, errs)
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}

	conflicts, err := a.hostConflicts(ctx, hosts, in.Slug, services)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if _, err := a.o.Store.GetProjectBySlug(ctx, in.Slug); err == nil {
		conflicts.add("slug", "already used")
	} else if !errors.Is(err, store.ErrNotFound) {
		a.serverError(w, r, err)
		return
	}
	if len(conflicts) > 0 {
		writeFields(w, http.StatusConflict, "name or domain already in use", conflicts)
		return
	}

	np := store.NewProject{
		Slug: in.Slug, RepoID: repo.ID, RepoFullName: repo.FullName, DefaultBranch: branch,
		BuildMode: mode, ComposeFile: in.ComposeFile, Services: services,
	}
	// A developer limited to assigned projects gets the one they import.
	if me, ok := core.PrincipalFrom(ctx); ok && !me.SeesAllProjects() {
		np.GrantUserID = me.UserID
	}
	for _, h := range hosts {
		np.Routes = append(np.Routes, store.NewRoute{Env: h.env, Service: h.service, Host: h.host})
	}
	for _, v := range vars {
		sealed := v.ciphertext
		if sealed == nil {
			var err error
			if sealed, err = a.o.Sealer.Seal([]byte(v.Value)); err != nil {
				a.serverError(w, r, fmt.Errorf("seal value: %w", err))
				return
			}
		}
		np.EnvVars = append(np.EnvVars, store.NewEnvVar{
			Env: v.env, Service: v.Service, Key: v.Key, Ciphertext: sealed, BuildTime: v.buildTime(),
		})
	}
	p, err := a.o.Store.CreateProject(ctx, np)
	if errors.Is(err, store.ErrConflict) {
		writeFields(w, http.StatusConflict, "name or domain already in use", fieldErrors{"slug": "already used"})
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	if (in.Deploy == nil || *in.Deploy) && mode == core.BuildServer {
		// The project exists now, so a failure here must not turn the answer
		// into an error: the user could only retry into a 409. The prod
		// environment shows no deployment and Deploy works from there.
		if err := a.deployBranchHead(ctx, p, core.TriggerManual); err != nil {
			a.log.Error("first deployment not queued", "project", p.Slug, "err", err)
		}
	}
	a.writeProject(w, r, http.StatusCreated, p)
}

func (v createVar) buildTime() bool {
	if v.BuildTime != nil {
		return *v.BuildTime
	}
	return isPublicKey(v.Key)
}

// checkCreateVars validates the initial values. A repeated key keeps its last
// value.
func (a *API) checkCreateVars(in []createVar, services map[string]int) ([]createVar, map[string]string) {
	errs := map[string]string{}
	if len(in) > maxVarsPerReq {
		errs["vars"] = fmt.Sprintf("at most %d values", maxVarsPerReq)
		return nil, errs
	}
	var out []createVar
	at := map[[3]string]int{}
	for i, v := range in {
		key := fmt.Sprintf("vars[%d].", i)
		ok := true
		if err := core.ValidEnvKey(v.Key); err != nil {
			errs[key+"key"], ok = err.Error(), false
		}
		switch v.Env {
		case "", string(core.EnvProd):
			v.env = core.EnvProd
		case string(core.EnvDev):
			v.env = core.EnvDev
		default:
			errs[key+"env"], ok = "use prod or dev", false
		}
		if v.Sealed != "" {
			ct, err := decodeSealed(v.Sealed)
			switch {
			case v.Value != "":
				errs[key+"sealed"], ok = "send a value or a sealed value, not both", false
			case err != nil:
				errs[key+"sealed"], ok = err.Error(), false
			default:
				v.ciphertext = ct
			}
		} else if err := validValue(v.Value); err != nil {
			errs[key+"value"], ok = err.Error(), false
		}
		if _, known := services[v.Service]; v.Service != "" && !known {
			errs[key+"service"], ok = "unknown service", false
		}
		if !ok {
			continue
		}
		id := [3]string{string(v.env), v.Service, v.Key}
		if j, dup := at[id]; dup {
			out[j] = v
			continue
		}
		at[id] = len(out)
		out = append(out, v)
	}
	return out, errs
}

// ageHeader starts every value sealed by the secrets package.
const ageHeader = "age-encryption.org/v1\n"

// decodeSealed reads a sealed value from a scan. It cannot tell whether the
// value is sealed for this server (only the worker can open it), but it
// refuses anything that is not an age file or is too large.
func decodeSealed(s string) ([]byte, error) {
	ct, err := base64.StdEncoding.DecodeString(s)
	if err != nil || !strings.HasPrefix(string(ct), ageHeader) {
		return nil, errors.New("not a sealed value")
	}
	if len(ct) > maxValueBytes+1024 {
		return nil, errors.New("value is larger than 64 KB")
	}
	return ct, nil
}

type plannedHost struct {
	env     core.EnvName
	service string
	host    string
	main    bool
}

// defaultHosts lists the automatic route of every web service in both
// environments and checks that each one is a valid host name.
func (a *API) defaultHosts(slug, main string, services []core.Service, errs fieldErrors) []plannedHost {
	if core.ValidSlug(slug) != nil {
		return nil
	}
	var out []plannedHost
	for i, s := range services {
		if s.Type != core.ServiceWeb || core.ValidServiceName(s.Name) != nil {
			continue
		}
		for _, env := range []core.EnvName{core.EnvProd, core.EnvDev} {
			h := core.DefaultHost(slug, env, s.Name, s.Name == main, a.o.BaseDomain)
			if err := core.ValidHost(h); err != nil {
				key := fmt.Sprintf("services[%d].name", i)
				if s.Name == main {
					key = "slug"
				}
				errs.add(key, "the domain %s is not valid: the name is too long", h)
				continue
			}
			out = append(out, plannedHost{env: env, service: s.Name, host: h, main: s.Name == main})
		}
	}
	return out
}

// hostConflicts reports planned hosts that are the dashboard or already
// routed. The field is the slug for the main service, else the service name.
func (a *API) hostConflicts(ctx context.Context, hosts []plannedHost, slug string, services []core.Service) (fieldErrors, error) {
	used, err := a.hostsInUse(ctx)
	if err != nil {
		return nil, err
	}
	out := fieldErrors{}
	index := map[string]int{}
	for i, s := range services {
		index[s.Name] = i
	}
	for _, h := range hosts {
		key := fmt.Sprintf("services[%d].name", index[h.service])
		if h.main {
			key = "slug"
		}
		switch {
		case h.host == a.o.DashboardHost:
			out.add(key, "%s is the dashboard's own address", h.host)
		case len(used[h.host]) > 0:
			out.add(key, "%s is already used by project %s", h.host, used[h.host][0].project)
		}
	}
	return out, nil
}

type hostUse struct {
	envID   int64
	project string
}

// hostsInUse maps every routed host to its users. It reads every project, so
// it is for rare calls such as import and adding a route.
func (a *API) hostsInUse(ctx context.Context) (map[string][]hostUse, error) {
	projects, err := a.o.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]hostUse{}
	for _, p := range projects {
		envs, err := a.o.Store.ListEnvironments(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			routes, err := a.o.Store.ListRoutes(ctx, e.ID)
			if err != nil {
				return nil, err
			}
			for _, rt := range routes {
				out[rt.Host] = append(out[rt.Host], hostUse{envID: e.ID, project: p.Slug})
			}
		}
	}
	return out, nil
}

// deployBranchHead queues a deployment of the prod branch head.
func (a *API) deployBranchHead(ctx context.Context, p core.Project, trigger core.Trigger) error {
	env, err := a.o.Store.GetEnvironmentByName(ctx, p.ID, core.EnvProd)
	if err != nil {
		return err
	}
	_, err = a.deploy(ctx, core.Deployment{EnvironmentID: env.ID, Trigger: trigger}, nil)
	return err
}

// ---------------------------------------------------------------- patch, delete

func (a *API) patchProject(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var in struct {
		BuildMode *string `json:"buildMode"`
		// ComposeFile switches where the services come from: a repo-relative
		// Compose file, or "" for the services Shiplet keeps itself.
		ComposeFile *string `json:"composeFile"`
	}
	if !decode(w, r, &in, true) {
		return
	}
	changed := false
	if in.BuildMode != nil {
		mode, ok := parseBuildMode(*in.BuildMode)
		if !ok {
			writeFields(w, http.StatusUnprocessableEntity, "invalid input", fieldErrors{"buildMode": "use server or actions"})
			return
		}
		if mode != p.BuildMode {
			p.BuildMode = mode
			changed = true
		}
	}
	if in.ComposeFile != nil {
		file := strings.TrimSpace(*in.ComposeFile)
		if file != "" {
			if err := core.ValidRepoPath(file); err != nil {
				writeFields(w, http.StatusUnprocessableEntity, "invalid input", fieldErrors{"composeFile": err.Error()})
				return
			}
		}
		if file != p.ComposeFile {
			p.ComposeFile = file
			changed = true
		}
	}
	if changed {
		// Nothing runs differently until the next deploy, which reads these.
		if err := a.o.Store.UpdateProject(r.Context(), p); err != nil {
			a.storeError(w, r, err)
			return
		}
		if err := a.touchProject(r.Context(), p.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
	}
	a.writeProject(w, r, http.StatusOK, p)
}

func (a *API) deleteProject(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var in struct {
		Confirm    string `json:"confirm"`
		DeleteData bool   `json:"deleteData"`
	}
	if !decode(w, r, &in, true) {
		return
	}
	if in.Confirm != p.Slug {
		writeFields(w, http.StatusUnprocessableEntity, "type the project name to confirm", fieldErrors{"confirm": "must equal " + p.Slug})
		return
	}
	envs, err := a.o.Store.ListEnvironments(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.cancelUnfinished(ctx, envs)
	// Queue the teardown first: the rows hold the only copy of what to remove.
	for _, e := range envs {
		err := a.enqueue(ctx, core.TaskRemoveEnv, envLock(e.ID),
			core.TaskRemoveEnvPayload{ProjectSlug: p.Slug, Env: e.Name, DeleteData: in.DeleteData})
		if err != nil {
			a.serverError(w, r, err)
			return
		}
	}
	if err := a.o.Store.DeleteProject(ctx, p.ID); err != nil {
		a.storeError(w, r, err)
		return
	}
	for _, e := range envs {
		if err := a.o.Store.DeleteSetting(ctx, changedKey(e.ID)); err != nil {
			a.log.Warn("delete change marker", "env", e.ID, "err", err)
		}
	}
	noContent(w, http.StatusAccepted)
}

// cancelUnfinished stops deployments of these environments that are queued or
// running. It is best effort: the teardown task runs after them anyway.
func (a *API) cancelUnfinished(ctx context.Context, envs []core.Environment) {
	inEnv := map[int64]bool{}
	for _, e := range envs {
		inEnv[e.ID] = true
	}
	list, err := a.o.Store.ListUnfinishedDeployments(ctx)
	if err != nil {
		a.log.Warn("list unfinished deployments", "err", err)
		return
	}
	for _, d := range list {
		if !inEnv[d.EnvironmentID] {
			continue
		}
		if ok, err := a.o.Worker.Cancel(ctx, d.ID); err == nil && ok {
			continue
		}
		if d.Status == core.DeployQueued {
			if err := a.o.Store.SetDeploymentStatus(ctx, d.ID, core.DeployCanceled, "canceled"); err != nil {
				a.log.Warn("cancel queued deployment", "id", d.ID, "err", err)
			}
		}
	}
}

// ---------------------------------------------------------------- services

func (a *API) createService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var in serviceInput
	if !decode(w, r, &in, false) {
		return
	}
	errs := fieldErrors{}
	svc := in.validate("", errs)
	existing, err := a.o.Store.ListServices(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	hasWeb := false
	for _, s := range existing {
		hasWeb = hasWeb || s.Type == core.ServiceWeb
		if s.Name == svc.Name {
			writeFields(w, http.StatusConflict, "name already in use", fieldErrors{"name": "already used by another service"})
			return
		}
	}
	if len(existing) >= maxServices {
		errs.add("name", "a project can have at most %d services", maxServices)
	}
	envs, err := a.o.Store.ListEnvironments(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	var hosts []plannedHost
	if svc.Type == core.ServiceWeb {
		hosts = a.serviceHosts(p, svc.Name, !hasWeb, envs, errs)
	}
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}
	if len(hosts) > 0 {
		conflicts, err := a.hostConflicts(ctx, hosts, p.Slug, []core.Service{svc})
		if err != nil {
			a.serverError(w, r, err)
			return
		}
		if len(conflicts) > 0 {
			writeFields(w, http.StatusConflict, "domain already in use", rekey(conflicts, "name"))
			return
		}
	}
	created, err := a.o.Store.CreateService(ctx, p.ID, svc)
	if errors.Is(err, store.ErrConflict) {
		writeFields(w, http.StatusConflict, "name already in use", fieldErrors{"name": "already used by another service"})
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if err := a.addDefaultRoutes(ctx, created, hosts, envs); err != nil {
		if errors.Is(err, store.ErrConflict) {
			_ = a.o.Store.DeleteService(ctx, created.ID)
			writeFields(w, http.StatusConflict, "domain already in use", fieldErrors{"name": "its domain is already used"})
			return
		}
		a.serverError(w, r, err)
		return
	}
	if err := a.touchProject(ctx, p.ID); err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// rekey moves every message to one field.
func rekey(f fieldErrors, key string) fieldErrors {
	out := fieldErrors{}
	for _, v := range f {
		out.add(key, "%s", v)
	}
	return out
}

func (a *API) serviceHosts(p core.Project, name string, main bool, envs []core.Environment, errs fieldErrors) []plannedHost {
	var out []plannedHost
	for _, e := range envs {
		h := core.DefaultHost(p.Slug, e.Name, name, main, a.o.BaseDomain)
		if err := core.ValidHost(h); err != nil {
			errs.add("name", "the domain %s is not valid: the name is too long", h)
			continue
		}
		out = append(out, plannedHost{env: e.Name, service: name, host: h, main: main})
	}
	return out
}

func (a *API) addDefaultRoutes(ctx context.Context, svc core.Service, hosts []plannedHost, envs []core.Environment) error {
	byName := map[core.EnvName]int64{}
	for _, e := range envs {
		byName[e.Name] = e.ID
	}
	for _, h := range hosts {
		_, err := a.o.Store.CreateRoute(ctx, core.Route{EnvironmentID: byName[h.env], ServiceID: svc.ID, Host: h.host})
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *API) updateService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r, "serviceId")
	if !ok {
		notFound(w)
		return
	}
	old, err := a.o.Store.GetService(ctx, id)
	if err != nil || old.ProjectID != p.ID {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.serverError(w, r, err)
		} else {
			notFound(w)
		}
		return
	}
	var in serviceInput
	if !decode(w, r, &in, false) {
		return
	}
	errs := fieldErrors{}
	svc := in.validate("", errs)
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}
	svc.ID, svc.ProjectID = old.ID, old.ProjectID

	envs, err := a.o.Store.ListEnvironments(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	var hosts []plannedHost
	if svc.Type == core.ServiceWeb {
		if hosts, err = a.missingRoutes(ctx, p, svc, envs, errs); err != nil {
			a.serverError(w, r, err)
			return
		}
		if len(errs) > 0 {
			writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
			return
		}
	}
	updated, err := a.o.Store.UpdateService(ctx, svc)
	if errors.Is(err, store.ErrConflict) {
		writeFields(w, http.StatusConflict, "name already in use", fieldErrors{"name": "already used by another service"})
		return
	}
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	if err := a.addDefaultRoutes(ctx, updated, hosts, envs); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeFields(w, http.StatusConflict, "domain already in use", fieldErrors{"name": "its domain is already used"})
			return
		}
		a.serverError(w, r, err)
		return
	}
	if err := a.touchProject(ctx, p.ID); err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// missingRoutes returns the default routes a service needs when it becomes a
// web service: one per environment in which it has no route yet.
func (a *API) missingRoutes(ctx context.Context, p core.Project, svc core.Service, envs []core.Environment, errs fieldErrors) ([]plannedHost, error) {
	services, err := a.o.Store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	hasOtherWeb := false
	for _, s := range services {
		hasOtherWeb = hasOtherWeb || (s.ID != svc.ID && s.Type == core.ServiceWeb)
	}
	var missing []core.Environment
	for _, e := range envs {
		routes, err := a.o.Store.ListRoutes(ctx, e.ID)
		if err != nil {
			return nil, err
		}
		has := false
		for _, rt := range routes {
			has = has || rt.ServiceID == svc.ID
		}
		if !has {
			missing = append(missing, e)
		}
	}
	hosts := a.serviceHosts(p, svc.Name, !hasOtherWeb, missing, errs)
	if len(errs) > 0 || len(hosts) == 0 {
		return nil, nil
	}
	conflicts, err := a.hostConflicts(ctx, hosts, p.Slug, []core.Service{svc})
	if err != nil {
		return nil, err
	}
	for _, msg := range conflicts {
		errs.add("name", "%s", msg)
	}
	return hosts, nil
}

func (a *API) deleteService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r, "serviceId")
	if !ok {
		notFound(w)
		return
	}
	services, err := a.o.Store.ListServices(ctx, p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	found := false
	for _, s := range services {
		found = found || s.ID == id
	}
	switch {
	case !found:
		notFound(w)
		return
	case len(services) == 1:
		writeError(w, http.StatusConflict, "a project needs at least one service, delete the project instead")
		return
	}
	if err := a.o.Store.DeleteService(ctx, id); err != nil {
		a.storeError(w, r, err)
		return
	}
	if err := a.touchProject(ctx, p.ID); err != nil {
		a.serverError(w, r, err)
		return
	}
	noContent(w, http.StatusNoContent)
}

// ---------------------------------------------------------------- workflow

func (a *API) getWorkflow(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	if a.o.WorkflowFile == nil {
		notFound(w)
		return
	}
	if p.BuildMode != core.BuildActions {
		writeError(w, http.StatusConflict, "this project builds on the server, switch it to GitHub Actions first")
		return
	}
	services, err := a.o.Store.ListServices(r.Context(), p.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	path, content, commitURL, runsURL, err := a.o.WorkflowFile(r.Context(), p, services)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": path, "content": content, "commitUrl": commitURL, "runsUrl": runsURL})
}
