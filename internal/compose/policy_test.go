package compose

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func noPolicy(p core.Policy) bool { return reflect.DeepEqual(p, core.Policy{}) }

func workerSvc(name string) core.Service {
	return core.Service{Name: name, Type: core.ServiceWorker, Framework: core.FrameworkImage}
}

// blockedCases: every option the brief says must be blocked, the Compose text
// that sets it, the violation option expected, and the policy that lifts it.
var blockedCases = []struct {
	name   string
	body   string // service body below "image:"
	extra  string // extra top-level text
	option string
	policy core.Policy
}{
	{name: "privileged", body: "    privileged: true\n", option: "privileged", policy: core.Policy{Privileged: true}},
	{name: "network host", body: "    network_mode: host\n", option: "network_mode", policy: core.Policy{HostNetwork: true}},
	{name: "network container", body: "    network_mode: container:other\n", option: "network_mode", policy: core.Policy{HostNetwork: true}},
	{name: "network other service", body: "    network_mode: service:other\n", extra: "  other:\n    image: nginx\n", option: "network_mode"},
	{name: "network named docker network", body: "    network_mode: bridge2\n", option: "network_mode", policy: core.Policy{External: true}},
	{name: "pid host", body: "    pid: host\n", option: "pid", policy: core.Policy{HostNamespaces: true}},
	{name: "ipc host", body: "    ipc: host\n", option: "ipc", policy: core.Policy{HostNamespaces: true}},
	{name: "ipc container", body: "    ipc: container:abc\n", option: "ipc", policy: core.Policy{HostNamespaces: true}},
	{name: "uts host", body: "    uts: host\n", option: "uts", policy: core.Policy{HostNamespaces: true}},
	{name: "userns host", body: "    userns_mode: host\n", option: "userns_mode", policy: core.Policy{HostNamespaces: true}},
	{name: "cgroup host", body: "    cgroup: host\n", option: "cgroup", policy: core.Policy{HostNamespaces: true}},
	{name: "pid service outside", body: "    pid: service:other\n", extra: "  other:\n    image: nginx\n", option: "pid"},
	{name: "devices", body: "    devices:\n      - /dev/sda:/dev/xvda\n", option: "devices", policy: core.Policy{Devices: []string{"/dev/sda"}}},
	{name: "device_cgroup_rules", body: "    device_cgroup_rules:\n      - 'c 1:3 mr'\n", option: "device_cgroup_rules", policy: core.Policy{Devices: []string{"cgroup_rules"}}},
	{name: "gpus", body: "    gpus: all\n", option: "gpus", policy: core.Policy{Devices: []string{"gpus"}}},
	{name: "device reservations", body: "    deploy:\n      resources:\n        reservations:\n          devices:\n            - capabilities: [gpu]\n", option: "deploy.resources.reservations.devices", policy: core.Policy{Devices: []string{"gpus"}}},
	{name: "cap_add SYS_ADMIN", body: "    cap_add: [SYS_ADMIN]\n", option: "cap_add", policy: core.Policy{Capabilities: []string{"SYS_ADMIN"}}},
	{name: "cap_add ALL", body: "    cap_add: [ALL]\n", option: "cap_add", policy: core.Policy{Capabilities: []string{"all"}}},
	{name: "cap_add prefix", body: "    cap_add: [CAP_NET_ADMIN]\n", option: "cap_add", policy: core.Policy{Capabilities: []string{"NET_ADMIN"}}},
	{name: "security_opt seccomp", body: "    security_opt: [seccomp=unconfined]\n", option: "security_opt", policy: core.Policy{Privileged: true}},
	{name: "security_opt apparmor", body: "    security_opt: ['apparmor:unconfined']\n", option: "security_opt", policy: core.Policy{Privileged: true}},
	{name: "security_opt no-new-privileges false", body: "    security_opt: ['no-new-privileges:false']\n", option: "security_opt", policy: core.Policy{Privileged: true}},
	{name: "socket /var/run", body: "    volumes: ['/var/run/docker.sock:/var/run/docker.sock']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "socket /run", body: "    volumes: ['/run/docker.sock:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "socket unclean", body: "    volumes: ['//var/run/./docker.sock:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "socket dotdot", body: "    volumes: ['/var/lib/../run/docker.sock:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "socket trailing slash", body: "    volumes: ['/var/run/docker.sock/:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "socket via proc", body: "    volumes: ['/proc/self/root/run/docker.sock:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true, HostPaths: []string{"/proc"}}},
	{name: "socket parent /var/run", body: "    volumes: ['/var/run:/host-run']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true, HostPaths: []string{"/var/run"}}},
	{name: "socket parent /run", body: "    volumes: ['/run:/host-run']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true, HostPaths: []string{"/run"}}},
	{name: "socket parent /", body: "    volumes: ['/:/host']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true, HostPaths: []string{"/"}}},
	{name: "socket long syntax", body: "    volumes:\n      - type: bind\n        source: /var/run/docker.sock\n        target: /s\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true}},
	{name: "containerd socket", body: "    volumes: ['/run/containerd/containerd.sock:/s']\n", option: "volumes[0]", policy: core.Policy{DockerSocket: true, HostPaths: []string{"/run/containerd"}}},
	{name: "use_api_socket", body: "    use_api_socket: true\n", option: "use_api_socket", policy: core.Policy{DockerSocket: true}},
	{name: "bind /etc", body: "    volumes: ['/etc:/host-etc:ro']\n", option: "volumes[0]", policy: core.Policy{HostPaths: []string{"/etc"}}},
	{name: "bind dotdot", body: "    volumes: ['../outside:/x']\n", option: "volumes[0]", policy: core.Policy{HostPaths: []string{"/"}}},
	{name: "bind home", body: "    volumes: ['~/.ssh:/ssh']\n", option: "volumes[0]"},
	{name: "volume type image", body: "    volumes:\n      - type: image\n        source: alpine\n        target: /x\n", option: "volumes[0]"},
	{name: "named volume driver_opts", extra: "volumes:\n  vol:\n    driver_opts:\n      type: none\n      o: bind\n      device: /etc\n", body: "    volumes: ['vol:/x']\n", option: "volumes.vol.driver_opts", policy: core.Policy{Privileged: true}},
	{name: "named volume driver", extra: "volumes:\n  vol:\n    driver: nfs\n", body: "    volumes: ['vol:/x']\n", option: "volumes.vol.driver", policy: core.Policy{Privileged: true}},
	{name: "external volume", extra: "volumes:\n  vol:\n    external: true\n", body: "    volumes: ['vol:/x']\n", option: "volumes.vol.external", policy: core.Policy{External: true}},
	{name: "volume name", extra: "volumes:\n  vol:\n    name: other-project_data\n", body: "    volumes: ['vol:/x']\n", option: "volumes.vol.name", policy: core.Policy{External: true}},
	{name: "external network", extra: "networks:\n  n:\n    external: true\n", body: "    networks: [n]\n", option: "networks.n.external", policy: core.Policy{External: true}},
	{name: "network name", extra: "networks:\n  n:\n    name: other-net\n", body: "    networks: [n]\n", option: "networks.n.name", policy: core.Policy{External: true}},
	{name: "network driver macvlan", extra: "networks:\n  n:\n    driver: macvlan\n", body: "    networks: [n]\n", option: "networks.n.driver", policy: core.Policy{HostNetwork: true}},
	{name: "network driver host", extra: "networks:\n  n:\n    driver: host\n", body: "    networks: [n]\n", option: "networks.n.driver", policy: core.Policy{HostNetwork: true}},
	{name: "network driver_opts", extra: "networks:\n  n:\n    driver_opts:\n      com.docker.network.bridge.host_binding_ipv4: 0.0.0.0\n", body: "    networks: [n]\n", option: "networks.n.driver_opts", policy: core.Policy{HostNetwork: true}},
	{name: "service network driver_opts", extra: "networks:\n  n: {}\n", body: "    networks:\n      n:\n        driver_opts:\n          a: b\n", option: "networks.n.driver_opts", policy: core.Policy{Privileged: true}},
	{name: "sysctls", body: "    sysctls:\n      net.core.somaxconn: 1024\n", option: "sysctls", policy: core.Policy{Privileged: true}},
	{name: "cgroup_parent", body: "    cgroup_parent: /system.slice\n", option: "cgroup_parent", policy: core.Policy{Privileged: true}},
	{name: "runtime", body: "    runtime: nvidia\n", option: "runtime", policy: core.Policy{Privileged: true}},
	{name: "volumes_from container", body: "    volumes_from: ['container:other']\n", option: "volumes_from[0]", policy: core.Policy{External: true}},
	{name: "volumes_from service outside", body: "    volumes_from: ['other']\n", extra: "  other:\n    image: nginx\n", option: "volumes_from[0]"},
	{name: "provider", body: "    provider:\n      type: awesome\n", option: "provider"},
	{name: "post_start privileged", body: "    post_start:\n      - command: id\n        privileged: true\n", option: "post_start[0].privileged", policy: core.Policy{Privileged: true}},
	{name: "pre_stop privileged", body: "    pre_stop:\n      - command: id\n        privileged: true\n", option: "pre_stop[0].privileged", policy: core.Policy{Privileged: true}},
	{name: "credential_spec", body: "    credential_spec:\n      registry: HKLM\n", option: "credential_spec", policy: core.Policy{Privileged: true}},
	{name: "service models", extra: "models:\n  m:\n    model: ai/smollm2\n", body: "    models: [m]\n", option: "models"},
	{name: "pre_start", body: "    pre_start:\n      - command: echo hi\n", option: "pre_start"},
	{name: "secret from variable", extra: "secrets:\n  s:\n    environment: HOME\n", body: "    secrets: [s]\n", option: "secrets.s.environment"},
	{name: "secret external", extra: "secrets:\n  s:\n    external: true\n", body: "    secrets: [s]\n", option: "secrets.s.external", policy: core.Policy{External: true}},
}

func TestBlockedOptions(t *testing.T) {
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"compose.yml": "services:\n  svc:\n    image: nginx:alpine\n" + tc.body + tc.extra}
			dir := repo(t, files)
			in := baseInput(t, dir, workerSvc("svc"))
			vs := blocked(t, in)
			if !hasViolation(vs, tc.option) {
				t.Fatalf("want violation %q, got %+v", tc.option, vs)
			}
			for _, v := range vs {
				if v.Reason == "" || v.Option == "" {
					t.Errorf("incomplete violation %+v", v)
				}
			}
			if noPolicy(tc.policy) {
				return
			}
			in.Policy = tc.policy
			if _, err := Render(context.Background(), in); err != nil {
				t.Fatalf("policy %+v should allow it: %v", tc.policy, err)
			}
		})
	}
}

// allowedPlain: options that must pass with the empty policy.
func TestAllowedByDefault(t *testing.T) {
	body := "    extra_hosts: ['host.docker.internal:host-gateway']\n" +
		"    cap_add: [NET_BIND_SERVICE, CHOWN, SETUID, SETGID, DAC_OVERRIDE, FOWNER, KILL, cap_kill]\n" +
		"    security_opt: ['no-new-privileges:true']\n" +
		"    pid: private\n    ipc: shareable\n    network_mode: bridge\n" +
		"    tmpfs: [/run]\n    read_only: true\n    user: '1000:1000'\n    dns: [1.1.1.1]\n" +
		"    ulimits:\n      nofile: 4096\n    healthcheck:\n      test: [CMD, 'true']\n"
	dir := repo(t, singleCompose(body))
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	if !strings.Contains(string(out.YAML), "host.docker.internal") {
		t.Error("extra_hosts lost")
	}
}

func TestPolicyErrorText(t *testing.T) {
	dir := repo(t, singleCompose("    privileged: true\n"))
	_, err := Render(context.Background(), baseInput(t, dir, workerSvc("svc")))
	if err == nil || !strings.Contains(err.Error(), "privileged") {
		t.Fatalf("got %v", err)
	}
}

func TestLoadPolicy(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("missing file", func(t *testing.T) {
		f, err := LoadPolicy(filepath.Join(dir, "nope.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if !noPolicy(f("myapp")) {
			t.Error("expected no exceptions")
		}
	})
	t.Run("valid", func(t *testing.T) {
		p := write("ok.yml", "projects:\n  myapp:\n    privileged: true\n    capabilities: [NET_ADMIN]\n    host_paths: [/srv/data]\n", 0o600)
		f, err := LoadPolicy(p)
		if err != nil {
			t.Fatal(err)
		}
		got := f("myapp")
		if !got.Privileged || got.Capabilities[0] != "NET_ADMIN" || got.HostPaths[0] != "/srv/data" {
			t.Errorf("got %+v", got)
		}
		if !noPolicy(f("other")) {
			t.Error("other project should have no exceptions")
		}
	})
	t.Run("empty file", func(t *testing.T) {
		p := write("empty.yml", "", 0o600)
		if _, err := LoadPolicy(p); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unknown key", func(t *testing.T) {
		p := write("bad.yml", "projects:\n  myapp:\n    privilaged: true\n", 0o600)
		if _, err := LoadPolicy(p); err == nil {
			t.Fatal("want error for unknown key")
		}
	})
	t.Run("unknown top level key", func(t *testing.T) {
		p := write("bad2.yml", "project:\n  myapp: {}\n", 0o600)
		if _, err := LoadPolicy(p); err == nil {
			t.Fatal("want error for unknown top level key")
		}
	})
	t.Run("group writable", func(t *testing.T) {
		p := write("gw.yml", "projects: {}\n", 0o660)
		if _, err := LoadPolicy(p); err == nil {
			t.Fatal("want error for group writable file")
		}
	})
	t.Run("world writable", func(t *testing.T) {
		p := write("ww.yml", "projects: {}\n", 0o602)
		if _, err := LoadPolicy(p); err == nil {
			t.Fatal("want error for world writable file")
		}
	})
	t.Run("readable by others is fine", func(t *testing.T) {
		p := write("r.yml", "projects: {}\n", 0o644)
		if _, err := LoadPolicy(p); err != nil {
			t.Fatal(err)
		}
	})
}

// A host path smuggled in as a named volume is refused by compose-go itself.
func TestVolumeTypeWithHostPath(t *testing.T) {
	dir := repo(t, singleCompose("    volumes:\n      - type: volume\n        source: /etc\n        target: /x\n"))
	renderErr(t, baseInput(t, dir, workerSvc("svc")))
}
