package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// run executes docker and returns its combined output.
func (b *Builder) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = childEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func isNoSuchImage(out string) bool {
	return strings.Contains(strings.ToLower(out), "no such image")
}

// ImageExists reports whether a local image with that reference exists.
func (b *Builder) ImageExists(ctx context.Context, ref string) (bool, error) {
	out, err := b.run(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if err == nil {
		return true, nil
	}
	if isNoSuchImage(out) {
		return false, nil
	}
	return false, fmt.Errorf("inspect image %s: %w: %s", ref, err, out)
}

// RemoveImage deletes a local image. A missing image is not an error.
func (b *Builder) RemoveImage(ctx context.Context, ref string) error {
	out, err := b.run(ctx, "image", "rm", ref)
	if err == nil || isNoSuchImage(out) {
		return nil
	}
	return fmt.Errorf("remove image %s: %w: %s", ref, err, out)
}

// PruneCache trims the build cache of Shiplet's own builder to at most
// maxBytes. It waits for a running build to finish first.
func (b *Builder) PruneCache(ctx context.Context, maxBytes int64) error {
	if maxBytes <= 0 {
		return errors.New("prune cache: maxBytes must be positive")
	}
	if err := b.checkName(); err != nil {
		return err
	}
	unlock, err := b.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	out, err := b.run(ctx, "buildx", "prune", "--builder", b.opts.BuilderName, "--force",
		"--max-used-space", strconv.FormatInt(maxBytes, 10))
	if err != nil {
		return fmt.Errorf("prune build cache: %w: %s", err, out)
	}
	return nil
}

var builderNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

// checkName refuses names that could point at a builder Shiplet does not own.
func (b *Builder) checkName() error {
	n := b.opts.BuilderName
	if !builderNameRe.MatchString(n) || n == "default" || n == "desktop-linux" {
		return fmt.Errorf("bad builder name %q", n)
	}
	return nil
}

const cpuPeriod = 100000

// EnsureBuilder makes sure the dedicated builder exists, is running and has
// the configured memory and CPU limits. A builder with other limits is
// removed and created again.
func (b *Builder) EnsureBuilder(ctx context.Context) error {
	if err := b.checkName(); err != nil {
		return err
	}
	unlock, err := b.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	name := b.opts.BuilderName
	if _, err := b.run(ctx, "buildx", "inspect", name); err == nil {
		if b.limitsMatch(ctx) {
			if out, err := b.run(ctx, "buildx", "inspect", "--bootstrap", name); err != nil {
				return fmt.Errorf("start builder %s: %w: %s", name, err, out)
			}
			return nil
		}
		if out, err := b.run(ctx, "buildx", "rm", "--force", name); err != nil {
			return fmt.Errorf("remove builder %s: %w: %s", name, err, out)
		}
	}

	args := []string{"buildx", "create", "--name", name, "--driver", "docker-container",
		"--driver-opt", "default-load=true"}
	if mb := b.opts.MemoryMB; mb > 0 {
		// Swap equal to memory means no swap: an over-limit step fails
		// instead of thrashing.
		args = append(args, "--driver-opt", fmt.Sprintf("memory=%dm", mb), "--driver-opt", fmt.Sprintf("memory-swap=%dm", mb))
	}
	if b.opts.CPUs > 0 {
		args = append(args, "--driver-opt", fmt.Sprintf("cpu-period=%d", cpuPeriod),
			"--driver-opt", fmt.Sprintf("cpu-quota=%d", b.cpuQuota()))
	}
	args = append(args, "--bootstrap")
	if out, err := b.run(ctx, args...); err != nil {
		return fmt.Errorf("create builder %s: %w: %s", name, err, out)
	}
	return nil
}

func (b *Builder) cpuQuota() int64 { return int64(b.opts.CPUs * cpuPeriod) }

// limitsMatch compares the running BuildKit container with the options. A
// container that cannot be inspected counts as a mismatch.
func (b *Builder) limitsMatch(ctx context.Context) bool {
	out, err := b.run(ctx, "inspect", "--format", "{{.HostConfig.Memory}} {{.HostConfig.CpuQuota}}",
		"buildx_buildkit_"+b.opts.BuilderName+"0")
	if err != nil {
		return false
	}
	var mem, quota int64
	if _, err := fmt.Sscanf(out, "%d %d", &mem, &quota); err != nil {
		return false
	}
	wantMem := int64(b.opts.MemoryMB) << 20
	if b.opts.MemoryMB <= 0 {
		wantMem = 0
	}
	wantQuota := int64(0)
	if b.opts.CPUs > 0 {
		wantQuota = b.cpuQuota()
	}
	return mem == wantMem && quota == wantQuota
}

// RemoveBuilder deletes the dedicated builder and its cache. It is meant for
// tests and uninstalling.
func (b *Builder) RemoveBuilder(ctx context.Context) error {
	if err := b.checkName(); err != nil {
		return err
	}
	if out, err := b.run(ctx, "buildx", "rm", "--force", b.opts.BuilderName); err != nil && !strings.Contains(out, "no builder") {
		return fmt.Errorf("remove builder: %w: %s", err, out)
	}
	return nil
}
