package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/dotenv"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

var authUserRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type envPatch struct {
	Enabled      *bool   `json:"enabled"`
	Branch       *string `json:"branch"`
	AuthUser     *string `json:"authUser"`
	AuthPassword *string `json:"authPassword"`
}

func (a *API) patchEnv(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	var in envPatch
	if !decode(w, r, &in, true) {
		return
	}
	errs := fieldErrors{}
	next := env
	branchChanged, authChanged := false, false

	if in.Branch != nil {
		if err := validBranch(*in.Branch); err != nil {
			errs.add("branch", "%s", err)
		} else if *in.Branch != env.Branch {
			next.Branch, branchChanged = *in.Branch, true
		}
	}
	if in.AuthUser != nil || in.AuthPassword != nil {
		authChanged = a.applyAuth(&next, in, errs)
	}
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}

	enabling := in.Enabled != nil && *in.Enabled && !env.Enabled
	disabling := in.Enabled != nil && !*in.Enabled && env.Enabled
	if in.Enabled != nil {
		next.Enabled = *in.Enabled
	}

	if disabling {
		a.cancelUnfinished(ctx, []core.Environment{env})
	}
	if next != env {
		if err := a.o.Store.UpdateEnvironment(ctx, next); err != nil {
			a.storeError(w, r, err)
			return
		}
	}
	switch {
	case disabling:
		if err := a.shutDown(ctx, p, env); err != nil {
			a.serverError(w, r, err)
			return
		}
	case enabling && p.BuildMode == core.BuildServer:
		if _, err := a.deploy(ctx, core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerManual}, nil); err != nil {
			a.serverError(w, r, err)
			return
		}
	case authChanged && env.Enabled && env.LiveDeploymentID != 0:
		if err := a.reroute(ctx, env.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
	}
	if branchChanged || enabling || disabling {
		if err := a.touch(ctx, env.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
	}

	fresh, err := a.o.Store.GetEnvironment(ctx, env.ID)
	if err != nil {
		a.storeError(w, r, err)
		return
	}
	v, err := a.envView(ctx, fresh)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// applyAuth changes the password settings of next. It reports whether
// anything changed.
func (a *API) applyAuth(next *core.Environment, in envPatch, errs fieldErrors) bool {
	user := next.AuthUser
	if in.AuthUser != nil {
		user = *in.AuthUser
	}
	if user == "" { // an empty user turns the password off
		changed := next.AuthUser != "" || next.AuthHash != ""
		next.AuthUser, next.AuthHash = "", ""
		return changed
	}
	if !authUserRe.MatchString(user) {
		errs.add("authUser", "use 1-64 letters, digits, dots, dashes or underscores")
	}
	if in.AuthPassword != nil {
		pw := *in.AuthPassword
		if len(pw) < 8 || len(pw) > 72 {
			errs.add("authPassword", "use 8 to 72 bytes")
		} else if len(errs) == 0 {
			hash, err := bcrypt.GenerateFromPassword([]byte(pw), a.o.BcryptCost)
			if err != nil {
				errs.add("authPassword", "could not be hashed")
				return false
			}
			next.AuthHash = string(hash)
		}
	} else if next.AuthHash == "" {
		errs.add("authPassword", "set a password to turn the login on")
	}
	if len(errs) > 0 {
		return false
	}
	changed := user != next.AuthUser || in.AuthPassword != nil
	next.AuthUser = user
	return changed
}

// shutDown stops what runs in an environment and forgets the live version, so
// that enabling it deploys from scratch. Volumes are kept.
func (a *API) shutDown(ctx context.Context, p core.Project, env core.Environment) error {
	err := a.enqueue(ctx, core.TaskRemoveEnv, envLock(env.ID),
		core.TaskRemoveEnvPayload{ProjectSlug: p.Slug, Env: env.Name, DeleteData: false})
	if err != nil {
		return err
	}
	// Queued deployments would otherwise start again after the teardown.
	if err := a.cancelQueued(ctx, env.ID); err != nil {
		return err
	}
	if env.LiveDeploymentID != 0 {
		// Keeps its images, so it stays a rollback target.
		if err := a.o.Store.SetDeploymentStatus(ctx, env.LiveDeploymentID, core.DeployReplaced, ""); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := a.o.Store.SetLive(ctx, env.ID, 0); err != nil {
			return err
		}
	}
	slots, err := a.o.Store.GetSlots(ctx, env.ID)
	if err != nil {
		return err
	}
	for _, s := range slots {
		if s.Active != "" {
			if err := a.o.Store.SetActive(ctx, env.ID, s.ServiceID, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *API) cancelQueued(ctx context.Context, envID int64) error {
	list, err := a.o.Store.ListUnfinishedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		if d.EnvironmentID == envID && d.Status == core.DeployQueued {
			if err := a.o.Store.SetDeploymentStatus(ctx, d.ID, core.DeployCanceled, "canceled: the environment was turned off"); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- values

type varView struct {
	ID        int64  `json:"id"`
	ServiceID int64  `json:"serviceId"`
	Key       string `json:"key"`
	BuildTime bool   `json:"buildTime"`
	Public    bool   `json:"public"`
	// Empty is true when the stored value is the empty string. The list never
	// carries a value, so this is all it can tell about one. Showing a value
	// goes through the worker, see revealVar.
	Empty     bool `json:"empty"`
	UpdatedAt any  `json:"updatedAt"`
}

func (a *API) varList(ctx context.Context, p core.Project, env core.EnvName) ([]varView, error) {
	vars, err := a.o.Store.ListEnvVars(ctx, p.ID, env)
	if err != nil {
		return nil, err
	}
	emptyLen := a.emptySealedLen()
	out := make([]varView, 0, len(vars))
	for _, v := range vars {
		out = append(out, varView{ID: v.ID, ServiceID: v.ServiceID, Key: v.Key, BuildTime: v.BuildTime,
			Public: isPublicKey(v.Key), Empty: emptyLen > 0 && len(v.Ciphertext) == emptyLen, UpdatedAt: v.UpdatedAt})
	}
	return out, nil
}

// emptySealedLen is the size of a sealed empty value, or 0 when it cannot be
// told. The web process can seal but never open values. An age file of an empty
// plaintext has a fixed size for one key, and any longer value is larger, so
// the size alone says whether a value is empty without revealing anything else.
func (a *API) emptySealedLen() int {
	if a.o.Sealer == nil {
		return 0
	}
	ct, err := a.o.Sealer.Seal(nil)
	if err != nil {
		return 0
	}
	return len(ct)
}

func (a *API) listVars(w http.ResponseWriter, r *http.Request) {
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	out, err := a.varList(r.Context(), p, env.Name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type varInput struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	BuildTime *bool  `json:"buildTime"`
}

func (a *API) putVars(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	var in struct {
		ServiceID int64      `json:"serviceId"`
		Dotenv    string     `json:"dotenv"`
		Vars      []varInput `json:"vars"`
	}
	if !decode(w, r, &in, false) {
		return
	}
	errs := fieldErrors{}
	if in.ServiceID != 0 {
		svc, err := a.o.Store.GetService(ctx, in.ServiceID)
		if err != nil || svc.ProjectID != p.ID {
			errs.add("serviceId", "unknown service")
		}
	}
	if len(in.Vars) > maxVarsPerReq {
		errs.add("vars", "at most %d values per request", maxVarsPerReq)
	}
	if in.Dotenv == "" && len(in.Vars) == 0 {
		errs.add("vars", "nothing to save")
	}

	// vars win over dotenv; later entries win over earlier ones.
	merged := map[string]varInput{}
	var order []string
	put := func(v varInput) {
		if _, ok := merged[v.Key]; !ok {
			order = append(order, v.Key)
		}
		merged[v.Key] = v
	}
	pairs, perrs := dotenv.Parse(in.Dotenv)
	for _, e := range perrs {
		errs.add("dotenv", "line %d: %s", e.Line, e.Msg)
	}
	for _, pr := range pairs {
		put(varInput{Key: pr.Key, Value: pr.Value})
	}
	for i, v := range in.Vars {
		ok := true
		if err := core.ValidEnvKey(v.Key); err != nil {
			errs.add(indexKey("vars", i, "key"), "%s", err)
			ok = false
		}
		if err := validValue(v.Value); err != nil {
			errs.add(indexKey("vars", i, "value"), "%s", err)
			ok = false
		}
		if ok {
			put(v)
		}
	}
	if len(merged) > maxVarsPerReq {
		errs.add("vars", "at most %d values per request", maxVarsPerReq)
	}
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}

	existing, err := a.o.Store.ListEnvVars(ctx, p.ID, env.Name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	known := map[string]core.EnvVar{}
	for _, v := range existing {
		if v.ServiceID == in.ServiceID {
			known[v.Key] = v
		}
	}
	save := make([]core.EnvVar, 0, len(order))
	for _, key := range order {
		v := merged[key]
		sealed, err := a.o.Sealer.Seal([]byte(v.Value))
		if err != nil {
			a.serverError(w, r, err)
			return
		}
		build := isPublicKey(key)
		if old, ok := known[key]; ok {
			build = old.BuildTime // replacing a value keeps its setting
		}
		if v.BuildTime != nil {
			build = *v.BuildTime
		}
		save = append(save, core.EnvVar{ProjectID: p.ID, Env: env.Name, ServiceID: in.ServiceID,
			Key: key, Ciphertext: sealed, BuildTime: build})
	}
	if err := a.o.Store.UpsertEnvVars(ctx, save); err != nil {
		a.serverError(w, r, err)
		return
	}
	if err := a.touch(ctx, env.ID); err != nil {
		a.serverError(w, r, err)
		return
	}
	out, err := a.varList(ctx, p, env.Name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func indexKey(list string, i int, field string) string {
	return list + "[" + strconv.Itoa(i) + "]." + field
}

func (a *API) deleteVar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	vars, err := a.o.Store.ListEnvVars(ctx, p.ID, env.Name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	for _, v := range vars {
		if v.ID != id {
			continue
		}
		if err := a.o.Store.DeleteEnvVar(ctx, p.ID, env.Name, v.ServiceID, v.Key); err != nil {
			a.storeError(w, r, err)
			return
		}
		if err := a.touch(ctx, env.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
		noContent(w, http.StatusNoContent)
		return
	}
	notFound(w)
}

// ---------------------------------------------------------------- routes

func (a *API) createRoute(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	var in struct {
		ServiceID int64  `json:"serviceId"`
		Host      string `json:"host"`
		Path      string `json:"path"`
	}
	if !decode(w, r, &in, false) {
		return
	}
	errs := fieldErrors{}
	host := strings.ToLower(strings.TrimSpace(in.Host))
	if err := core.ValidHost(host); err != nil {
		errs.add("host", "%s", err)
	}
	if err := core.ValidRoutePath(in.Path); err != nil {
		errs.add("path", "%s", err)
	}
	svc, err := a.o.Store.GetService(ctx, in.ServiceID)
	if err != nil || svc.ProjectID != p.ID || svc.Type != core.ServiceWeb {
		errs.add("serviceId", "choose a web service of this project")
	}
	if len(errs) > 0 {
		writeFields(w, http.StatusUnprocessableEntity, "some fields need attention", errs)
		return
	}
	msg, status, err := a.checkCustomHost(ctx, host, env.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if msg != "" {
		writeFields(w, status, msg, fieldErrors{"host": msg})
		return
	}
	route, err := a.o.Store.CreateRoute(ctx, core.Route{EnvironmentID: env.ID, ServiceID: svc.ID, Host: host, Path: in.Path, Custom: true})
	if errors.Is(err, store.ErrConflict) {
		writeFields(w, http.StatusConflict, "already used", fieldErrors{"host": "this host and path are already used"})
		return
	}
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if env.Enabled && env.LiveDeploymentID != 0 {
		if err := a.reroute(ctx, env.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, route)
}

// checkCustomHost applies the rules for hosts typed by the user. It returns a
// message and status, or "" when the host is fine.
func (a *API) checkCustomHost(ctx context.Context, host string, envID int64) (string, int, error) {
	if host == a.o.DashboardHost {
		return "this is the dashboard's own address", http.StatusUnprocessableEntity, nil
	}
	used, err := a.hostsInUse(ctx)
	if err != nil {
		return "", 0, err
	}
	for _, u := range used[host] {
		if u.envID != envID {
			return "already used by project " + u.project, http.StatusConflict, nil
		}
	}
	suffix := "." + a.o.BaseDomain
	if strings.HasSuffix(host, suffix) {
		label := strings.TrimSuffix(host, suffix)
		if strings.Contains(label, ".") {
			return "only one level below " + a.o.BaseDomain + " is allowed, for example name" + suffix, http.StatusUnprocessableEntity, nil
		}
	}
	return "", 0, nil
}

func (a *API) deleteRoute(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	routes, err := a.o.Store.ListRoutes(ctx, env.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	found := false
	for _, rt := range routes {
		found = found || rt.ID == id
	}
	if !found {
		notFound(w)
		return
	}
	if err := a.o.Store.DeleteRoute(ctx, id); err != nil {
		a.storeError(w, r, err)
		return
	}
	if env.Enabled && env.LiveDeploymentID != 0 {
		if err := a.reroute(ctx, env.ID); err != nil {
			a.serverError(w, r, err)
			return
		}
	}
	noContent(w, http.StatusNoContent)
}

// revealVar shows one stored value. It is a POST so nothing caches or
// prefetches it. Whoever may edit a value may see it, since they could replace
// it anyway. The request is logged with the name, never the value.
func (a *API) revealVar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, env, ok := a.projectEnv(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		notFound(w)
		return
	}
	vars, err := a.o.Store.ListEnvVars(ctx, p.ID, env.Name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	for _, v := range vars {
		if v.ID != id {
			continue
		}
		value, err := a.o.Worker.OpenValue(ctx, v.ID)
		if err != nil {
			a.log.Warn("reveal value", "project", p.Slug, "env", env.Name, "key", v.Key, "err", err)
			writeError(w, http.StatusBadGateway, "The value could not be read. Is the Shiplet worker running?")
			return
		}
		who := "unknown"
		if me, ok := core.PrincipalFrom(ctx); ok {
			who = me.Username
		}
		a.log.Info("value revealed", "project", p.Slug, "env", env.Name, "key", v.Key, "by", who)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"value": value})
		return
	}
	notFound(w)
}
