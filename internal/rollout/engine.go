// Package rollout turns a queued deployment into running containers, and
// leaves the previous version serving when anything goes wrong.
package rollout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/build"
	"github.com/sc0rp10n-py/shiplet/internal/compose"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// KeepImages is how many past versions per environment can be rolled back to.
const KeepImages = 5

// Engine runs deployments. All fields are required unless noted.
type Engine struct {
	Store   *store.Store
	Builder core.Builder
	Proxy   core.Proxy
	Git     *source.Git
	Secrets core.Opener
	HashKey []byte // for build hashes, so they reveal nothing about values
	Docker  Docker
	Remote  func(ctx context.Context, repoID int64, fullName string) (source.Remote, error)
	Policy  func(slug string) core.Policy
	Limits  core.Limits
	WorkDir string // absolute, same path on the host
	LogDir  string
	Log     *slog.Logger
	// Guard refuses builds when the disk is nearly full. Optional.
	Guard func(ctx context.Context) error
	// OnStatus is called after every status change. Optional.
	OnStatus func(ctx context.Context, d core.Deployment, e core.Environment, p core.Project)

	HealthTimeout time.Duration // default 2m
	SettleTime    time.Duration // how long a worker must stay up, default 8s
	DrainTime     time.Duration // before old containers stop, default 5s

	mu      sync.Mutex
	cancels map[int64]context.CancelCauseFunc
}

var errCanceled = errors.New("canceled")

// LogPath is where a deployment's log is written.
func LogPath(dir string, deploymentID int64) string {
	return filepath.Join(dir, fmt.Sprintf("deploy-%d.log", deploymentID))
}

// Cancel stops a running deployment. It reports false when it is not running
// here, or when it is too late to stop.
func (e *Engine) Cancel(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	cancel := e.cancels[id]
	if cancel == nil {
		return false
	}
	cancel(errCanceled)
	return true
}

func (e *Engine) track(ctx context.Context, id int64) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	e.mu.Lock()
	if e.cancels == nil {
		e.cancels = map[int64]context.CancelCauseFunc{}
	}
	e.cancels[id] = cancel
	e.mu.Unlock()
	return ctx, func() { e.untrack(id); cancel(nil) }
}

func (e *Engine) untrack(id int64) {
	e.mu.Lock()
	delete(e.cancels, id)
	e.mu.Unlock()
}

// run is the state of one deployment while it is being processed.
type run struct {
	*Engine
	dep      core.Deployment
	env      core.Environment
	project  core.Project
	services []core.Service
	byName   map[string]core.Service
	slots    map[string]core.Slots
	values   values
	remote   source.Remote
	checkout string
	images   map[string]string // service name -> image
	reused   map[string]bool
	out      core.RenderOutput
	stack    *stack
	log      io.Writer
	closeLog func() error

	// What has been touched, for undo.
	startedSlots []string // compose names
	replaced     []string // compose names recreated in place
	switched     bool     // Caddy points at the new slots
}

