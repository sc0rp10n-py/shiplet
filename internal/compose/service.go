package compose

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"github.com/compose-spec/compose-go/v2/types"
)

var templateFrameworks = map[core.Framework]bool{
	core.FrameworkNext: true, core.FrameworkReact: true, core.FrameworkFlask: true,
	core.FrameworkFastAPI: true, core.FrameworkFastify: true, core.FrameworkNode: true,
	core.FrameworkPython: true,
}

// service builds the final definition of one service for one slot. It starts
// from an empty ServiceConfig and copies only what is known to be safe, so a
// field added to compose-go later is dropped until it is classified (see
// fields.go and its test).
func (r *renderer) service(p *plan, slot core.Color) (types.ServiceConfig, error) {
	cs := p.cs
	in := r.in
	name := p.svc.Name
	out := types.ServiceConfig{Name: composeName(p, slot)}

	// Kept as written. The policy check has already run on these.
	out.CapAdd = cs.CapAdd
	out.Cgroup = cs.Cgroup
	out.CgroupParent = cs.CgroupParent
	out.CPUPeriod = cs.CPUPeriod
	out.CPUQuota = cs.CPUQuota
	out.CPUSet = cs.CPUSet
	out.CPUShares = cs.CPUShares
	out.Command = cs.Command
	out.CredentialSpec = cs.CredentialSpec
	out.DeviceCgroupRules = cs.DeviceCgroupRules
	out.Devices = cs.Devices
	out.DNS = cs.DNS
	out.DNSOpts = cs.DNSOpts
	out.DNSSearch = cs.DNSSearch
	out.DomainName = cs.DomainName
	out.Entrypoint = cs.Entrypoint
	out.ExtraHosts = withHostGateway(cs.ExtraHosts, cs.NetworkMode)
	out.Gpus = cs.Gpus
	out.GroupAdd = cs.GroupAdd
	out.Hostname = cs.Hostname
	out.Ipc = cs.Ipc
	out.MacAddress = cs.MacAddress
	out.MemReservation = cs.MemReservation
	out.MemSwappiness = cs.MemSwappiness
	out.NetworkMode = cs.NetworkMode
	out.Pid = cs.Pid
	out.Platform = cs.Platform
	out.Privileged = cs.Privileged
	out.ReadOnly = cs.ReadOnly
	out.Runtime = cs.Runtime
	out.ShmSize = cs.ShmSize
	out.StopGracePeriod = cs.StopGracePeriod
	out.StopSignal = cs.StopSignal
	out.Sysctls = cs.Sysctls
	out.Tmpfs = cs.Tmpfs
	out.Ulimits = cs.Ulimits
	out.Umask = cs.Umask
	out.UseAPISocket = cs.UseAPISocket
	out.User = cs.User
	out.UserNSMode = cs.UserNSMode
	out.Uts = cs.Uts
	out.VolumeDriver = cs.VolumeDriver
	out.VolumesFrom = cs.VolumesFrom
	out.WorkingDir = cs.WorkingDir
	out.Expose = cs.Expose
	out.HealthCheck = cs.HealthCheck
	out.StdinOpen = cs.StdinOpen
	out.Tty = cs.Tty
	out.PostStart = r.hooks(name, "post_start", cs.PostStart)
	out.PreStop = r.hooks(name, "pre_stop", cs.PreStop)

	// Templates have the start command in their image already.
	if cmd := p.svc.StartCommand; cmd != "" && !templateFrameworks[p.svc.Framework] {
		out.Entrypoint, out.Command = types.ShellCommand{"sh", "-c", cmd}, nil
	}

	r.reportDropped(name, cs)

	// Image.
	image := cs.Image
	if img := in.Images[name]; img != "" {
		image = img
	} else if p.shares != "" {
		image = in.Images[p.shares]
	}
	if image == "" {
		return out, fmt.Errorf("service %q has no image", name)
	}
	out.Image = image
	out.PullPolicy = cs.PullPolicy
	if out.PullPolicy == types.PullPolicyBuild || out.PullPolicy == types.PullPolicyRefresh {
		out.PullPolicy = ""
	}
	if p.built || p.shares != "" {
		out.PullPolicy = types.PullPolicyNever
	}

	// Security and logging.
	out.SecurityOpt = []string{"no-new-privileges:true"}
	for _, o := range cs.SecurityOpt {
		if !secOptAllowed(o) {
			out.SecurityOpt = append(out.SecurityOpt, o) // allowed by the policy
		}
	}
	out.CapDrop = cs.CapDrop
	if templateFrameworks[p.svc.Framework] {
		out.CapDrop = []string{"ALL"}
	}
	out.Logging = &types.LoggingConfig{
		Driver:  "json-file",
		Options: types.Options{"max-size": "10m", "max-file": "3"},
	}
	out.Init = cs.Init
	if out.Init == nil {
		t := true
		out.Init = &t
	}
	out.Restart = types.RestartPolicyUnlessStopped
	if p.strategy == core.StrategyJob {
		out.Restart = types.RestartPolicyNo
		out.Profiles = []string{jobProfile}
	}
	r.limits(p, &out)

	// Reservations for allowed devices survive; the rest of deploy does not.
	if cs.Deploy != nil && cs.Deploy.Resources.Reservations != nil && len(cs.Deploy.Resources.Reservations.Devices) > 0 {
		out.Deploy = &types.DeployConfig{Resources: types.Resources{
			Reservations: &types.Resource{Devices: cs.Deploy.Resources.Reservations.Devices},
		}}
	}

	env, err := r.environment(p)
	if err != nil {
		return out, err
	}
	out.Environment = env
	out.Labels = r.labels(p, slot)

	if err := r.networks(p, &out); err != nil {
		return out, err
	}
	if err := r.volumes(p, &out); err != nil {
		return out, err
	}
	for _, s := range cs.Secrets {
		out.Secrets = append(out.Secrets, s)
	}
	for _, c := range cs.Configs {
		out.Configs = append(out.Configs, c)
	}

	if p.svc.Type == core.ServiceWeb {
		out.Ports = []types.ServicePortConfig{{
			Mode:      "ingress",
			HostIP:    "127.0.0.1",
			Target:    uint32(p.port),
			Published: strconv.Itoa(r.slotPort(p, slot)),
			Protocol:  "tcp",
		}}
	}
	return out, nil
}

