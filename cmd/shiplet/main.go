// Command shiplet is a small deploy platform for one server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sc0rp10n-py/shiplet/internal/build"
	"github.com/sc0rp10n-py/shiplet/internal/caddy"
	"github.com/sc0rp10n-py/shiplet/internal/compose"
	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/ops"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

var version = "dev"

const usage = `usage: shiplet <command>

  init         create folders and keys (run by "make up")
  web          dashboard, API and webhooks
  worker       builds and deploys
  setup-code   print a new one-time setup code
  backup       write the database and keys to stdout
  restore      replace them with a backup from stdin
  admin deploy deploy a local git repo without GitHub, for testing
  admin delete delete a project, like the dashboard does
  version
`

// webGID is the group of the web process in the image. It may read logs and
// use the database; everything else belongs to root.
const webGID = 7474

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	if args[0] == "version" {
		fmt.Println(version)
		return nil
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch args[0] {
	case "init":
		return initServer(cfg)
	case "worker":
		return runWorker(ctx, cfg)
	case "web":
		return runWeb(ctx, cfg)
	case "setup-code":
		return setupCode(ctx, cfg)
	case "backup":
		ops.Version = version
		return ops.Backup(ctx, cfg, os.Stdout)
	case "restore":
		return ops.Restore(ctx, cfg, os.Stdin)
	case "admin":
		if len(args) > 1 && args[1] == "deploy" {
			return adminDeploy(ctx, cfg, args[2:])
		}
		if len(args) > 1 && args[1] == "delete" {
			return adminDelete(ctx, cfg, args[2:])
		}
	}
	fmt.Print(usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// initServer is safe to run again: it repairs permissions and never replaces
// keys.
func initServer(cfg config.Config) error {
	for _, d := range []struct {
		path string
		mode fs.FileMode
		gid  int
	}{
		{cfg.DataDir, 0o755, 0},
		{cfg.ConfigDir, 0o755, 0},
		{cfg.WorkDir(), 0o700, 0},
		{filepath.Join(cfg.WorkDir(), "tmp"), 0o700, 0},
		{filepath.Join(cfg.WorkDir(), "buildx"), 0o700, 0},
		// The web process must not be able to swap these folders or plant
		// symlinks where the worker writes as root. Only db is writable.
		{cfg.Shared(), 0o750, webGID},
		{cfg.LogDir(), 0o750 | fs.ModeSetgid, webGID},
		{filepath.Join(cfg.Shared(), "run"), 0o750 | fs.ModeSetgid, webGID},
		{filepath.Dir(cfg.Database()), 0o770 | fs.ModeSetgid, webGID},
	} {
		if err := os.MkdirAll(d.path, 0o755); err != nil {
			return err
		}
		if os.Getuid() == 0 {
			if err := os.Chown(d.path, 0, d.gid); err != nil {
				return err
			}
		}
		if err := os.Chmod(d.path, d.mode); err != nil {
			return err
		}
	}
	if _, err := os.Stat(cfg.PrivateKey()); errors.Is(err, fs.ErrNotExist) {
		if err := secrets.GenerateKeys(cfg.PrivateKey(), cfg.PublicKey()); err != nil {
			return err
		}
		fmt.Println("Created encryption keys in", cfg.ConfigDir)
	}
	return nil
}

// newEngine wires everything the worker needs. The caller sets Remote.
func newEngine(ctx context.Context, cfg config.Config, st *store.Store) (*rollout.Engine, *caddy.Manager, error) {
	opener, err := secrets.LoadOpener(cfg.PrivateKey())
	if err != nil {
		return nil, nil, err
	}
	hashKey, err := secrets.DeriveHMACKey(opener)
	if err != nil {
		return nil, nil, err
	}
	policy, err := compose.LoadPolicy(cfg.PolicyFile())
	if err != nil {
		return nil, nil, err
	}
	tmp := filepath.Join(cfg.WorkDir(), "tmp")
	for _, dir := range []string{tmp, filepath.Join(cfg.WorkDir(), "mirrors"), cfg.LogDir()} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, nil, err
		}
	}
	builder := build.New(build.Options{
		BuilderName: "shiplet", MemoryMB: cfg.BuildMemoryMB, CPUs: cfg.BuildCPUs, TempDir: tmp,
	})
	if err := builder.EnsureBuilder(ctx); err != nil {
		return nil, nil, err
	}
	proxy := caddy.New(caddy.Options{Dir: cfg.CaddyDir, Scheme: cfg.CaddyScheme(), TempDir: tmp})
	return &rollout.Engine{
		Store: st, Builder: builder, Proxy: proxy,
		Git:     &source.Git{Dir: filepath.Join(cfg.WorkDir(), "mirrors")},
		Secrets: opener, HashKey: hashKey,
		Docker:  rollout.Docker{Host: os.Getenv("DOCKER_HOST")},
		Policy:  policy,
		Limits:  core.Limits{MemoryMB: cfg.AppMemoryMB, CPUs: cfg.AppCPUs, PIDs: 512},
		WorkDir: cfg.WorkDir(), LogDir: cfg.LogDir(),
		Log: slog.Default(),
	}, proxy, nil
}
