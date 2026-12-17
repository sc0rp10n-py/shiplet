package ops

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/rollout"
)

// These tests use the real Docker daemon. Everything they create is named
// shiplet-test-<random>..., and exactly those names are removed afterwards.

func dockerRig(t *testing.T) (*rig, string) {
	t.Helper()
	if os.Getenv("SHIPLET_DOCKER_TESTS") != "1" {
		t.Skip("set SHIPLET_DOCKER_TESTS=1 to run Docker tests")
	}
	if err := exec.Command("docker", "version").Run(); err != nil {
		t.Skip("docker is not available:", err)
	}
	r := newRig(t)
	id := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	name := "shiplet-test-" + id
	r.c.docker = rollout.Docker{}
	// Only look at images of this test, not at other shiplet/* images that
	// other tests on this machine may have.
	r.c.imagePrefix = "shiplet/" + name + "/"
	r.c.MinImageAge = 0
	return r, name
}

func docker(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// tinyImage builds an image without layers. The label makes each one unique.
func tinyImage(t *testing.T, ref string) {
	t.Helper()
	docker(t, fmt.Sprintf("FROM scratch\nLABEL shiplet-test-id=%q\n", ref), "build", "--quiet", "-t", ref, "-")
	t.Cleanup(func() { exec.Command("docker", "image", "rm", ref).Run() })
}

func imageExists(ref string) bool {
	return exec.Command("docker", "image", "inspect", ref).Run() == nil
}

func TestDockerImageCleanup(t *testing.T) {
	r, name := dockerRig(t)
	ctx := context.Background()
	repo := "shiplet/" + name + "/app/prod/api"
	live, stale, untracked, inUse, recordedOld := repo+":live", repo+":stale", repo+":untracked", repo+":inuse", name+"-registry/app:old"
	otherNamespace := "shiplet/" + name + "-other/app/prod/api:v1" // looks like ours, is outside the prefix under test
	unrelated := name + "-other:1"
	for _, ref := range []string{live, stale, untracked, inUse, recordedOld, otherNamespace, unrelated} {
		tinyImage(t, ref)
	}
	// A second tag of the live image that nothing records: only the tag goes.
	docker(t, "", "image", "tag", live, repo+":live-alias")
	t.Cleanup(func() { exec.Command("docker", "image", "rm", repo+":live-alias").Run() })

	// A container uses one of the old images.
	container := name + "-c"
	docker(t, "", "create", "--name", container, inUse, "/nothing")
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", container).Run() })

	a := r.newApp(t, "app", 1, "api")
	// Enough history that "stale" and the registry image fall out of the last five.
	r.deploy(t, a, core.DeployReplaced, map[string]string{"api": recordedOld})
	r.deploy(t, a, core.DeployFailed, map[string]string{"api": stale})
	r.deploy(t, a, core.DeployLive, map[string]string{"api": live})

	var rep Report
	if err := r.c.cleanImages(ctx, &rep); err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]bool{
		live: true, repo + ":live-alias": false, stale: false, untracked: false, inUse: true,
		recordedOld: true, otherNamespace: true, unrelated: true,
	} {
		if got := imageExists(ref); got != want {
			t.Errorf("%s exists = %v, want %v", ref, got, want)
		}
	}
	if rep.Images != 3 {
		t.Errorf("report: %+v", rep)
	}

	// Images with other names stay, even when the database lists them and they
	// are out of the keep window.
	for i := 0; i < 5; i++ {
		ref := fmt.Sprintf("%s:v%d", repo, i)
		tinyImage(t, ref)
		r.deploy(t, a, core.DeployReplaced, map[string]string{"api": ref})
	}
	rep = Report{}
	if err := r.c.cleanImages(ctx, &rep); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{recordedOld, live, inUse, otherNamespace, unrelated, repo + ":v0", repo + ":v4"} {
		if !imageExists(ref) {
			t.Errorf("%s was removed", ref)
		}
	}
}

func TestDockerFreshImagesAreLeftAlone(t *testing.T) {
	r, name := dockerRig(t)
	ref := "shiplet/" + name + "/app/prod/api:just-built"
	tinyImage(t, ref)
	r.c.MinImageAge = time.Hour
	var rep Report
	if err := r.c.cleanImages(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	if !imageExists(ref) {
		t.Fatal("an image tagged a minute ago was removed; a running deploy may still need it")
	}
	r.c.MinImageAge = 0
	if err := r.c.cleanImages(context.Background(), &rep); err != nil {
		t.Fatal(err)
	}
	if imageExists(ref) {
		t.Fatal("an unrecorded image was kept without a reason")
	}
}

func TestDockerStatusSeesOurContainers(t *testing.T) {
	r, name := dockerRig(t)
	img := "shiplet/" + name + "/app/prod/api:v1"
	tinyImage(t, img)
	r.c.imagePrefix = "shiplet/" + name + "/"
	proxy := &fakeProxy{running: true}
	c := newCollector(Deps{Cfg: r.cfg, Proxy: proxy, BuilderName: name}, r.c)
	c.docker = rollout.Docker{}

	// A container that can run: reuse an image that is on the machine already.
	base := "nginx:stable-alpine"
	if !imageExists(base) {
		t.Skip(base + " is not available locally")
	}
	cname := name + "-run"
	docker(t, "", "run", "-d", "--name", cname,
		"--label", "shiplet.project="+name, "--label", "shiplet.env=prod", "--label", "shiplet.service=api", base)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", cname).Run() })
	time.Sleep(time.Second)

	s, err := c.Status(context.Background())
	// The builder of this test does not exist, so the cache size is missing.
	if err == nil || !strings.Contains(err.Error(), "build cache") {
		t.Fatalf("err = %v", err)
	}
	if s.ImagesBytes < 0 {
		t.Fatal("images")
	}
	var found bool
	for _, sv := range s.Services {
		if sv.Project == name {
			found = true
			if sv.State != "running" || sv.Env != "prod" || sv.Service != "api" || sv.Memory <= 0 {
				t.Fatalf("service = %+v", sv)
			}
		}
	}
	if !found {
		t.Fatalf("container not listed: %+v", s.Services)
	}
	if !s.CaddyRunning || s.DiskTotal == 0 {
		t.Fatalf("status = %+v", s)
	}
}
