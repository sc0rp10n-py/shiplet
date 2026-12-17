package compose

import (
	"context"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// sharedRepo is the layout that failed in production: migrate builds the
// image and worker runs it by name without a build section of its own.
func sharedRepo(t *testing.T, migrateImage, workerImage string) string {
	return repo(t, map[string]string{
		"Dockerfile": "FROM scratch\n",
		"compose.yml": "services:\n" +
			"  migrate:\n    build: .\n    image: " + migrateImage + "\n    restart: 'no'\n" +
			"  worker:\n    image: " + workerImage + "\n",
	})
}

func sharedInput(t *testing.T, dir string) core.RenderInput {
	return baseInput(t, dir,
		core.Service{Name: "migrate", Type: core.ServiceWorker, Framework: core.FrameworkDocker},
		core.Service{Name: "worker", Type: core.ServiceWorker, Framework: core.FrameworkImage},
	)
}

func TestImageOnlyServiceUsesSiblingBuild(t *testing.T) {
	in := sharedInput(t, sharedRepo(t, "app-worker:latest", "app-worker:latest"))
	d := parse(t, renderOK(t, in))
	want := in.Images["migrate"]
	if got := d.Services["worker"]["image"]; got != want {
		t.Errorf("worker image %v, want %v", got, want)
	}
	if got := d.Services["worker"]["pull_policy"]; got != "never" {
		t.Errorf("worker pull_policy %v, want never", got)
	}
}

func TestSharedImageIgnoresImplicitLatest(t *testing.T) {
	in := sharedInput(t, sharedRepo(t, "app-worker", "app-worker:latest"))
	d := parse(t, renderOK(t, in))
	if got := d.Services["worker"]["image"]; got != in.Images["migrate"] {
		t.Errorf("worker image %v", got)
	}
}

func TestSharedImageNeedsTheSameTag(t *testing.T) {
	in := sharedInput(t, sharedRepo(t, "app-worker:latest", "app-worker:v2"))
	d := parse(t, renderOK(t, in))
	if got := d.Services["worker"]["image"]; got != "app-worker:v2" {
		t.Errorf("worker image %v, want its own", got)
	}
	if got := d.Services["worker"]["pull_policy"]; got == "never" {
		t.Error("an unrelated image must still be pulled")
	}
}

func TestSharedImageSkippedWhenTwoServicesBuildTheTag(t *testing.T) {
	dir := repo(t, map[string]string{
		"Dockerfile": "FROM scratch\n",
		"compose.yml": "services:\n" +
			"  a:\n    build: .\n    image: shared:latest\n" +
			"  b:\n    build: .\n    image: shared:latest\n" +
			"  worker:\n    image: shared:latest\n",
	})
	in := baseInput(t, dir,
		core.Service{Name: "a", Type: core.ServiceWorker, Framework: core.FrameworkDocker},
		core.Service{Name: "b", Type: core.ServiceWorker, Framework: core.FrameworkDocker},
		core.Service{Name: "worker", Type: core.ServiceWorker, Framework: core.FrameworkImage},
	)
	d := parse(t, renderOK(t, in))
	if got := d.Services["worker"]["image"]; got != "shared:latest" {
		t.Errorf("ambiguous tag was linked: %v", got)
	}
}

func TestSharedImageWorksWithPlaceholderImages(t *testing.T) {
	// The draft render uses "pending" for built services, before any build.
	in := sharedInput(t, sharedRepo(t, "app-worker:latest", "app-worker:latest"))
	in.Images = map[string]string{"migrate": "pending"}
	out, err := Render(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out.YAML), "image: pending") {
		t.Errorf("draft lost the placeholder:\n%s", out.YAML)
	}
}

func TestNormalizeImage(t *testing.T) {
	for in, want := range map[string]string{
		"app":                   "app:latest",
		"app:v1":                "app:v1",
		"localhost:5000/app":    "localhost:5000/app:latest",
		"localhost:5000/app:v1": "localhost:5000/app:v1",
		"app@sha256:abc":        "app@sha256:abc",
		"ghcr.io/acme/app":      "ghcr.io/acme/app:latest",
	} {
		if got := normalizeImage(in); got != want {
			t.Errorf("normalizeImage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInspectNotesSharedImage(t *testing.T) {
	dir := sharedRepo(t, "app-worker:latest", "app-worker:latest")
	props, _, err := Inspect(context.Background(), dir, "compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range props {
		if p.Service.Name != "worker" {
			continue
		}
		joined := strings.Join(p.Notes, "|")
		if !strings.Contains(joined, "Runs the image that migrate builds") || strings.Contains(joined, "prebuilt") {
			t.Errorf("notes %q", joined)
		}
		return
	}
	t.Fatal("no proposal for worker")
}