// slotPort is the host port of a slot for a swap pair, or the only port.
func (r *renderer) slotPort(p *plan, slot core.Color) int {
	if p.strategy == core.StrategySwap {
		return r.in.Slots[p.svc.Name].Port(slot)
	}
	return p.hostPort
}

// reportDropped tells the user about options that were removed.
func (r *renderer) reportDropped(name string, cs types.ServiceConfig) {
	if len(cs.Ports) > 0 {
		r.warn("%s: published ports are replaced by Shiplet's loopback port", name)
	}
	drop := func(set bool, option string) {
		if set {
			r.warn("%s: %s is not supported and was removed", name, option)
		}
	}
	drop(len(cs.Annotations) > 0, "annotations")
	drop(cs.ContainerName != "", "container_name")
	drop(len(cs.Links) > 0, "links")
	drop(len(cs.ExternalLinks) > 0, "external_links")
	drop(cs.Develop != nil, "develop")
	drop(cs.BlkioConfig != nil, "blkio_config")
	drop(cs.MemSwapLimit != 0, "memswap_limit")
	drop(cs.OomKillDisable, "oom_kill_disable")
	drop(cs.OomScoreAdj != 0, "oom_score_adj")
	drop(cs.Isolation != "", "isolation")
	drop(len(cs.StorageOpt) > 0, "storage_opt")
	drop(cs.CPUCount != 0 || cs.CPUPercent != 0 || cs.CPURTPeriod != 0 || cs.CPURTRuntime != 0, "cpu_count, cpu_percent and cpu_rt_*")
	drop(cs.Scale != nil && *cs.Scale > 1, "scale above 1")
	drop(cs.Deploy != nil && cs.Deploy.Replicas != nil && *cs.Deploy.Replicas > 1, "deploy.replicas above 1")
	drop(cs.PullRefreshAfter != "", "pull_refresh_after")
}

