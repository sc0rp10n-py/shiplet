package templates_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
	"github.com/sc0rp10n-py/shiplet/templates"
)

// These tests build and run real images. They need Docker and are skipped
// unless SHIPLET_DOCKER_TESTS=1. Everything they create is named
// "shiplet-test-<run>-..." and removed afterwards.

func needDocker(t *testing.T) {
	t.Helper()
	if os.Getenv("SHIPLET_DOCKER_TESTS") != "1" {
		t.Skip("set SHIPLET_DOCKER_TESTS=1 to run Docker tests")
	}
}

var runID = fmt.Sprint(time.Now().UnixNano() % 1e9)

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func tail(s string) string {
	if len(s) > 3000 {
		return "..." + s[len(s)-3000:]
	}
	return s
}

// buildImage renders tc into a Dockerfile outside ctxDir, builds it and
// returns the image name. secret is the content of the build secret file.
func buildImage(t *testing.T, name, ctxDir string, tc core.Toolchain, secret, hash string) string {
	t.Helper()
	df, err := templates.Dockerfile(tc)
	if err != nil {
		t.Fatalf("Dockerfile: %v", err)
	}
	tmp := t.TempDir()
	dfPath := filepath.Join(tmp, "Dockerfile")
	must(t, os.WriteFile(dfPath, df, 0o600))
	must(t, os.WriteFile(dfPath+".dockerignore", templates.Dockerignore(), 0o600))
	image := fmt.Sprintf("shiplet-test-%s-%s:t", runID, name)
	args := []string{"buildx", "build", "--load", "--progress", "plain",
		"-f", dfPath, "-t", image, "--build-arg", core.BuildHashArg + "=" + hash}
	if secret != "" {
		sp := filepath.Join(tmp, "secret.env")
		must(t, os.WriteFile(sp, []byte(secret), 0o600))
		args = append(args, "--secret", "id="+core.BuildSecretID+",src="+sp)
	}
	args = append(args, ctxDir)
	t.Cleanup(func() { docker(t, "rmi", "-f", image) })
	if out, err := docker(t, args...); err != nil {
		t.Fatalf("build failed: %v\n%s\n--- Dockerfile\n%s", err, tail(out), df)
	}
	return image
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// runContainer starts the image the way Shiplet will: no capabilities,
// no-new-privileges, PORT set, published on a random loopback port.
func runContainer(t *testing.T, name, image string, port int) string {
	t.Helper()
	cname := fmt.Sprintf("shiplet-test-%s-%s", runID, name)
	args := []string{"run", "-d", "--name", cname, "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", fmt.Sprintf("PORT=%d", port), "-e", "GREETING=hi"}
	if port > 0 {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1::%d", port))
	}
	args = append(args, image)
	t.Cleanup(func() { docker(t, "rm", "-f", cname) })
	if out, err := docker(t, args...); err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	return cname
}

func hostPort(t *testing.T, cname string, port int) string {
	t.Helper()
	out, err := docker(t, "port", cname, fmt.Sprint(port))
	if err != nil {
		t.Fatalf("docker port: %v\n%s", err, out)
	}
	line := strings.Fields(strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]))
	return line[len(line)-1]
}

