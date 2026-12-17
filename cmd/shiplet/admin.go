package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }

// adminDeploy imports a local git repo on first use, then deploys it in this
// process. It is the way to test the engine without GitHub or the dashboard.
func adminDeploy(ctx context.Context, cfg config.Config, args []string) error {
	fl := flag.NewFlagSet("admin deploy", flag.ContinueOnError)
	slug := fl.String("slug", "", "project name (default: folder name)")
	envName := fl.String("env", "prod", "prod or dev")
	composeFile := fl.String("compose", "", "use this Compose file from the repo")
	rollback := fl.Int64("rollback", 0, "redeploy the images of this deployment")
	resume := fl.Int64("resume", 0, "continue this interrupted deployment")
	var sets, buildSets, releases multiFlag
	fl.Var(&sets, "set", "KEY=VALUE, or service:KEY=VALUE (repeatable)")
	fl.Var(&buildSets, "set-build", "like -set, also available while building")
	fl.Var(&releases, "release", "service=command to run before each rollout")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: shiplet admin deploy [flags] <repo folder>")
	}
	repo, err := filepath.Abs(fl.Arg(0))
	if err != nil {
		return err
	}
	if *slug == "" {
		*slug = filepath.Base(repo)
	}

	st, err := store.Open(ctx, cfg.Database())
	if err != nil {
		return err
	}
	defer st.Close()
	engine, _, err := newEngine(ctx, cfg, st)
	if err != nil {
		return err
	}
	engine.Remote = func(context.Context, int64, string) (source.Remote, error) {
		return source.Remote{Key: "local-" + *slug, URL: repo, Local: true}, nil
	}

	p, err := st.GetProjectBySlug(ctx, *slug)
	if errors.Is(err, store.ErrNotFound) {
		p, err = importLocal(ctx, cfg, st, engine, *slug, *composeFile)
	}
	if err != nil {
		return err
	}
	services, err := st.ListServices(ctx, p.ID)
	if err != nil {
		return err
	}
	for _, r := range releases {
		name, cmd, _ := strings.Cut(r, "=")
		for _, s := range services {
			if s.Name == name {
				s.ReleaseCommand = cmd
				if _, err := st.UpdateService(ctx, s); err != nil {
					return err
				}
			}
		}
	}
	for i, list := range []multiFlag{sets, buildSets} {
		if err := saveVars(ctx, st, engine, p, services, core.EnvName(*envName), list, i == 1); err != nil {
			return err
		}
	}
	env, err := st.GetEnvironmentByName(ctx, p.ID, core.EnvName(*envName))
	if err != nil {
		return err
	}
	d := core.Deployment{EnvironmentID: env.ID, Trigger: core.TriggerManual}
	if *rollback != 0 {
		old, err := st.GetDeployment(ctx, *rollback)
		if err != nil {
			return err
		}
		d.Trigger, d.RollbackOf, d.CommitSHA = core.TriggerRollback, old.ID, old.CommitSHA
	}
	if *resume != 0 {
		d, err = st.GetDeployment(ctx, *resume)
	} else {
		d, err = st.CreateDeployment(ctx, d)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Deployment %d\n", d.ID)

	stop := make(chan struct{})
	printed := make(chan struct{})
	go func() { defer close(printed); follow(rollout.LogPath(cfg.LogDir(), d.ID), os.Stdout, stop) }()
	err = engine.Deploy(ctx, d.ID)
	close(stop)
	<-printed
	if err != nil {
		return err
	}
	if d, err = st.GetDeployment(ctx, d.ID); err != nil {
		return err
	}
	fmt.Println("Status:", d.Status)
	if d.Status != core.DeployLive {
		return errors.New(d.Error)
	}
	routes, err := st.ListRoutes(ctx, env.ID)
	for _, r := range routes {
		fmt.Printf("%s://%s%s\n", cfg.Scheme, r.Host, r.Path)
	}
	return err
}

