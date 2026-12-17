package rollout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Docker runs the Docker CLI with a minimal environment.
type Docker struct {
	// Host overrides DOCKER_HOST. Optional.
	Host string
}

func (d Docker) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if d.Host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+d.Host)
	}
	// Let the CLI clean up after itself before it is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 15 * time.Second
	return cmd
}

// Stream runs a command and sends all its output to w.
func (d Docker) Stream(ctx context.Context, w io.Writer, args ...string) error {
	cmd := d.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// Output runs a command and returns stdout. Errors carry stderr.
func (d Docker) Output(ctx context.Context, args ...string) (string, error) {
	cmd := d.command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// stack is one Compose project. Containers are found by their labels, so
// removing works without the Compose file that created them.
type stack struct {
	docker Docker
	name   string
	dir    string // for the temporary Compose file
	file   []byte
}

// write sets the Compose file used by the next commands.
func (s *stack) write(yaml []byte) error {
	s.file = yaml
	return os.MkdirAll(s.dir, 0o700)
}

// withFile puts the Compose file on disk only while a command runs, because
// it contains secrets.
func (s *stack) withFile(fn func(args []string) error) error {
	if len(s.file) == 0 {
		return errors.New("no Compose file")
	}
	dir, err := os.MkdirTemp(s.dir, "compose-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(path, s.file, 0o600); err != nil {
		return err
	}
	return fn([]string{"compose", "--ansi=never", "--progress=plain", "--project-name", s.name, "--project-directory", dir, "--file", path})
}

// up creates or updates exactly the given services.
func (s *stack) up(ctx context.Context, w io.Writer, wait bool, services ...string) error {
	if len(services) == 0 {
		return nil
	}
	return s.withFile(func(args []string) error {
		args = append(args, "up", "--detach", "--no-deps", "--no-build", "--quiet-pull")
		if wait {
			args = append(args, "--wait", "--wait-timeout", "180")
		}
		return s.docker.Stream(ctx, w, append(args, services...)...)
	})
}

// run starts a one-off container of a service and waits for it.
func (s *stack) run(ctx context.Context, w io.Writer, service string, shell string) error {
	return s.withFile(func(args []string) error {
		args = append(args, "run", "--rm", "--no-deps", "--no-TTY", "--quiet-pull")
		if shell == "" {
			return s.docker.Stream(ctx, w, append(args, service)...)
		}
		return s.docker.Stream(ctx, w, append(args, "--entrypoint", "sh", service, "-c", shell)...)
	})
}

// services lists every service the current file defines.
func (s *stack) services(ctx context.Context) ([]string, error) {
	var names []string
	err := s.withFile(func(args []string) error {
		out, err := s.docker.Output(ctx, append(args, "--profile", "*", "config", "--services")...)
		names = strings.Fields(out)
		return err
	})
	return names, err
}

type container struct{ id, service, state string }

func (s *stack) containers(ctx context.Context) ([]container, error) {
	out, err := s.docker.Output(ctx, "ps", "--all", "--no-trunc",
		"--filter", "label=com.docker.compose.project="+s.name,
		"--format", `{{.ID}}|{{.Label "com.docker.compose.service"}}|{{.State}}`)
	if err != nil || out == "" {
		return nil, err
	}
	var list []container
	for _, line := range strings.Split(out, "\n") {
		if p := strings.SplitN(line, "|", 3); len(p) == 3 {
			list = append(list, container{p[0], p[1], p[2]})
		}
	}
	return list, nil
}

// remove stops and deletes containers of the given services. Volumes stay.
func (s *stack) remove(ctx context.Context, services ...string) error {
	return s.removeWhere(ctx, func(name string) bool { return slices.Contains(services, name) })
}

// removeExcept deletes every container of the project not listed in keep.
func (s *stack) removeExcept(ctx context.Context, keep []string) error {
	return s.removeWhere(ctx, func(name string) bool { return !slices.Contains(keep, name) })
}

func (s *stack) removeWhere(ctx context.Context, match func(string) bool) error {
	list, err := s.containers(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, c := range list {
		if match(c.service) {
			ids = append(ids, c.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// SIGTERM first, so requests in flight can finish.
	if _, err := s.docker.Output(ctx, append([]string{"stop", "--time", "30"}, ids...)...); err != nil {
		return err
	}
	_, err = s.docker.Output(ctx, append([]string{"rm", "--force"}, ids...)...)
	return err
}