func get(t *testing.T, cname, addr string) string {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return string(body)
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			logs, _ := docker(t, "logs", cname)
			t.Fatalf("no answer from %s: %v\nlogs:\n%s", addr, err, tail(logs))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func notRoot(t *testing.T, cname string) {
	t.Helper()
	out, err := docker(t, "exec", cname, "id", "-u")
	if err != nil {
		t.Fatalf("id -u: %v\n%s", err, out)
	}
	if uid := strings.TrimSpace(out); uid == "0" || uid == "" {
		t.Fatalf("container runs as uid %q", uid)
	}
}

var examples = []string{
	"nextjs-single", "react-single", "flask-single", "fastapi-single", "fastify-single",
	"fullstack", "pnpm-workspace", // fullstack-compose has its own Dockerfiles
}

func TestDockerExamples(t *testing.T) {
	needDocker(t)
	for _, ex := range examples {
		exDir, _ := filepath.Abs(filepath.Join("..", "examples", ex))
		res, err := scan.Scan(os.DirFS(exDir))
		must(t, err)
		for _, p := range res.Services {
			svc := p.Service
			t.Run(ex+"/"+svc.Name, func(t *testing.T) {
				tc, err := scan.Toolchain(os.DirFS(exDir), svc)
				must(t, err)
				name := ex + "-" + svc.Name
				image := buildImage(t, name, filepath.Join(exDir, svc.Context), tc, "", "h0")
				cname := runContainer(t, name, image, portOf(svc, tc))
				if svc.Type == core.ServiceWorker {
					checkWorker(t, cname)
				} else {
					body := get(t, cname, hostPort(t, cname, tc.Port))
					if svc.Framework == core.FrameworkReact {
						if !strings.Contains(body, `<div id="root">`) {
							t.Fatalf("unexpected body: %s", body)
						}
						checkSPA(t, hostPort(t, cname, tc.Port), body)
					} else if !strings.Contains(body, "hi") {
						t.Fatalf("body does not contain GREETING: %s", body)
					}
				}
				notRoot(t, cname)
			})
		}
	}
}

func portOf(svc core.Service, tc core.Toolchain) int {
	if svc.Type == core.ServiceWorker {
		return 0
	}
	return tc.Port
}

func checkWorker(t *testing.T, cname string) {
	t.Helper()
	time.Sleep(7 * time.Second)
	out, err := docker(t, "inspect", "-f", "{{.State.Running}}", cname)
	if err != nil || strings.TrimSpace(out) != "true" {
		logs, _ := docker(t, "logs", cname)
		t.Fatalf("worker is not running: %v %s\nlogs:\n%s", err, out, tail(logs))
	}
	logs, _ := docker(t, "logs", cname)
	if !strings.Contains(logs, "tick") {
		t.Fatalf("worker did not log: %s", logs)
	}
}

// scanOne scans a folder that holds one service and returns its toolchain.
func scanOne(t *testing.T, dir string) (core.Service, core.Toolchain) {
	t.Helper()
	res, err := scan.Scan(os.DirFS(dir))
	must(t, err)
	if len(res.Services) != 1 {
		t.Fatalf("want one service in %s, got %d", dir, len(res.Services))
	}
	svc := res.Services[0].Service
	tc, err := scan.Toolchain(os.DirFS(dir), svc)
	must(t, err)
	return svc, tc
}

func TestDockerVariants(t *testing.T) {
	needDocker(t)
	variants := []string{
		"yarn1-fastify", "yarn-berry-fastify", "bun-fastify",
		"uv-fastapi", "poetry-fastapi", "pyproject-fastapi",
	}
	for _, v := range variants {
		t.Run(v, func(t *testing.T) {
			dir, _ := filepath.Abs(filepath.Join("..", "internal", "scan", "testdata", "variants", v))
			_, tc := scanOne(t, dir)
			image := buildImage(t, v, dir, tc, "", "h0")
			cname := runContainer(t, v, image, tc.Port)
			if body := get(t, cname, hostPort(t, cname, tc.Port)); !strings.Contains(body, "hi") {
				t.Fatalf("unexpected body %q", body)
			}
			notRoot(t, cname)
		})
	}
}

// A build step switches on the prune of dev dependencies. The app must still
// start afterwards, for npm and for pnpm workspaces.
func TestDockerPrune(t *testing.T) {
	needDocker(t)
	cases := []struct{ name, dir, service string }{
		{"npm", "fastify-single", ""},
		{"pnpm", "pnpm-workspace", "api"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := filepath.Abs(filepath.Join("..", "examples", c.dir))
			res, err := scan.Scan(os.DirFS(dir))
			must(t, err)
			for _, p := range res.Services {
				if c.service != "" && p.Service.Name != c.service {
					continue
				}
				svc := p.Service
				svc.BuildCommand = "node --version"
				tc, err := scan.Toolchain(os.DirFS(dir), svc)
				must(t, err)
				image := buildImage(t, "prune-"+c.name, filepath.Join(dir, svc.Context), tc, "", "h0")
				cname := runContainer(t, "prune-"+c.name, image, tc.Port)
				if body := get(t, cname, hostPort(t, cname, tc.Port)); !strings.Contains(body, "hi") {
					t.Fatalf("unexpected body %q", body)
				}
			}
		})
	}
}

// copyTree copies a folder, skipping nothing.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	must(t, filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	}))
}

