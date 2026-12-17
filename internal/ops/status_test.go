package ops

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

type fakeProxy struct {
	mu      sync.Mutex
	running bool
	err     error
	calls   int
}

func (p *fakeProxy) Apply(context.Context, core.Site) error { return nil }
func (p *fakeProxy) Remove(context.Context, string) error   { return nil }
func (p *fakeProxy) Running(context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.running, p.err
}

const meminfo = `MemTotal:       16384000 kB
MemFree:         1000000 kB
MemAvailable:    6384000 kB
Buffers:          100000 kB
Cached:          2000000 kB
`

func newCollectorRig(t *testing.T) (*Collector, *rig, *fakeProxy) {
	t.Helper()
	r := newRig(t)
	proxy := &fakeProxy{running: true}
	c := newCollector(Deps{Cfg: r.cfg, Proxy: proxy, BuilderName: "shiplet"}, r.c)
	c.docker = r.docker
	c.meminfo = filepath.Join(shortDir(t), "meminfo")
	os.WriteFile(c.meminfo, []byte(meminfo), 0o644)
	r.docker.buildx = "ID\tRECLAIMABLE\tSIZE\nabc\ttrue\t1MB\n\nShared:\t1MB\nPrivate:\t76.15MB\nReclaimable:\t4.708GB\nTotal:\t\t4.708GB\n"
	return c, r, proxy
}

func TestStatus(t *testing.T) {
	c, r, _ := newCollectorRig(t)
	a := r.newApp(t, "app", 1, "api")
	r.docker.add("shiplet/app/prod/api:v1", "i1", time.Hour)
	r.docker.add("shiplet/app/prod/api:v2", "i1", time.Hour) // same image, second tag: counted once
	r.docker.add("shiplet/app/prod/api:v3", "i3", time.Hour)
	r.docker.add("postgres:17", "pg", time.Hour) // not ours
	r.deploy(t, a, core.DeployLive, map[string]string{"api": "shiplet/app/prod/api:v3"})
	r.docker.containers = []fakeContainer{
		{id: "aaa", state: "running", project: "app", env: "prod", service: "api"},
		{id: "bbb", state: "exited", project: "app", env: "prod", service: "worker"},
		{id: "ccc", state: "restarting", project: "app", env: "dev", service: "api"},
		{id: "ddd", state: "running"}, // not ours: no labels
	}
	r.docker.stats = `{"ID":"aaa","CPUPerc":"12.50%","MemUsage":"48.5MiB / 512MiB"}
{"ID":"ccc","CPUPerc":"0.00%","MemUsage":"1GiB / 2GiB"}`

	s, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !s.CaddyRunning {
		t.Error("caddy")
	}
	if s.MemoryTotal != 16384000*1024 || s.MemoryUsed != (16384000-6384000)*1024 {
		t.Errorf("memory = %d / %d", s.MemoryUsed, s.MemoryTotal)
	}
	if s.DiskTotal <= 0 || s.DiskUsed <= 0 || s.DiskUsed > s.DiskTotal {
		t.Errorf("disk = %d / %d", s.DiskUsed, s.DiskTotal)
	}
	if s.ImagesBytes != 2000 { // i1 once, i3 once, postgres not at all
		t.Errorf("images = %d", s.ImagesBytes)
	}
	if s.BuildCacheBytes != 4_708_000_000 {
		t.Errorf("cache = %d", s.BuildCacheBytes)
	}
	want := []string{"app/prod/api/running/48.5MiB", "app/prod/worker/exited/0", "app/dev/api/restarting/1GiB"}
	var got []string
	for _, v := range s.Services {
		mem := map[int64]string{0: "0", 50855936: "48.5MiB", 1 << 30: "1GiB"}[v.Memory]
		got = append(got, strings.Join([]string{v.Project, v.Env, v.Service, v.State, mem}, "/"))
	}
	if !slices.Equal(got, want) {
		t.Errorf("services = %v", got)
	}
	if s.Services[0].CPUPercent != 12.5 {
		t.Errorf("cpu = %v", s.Services[0].CPUPercent)
	}
	if r.docker.statsCalls != 1 {
		t.Errorf("docker stats called %d times", r.docker.statsCalls)
	}
}

func TestStatusAsksAgainWhenAContainerStopsDuringStats(t *testing.T) {
	c, r, _ := newCollectorRig(t)
	r.docker.containers = []fakeContainer{{id: "aaa", state: "running", project: "app", env: "prod", service: "api"}}
	r.docker.stats = `{"ID":"aaa","CPUPerc":"1.00%","MemUsage":"1GiB / 2GiB"}`
	r.docker.statsFail = 1
	s, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Services) != 1 || s.Services[0].Memory != 1<<30 || r.docker.statsCalls != 2 {
		t.Errorf("services = %+v, stats calls = %d", s.Services, r.docker.statsCalls)
	}
}