func importLocal(ctx context.Context, cfg config.Config, st *store.Store, e *rollout.Engine, slug, composeFile string) (core.Project, error) {
	if err := core.ValidSlug(slug); err != nil {
		return core.Project{}, fmt.Errorf("project name %q: %w", slug, err)
	}
	remote, err := e.Remote(ctx, 0, "")
	if err != nil {
		return core.Project{}, err
	}
	c, err := e.Git.Fetch(ctx, remote, "main")
	if err != nil {
		return core.Project{}, err
	}
	dir := filepath.Join(cfg.WorkDir(), "checkouts", "import-"+slug)
	defer os.RemoveAll(dir)
	if err := e.Git.Checkout(ctx, remote, c.SHA, dir); err != nil {
		return core.Project{}, err
	}
	report, err := worker.ScanDir(ctx, dir, c.SHA, nil)
	if err != nil {
		return core.Project{}, err
	}
	proposals := report.Services
	if composeFile != "" {
		proposals = nil
		for _, f := range report.ComposeFiles {
			if f.Path == composeFile {
				proposals = f.Services
				for _, p := range f.Problems {
					fmt.Println("Compose:", p)
				}
			}
		}
	}
	if len(proposals) == 0 {
		return core.Project{}, errors.New("no services found")
	}
	np := store.NewProject{
		Slug: slug, RepoFullName: "local/" + slug, DefaultBranch: "main",
		BuildMode: core.BuildServer, ComposeFile: composeFile,
	}
	for _, p := range proposals {
		np.Services = append(np.Services, p.Service)
	}
	main := core.MainService(np.Services)
	for _, p := range proposals {
		fmt.Printf("Service %s: %s, %s\n", p.Service.Name, p.Service.Type, p.Service.Framework)
		if p.Service.Type != core.ServiceWeb {
			continue
		}
		for _, env := range []core.EnvName{core.EnvProd, core.EnvDev} {
			np.Routes = append(np.Routes, store.NewRoute{
				Env: env, Service: p.Service.Name, Host: core.DefaultHost(slug, env, p.Service.Name, p.Service.Name == main, cfg.BaseDomain),
			})
		}
	}
	return st.CreateProject(ctx, np)
}

func saveVars(ctx context.Context, st *store.Store, e *rollout.Engine, p core.Project, services []core.Service, env core.EnvName, list []string, buildTime bool) error {
	var vars []core.EnvVar
	for _, kv := range list {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("%q is not KEY=VALUE", key)
		}
		v := core.EnvVar{ProjectID: p.ID, Env: env, BuildTime: buildTime}
		if svc, k, ok := strings.Cut(key, ":"); ok {
			key = k
			for _, s := range services {
				if s.Name == svc {
					v.ServiceID = s.ID
				}
			}
			if v.ServiceID == 0 {
				return fmt.Errorf("no service named %q", svc)
			}
		}
		if err := core.ValidEnvKey(key); err != nil {
			return err
		}
		v.Key = key
		var err error
		if v.Ciphertext, err = e.Secrets.Seal([]byte(value)); err != nil {
			return err
		}
		vars = append(vars, v)
	}
	if len(vars) == 0 {
		return nil
	}
	return st.UpsertEnvVars(ctx, vars)
}

// follow copies a growing file to w until stop closes, then drains the rest.
func follow(path string, w io.Writer, stop <-chan struct{}) {
	var f *os.File
	for done := false; ; {
		if f == nil {
			f, _ = os.Open(path)
		}
		if f != nil {
			io.Copy(w, f)
		}
		if done {
			if f != nil {
				f.Close()
			}
			return
		}
		select {
		case <-stop:
			done = true
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// adminDelete removes a project like the dashboard does: it queues the
// teardown of each environment for the worker, then deletes the rows. Volumes
// are kept unless -data is given.
func adminDelete(ctx context.Context, cfg config.Config, args []string) error {
	fl := flag.NewFlagSet("admin delete", flag.ContinueOnError)
	data := fl.Bool("data", false, "also delete the project's volumes")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: shiplet admin delete [-data] <project>")
	}
	st, err := store.Open(ctx, cfg.Database())
	if err != nil {
		return err
	}
	defer st.Close()
	p, err := st.GetProjectBySlug(ctx, fl.Arg(0))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no project named %q", fl.Arg(0))
	}
	if err != nil {
		return err
	}
	envs, err := st.ListEnvironments(ctx, p.ID)
	if err != nil {
		return err
	}
	unfinished, err := st.ListUnfinishedDeployments(ctx)
	if err != nil {
		return err
	}
	for _, d := range unfinished {
		for _, e := range envs {
			if d.EnvironmentID == e.ID {
				return fmt.Errorf("%s is deploying, wait for it to finish, then try again", e.Name)
			}
		}
	}
	q := queue.New(st.DB())
	// Queue the teardown first: the rows hold the only copy of what to remove.
	for _, e := range envs {
		payload := core.TaskRemoveEnvPayload{ProjectSlug: p.Slug, Env: e.Name, DeleteData: *data}
		if _, err := q.Enqueue(ctx, core.TaskRemoveEnv, "env:"+strconv.FormatInt(e.ID, 10), payload); err != nil {
			return err
		}
	}
	if err := st.DeleteProject(ctx, p.ID); err != nil {
		return err
	}
	worker.NewClient(worker.SocketPath(cfg.Shared())).Wake(ctx)
	fmt.Printf("Deleted %s. The worker removes its containers and addresses now.\n", p.Slug)
	return nil
}
