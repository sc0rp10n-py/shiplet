package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

type fakeImage struct {
	id     string
	size   int64
	tagged time.Time
}

type fakeContainer struct {
	id, imageID string
	mounts      []string
	// labels and state are used by the status tests.
	project, env, service, state string
}

// fakeDocker answers the few Docker commands that cleanup and status use.
type fakeDocker struct {
	mu         sync.Mutex
	images     map[string]fakeImage // reference -> image
	containers []fakeContainer
	removed    []string
	failOn     string // fail commands that start with this word
	infoRoot   string
	buildx     string // output of "buildx du"
	stats      string // output of "stats"
	statsCalls int
	statsFail  int // fail this many "stats" calls first, like a container that just stopped
	calls      [][]string
}

func newFakeDocker() *fakeDocker { return &fakeDocker{images: map[string]fakeImage{}} }

func (f *fakeDocker) add(ref, id string, age time.Duration) {
	f.images[ref] = fakeImage{id: "sha256:" + id, size: 1000, tagged: time.Now().Add(-age)}
}

func (f *fakeDocker) has(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.images[ref]
	return ok
}

func (f *fakeDocker) removedRefs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.removed...)
	sort.Strings(out)
	return out
}

func (f *fakeDocker) Output(ctx context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, args)
	if f.failOn != "" && args[0] == f.failOn {
		return "", errors.New("docker " + args[0] + ": boom")
	}
	switch args[0] {
	case "image":
		return f.image(args[1:])
	case "ps":
		return f.ps(args[1:])
	case "container":
		return f.inspectContainers(args[len(args)-containerCount(args):])
	case "info":
		return f.infoRoot, nil
	case "buildx":
		if f.buildx == "" {
			return "", errors.New("no builder")
		}
		return f.buildx, nil
	case "stats":
		f.statsCalls++
		if f.statsCalls <= f.statsFail {
			return "", errors.New("docker stats: exit status 1: EOF")
		}
		return f.stats, nil
	}
	return "", fmt.Errorf("fake docker: unexpected command %v", args)
}

// containerCount is how many trailing arguments of "container inspect" are IDs.
func containerCount(args []string) int {
	n := 0
	for i := len(args) - 1; i >= 0 && !strings.HasPrefix(args[i], "{{") && args[i] != "--format"; i-- {
		n++
	}
	return n
}

func (f *fakeDocker) image(args []string) (string, error) {
	switch args[0] {
	case "ls":
		var lines []string
		for ref := range f.images {
			i := strings.LastIndex(ref, ":")
			if strings.Contains(ref, "@") || i < 0 {
				continue
			}
			lines = append(lines, ref[:i]+"|"+ref[i+1:])
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n"), nil
	case "inspect":
		ref := args[len(args)-1]
		img, ok := f.images[ref]
		if !ok {
			return "", errors.New("Error response from daemon: No such image: " + ref)
		}
		tagged := "0001-01-01T00:00:00Z"
		if !img.tagged.IsZero() {
			tagged = img.tagged.UTC().Format(time.RFC3339Nano)
		}
		b, _ := json.Marshal(map[string]any{"Id": img.id, "Size": img.size, "Metadata": map[string]any{"LastTagTime": tagged}})
		return string(b), nil
	case "rm":
		ref := args[len(args)-1]
		if _, ok := f.images[ref]; !ok {
			return "", errors.New("No such image: " + ref)
		}
		delete(f.images, ref)
		f.removed = append(f.removed, ref)
		return "Untagged: " + ref, nil
	}
	return "", fmt.Errorf("fake docker: unexpected image command %v", args)
}

func (f *fakeDocker) ps(args []string) (string, error) {
	var lines []string
	for _, c := range f.containers {
		if contains(args, "-q") && contains(args, "--filter") {
			if c.project != "" && c.state == "running" {
				lines = append(lines, c.id)
			}
		} else if contains(args, "--filter") {
			if c.project == "" {
				continue
			}
			lines = append(lines, strings.Join([]string{c.id, c.state, c.project, c.env, c.service}, "|"))
		} else {
			lines = append(lines, c.id)
		}
	}
	return strings.Join(lines, "\n"), nil
}

func (f *fakeDocker) inspectContainers(ids []string) (string, error) {
	var lines []string
	for _, id := range ids {
		for _, c := range f.containers {
			if c.id != id {
				continue
			}
			var mounts []map[string]string
			for _, m := range c.mounts {
				mounts = append(mounts, map[string]string{"Type": "bind", "Source": m})
			}
			b, _ := json.Marshal(mounts)
			lines = append(lines, c.imageID+"\t"+string(b))
		}
	}
	return strings.Join(lines, "\n"), nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type fakeBuilder struct {
	mu    sync.Mutex
	calls []int64
	err   error
	after func() // runs when a prune happens
}

func (b *fakeBuilder) Build(context.Context, core.BuildRequest, io.Writer) error { return nil }
func (b *fakeBuilder) ImageExists(context.Context, string) (bool, error)         { return false, nil }
func (b *fakeBuilder) RemoveImage(context.Context, string) error                 { return nil }

func (b *fakeBuilder) PruneCache(_ context.Context, maxBytes int64) error {
	b.mu.Lock()
	b.calls = append(b.calls, maxBytes)
	after := b.after
	b.mu.Unlock()
	if after != nil {
		after()
	}
	return b.err
}