// Deploy processes one deployment. Failures of the deployment itself are
// recorded on it and return nil; an error means it should be retried.
//
// It is safe to call again after a crash: until Promote, the old version is
// the active one, and everything before that can simply be redone.
func (e *Engine) Deploy(ctx context.Context, id int64) error {
	dep, err := e.Store.GetDeployment(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil // project was deleted
	}
	if err != nil {
		return err
	}
	if dep.Status.Done() {
		return nil
	}
	env, err := e.Store.GetEnvironment(ctx, dep.EnvironmentID)
	if err != nil {
		return err
	}
	project, err := e.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}

	logFile, err := os.OpenFile(LogPath(e.LogDir, id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer logFile.Close()

	r := &run{Engine: e, dep: dep, env: env, project: project, log: logFile}
	defer func() {
		if r.closeLog != nil {
			r.closeLog()
		}
	}()
	ctx, done := e.track(ctx, id)
	defer done()

	err = r.deploy(ctx)
	if err == nil {
		return nil
	}
	// The worker itself is stopping: leave the deployment to the next start.
	if ctx.Err() != nil && !errors.Is(context.Cause(ctx), errCanceled) {
		r.say("Interrupted, will start over")
		return ctx.Err()
	}

	// Undo must finish even though ctx may be canceled.
	undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	status := core.DeployFailed
	if errors.Is(context.Cause(ctx), errCanceled) {
		status, err = core.DeployCanceled, errCanceled
	}
	r.say("")
	r.say("Failed: %v", err)
	r.undo(undoCtx)
	return r.setStatus(undoCtx, status, err.Error())
}

func (r *run) deploy(ctx context.Context) error {
	defer r.cleanupFiles()
	for _, step := range []func(context.Context) error{
		r.load, r.fetch, r.syncConfig, r.syncEnvFiles, r.reportEnvFiles, r.prepare, r.build, r.start,
	} {
		if err := step(ctx); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}
	return nil
}

func (r *run) load(ctx context.Context) error {
	var err error
	if r.services, err = r.Store.ListServices(ctx, r.project.ID); err != nil {
		return err
	}
	if len(r.services) == 0 {
		return errors.New("this project has no services")
	}
	r.byName = map[string]core.Service{}
	r.slots = map[string]core.Slots{}
	for _, s := range r.services {
		r.byName[s.Name] = s
		if s.Type == core.ServiceWeb {
			if r.slots[s.Name], err = r.Store.EnsureSlots(ctx, r.env.ID, s.ID); err != nil {
				return err
			}
		}
	}
	if r.values, err = r.loadValues(ctx, r.project.ID, r.env.Name, r.services); err != nil {
		return err
	}
	// From here on nothing secret reaches the log.
	masker := build.NewMasker(r.log, r.values.secrets())
	r.log, r.closeLog = masker, masker.Close
	r.stack = &stack{docker: r.Docker, name: core.ComposeProject(r.project.Slug, r.env.Name), dir: filepath.Join(r.WorkDir, "tmp")}
	return nil
}

func (r *run) fetch(ctx context.Context) error {
	if err := r.setStatus(ctx, core.DeployFetching, ""); err != nil {
		return err
	}
	ref := r.dep.CommitSHA
	if ref == "" {
		ref = r.env.Branch
	}
	c, err := r.checkOut(ctx, ref, fmt.Sprint(r.dep.ID))
	if err != nil {
		return err
	}
	if err := r.Store.SetCommit(ctx, r.dep.ID, c.SHA, c.Message, c.Author); err != nil {
		return err
	}
	r.say("Commit %.12s: %s", c.SHA, c.Message)
	return nil
}

// checkOut fetches a branch or commit and writes its files to a new folder.
func (r *run) checkOut(ctx context.Context, ref, folder string) (source.Commit, error) {
	var err error
	if r.remote, err = r.Remote(ctx, r.project.RepoID, r.project.RepoFullName); err != nil {
		return source.Commit{}, err
	}
	c, err := r.Git.Fetch(ctx, r.remote, ref)
	if err != nil {
		return c, err
	}
	r.dep.CommitSHA, r.dep.CommitMessage, r.dep.CommitAuthor = c.SHA, c.Message, c.Author
	r.checkout = filepath.Join(r.WorkDir, "checkouts", folder)
	if err := os.RemoveAll(r.checkout); err != nil { // left over from a crash
		return c, err
	}
	return c, r.Git.Checkout(ctx, r.remote, c.SHA, r.checkout)
}

// prepare decides what to build and renders the final Compose file. All
// policy problems surface here, before anything is built or started.
func (r *run) prepare(ctx context.Context) error {
	draft, err := r.draft(ctx)
	if err != nil {
		return err
	}
	if err := r.chooseImages(ctx, draft); err != nil {
		return err
	}
	if r.out, err = r.render(ctx, r.images); err != nil {
		return err
	}
	for _, w := range r.out.Warnings {
		r.say("Warning: %s", w)
	}
	sealed, err := r.Secrets.Seal(r.out.YAML)
	if err != nil {
		return err
	}
	return r.Store.SetCompose(ctx, r.dep.ID, sealed, string(r.out.MaskedYAML))
}

// draft renders with placeholder images, to learn how services are built and
// to fail early on policy problems.
func (r *run) draft(ctx context.Context) (core.RenderOutput, error) {
	pending := map[string]string{}
	for _, s := range r.services {
		if s.Framework != core.FrameworkImage {
			pending[s.Name] = "pending"
		}
	}
	return r.render(ctx, pending)
}

func (r *run) render(ctx context.Context, images map[string]string) (core.RenderOutput, error) {
	key := r.project.Slug + "-" + string(r.env.Name)
	target := map[string]core.Color{}
	for name, s := range r.slots {
		target[name] = core.Blue
		if s.Active != "" {
			target[name] = s.Active.Other()
		}
	}
	out, err := compose.Render(ctx, core.RenderInput{
		Project: r.project, Environment: r.env, Services: r.services,
		CheckoutDir: r.checkout,
		BindsDir:    filepath.Join(r.WorkDir, "binds", key),
		DataDir:     filepath.Join(r.WorkDir, "data", key),
		Images:      images, Slots: r.slots, Target: target,
		Shared: r.values.shared, PerSvc: r.values.perSvc,
		Policy: r.Policy(r.project.Slug), Limits: r.Limits,
	})
	var pe *compose.PolicyError
	if errors.As(err, &pe) {
		r.say("The Compose file asks for things Shiplet blocks by default:")
		for _, v := range pe.Violations {
			r.say("  %s: %s: %s", v.Service, v.Option, v.Reason)
		}
		r.say("If you need them, allow them for this project in policy.yml on the server.")
		return out, errors.New("blocked Compose options, see the log")
	}
	return out, err
}

// start replaces the running version. Order matters: everything that can
// fail happens before traffic moves, and old containers stop last.
func (r *run) start(ctx context.Context) error {
	if err := compose.Materialize(r.out); err != nil {
		return err
	}
	if err := r.stack.write(r.out.YAML); err != nil {
		return err
	}
	var data, inPlace, swap []core.RenderedService
	for _, s := range r.out.Services {
		switch {
		case s.Strategy == core.StrategyJob:
		case s.Type == core.ServiceData:
			data = append(data, s)
		case s.Strategy == core.StrategySwap:
			swap = append(swap, s)
		default:
			inPlace = append(inPlace, s)
		}
	}

	// After a crash Caddy may already point at the slots we are about to
	// replace. Move it back to the version that is officially live.
	if r.env.LiveDeploymentID != 0 {
		if err := r.applySite(ctx, nil); err != nil {
			return err
		}
	}

	if len(data) > 0 {
		r.say("\nStarting data services")
		r.replaced = append(r.replaced, composeNames(data)...)
		if err := r.stack.up(ctx, r.log, true, composeNames(data)...); err != nil {
			return fmt.Errorf("start data services: %w", err)
		}
	}
	if err := r.release(ctx); err != nil {
		return err
	}
	if err := r.setStatus(ctx, core.DeployRollingOut, ""); err != nil {
		return err
	}

	if len(swap) > 0 {
		names := composeNames(swap)
		r.say("\nStarting %s", strings.Join(names, ", "))
		if err := r.stack.remove(ctx, names...); err != nil {
			return err
		}
		if err := portsFree(swap); err != nil {
			return err
		}
		r.startedSlots = names
		if err := r.stack.up(ctx, r.log, false, names...); err != nil {
			return fmt.Errorf("start new version: %w", err)
		}
		if err := r.waitHealthy(ctx, swap); err != nil {
			return err
		}
	}
	if len(inPlace) > 0 {
		names := composeNames(inPlace)
		r.say("\nReplacing %s", strings.Join(names, ", "))
		r.replaced = append(r.replaced, names...)
		// A service that used to swap may still hold the blue port.
		for _, s := range inPlace {
			if s.HostPort != 0 && r.slots[s.Name].Active == core.Blue {
				old := s.Name + "-" + string(core.Blue)
				r.replaced = append(r.replaced, old)
				if err := r.stack.remove(ctx, old); err != nil {
					return err
				}
			}
		}
		if err := r.stack.up(ctx, r.log, false, names...); err != nil {
			return fmt.Errorf("replace services: %w", err)
		}
		if err := r.waitHealthy(ctx, inPlace); err != nil {
			return err
		}
	}

	// Past this point a cancel would leave things half done.
	r.untrack(r.dep.ID)
	ctx = context.WithoutCancel(ctx)

	colors := map[int64]core.Color{}
	for name := range r.slots {
		colors[r.byName[name].ID] = r.targetColor(name)
	}
	r.switched = true
	if err := r.applySite(ctx, colors); err != nil {
		return fmt.Errorf("switch traffic: %w", err)
	}
	if err := r.saveImages(ctx); err != nil {
		return err
	}
	if err := r.Store.Promote(ctx, r.dep.ID, colors); err != nil {
		return err
	}
	r.dep.Status = core.DeployLive
	r.say("\nLive")
	r.notify(ctx)

	// The new version is live. Problems from here on are only leftovers.
	r.retire(ctx, swap)
	return nil
}

// targetColor is the slot this deploy starts. Services that are replaced in
// place have one container and always use blue.
func (r *run) targetColor(service string) core.Color {
	for _, s := range r.out.Services {
		if s.Name == service && s.Strategy != core.StrategySwap {
			return core.Blue
		}
	}
	if a := r.slots[service].Active; a != "" {
		return a.Other()
	}
	return core.Blue
}

// retire stops the previous version and removes what is no longer needed.
func (r *run) retire(ctx context.Context, swap []core.RenderedService) {
	sleep(ctx, orDefault(r.DrainTime, 5*time.Second))
	keep := []string{}
	for _, s := range r.out.Services {
		keep = append(keep, s.Compose)
	}
	if err := r.stack.removeExcept(ctx, keep); err != nil {
		r.Log.Warn("remove old containers", "project", r.stack.name, "err", err)
	}
	if err := r.removeOldImages(ctx); err != nil {
		r.Log.Warn("remove old images", "project", r.stack.name, "err", err)
	}
}

// undo puts the previous version back. It keeps going after errors, because
// each part helps on its own.
func (r *run) undo(ctx context.Context) {
	if r.stack == nil {
		return
	}
	warn := func(what string, err error) {
		if err != nil {
			r.say("Could not %s: %v", what, err)
			r.Log.Error("undo: "+what, "project", r.stack.name, "err", err)
		}
	}
	if r.switched && r.env.LiveDeploymentID != 0 {
		warn("move traffic back", r.applySite(ctx, nil))
	} else if r.switched {
		warn("remove routes", r.Proxy.Remove(ctx, r.siteName()))
	}
	if len(r.startedSlots) > 0 {
		warn("remove the new containers", r.stack.remove(ctx, r.startedSlots...))
	}
	if len(r.replaced) > 0 {
		warn("restore replaced services", r.restoreReplaced(ctx))
	}
	if r.env.LiveDeploymentID != 0 {
		r.say("The previous version is still live.")
	}
}

// restoreReplaced brings services that were recreated in place back to the
// live deployment's definition. Ones that are new get removed. Volumes stay.
func (r *run) restoreReplaced(ctx context.Context) error {
	if r.env.LiveDeploymentID == 0 {
		return r.stack.remove(ctx, r.replaced...)
	}
	prev, err := r.openCompose(ctx, r.env.LiveDeploymentID)
	if err != nil {
		return err
	}
	if err := r.stack.write(prev); err != nil {
		return err
	}
	known, err := r.stack.services(ctx)
	if err != nil {
		return err
	}
	var back, gone []string
	for _, name := range r.replaced {
		if slices.Contains(known, name) {
			back = append(back, name)
		} else {
			gone = append(gone, name)
		}
	}
	// Remove first: a new container may hold a port the old one needs.
	err = r.stack.remove(ctx, gone...)
	return errors.Join(err, r.stack.up(ctx, io.Discard, false, back...))
}

func (e *Engine) openCompose(ctx context.Context, deploymentID int64) ([]byte, error) {
	d, err := e.Store.GetDeployment(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	if len(d.ComposeSealed) == 0 {
		return nil, errors.New("the live deployment has no stored Compose file")
	}
	return e.Secrets.Open(d.ComposeSealed)
}

func (r *run) cleanupFiles() {
	if r.checkout != "" {
		os.RemoveAll(r.checkout)
	}
}

func (r *run) setStatus(ctx context.Context, s core.DeployStatus, msg string) error {
	if err := r.Store.SetDeploymentStatus(ctx, r.dep.ID, s, msg); err != nil {
		return err
	}
	r.dep.Status, r.dep.Error = s, msg
	r.notify(ctx)
	return nil
}

func (r *run) notify(ctx context.Context) {
	if r.OnStatus != nil {
		r.OnStatus(ctx, r.dep, r.env, r.project)
	}
}

func (r *run) say(format string, args ...any) {
	fmt.Fprintf(r.log, format+"\n", args...)
}

func composeNames(list []core.RenderedService) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.Compose
	}
	return out
}

func orDefault(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
