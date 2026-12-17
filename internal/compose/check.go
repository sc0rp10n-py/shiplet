package compose

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"github.com/compose-spec/compose-go/v2/types"
)

// harmlessCaps may be added without a policy exception.
var harmlessCaps = map[string]bool{
	"NET_BIND_SERVICE": true, "CHOWN": true, "SETUID": true, "SETGID": true,
	"DAC_OVERRIDE": true, "FOWNER": true, "KILL": true,
}

// checker collects violations for one service.
type checker struct {
	service  string
	policy   core.Policy
	root     string          // real checkout path
	siblings map[string]bool // services that will be in the final file
	vios     []core.Violation
}

func (c *checker) block(option, reason string) {
	c.vios = append(c.vios, core.Violation{Service: c.service, Option: option, Reason: reason})
}

// socketPaths are the container runtime sockets that give root on the host.
var socketPaths = []string{"/var/run/docker.sock", "/run/docker.sock"}

// socketClass says whether mounting p gives access to a container runtime
// socket: the socket itself, a parent folder, or a socket-like file under
// /run. exact is true for the two Docker sockets.
func socketClass(p string) (hit, exact bool) {
	for _, s := range socketPaths {
		if p == s {
			return true, true
		}
		if within(p, s) { // p is a parent of the socket, "/" included
			return true, false
		}
	}
	for _, base := range []string{"/run", "/var/run"} {
		if !within(base, p) {
			continue
		}
		rel := strings.TrimPrefix(p, base+"/")
		first, _, _ := strings.Cut(rel, "/")
		switch first {
		case "docker", "containerd", "podman", "crio", "cri-dockerd", "dockershim":
			return true, false
		}
		if strings.HasSuffix(p, ".sock") {
			return true, false
		}
	}
	return false, false
}

// procSpelling catches paths such as /proc/self/root/run/docker.sock, which
// name the host root through the proc filesystem.
func procSpelling(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "/proc/")
	if !ok {
		return "", false
	}
	_, after, found := strings.Cut(rest, "/")
	if !found {
		return "", false
	}
	for _, r := range []string{"root", "cwd"} {
		if after == r {
			return "/", true
		}
		if tail, ok := strings.CutPrefix(after, r+"/"); ok {
			return "/" + tail, true
		}
	}
	return "", false
}

func (c *checker) hostPathAllowed(p string) bool {
	for _, h := range c.policy.HostPaths {
		h = filepath.Clean(h)
		if !filepath.IsAbs(h) {
			continue
		}
		if within(h, p) {
			return true
		}
		// The folder may itself be reached through a symlink, e.g. /var/run.
		if real, err := realPath(h); err == nil && within(real, p) {
			return true
		}
	}
	return false
}

// mountKind says what a rewritten bind mount becomes.
type mountKind int

const (
	mountOther mountKind = iota // volume, tmpfs: no host path involved
	mountRepo                   // existing file or folder of the repo: copied
	mountData                   // folder the repo does not have: DataDir
	mountHost                   // absolute host path allowed by the policy
)

type mountInfo struct {
	kind mountKind
	src  string // real path for mountRepo, cleaned path for mountHost
	rel  string // repo relative path for mountData
}

// mount checks one entry of volumes: and says what to do with it.
func (c *checker) mount(idx int, v types.ServiceVolumeConfig) mountInfo {
	opt := fmt.Sprintf("volumes[%d]", idx)
	switch v.Type {
	case types.VolumeTypeVolume, types.VolumeTypeTmpfs:
		return mountInfo{}
	case types.VolumeTypeBind:
	default:
		c.block(opt, fmt.Sprintf("mount type %q is not supported", v.Type))
		return mountInfo{}
	}
	if v.Source == "" {
		c.block(opt, "bind mount without a source")
		return mountInfo{}
	}
	p := filepath.Clean(v.Source)
	if !filepath.IsAbs(p) {
		c.block(opt, "bind source is not an absolute path")
		return mountInfo{}
	}
	if c.root != "" && within(c.root, p) {
		real, err := realPath(p)
		if err != nil {
			c.block(opt, "cannot resolve bind source: "+err.Error())
			return mountInfo{}
		}
		if within(c.root, real) {
			if _, err := os.Lstat(real); err == nil {
				return mountInfo{kind: mountRepo, src: real}
			}
			return mountInfo{kind: mountData, rel: repoRel(c.root, real)}
		}
		// A symlink in the repo points elsewhere: judge where it leads.
		return c.host(opt, real, v.Source)
	}
	return c.host(opt, p, v.Source)
}