func TestStatusReturnsPartialResultsWhenASourceFails(t *testing.T) {
	c, r, proxy := newCollectorRig(t)
	proxy.err = errors.New("caddy admin down")
	os.Remove(c.meminfo)
	r.docker.buildx = "" // buildx du fails
	r.docker.containers = []fakeContainer{{id: "aaa", state: "running", project: "app", env: "prod", service: "api"}}
	r.docker.stats = `{"ID":"aaa","CPUPerc":"1%","MemUsage":"1MiB / 2MiB"}`

	s, err := c.Status(context.Background())
	if err == nil {
		t.Fatal("expected the failures to be reported")
	}
	for _, part := range []string{"caddy", "memory", "build cache"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error does not mention %s: %v", part, err)
		}
	}
	if s.DiskTotal == 0 || len(s.Services) != 1 || s.Services[0].Memory != 1<<20 {
		t.Fatalf("the working sources are missing: %+v", s)
	}
	if s.Services == nil {
		t.Fatal("services must be an empty list, not null")
	}

	// A failing docker stats still lists the containers.
	c2, r2, _ := newCollectorRig(t)
	r2.docker.containers = []fakeContainer{{id: "aaa", state: "running", project: "app", env: "prod", service: "api"}}
	r2.docker.failOn = "stats"
	s2, err := c2.Status(context.Background())
	if err == nil || len(s2.Services) != 1 {
		t.Fatalf("services = %+v err = %v", s2.Services, err)
	}
}

func TestStatusIsCachedAndSharedBetweenParallelCallers(t *testing.T) {
	c, r, proxy := newCollectorRig(t)
	r.docker.containers = []fakeContainer{{id: "aaa", state: "running", project: "app", env: "prod", service: "api"}}
	r.docker.stats = `{"ID":"aaa","CPUPerc":"1%","MemUsage":"1MiB / 2MiB"}`
	now := time.Now()
	c.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Status(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if proxy.calls != 1 || r.docker.statsCalls != 1 {
		t.Fatalf("computed more than once: caddy %d, stats %d", proxy.calls, r.docker.statsCalls)
	}
	now = now.Add(2 * time.Second)
	c.Status(context.Background())
	if proxy.calls != 1 {
		t.Fatal("not cached")
	}
	now = now.Add(10 * time.Second)
	c.Status(context.Background())
	if proxy.calls != 2 {
		t.Fatalf("not refreshed: %d", proxy.calls)
	}
}

func TestStatusCallerCanGiveUp(t *testing.T) {
	c, _, _ := newCollectorRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Status(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// The computation went on; the next caller gets a result.
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"4.708GB": 4_708_000_000, "446B": 446, "4.096kB": 4096, "0B": 0, "1.5MiB": 1572864, "12MiB": 12 << 20, "2GiB": 2 << 30, "76.15MB": 76_150_000,
	} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "GB", "12 parsecs"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) should fail", bad)
		}
	}
}

func TestReadMemoryWithoutMemAvailable(t *testing.T) {
	p := filepath.Join(shortDir(t), "m")
	os.WriteFile(p, []byte("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 150 kB\n"), 0o644)
	total, used, err := readMemory(p)
	if err != nil || total != 1000*1024 || used != 700*1024 {
		t.Fatalf("%d %d %v", total, used, err)
	}
}

// ---------------------------------------------------------------- addresses

func TestPublicIPs(t *testing.T) {
	parse := func(cidr string) net.Addr {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	got := publicIPs([]net.Addr{
		parse("203.0.113.7/24"), parse("203.0.113.7/24"), // duplicate
		parse("10.0.0.5/8"), parse("172.17.0.1/16"), parse("192.168.1.2/24"), // private
		parse("100.64.1.1/10"),                           // carrier-grade NAT
		parse("127.0.0.1/8"),                             // loopback
		parse("169.254.1.1/16"),                          // link-local
		parse("fe80::1/64"),                              // link-local v6
		parse("fd12:3456::1/64"),                         // unique local
		parse("2001:db8::42/64"),                         // global
		parse("::1/128"),                                 // loopback v6
		parse("198.51.100.9/32"),                         // global
		&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.1")}, // v4 in v6, public
	})
	want := []string{"192.0.2.1", "198.51.100.9", "2001:db8::42", "203.0.113.7"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := publicIPs(nil); got == nil || len(got) != 0 {
		t.Fatalf("publicIPs(nil) = %#v, want an empty list", got)
	}
}

func TestRecordAddresses(t *testing.T) {
	r := newRig(t)
	o := &Ops{st: r.st, addrs: func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("10.1.1.1"), Mask: net.CIDRMask(8, 32)}}, nil
	}}
	if err := o.RecordAddresses(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, err := r.st.GetSetting(context.Background(), "server_ips")
	if err != nil || string(v) != `["203.0.113.7"]` {
		t.Fatalf("server_ips = %q, %v", v, err)
	}
	// The real interfaces: whatever they are, it is a JSON array.
	o.addrs = interfaceAddrs
	if err := o.RecordAddresses(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, _ = r.st.GetSetting(context.Background(), "server_ips")
	if !strings.HasPrefix(string(v), "[") {
		t.Fatalf("server_ips = %q", v)
	}
}
