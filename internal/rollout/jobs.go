package rollout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/build"
	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// maxJobTime stops jobs that hang.
const maxJobTime = 6 * time.Hour

// JobLogPath is where a job run's output is written.
func JobLogPath(dir string, runID int64) string {
	return filepath.Join(dir, fmt.Sprintf("job-%d.log", runID))
}

// RunJob runs a job service once with the live version's image and values.
func (e *Engine) RunJob(ctx context.Context, environmentID, serviceID int64, trigger core.Trigger) error {
	env, err := e.Store.GetEnvironment(ctx, environmentID)
	if err != nil {
		return err
	}
	if !env.Enabled || env.LiveDeploymentID == 0 {
		return nil
	}
	p, err := e.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	services, err := e.Store.ListServices(ctx, p.ID)
	if err != nil {
		return err
	}
	var name string
	for _, s := range services {
		if s.ID == serviceID && s.Type == core.ServiceJob {
			name = s.Name
		}
	}
	if name == "" {
		return errors.New("this service is not a job")
	}
	yaml, err := e.openCompose(ctx, env.LiveDeploymentID)
	if err != nil {
		return err
	}
	vals, err := e.loadValues(ctx, p.ID, env.Name, services)
	if err != nil {
		return err
	}

	jobRun, err := e.Store.StartJobRun(ctx, environmentID, serviceID, trigger)
	if err != nil {
		return err
	}
	runID := jobRun.ID
	f, err := os.OpenFile(JobLogPath(e.LogDir, runID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	log := build.NewMasker(f, vals.secrets())
	defer log.Close()

	st := &stack{docker: e.Docker, name: core.ComposeProject(p.Slug, env.Name), dir: filepath.Join(e.WorkDir, "tmp")}
	if err := st.write(yaml); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, maxJobTime)
	defer cancel()
	code := 0
	if err := st.run(runCtx, log, name, ""); err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		fmt.Fprintf(log, "\nFailed: %v\n", err)
	}
	return e.Store.FinishJobRun(context.WithoutCancel(ctx), runID, code)
}

// FollowLogs streams the output of a service's live container until ctx ends
// or the container stops. Values from the dashboard are masked.
func (e *Engine) FollowLogs(ctx context.Context, environmentID, serviceID int64, w io.Writer) error {
	env, err := e.Store.GetEnvironment(ctx, environmentID)
	if err != nil {
		return err
	}
	p, err := e.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	services, err := e.Store.ListServices(ctx, p.ID)
	if err != nil {
		return err
	}
	var name string
	for _, s := range services {
		if s.ID == serviceID {
			name = s.Name
		}
	}
	slots, err := e.Store.GetSlots(ctx, environmentID)
	if err != nil {
		return err
	}
	active := ""
	for _, s := range slots {
		if s.ServiceID == serviceID && s.Active != "" {
			active = name + "-" + string(s.Active)
		}
	}
	vals, err := e.loadValues(ctx, p.ID, env.Name, services)
	if err != nil {
		return err
	}
	st := &stack{docker: e.Docker, name: core.ComposeProject(p.Slug, env.Name)}
	list, err := st.containers(ctx)
	if err != nil {
		return err
	}
	for _, c := range list {
		if name != "" && (c.service == active || c.service == name) {
			log := build.NewMasker(w, vals.secrets())
			defer log.Close()
			return e.Docker.Stream(ctx, log, "logs", "--follow", "--tail", "200", c.id)
		}
	}
	return errors.New("this service is not running")
}

// Recover tidies up after an unclean stop. Call it once before taking tasks.
func (e *Engine) Recover(ctx context.Context) error {
	for _, dir := range []string{"tmp", "checkouts"} {
		path := filepath.Join(e.WorkDir, dir)
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
	}
	return nil
}