func (r *renderer) hooks(name, option string, in []types.ServiceHook) []types.ServiceHook {
	var out []types.ServiceHook
	for _, h := range in {
		h.Extensions = nil
		env := types.MappingWithEquals{}
		for k, v := range h.Environment {
			if v == nil {
				r.warn("%s: %s variable %s has no value and was removed", name, option, k)
				continue
			}
			env[k] = v
		}
		if len(env) == 0 {
			env = nil
		}
		h.Environment = env
		out = append(out, h)
	}
	return out
}

// limits sets mem_limit, cpus and pids_limit. Nothing is ever unlimited.
func (r *renderer) limits(p *plan, out *types.ServiceConfig) {
	cs := p.cs
	var dl *types.Resource
	if cs.Deploy != nil {
		dl = cs.Deploy.Resources.Limits
	}
	mem := int64(r.in.Limits.MemoryMB) << 20
	switch {
	case p.svc.MemoryMB > 0:
		mem = int64(p.svc.MemoryMB) << 20
	case cs.MemLimit > 0:
		mem = int64(cs.MemLimit)
	case dl != nil && dl.MemoryBytes > 0:
		mem = int64(dl.MemoryBytes)
	}
	cpus := float32(r.in.Limits.CPUs)
	switch {
	case p.svc.CPUs > 0:
		cpus = float32(p.svc.CPUs)
	case cs.CPUS > 0:
		cpus = cs.CPUS
	case dl != nil && dl.NanoCPUs > 0:
		cpus = float32(dl.NanoCPUs)
	}
	pids := r.in.Limits.PIDs
	switch {
	case cs.PidsLimit > 0:
		pids = cs.PidsLimit
	case dl != nil && dl.Pids > 0:
		pids = dl.Pids
	}
	if cs.PidsLimit < 0 {
		r.warn("%s: pids_limit %d means unlimited and was replaced by the default", p.svc.Name, cs.PidsLimit)
	}
	out.MemLimit = types.UnitBytes(mem)
	out.CPUS = cpus
	out.PidsLimit = pids
}

// environment merges, in order: Compose values, Shared (not for data
// services), PerSvc, then PORT and SHIPLET_ENV.
func (r *renderer) environment(p *plan) (types.MappingWithEquals, error) {
	cs := p.cs
	name := p.svc.Name
	vals := map[string]string{}

	lookup := func(k string) (string, bool) {
		if v, ok := p.env[k]; ok {
			return v, true
		}
		v, ok := vals[k]
		return v, ok
	}
	for _, ef := range cs.EnvFiles {
		vars, ok, err := readEnvFile(r.root, ef, lookup)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		if !ok {
			r.warn("%s: env_file %s does not exist", name, repoRel(r.root, ef.Path))
			continue
		}
		for k, v := range vars {
			vals[k] = v
		}
	}
	for k, v := range cs.Environment {
		switch {
		case v != nil:
			vals[k] = *v
		default:
			if pv, ok := p.env[k]; ok {
				vals[k] = pv
			} else {
				r.warn("%s: variable %s has no value and was removed", name, k)
			}
		}
	}
	if p.svc.Type != core.ServiceData {
		for k, v := range r.in.Shared {
			vals[k] = v
		}
	}
	for k, v := range r.in.PerSvc[name] {
		vals[k] = v
	}
	if p.svc.Type == core.ServiceWeb {
		vals["PORT"] = strconv.Itoa(p.port)
	}
	vals["SHIPLET_ENV"] = string(r.in.Environment.Name)

	env := make(types.MappingWithEquals, len(vals))
	for k, v := range vals {
		v := v
		env[k] = &v
	}
	return env, nil
}

// labels keeps the repo's labels except the ones Compose and Shiplet own.
func (r *renderer) labels(p *plan, slot core.Color) types.Labels {
	name := p.svc.Name
	labels := types.Labels{}
	for _, lf := range p.cs.LabelFiles {
		vars, ok, err := readEnvFile(r.root, types.EnvFile{Path: lf, Required: true}, func(string) (string, bool) { return "", false })
		if err != nil {
			r.warn("%s: label_file %s could not be read and was ignored", name, repoRel(r.root, lf))
			continue
		}
		if !ok {
			r.warn("%s: label_file %s does not exist", name, repoRel(r.root, lf))
			continue
		}
		for k, v := range vars {
			labels[k] = v
		}
	}
	for k, v := range p.cs.Labels {
		labels[k] = v
	}
	for k := range labels {
		if strings.HasPrefix(k, "com.docker.compose.") || strings.HasPrefix(k, "shiplet.") {
			r.warn("%s: label %s is reserved and was removed", name, k)
			delete(labels, k)
		}
	}
	labels["shiplet.project"] = r.in.Project.Slug
	labels["shiplet.env"] = string(r.in.Environment.Name)
	labels["shiplet.service"] = name
	labels["shiplet.slot"] = string(slot)
	return labels
}

