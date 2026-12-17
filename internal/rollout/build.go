package rollout

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/templates"
)

// chooseImages picks the image of every built service: the one being rolled
// back to, one built by GitHub Actions, the live one when nothing relevant
// changed, or a new tag to build.
func (r *run) chooseImages(ctx context.Context, draft core.RenderOutput) error {
	r.images, r.reused = map[string]string{}, map[string]bool{}

	given, err := r.givenImages(ctx)
	if err != nil {
		return err
	}
	live, err := r.liveImages(ctx)
	if err != nil {
		return err
	}
	changed, known := r.changedFiles(ctx)

	for _, s := range r.services {
		if s.Framework == core.FrameworkImage {
			continue
		}
		if given != nil {
			img := given[s.ID]
			if img == "" {
				return fmt.Errorf("there is no image for %s in that version", s.Name)
			}
			r.images[s.Name], r.reused[s.Name] = img, true
			continue
		}
		req, hash, err := r.buildRequest(s, composeBuild(draft, s.Name))
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		if img := live[s.ID]; known && r.reusable(ctx, s, img, hash, changed) {
			r.images[s.Name], r.reused[s.Name] = img, true
			continue
		}
		r.images[s.Name] = req.Tag
	}
	return nil
}

// reusable reports whether the live image is what a new build would give.
func (r *run) reusable(ctx context.Context, s core.Service, img, hash string, changed []string) bool {
	if img == "" || !strings.HasSuffix(img, "-"+hash[:8]) || touches(changed, watchPaths(s)) {
		return false
	}
	ok, err := r.Builder.ImageExists(ctx, img)
	return err == nil && ok
}

func (r *run) build(ctx context.Context) error {
	if err := r.setStatus(ctx, core.DeployBuilding, ""); err != nil {
		return err
	}
	guarded := r.Guard == nil
	for _, s := range r.services {
		img := r.images[s.Name]
		if img == "" {
			continue
		}
		exists, err := r.Builder.ImageExists(ctx, img)
		if err != nil {
			return err
		}
		switch {
		case exists && r.reused[s.Name]:
			r.say("\n%s: no changes, using the existing image", s.Name)
			continue
		case exists:
			r.say("\n%s: already built", s.Name)
			continue
		case r.reused[s.Name]:
			return fmt.Errorf("the image for %s is no longer on this server", s.Name)
		}
		req, _, err := r.buildRequest(s, composeBuild(r.out, s.Name))
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		if !guarded {
			if err := r.Guard(ctx); err != nil {
				return err
			}
			guarded = true
		}
		r.say("\nBuilding %s", s.Name)
		if err := r.Builder.Build(ctx, req, r.log); err != nil {
			return fmt.Errorf("build %s: %w", s.Name, err)
		}
	}
	return nil
}

// buildRequest describes the build of a service. The hash covers everything
// except the source files, which the commit in the tag stands for.
func (r *run) buildRequest(s core.Service, cb *core.ComposeBuild) (core.BuildRequest, string, error) {
	vals := r.values.buildFor(s.Name)
	req := core.BuildRequest{Labels: map[string]string{
		"shiplet.project": r.project.Slug, "shiplet.env": string(r.env.Name), "shiplet.service": s.Name,
	}}
	inputs := map[string]string{"framework": string(s.Framework)}
	var err error
	if s.Framework == core.FrameworkDocker {
		if cb != nil {
			req.ContextDir, req.DockerfilePath, req.Target = cb.Context, cb.Dockerfile, cb.Target
			req.Args = maps.Clone(cb.Args)
		} else {
			if req.ContextDir, err = inside(r.checkout, s.Context); err != nil {
				return req, "", err
			}
			file := s.Dockerfile
			if file == "" {
				file = path.Join(s.Root, "Dockerfile")
			}
			if req.DockerfilePath, err = inside(r.checkout, file); err != nil {
				return req, "", err
			}
		}
		if req.Args == nil {
			req.Args = map[string]string{}
		}
		maps.Copy(req.Args, vals)
		inputs["dockerfile"] = rel(r.checkout, req.DockerfilePath)
		inputs["target"] = req.Target
		for k, v := range req.Args {
			inputs["arg:"+k] = v
		}
	} else {
		if req.ContextDir, err = inside(r.checkout, s.Context); err != nil {
			return req, "", err
		}
		root, err := os.OpenRoot(r.checkout)
		if err != nil {
			return req, "", err
		}
		defer root.Close()
		tc, err := scan.Toolchain(root.FS(), s)
		if err != nil {
			return req, "", err
		}
		if req.DockerfileBody, err = templates.Dockerfile(tc); err != nil {
			return req, "", err
		}
		req.Secrets = vals
		req.Args = map[string]string{core.BuildHashArg: secrets.BuildHash(vals, r.HashKey)}
		inputs["body"] = string(req.DockerfileBody)
		for k, v := range vals {
			inputs["secret:"+k] = v
		}
	}
	inputs["context"] = rel(r.checkout, req.ContextDir)
	hash := secrets.BuildHash(inputs, r.HashKey)
	req.Tag = core.ImageTag(r.project.Slug, r.env.Name, s.Name, r.dep.CommitSHA, hash)
	return req, hash, nil
}

