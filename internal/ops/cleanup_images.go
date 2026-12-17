package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/rollout"
)

// localImage is one image reference on this server.
type localImage struct {
	Ref    string
	ID     string
	Size   int64
	Tagged time.Time // when the reference was last applied; zero if unknown
}

// cleanImages removes our images that no environment keeps and no container
// uses. "Ours" means a reference under imagePrefix: everything Shiplet builds
// or pulls for a deployment gets such a name. Other images on the server are
// never looked at, whatever the database says.
//
// The keep list and the container list are both worked out before the first
// removal. If either cannot be computed, nothing is removed.
func (c *Cleaner) cleanImages(ctx context.Context, rep *Report) error {
	keep, err := c.keepImages(ctx)
	if err != nil {
		return fmt.Errorf("work out which images to keep (nothing removed): %w", err)
	}
	facts, err := c.containerFacts(ctx)
	if err != nil {
		return fmt.Errorf("list containers (nothing removed): %w", err)
	}
	ours, err := c.ourImages(ctx)
	if err != nil {
		return fmt.Errorf("list images (nothing removed): %w", err)
	}

	failed := 0
	now := c.now()
	for _, img := range ours {
		switch {
		case keep[img.Ref]:
		case facts.imageIDs[img.ID]:
		case !img.Tagged.IsZero() && now.Sub(img.Tagged) < c.MinImageAge:
		default:
			if _, err := c.docker.Output(ctx, "image", "rm", img.Ref); err != nil {
				// Usually a container appeared since the list was made.
				c.log.Warn("cleanup: could not remove image", "image", img.Ref, "err", err)
				failed++
				continue
			}
			c.log.Info("cleanup: removed image", "image", img.Ref)
			rep.Images++
		}
	}
	if failed > 0 {
		rep.Skipped = append(rep.Skipped, fmt.Sprintf("%d images could not be removed", failed))
	}
	return nil
}

// keepImages is the union of store.ImagesToKeep of every environment.
func (c *Cleaner) keepImages(ctx context.Context) (map[string]bool, error) {
	projects, err := c.st.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, p := range projects {
		envs, err := c.st.ListEnvironments(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range envs {
			list, err := c.st.ImagesToKeep(ctx, e.ID, rollout.KeepImages)
			if err != nil {
				return nil, err
			}
			for _, ref := range list {
				keep[ref] = true
			}
		}
	}
	return keep, nil
}

// ourImages returns the local images that are ours, one entry per reference.
func (c *Cleaner) ourImages(ctx context.Context) ([]localImage, error) {
	out, err := c.docker.Output(ctx, "image", "ls", "--format", "{{.Repository}}|{{.Tag}}")
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		repo, tag, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok || repo == "<none>" || tag == "<none>" || !strings.HasPrefix(repo, c.imagePrefix) {
			continue
		}
		refs = append(refs, repo+":"+tag)
	}
	return c.inspectImages(ctx, refs), nil
}

// inspectImages reads size, ID and tag time. References that are gone by
// now are left out.
func (c *Cleaner) inspectImages(ctx context.Context, refs []string) []localImage {
	var out []localImage
	for _, ref := range refs {
		raw, err := c.docker.Output(ctx, "image", "inspect", "--format", "{{json .}}", ref)
		if err != nil {
			continue
		}
		var v struct {
			ID       string `json:"Id"`
			Size     int64
			Metadata struct{ LastTagTime time.Time }
		}
		if json.Unmarshal([]byte(raw), &v) != nil || v.ID == "" {
			continue
		}
		img := localImage{Ref: ref, ID: v.ID, Size: v.Size}
		if v.Metadata.LastTagTime.Year() > 1 {
			img.Tagged = v.Metadata.LastTagTime
		}
		out = append(out, img)
	}
	return out
}

// containerFacts is what the existing containers use.
type containerFacts struct {
	imageIDs map[string]bool
	mounts   []string // host paths of bind mounts and volumes
}

// containerFacts inspects every container, running or not.
func (c *Cleaner) containerFacts(ctx context.Context) (containerFacts, error) {
	facts := containerFacts{imageIDs: map[string]bool{}}
	out, err := c.docker.Output(ctx, "ps", "-a", "-q", "--no-trunc")
	if err != nil {
		return facts, err
	}
	ids := strings.Fields(out)
	for len(ids) > 0 {
		n := min(len(ids), 50)
		args := append([]string{"container", "inspect", "--format", "{{.Image}}\t{{json .Mounts}}"}, ids[:n]...)
		ids = ids[n:]
		out, err := c.docker.Output(ctx, args...)
		if err != nil {
			return facts, err
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			image, mounts, ok := strings.Cut(line, "\t")
			if !ok {
				return facts, fmt.Errorf("unexpected container inspect line %q", line)
			}
			facts.imageIDs[image] = true
			var list []struct{ Source string }
			if err := json.Unmarshal([]byte(mounts), &list); err != nil {
				return facts, fmt.Errorf("container mounts: %w", err)
			}
			for _, m := range list {
				if m.Source != "" {
					facts.mounts = append(facts.mounts, m.Source)
				}
			}
		}
	}
	return facts, nil
}