// networks copies the service's networks. Swap services answer to their plain
// name on every network, whichever slot is running.
func (r *renderer) networks(p *plan, out *types.ServiceConfig) error {
	nets := map[string]*types.ServiceNetworkConfig{}
	for n, cfg := range p.cs.Networks {
		var c types.ServiceNetworkConfig
		if cfg != nil {
			c = *cfg
			c.Extensions = nil
			c.Aliases = append([]string(nil), cfg.Aliases...)
		}
		nets[n] = &c
	}
	if p.strategy == core.StrategySwap && p.cs.NetworkMode == "" {
		if len(nets) == 0 {
			nets["default"] = &types.ServiceNetworkConfig{}
			r.nets["default"] = true
		}
		for _, c := range nets {
			found := false
			for _, a := range c.Aliases {
				found = found || a == p.svc.Name
			}
			if !found {
				c.Aliases = append(c.Aliases, p.svc.Name)
			}
			sort.Strings(c.Aliases)
		}
	}
	if len(nets) > 0 {
		out.Networks = nets
	}
	return nil
}

// volumes rewrites bind mounts: repo files become read-only copies, folders
// the repo lacks become data folders.
func (r *renderer) volumes(p *plan, out *types.ServiceConfig) error {
	for i, v := range p.cs.Volumes {
		m := p.mounts[i]
		v.Extensions = nil
		switch m.kind {
		case mountRepo:
			dst, err := r.copyBind(m.src)
			if err != nil {
				return fmt.Errorf("service %q: %w", p.svc.Name, err)
			}
			if !v.ReadOnly {
				r.warn("%s: %s is mounted read-only; Shiplet mounts a copy of repo files", p.svc.Name, repoRel(r.root, m.src))
			}
			v = types.ServiceVolumeConfig{Type: types.VolumeTypeBind, Source: dst, Target: v.Target, ReadOnly: true, Bind: &types.ServiceVolumeBind{}}
		case mountData:
			dir := r.dataDir(m.rel)
			r.dataDirs[dir] = true
			r.owners[dir] = p.svc.Name
			v.Source = dir
			v.Bind = bindOptions(v.Bind)
		case mountHost:
			v.Source = m.src // cleaned: the kernel resolves ".." after symlinks
			v.Bind = bindOptions(v.Bind)
		}
		out.Volumes = append(out.Volumes, v)
	}
	return nil
}

// bindOptions drops mount propagation, which could leak mounts to the host.
func bindOptions(b *types.ServiceVolumeBind) *types.ServiceVolumeBind {
	n := &types.ServiceVolumeBind{}
	if b != nil {
		n.SELinux = b.SELinux
		n.Recursive = b.Recursive
		n.CreateHostPath = b.CreateHostPath
	}
	return n
}

// HostGatewayName is the name Docker Desktop gives the machine that runs
// Docker. On Linux it does not exist unless the container asks for it, so a
// URL written for a laptop (host.docker.internal:5432) would not resolve.
const HostGatewayName = "host.docker.internal"

// withHostGateway adds HostGatewayName, pointing at the host's address as
// Docker sees it. It does not give a container anything it could not already
// reach at the bridge address, and leaves out a name the repo set itself.
// Docker refuses extra hosts for a container that shares another network
// namespace, so those services are left alone.
func withHostGateway(hosts types.HostsList, networkMode string) types.HostsList {
	if networkMode != "" || hosts[HostGatewayName] != nil {
		return hosts
	}
	out := make(types.HostsList, len(hosts)+1)
	for k, v := range hosts {
		out[k] = v
	}
	out[HostGatewayName] = []string{"host-gateway"}
	return out
}