// givenImages returns images fixed before the deployment started, or nil.
func (r *run) givenImages(ctx context.Context) (map[int64]string, error) {
	from := r.dep.RollbackOf
	if from == 0 {
		if r.project.BuildMode != core.BuildActions {
			return nil, nil
		}
		from = r.dep.ID // recorded when Actions reported its build
	}
	return r.imagesOf(ctx, from)
}

func (r *run) liveImages(ctx context.Context) (map[int64]string, error) {
	if r.env.LiveDeploymentID == 0 {
		return nil, nil
	}
	return r.imagesOf(ctx, r.env.LiveDeploymentID)
}

func (r *run) imagesOf(ctx context.Context, deploymentID int64) (map[int64]string, error) {
	list, err := r.Store.GetDeploymentImages(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	out := map[int64]string{}
	for _, i := range list {
		out[i.ServiceID] = i.Image
	}
	return out, nil
}

func (r *run) saveImages(ctx context.Context) error {
	var list []core.DeploymentImage
	for _, s := range r.services {
		if img := r.images[s.Name]; img != "" {
			list = append(list, core.DeploymentImage{DeploymentID: r.dep.ID, ServiceID: s.ID, Image: img, Reused: r.reused[s.Name]})
		}
	}
	return r.Store.SetDeploymentImages(ctx, list)
}

func (r *run) changedFiles(ctx context.Context) ([]string, bool) {
	if r.env.LiveDeploymentID == 0 {
		return nil, false
	}
	live, err := r.Store.GetDeployment(ctx, r.env.LiveDeploymentID)
	if err != nil {
		return nil, false
	}
	return r.Git.Changed(ctx, r.remote, live.CommitSHA, r.dep.CommitSHA)
}

// watchPaths defaults to the build context: anything in it can end up in the
// image.
func watchPaths(s core.Service) []string {
	if len(s.WatchPaths) == 0 {
		return []string{s.Context, s.Root, s.Dockerfile}
	}
	return append([]string{s.Root, s.Dockerfile}, s.WatchPaths...)
}

func touches(files, prefixes []string) bool {
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		p = path.Clean(p)
		if p == "." {
			if len(files) > 0 {
				return true
			}
			continue
		}
		if slices.ContainsFunc(files, func(f string) bool { return f == p || strings.HasPrefix(f, p+"/") }) {
			return true
		}
	}
	return false
}

// release runs each service's release command with the new image.
func (r *run) release(ctx context.Context) error {
	started := false
	for _, s := range r.out.Services {
		cmd := r.byName[s.Name].ReleaseCommand
		if cmd == "" || s.Strategy == core.StrategyJob {
			continue
		}
		if !started {
			if err := r.setStatus(ctx, core.DeployReleasing, ""); err != nil {
				return err
			}
			started = true
		}
		r.say("\nRelease command for %s: %s", s.Name, cmd)
		if err := r.stack.run(ctx, r.log, s.Compose, cmd); err != nil {
			return fmt.Errorf("release command for %s: %w", s.Name, err)
		}
	}
	return nil
}

// removeOldImages keeps what the last few versions need.
func (r *run) removeOldImages(ctx context.Context) error {
	keep, err := r.Store.ImagesToKeep(ctx, r.env.ID, KeepImages)
	if err != nil {
		return err
	}
	have, err := r.Docker.Output(ctx, "image", "ls", "--format", "{{.Repository}}:{{.Tag}}",
		"--filter", "reference="+imagePrefix(r.project.Slug, r.env.Name)+"*")
	if err != nil {
		return err
	}
	var errs []error
	for _, img := range strings.Fields(have) {
		if !slices.Contains(keep, img) {
			errs = append(errs, r.Builder.RemoveImage(ctx, img))
		}
	}
	return errors.Join(errs...)
}

func imagePrefix(slug string, env core.EnvName) string {
	return "shiplet/" + slug + "/" + string(env) + "/"
}

func composeBuild(out core.RenderOutput, service string) *core.ComposeBuild {
	for _, s := range out.Services {
		if s.Name == service {
			return s.Build
		}
	}
	return nil
}

// inside joins a repo-relative path to dir and makes sure it stays there,
// also after following symlinks.
func inside(dir, p string) (string, error) {
	if p == "" {
		p = "."
	}
	if !filepath.IsLocal(filepath.FromSlash(p)) {
		return "", fmt.Errorf("%s is outside the repository", strconv.Quote(p))
	}
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, p))
	if err != nil {
		return "", fmt.Errorf("%s does not exist in the repository", strconv.Quote(p))
	}
	if full != base && !strings.HasPrefix(full, base+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository", strconv.Quote(p))
	}
	return full, nil
}

func rel(base, p string) string {
	if b, err := filepath.EvalSymlinks(base); err == nil {
		base = b
	}
	out, err := filepath.Rel(base, p)
	if err != nil {
		return p
	}
	return out
}