// host judges an absolute path outside the checkout.
func (c *checker) host(opt, p, written string) mountInfo {
	candidates := []string{p}
	if proc, ok := procSpelling(p); ok {
		candidates = append(candidates, proc)
	}
	if real, err := realPath(p); err == nil && real != p {
		candidates = append(candidates, real)
	}
	var exact, parent bool
	for _, cand := range candidates {
		if hit, ex := socketClass(cand); hit {
			if ex {
				exact = true
			} else {
				parent = true
			}
		}
	}
	if exact || parent {
		if !c.policy.DockerSocket {
			c.block(opt, "mounts the Docker socket or a folder that contains it")
			return mountInfo{}
		}
		if parent {
			// Only the socket itself is covered by docker_socket.
			if !c.allHostAllowed(candidates) {
				c.block(opt, "mounts a folder that contains the Docker socket; allow it in host_paths")
				return mountInfo{}
			}
		}
		return mountInfo{kind: mountHost, src: p}
	}
	if !c.allHostAllowed(candidates) {
		c.block(opt, fmt.Sprintf("bind source %s is outside the repository", written))
		return mountInfo{}
	}
	return mountInfo{kind: mountHost, src: p}
}

func (c *checker) allHostAllowed(cands []string) bool {
	for _, cand := range cands {
		if !c.hostPathAllowed(cand) {
			return false
		}
	}
	return true
}

// nsCheck covers pid, ipc, uts, userns_mode and cgroup: only private values
// or a sibling service are fine.
func (c *checker) nsCheck(option, value string) {
	switch value {
	case "", "private", "shareable", "none":
		return
	}
	if name, ok := strings.CutPrefix(value, "service:"); ok {
		if !c.siblings[name] {
			c.block(option, fmt.Sprintf("shares a namespace with %q, which is not part of this project", name))
		}
		return
	}
	if c.policy.HostNamespaces {
		return
	}
	c.block(option, fmt.Sprintf("%q shares a namespace with the host or another container", value))
}

func (c *checker) networkMode(option, value string) {
	switch value {
	case "", "bridge", "none", "default":
		return
	case "host":
		if !c.policy.HostNetwork {
			c.block(option, "host network")
		}
		return
	}
	if name, ok := strings.CutPrefix(value, "service:"); ok {
		if !c.siblings[name] {
			c.block(option, fmt.Sprintf("shares the network of %q, which is not part of this project", name))
		}
		return
	}
	if strings.HasPrefix(value, "container:") {
		if !c.policy.HostNetwork {
			c.block(option, "shares the network of another container")
		}
		return
	}
	// Any other value names a Docker network, possibly one of another project.
	if !c.policy.External {
		c.block(option, fmt.Sprintf("%q would attach to an existing Docker network", value))
	}
}

func normCap(s string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(s)), "CAP_")
}

func (c *checker) capAdd(list []string) {
	for _, raw := range list {
		cp := normCap(raw)
		if harmlessCaps[cp] {
			continue
		}
		allowed := false
		for _, a := range c.policy.Capabilities {
			if normCap(a) == cp {
				allowed = true
			}
		}
		if !allowed {
			c.block("cap_add", fmt.Sprintf("capability %s is not allowed", cp))
		}
	}
}

