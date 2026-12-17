package rollout

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// PlannedBuild is one image for GitHub Actions to build.
type PlannedBuild struct {
	Service string `json:"service"`
	// Reuse is the image to keep when nothing relevant changed. The other
	// fields are empty then.
	Reuse string `json:"reuse,omitempty"`
	// Tag is the image tag, without a repository.
	Tag string `json:"tag,omitempty"`
	// Repo-relative paths. Dockerfile is empty when DockerfileBody is set.
	Context        string            `json:"context,omitempty"`
	Dockerfile     string            `json:"dockerfile,omitempty"`
	DockerfileBody string            `json:"dockerfileBody,omitempty"`
	Target         string            `json:"target,omitempty"`
	Args           map[string]string `json:"args,omitempty"`
	// Secrets are build-time values. Runtime-only values are never included.
	Secrets map[string]string `json:"secrets,omitempty"`
}

// PlanBuilds works out what has to be built for a commit, with the same
// rules as a build on the server. The caller must have checked that whoever
// asks may see the project's build-time values.
func (e *Engine) PlanBuilds(ctx context.Context, p core.Project, env core.Environment, sha string) ([]PlannedBuild, error) {
	r := &run{Engine: e, project: p, env: env, log: io.Discard}
	if err := r.load(ctx); err != nil {
		return nil, err
	}
	defer r.cleanupFiles()
	if _, err := r.checkOut(ctx, sha, fmt.Sprintf("plan-%d", time.Now().UnixNano())); err != nil {
		return nil, err
	}
	// Same settings as the deploy will use, but nothing is saved from here.
	if err := r.applyConfig(ctx, false); err != nil {
		return nil, err
	}
	draft, err := r.draft(ctx)
	if err != nil {
		return nil, err
	}
	live, err := r.liveImages(ctx)
	if err != nil {
		return nil, err
	}
	changed, known := r.changedFiles(ctx)

	var out []PlannedBuild
	for _, s := range r.services {
		if s.Framework == core.FrameworkImage {
			continue
		}
		req, hash, err := r.buildRequest(s, composeBuild(draft, s.Name))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		if img := live[s.ID]; known && r.reusable(ctx, s, img, hash, changed) {
			out = append(out, PlannedBuild{Service: s.Name, Reuse: img})
			continue
		}
		b := PlannedBuild{
			Service: s.Name, Tag: req.Tag[strings.LastIndex(req.Tag, ":")+1:],
			Context: rel(r.checkout, req.ContextDir), DockerfileBody: string(req.DockerfileBody),
			Target: req.Target, Args: req.Args, Secrets: req.Secrets,
		}
		if req.DockerfilePath != "" {
			b.Dockerfile = rel(r.checkout, req.DockerfilePath)
		}
		out = append(out, b)
	}
	return out, nil
}