// Local state and secrets in the repo must not reach the image, although the
// Dockerfile is outside the context.
func TestDockerIgnore(t *testing.T) {
	needDocker(t)
	dir := t.TempDir()
	src, _ := filepath.Abs("../examples/flask-single")
	copyTree(t, src, dir)
	for p, content := range map[string]string{
		".env":                      "SECRET=leak",
		"sub/.env.production":       "SECRET=leak",
		"node_modules/pkg/index.js": "leak",
		".git/config":               "leak",
		"__pycache__/x.pyc":         "leak",
		".venv/pyvenv.cfg":          "leak",
		"keep.txt":                  "kept",
	} {
		full := filepath.Join(dir, p)
		must(t, os.MkdirAll(filepath.Dir(full), 0o755))
		must(t, os.WriteFile(full, []byte(content), 0o644))
	}
	_, tc := scanOne(t, dir)
	tc.StartCommand = "find /app -type f -o -type d"
	image := buildImage(t, "ignore", dir, tc, "", "h0")
	out, err := docker(t, "run", "--rm", image)
	must(t, err)
	if !strings.Contains(out, "keep.txt") {
		t.Fatalf("source files missing:\n%s", out)
	}
	for _, bad := range []string{".env", "node_modules", ".git", "__pycache__", ".venv"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%s reached the image:\n%s", bad, out)
		}
	}
}

// A standalone Next.js app without a public folder must still build.
func TestDockerNextNoPublic(t *testing.T) {
	needDocker(t)
	dir := t.TempDir()
	src, _ := filepath.Abs("../examples/nextjs-single")
	copyTree(t, src, dir)
	must(t, os.RemoveAll(filepath.Join(dir, "public")))
	_, tc := scanOne(t, dir)
	if !tc.Standalone {
		t.Fatal("expected standalone output")
	}
	image := buildImage(t, "next-nopublic", dir, tc, "", "h0")
	cname := runContainer(t, "next-nopublic", image, tc.Port)
	addr := hostPort(t, cname, tc.Port)
	body := get(t, cname, addr)
	// Static files come from .next/static, which the standalone copy needs.
	m := regexp.MustCompile(`/_next/static/[^"]+\.js`).FindString(body)
	if m == "" {
		t.Fatalf("no static script in page: %s", body)
	}
	resp, err := http.Get("http://" + addr + m)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("static file %s: status %d", m, resp.StatusCode)
	}
}

// Build-time values come from the secret; the hash arg makes a changed value
// rebuild the step. The value must not show up in the image history.
func TestDockerBuildSecretAndHash(t *testing.T) {
	needDocker(t)
	dir, _ := filepath.Abs("../examples/react-single")
	_, tc := scanOne(t, dir)

	bundle := func(image string) string {
		out, err := docker(t, "run", "--rm", "--entrypoint", "sh", image, "-c", "cat /srv/assets/*.js")
		must(t, err)
		return out
	}
	first := buildImage(t, "hash-a", dir, tc, "VITE_GREETING='first-value'\n", "hash-a")
	if !strings.Contains(bundle(first), "first-value") {
		t.Fatal("bundle does not contain the first value")
	}
	second := buildImage(t, "hash-b", dir, tc, "VITE_GREETING='second-value'\n", "hash-b")
	b := bundle(second)
	if !strings.Contains(b, "second-value") || strings.Contains(b, "first-value") {
		t.Fatal("changing the secret and the hash did not change the bundle")
	}
	for _, image := range []string{first, second} {
		hist, err := docker(t, "history", "--no-trunc", "--format", "{{.CreatedBy}}", image)
		must(t, err)
		if strings.Contains(hist, "first-value") || strings.Contains(hist, "second-value") {
			t.Fatalf("build value appears in image history:\n%s", hist)
		}
	}
}

// checkSPA checks the static server: app routes fall back to index.html,
// hashed assets are cached for long and the HTML is always checked again.
func checkSPA(t *testing.T, addr, index string) {
	t.Helper()
	fetch := func(p string) (*http.Response, string) {
		resp, err := http.Get("http://" + addr + p)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	resp, body := fetch("/some/deep/route")
	if resp.StatusCode != 200 || body != index {
		t.Errorf("no SPA fallback: status %d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("index.html Cache-Control = %q", cc)
	}
	asset := regexp.MustCompile(`/assets/[^"]+\.js`).FindString(index)
	if asset == "" {
		t.Fatalf("no asset in page: %s", index)
	}
	resp, _ = fetch(asset)
	if cc := resp.Header.Get("Cache-Control"); resp.StatusCode != 200 || !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
		t.Errorf("asset %s: status %d Cache-Control %q", asset, resp.StatusCode, cc)
	}
}