// secOptAllowed reports whether a security_opt entry only turns on
// no-new-privileges.
func secOptAllowed(s string) bool {
	switch strings.ReplaceAll(strings.TrimSpace(s), "=", ":") {
	case "no-new-privileges", "no-new-privileges:true":
		return true
	}
	return false
}

func (c *checker) devices(s types.ServiceConfig) {
	allow := func(name string) bool {
		for _, d := range c.policy.Devices {
			if d == name {
				return true
			}
		}
		return false
	}
	for i, d := range s.Devices {
		if !allow(d.Source) {
			c.block(fmt.Sprintf("devices[%d]", i), fmt.Sprintf("device %s is not allowed", d.Source))
		}
	}
	if len(s.DeviceCgroupRules) > 0 && !allow("cgroup_rules") {
		c.block("device_cgroup_rules", "device cgroup rules are not allowed")
	}
	if len(s.Gpus) > 0 && !allow("gpus") {
		c.block("gpus", "GPU access is not allowed")
	}
	if s.Deploy != nil && s.Deploy.Resources.Reservations != nil && len(s.Deploy.Resources.Reservations.Devices) > 0 && !allow("gpus") {
		c.block("deploy.resources.reservations.devices", "device reservations are not allowed")
	}
}

func (c *checker) volumesFrom(list []string) {
	for i, v := range list {
		opt := fmt.Sprintf("volumes_from[%d]", i)
		parts := strings.Split(v, ":")
		kind, name := "service", parts[0]
		if parts[0] == "container" || parts[0] == "service" {
			if len(parts) < 2 {
				c.block(opt, "invalid reference")
				continue
			}
			kind, name = parts[0], parts[1]
		}
		if kind == "container" {
			if !c.policy.External {
				c.block(opt, "uses volumes of a container outside this project")
			}
			continue
		}
		if !c.siblings[name] {
			c.block(opt, fmt.Sprintf("service %q is not part of this project", name))
		}
	}
}

// privOnly blocks an option that has no policy field of its own unless the
// project is allowed to be privileged.
func (c *checker) privOnly(set bool, option, reason string) {
	if set && !c.policy.Privileged {
		c.block(option, reason)
	}
}

// service checks everything about one service except volumes, which the
// renderer walks itself through mount.
func (c *checker) checkService(s types.ServiceConfig) {
	if s.Privileged && !c.policy.Privileged {
		c.block("privileged", "privileged containers are not allowed")
	}
	if s.Net != "" {
		c.block("net", "the legacy net option is not supported; use network_mode")
	}
	c.networkMode("network_mode", s.NetworkMode)
	c.nsCheck("pid", s.Pid)
	c.nsCheck("ipc", s.Ipc)
	c.nsCheck("uts", s.Uts)
	c.nsCheck("userns_mode", s.UserNSMode)
	c.nsCheck("cgroup", s.Cgroup)
	c.devices(s)
	c.capAdd(s.CapAdd)
	for _, o := range s.SecurityOpt {
		if !secOptAllowed(o) {
			c.privOnly(true, "security_opt", fmt.Sprintf("%q is not allowed", o))
		}
	}
	c.privOnly(len(s.Sysctls) > 0, "sysctls", "sysctls are not allowed")
	c.privOnly(s.CgroupParent != "", "cgroup_parent", "cgroup_parent is not allowed")
	c.privOnly(s.Runtime != "", "runtime", "a custom runtime is not allowed")
	c.privOnly(s.VolumeDriver != "", "volume_driver", "volume_driver is not allowed")
	c.privOnly(s.CredentialSpec != nil, "credential_spec", "credential_spec is not allowed")
	if s.UseAPISocket && !c.policy.DockerSocket {
		c.block("use_api_socket", "gives the container the Docker API socket")
	}
	c.volumesFrom(s.VolumesFrom)
	if s.Provider != nil {
		c.block("provider", "provider services run code on the host and are not supported")
	}
	if len(s.Models) > 0 {
		c.block("models", "models are not supported")
	}
	if len(s.PreStart) > 0 {
		c.block("pre_start", "pre_start init containers are not supported")
	}
	for i, h := range s.PostStart {
		c.privOnly(h.Privileged, fmt.Sprintf("post_start[%d].privileged", i), "privileged hooks are not allowed")
	}
	for i, h := range s.PreStop {
		c.privOnly(h.Privileged, fmt.Sprintf("pre_stop[%d].privileged", i), "privileged hooks are not allowed")
	}
	for name, n := range s.Networks {
		if n != nil && len(n.DriverOpts) > 0 {
			c.privOnly(true, fmt.Sprintf("networks.%s.driver_opts", name), "network driver options are not allowed")
		}
	}
}

