package ops

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/worker"
)

// statusTTL is how long a result is reused. The dashboard polls, and a
// `docker stats` call takes a second or two.
const statusTTL = 5 * time.Second

// Collector gathers the server numbers for worker.Status. Results are cached
// for a few seconds, and callers that arrive during a computation share it.
type Collector struct {
	proxy       core.Proxy
	docker      dockerCLI
	cleaner     *Cleaner
	builderName string
	dataDir     string
	meminfo     string // path of /proc/meminfo; tests change it
	now         func() time.Time

	mu       sync.Mutex
	cached   worker.Status
	cachedAt time.Time
	cachedEr error
	flight   *flight // computation in progress, if any
}

type flight struct {
	done chan struct{}
}

func newCollector(d Deps, c *Cleaner) *Collector {
	return &Collector{
		proxy: d.Proxy, docker: d.Docker, cleaner: c, builderName: d.BuilderName,
		dataDir: d.Cfg.DataDir, meminfo: "/proc/meminfo", now: time.Now,
	}
}

// Status returns the server numbers. When one source fails the others are
// still filled in, and the error says what is missing.
func (c *Collector) Status(ctx context.Context) (worker.Status, error) {
	c.mu.Lock()
	if !c.cachedAt.IsZero() && c.now().Sub(c.cachedAt) < statusTTL {
		s, err := c.cached, c.cachedEr
		c.mu.Unlock()
		return s, err
	}
	f := c.flight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		c.flight = f
		go c.compute(f)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.cached, c.cachedEr
	case <-ctx.Done():
		return worker.Status{}, ctx.Err()
	}
}

// compute runs on its own context, so one caller giving up does not spoil
// the result for the others.
func (c *Collector) compute(f *flight) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := c.collect(ctx)
	c.mu.Lock()
	c.cached, c.cachedEr, c.cachedAt = s, err, c.now()
	c.flight = nil
	c.mu.Unlock()
	close(f.done)
}

// collect reads every source at the same time.
func (c *Collector) collect(ctx context.Context) (worker.Status, error) {
	var s worker.Status
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
				mu.Unlock()
			}
		}()
	}
	run("caddy", func() error {
		if c.proxy == nil {
			return nil
		}
		ok, err := c.proxy.Running(ctx)
		s.CaddyRunning = ok // only this goroutine writes the field
		return err
	})
	run("memory", func() error {
		total, used, err := readMemory(c.meminfo)
		s.MemoryTotal, s.MemoryUsed = total, used
		return err
	})
	run("disk", func() error {
		total, free, err := diskUsage(c.dataDir)
		s.DiskTotal, s.DiskUsed = total, total-free
		return err
	})
	run("images", func() error {
		n, err := c.imageBytes(ctx)
		s.ImagesBytes = n
		return err
	})
	run("build cache", func() error {
		n, err := c.cacheBytes(ctx)
		s.BuildCacheBytes = n
		return err
	})
	run("containers", func() error {
		list, err := c.containers(ctx)
		s.Services = list
		return err
	})
	wg.Wait()
	if s.Services == nil {
		s.Services = []worker.ServiceStatus{}
	}
	return s, errors.Join(errs...)
}

// readMemory reads /proc/meminfo. Used is total minus what can be reclaimed.
// This is the host's memory, even from inside a container.
func readMemory(path string) (total, used int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	var avail, free, buffers, cached int64 = -1, 0, 0, 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "MemTotal":
			total = kb * 1024
		case "MemAvailable":
			avail = kb * 1024
		case "MemFree":
			free = kb * 1024
		case "Buffers":
			buffers = kb * 1024
		case "Cached":
			cached = kb * 1024
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, err
	}
	if total == 0 {
		return 0, 0, errors.New("no MemTotal in " + path)
	}
	if avail < 0 {
		avail = free + buffers + cached
	}
	return total, max(total-avail, 0), nil
}

// imageBytes adds up the size of our images. Layers shared by two of them are
// counted once per image ID, not once per tag.
func (c *Collector) imageBytes(ctx context.Context) (int64, error) {
	list, err := c.cleaner.ourImages(ctx)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	var sum int64
	for _, img := range list {
		if !seen[img.ID] {
			seen[img.ID] = true
			sum += img.Size
		}
	}
	return sum, nil
}

// cacheBytes reads the total of Shiplet's own builder from `buildx du`.
func (c *Collector) cacheBytes(ctx context.Context) (int64, error) {
	out, err := c.docker.Output(ctx, "buildx", "du", "--builder", c.builderName)
	if err != nil {
		return 0, err
	}
	return parseBuildxTotal(out)
}

func parseBuildxTotal(out string) (int64, error) {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Total:"); ok {
			return parseSize(v)
		}
	}
	return 0, errors.New("no total in buildx du output")
}

type containerInfo struct {
	id, state, project, env, service string
}

// containers lists our containers and adds memory and CPU of the running ones
// from one `docker stats` call.
func (c *Collector) containers(ctx context.Context) ([]worker.ServiceStatus, error) {
	out, err := c.docker.Output(ctx, "ps", "-a", "--no-trunc", "--filter", "label=shiplet.project", "--format",
		`{{.ID}}|{{.State}}|{{.Label "shiplet.project"}}|{{.Label "shiplet.env"}}|{{.Label "shiplet.service"}}`)
	if err != nil {
		return nil, err
	}
	var list []containerInfo
	var running []string
	for _, line := range strings.Split(out, "\n") {
		p := strings.Split(strings.TrimSpace(line), "|")
		if len(p) != 5 {
			continue
		}
		list = append(list, containerInfo{p[0], p[1], p[2], p[3], p[4]})
		if p[1] == "running" {
			running = append(running, p[0])
		}
	}
	stats, statsErr := c.stats(ctx, running)
	if statsErr != nil {
		// A container stopped between the two calls, as during a deploy or a
		// delete. Ask once more, for the ones still running.
		out, err := c.docker.Output(ctx, "ps", "-q", "--no-trunc", "--filter", "label=shiplet.project", "--filter", "status=running")
		if err == nil {
			stats, statsErr = c.stats(ctx, strings.Fields(out))
		}
	}

	result := make([]worker.ServiceStatus, 0, len(list))
	for _, ci := range list {
		st := worker.ServiceStatus{Project: ci.project, Env: ci.env, Service: ci.service, State: serviceState(ci.state)}
		if s, ok := stats[ci.id]; ok {
			st.Memory, st.CPUPercent = s.memory, s.cpu
		}
		result = append(result, st)
	}
	return result, statsErr
}

// serviceState maps Docker's states to the three the dashboard knows.
func serviceState(s string) string {
	switch s {
	case "running", "restarting":
		return s
	}
	return "exited"
}

type containerStat struct {
	memory int64
	cpu    float64
}

// stats runs one `docker stats --no-stream` for the given containers and
// returns the numbers by full container ID.
func (c *Collector) stats(ctx context.Context, ids []string) (map[string]containerStat, error) {
	out := map[string]containerStat{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]string{"stats", "--no-stream", "--no-trunc", "--format", "{{json .}}"}, ids...)
	raw, err := c.docker.Output(ctx, args...)
	if err != nil {
		return out, err
	}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var v struct{ ID, CPUPerc, MemUsage string }
		if json.Unmarshal([]byte(line), &v) != nil {
			continue
		}
		used, _, _ := strings.Cut(v.MemUsage, "/")
		mem, _ := parseSize(used)
		cpu, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v.CPUPerc), "%"), 64)
		out[v.ID] = containerStat{memory: mem, cpu: cpu}
	}
	return out, nil
}