// topNetwork checks a top-level network that a service uses.
func (c *checker) topNetwork(name string, n types.NetworkConfig, projectName string) {
	opt := "networks." + name
	if bool(n.External) && !c.policy.External {
		c.block(opt+".external", "external networks would attach to something outside this project")
	}
	if explicitName(n.Name, projectName, name, bool(n.External)) && !c.policy.External {
		c.block(opt+".name", "an explicit network name could attach to another project's network")
	}
	if n.Driver != "" && n.Driver != "bridge" && !c.policy.HostNetwork {
		c.block(opt+".driver", fmt.Sprintf("network driver %q is not allowed", n.Driver))
	}
	if len(n.DriverOpts) > 0 && !c.policy.HostNetwork {
		c.block(opt+".driver_opts", "network driver options are not allowed")
	}
	if n.Ipam.Driver != "" && n.Ipam.Driver != "default" && !c.policy.HostNetwork {
		c.block(opt+".ipam.driver", "IPAM drivers are not allowed")
	}
	for i, pool := range n.Ipam.Config {
		// Docker adds a route on the host for every subnet. A public range
		// would send the server's own traffic into this network.
		if pool != nil && pool.Subnet != "" && !privateSubnet(pool.Subnet) && !c.policy.HostNetwork {
			c.block(fmt.Sprintf("%s.ipam.config[%d].subnet", opt, i), fmt.Sprintf("%s is not a private address range", pool.Subnet))
		}
	}
}

var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"),
}

func privateSubnet(s string) bool {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return false
	}
	for _, r := range privateRanges {
		if p.Bits() >= r.Bits() && r.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// topVolume checks a named volume that a service uses.
func (c *checker) topVolume(name string, v types.VolumeConfig, projectName string) {
	opt := "volumes." + name
	if bool(v.External) && !c.policy.External {
		c.block(opt+".external", "external volumes would attach to another project's data")
	}
	if explicitName(v.Name, projectName, name, bool(v.External)) && !c.policy.External {
		c.block(opt+".name", "an explicit volume name could attach to another project's data")
	}
	if v.Driver != "" && v.Driver != "local" && !c.policy.Privileged {
		c.block(opt+".driver", fmt.Sprintf("volume driver %q is not allowed", v.Driver))
	}
	if len(v.DriverOpts) > 0 && !c.policy.Privileged {
		c.block(opt+".driver_opts", "volume driver options can bind host paths")
	}
}

// topFile checks a top-level secret or config.
func (c *checker) topFile(kind, name string, f types.FileObjectConfig, projectName string) {
	opt := kind + "." + name
	if bool(f.External) && !c.policy.External {
		c.block(opt+".external", "external "+kind+" would attach to something outside this project")
	}
	if f.Driver != "" || len(f.DriverOpts) > 0 || f.TemplateDriver != "" {
		c.block(opt, "drivers are not supported")
	}
}

// explicitName reports whether a top-level resource carries a name the user
// wrote. compose-go fills in "<project>_<key>" for everything else.
func explicitName(name, projectName, key string, external bool) bool {
	if name == "" || name == projectName+"_"+key {
		return false
	}
	if external && name == key {
		return false // the key was used as the default
	}
	return true
}
