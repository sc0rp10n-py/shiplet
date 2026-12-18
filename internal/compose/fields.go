package compose

// fieldClass says what Render does with every field of the compose-go types
// it handles. Render builds the final service from an empty struct and copies
// only what is listed here as kept, checked or rewritten, so a field that
// compose-go adds later is dropped by default. fields_test.go fails when this
// table and the pinned compose-go disagree, which forces a decision.
//
// Classes:
//
//	kept       copied as written
//	checked    copied after a policy check; blocked unless the policy allows it
//	blocked    always an error; Shiplet cannot or will not run it
//	rewritten  Shiplet sets its own value
//	dropped    removed, with a warning when it changes behavior
//	resolved   consumed while loading (extends, env_file); not in the output
const (
	kept      = "kept"
	checked   = "checked"
	blockedC  = "blocked"
	rewritten = "rewritten"
	dropped   = "dropped"
	resolved  = "resolved"
)

var fieldClass = map[string]string{
	// ---- Project
	"Project.Name":             rewritten,
	"Project.WorkingDir":       dropped,
	"Project.Services":         rewritten,
	"Project.Jobs":             dropped, // warned about
	"Project.Networks":         checked,
	"Project.Volumes":          checked,
	"Project.Secrets":          rewritten,
	"Project.Configs":          rewritten,
	"Project.Models":           blockedC, // models on a service are blocked
	"Project.Extensions":       dropped,
	"Project.ComposeFiles":     dropped,
	"Project.Environment":      dropped,
	"Project.DisabledServices": dropped,
	"Project.DisabledJobs":     dropped,
	"Project.Profiles":         dropped,

	// ---- ServiceConfig, with ContainerSpec and WorkloadSpec flattened
	"ServiceConfig.Name":              kept,
	"ServiceConfig.Profiles":          rewritten,
	"ServiceConfig.Deploy":            rewritten, // only device reservations the policy allowed
	"ServiceConfig.Develop":           dropped,
	"ServiceConfig.Restart":           rewritten,
	"ServiceConfig.Scale":             dropped,
	"ServiceConfig.Attach":            dropped,
	"ServiceConfig.ContainerName":     dropped,
	"ServiceConfig.Provider":          blockedC,
	"ServiceConfig.Extends":           resolved,
	"ServiceConfig.ExternalLinks":     dropped,
	"ServiceConfig.Links":             dropped,
	"ServiceConfig.Net":               blockedC,
	"ServiceConfig.PreStart":          blockedC,
	"ServiceConfig.PostStart":         checked,
	"ServiceConfig.PreStop":           checked,
	"ServiceConfig.Extensions":        dropped,
	"ServiceConfig.Annotations":       dropped, // runc reads some as systemd properties
	"ServiceConfig.BlkioConfig":       dropped,
	"ServiceConfig.CapAdd":            checked,
	"ServiceConfig.CapDrop":           rewritten,
	"ServiceConfig.CgroupParent":      checked,
	"ServiceConfig.Cgroup":            checked,
	"ServiceConfig.CPUCount":          dropped,
	"ServiceConfig.CPUPercent":        dropped,
	"ServiceConfig.CPUPeriod":         kept,
	"ServiceConfig.CPUQuota":          kept,
	"ServiceConfig.CPURTPeriod":       dropped,
	"ServiceConfig.CPURTRuntime":      dropped,
	"ServiceConfig.CPUS":              rewritten,
	"ServiceConfig.CPUSet":            kept,
	"ServiceConfig.CPUShares":         kept,
	"ServiceConfig.Command":           kept,
	"ServiceConfig.Configs":           rewritten,
	"ServiceConfig.CredentialSpec":    checked,
	"ServiceConfig.DeviceCgroupRules": checked,
	"ServiceConfig.Devices":           checked,
	"ServiceConfig.DNS":               kept,
	"ServiceConfig.DNSOpts":           kept,
	"ServiceConfig.DNSSearch":         kept,
	"ServiceConfig.DomainName":        kept,
	"ServiceConfig.Entrypoint":        kept,
	"ServiceConfig.Environment":       rewritten,
	"ServiceConfig.EnvFiles":          resolved,
	"ServiceConfig.ExtraHosts":        rewritten, // as written, plus host.docker.internal unless set or the network mode forbids it
	"ServiceConfig.GroupAdd":          kept,
	"ServiceConfig.Gpus":              checked,
	"ServiceConfig.Hostname":          kept,
	"ServiceConfig.Image":             rewritten,
	"ServiceConfig.Init":              rewritten,
	"ServiceConfig.Ipc":               checked,
	"ServiceConfig.Isolation":         dropped,
	"ServiceConfig.Labels":            rewritten,
	"ServiceConfig.LabelFiles":        resolved,
	"ServiceConfig.CustomLabels":      dropped,
	"ServiceConfig.Logging":           rewritten,
	"ServiceConfig.LogDriver":         dropped, // replaced by logging
	"ServiceConfig.LogOpt":            dropped,
	"ServiceConfig.MemLimit":          rewritten,
	"ServiceConfig.MemReservation":    kept,
	"ServiceConfig.MemSwapLimit":      dropped, // -1 would lift the memory cap
	"ServiceConfig.MemSwappiness":     kept,
	"ServiceConfig.MacAddress":        kept,
	"ServiceConfig.Models":            blockedC,
	"ServiceConfig.NetworkMode":       checked,
	"ServiceConfig.Networks":          rewritten,
	"ServiceConfig.OomKillDisable":    dropped,
	"ServiceConfig.OomScoreAdj":       dropped,
	"ServiceConfig.Pid":               checked,
	"ServiceConfig.PidsLimit":         rewritten,
	"ServiceConfig.Platform":          kept,
	"ServiceConfig.Privileged":        checked,
	"ServiceConfig.PullPolicy":        rewritten,
	"ServiceConfig.PullRefreshAfter":  dropped,
	"ServiceConfig.ReadOnly":          kept,
	"ServiceConfig.Runtime":           checked,
	"ServiceConfig.Secrets":           rewritten,
	"ServiceConfig.SecurityOpt":       checked,
	"ServiceConfig.ShmSize":           kept,
	"ServiceConfig.StopGracePeriod":   kept,
	"ServiceConfig.StopSignal":        kept,
	"ServiceConfig.StorageOpt":        dropped,
	"ServiceConfig.Sysctls":           checked,
	"ServiceConfig.Tmpfs":             kept,
	"ServiceConfig.Ulimits":           kept,
	"ServiceConfig.Umask":             kept,
	"ServiceConfig.UseAPISocket":      checked,
	"ServiceConfig.User":              kept,
	"ServiceConfig.UserNSMode":        checked,
	"ServiceConfig.Uts":               checked,
	"ServiceConfig.VolumeDriver":      checked,
	"ServiceConfig.Volumes":           rewritten,
	"ServiceConfig.VolumesFrom":       checked,
	"ServiceConfig.WorkingDir":        kept,
	"ServiceConfig.Build":             rewritten, // becomes RenderedService.Build
	"ServiceConfig.DependsOn":         dropped,
	"ServiceConfig.Dockerfile":        dropped,
	"ServiceConfig.Expose":            kept,
	"ServiceConfig.HealthCheck":       kept,
	"ServiceConfig.Ports":             rewritten,
	"ServiceConfig.StdinOpen":         kept,
	"ServiceConfig.Tty":               kept,

	// ---- ServiceVolumeConfig and its options
	"ServiceVolumeConfig.Type":         checked,
	"ServiceVolumeConfig.Source":       rewritten,
	"ServiceVolumeConfig.Target":       kept,
	"ServiceVolumeConfig.ReadOnly":     kept,
	"ServiceVolumeConfig.Consistency":  kept,
	"ServiceVolumeConfig.Bind":         rewritten,
	"ServiceVolumeConfig.Volume":       kept,
	"ServiceVolumeConfig.Tmpfs":        kept,
	"ServiceVolumeConfig.Image":        blockedC,
	"ServiceVolumeConfig.Extensions":   dropped,
	"ServiceVolumeBind.SELinux":        kept,
	"ServiceVolumeBind.Propagation":    dropped,
	"ServiceVolumeBind.CreateHostPath": kept,
	"ServiceVolumeBind.Recursive":      kept,
	"ServiceVolumeBind.Extensions":     dropped,

	// ---- ServiceNetworkConfig
	"ServiceNetworkConfig.Aliases":             rewritten,
	"ServiceNetworkConfig.DriverOpts":          checked,
	"ServiceNetworkConfig.GatewayPriority":     kept,
	"ServiceNetworkConfig.InterfaceName":       kept,
	"ServiceNetworkConfig.Ipv4Address":         kept,
	"ServiceNetworkConfig.Ipv6Address":         kept,
	"ServiceNetworkConfig.LinkLocalIPs":        kept,
	"ServiceNetworkConfig.MacAddress":          kept,
	"ServiceNetworkConfig.Priority":            kept,
	"ServiceNetworkConfig.UseServiceNameAlias": kept,
	"ServiceNetworkConfig.Extensions":          dropped,

	// ---- Hooks
	"ServiceHook.Command":     kept,
	"ServiceHook.User":        kept,
	"ServiceHook.Privileged":  checked,
	"ServiceHook.WorkingDir":  kept,
	"ServiceHook.Environment": rewritten,
	"ServiceHook.Extensions":  dropped,

	// ---- Build: see build.go
	"BuildConfig.Context":            rewritten,
	"BuildConfig.Dockerfile":         rewritten,
	"BuildConfig.DockerfileInline":   blockedC,
	"BuildConfig.Entitlements":       blockedC,
	"BuildConfig.Args":               rewritten,
	"BuildConfig.Provenance":         dropped,
	"BuildConfig.SBOM":               dropped,
	"BuildConfig.SSH":                blockedC,
	"BuildConfig.Labels":             dropped,
	"BuildConfig.CacheFrom":          dropped,
	"BuildConfig.CacheTo":            dropped,
	"BuildConfig.NoCache":            dropped,
	"BuildConfig.NoCacheFilter":      dropped,
	"BuildConfig.AdditionalContexts": blockedC,
	"BuildConfig.Pull":               dropped,
	"BuildConfig.ExtraHosts":         dropped,
	"BuildConfig.Isolation":          dropped,
	"BuildConfig.Network":            checked,
	"BuildConfig.Target":             rewritten,
	"BuildConfig.Secrets":            blockedC,
	"BuildConfig.ShmSize":            dropped,
	"BuildConfig.Tags":               blockedC,
	"BuildConfig.Ulimits":            dropped,
	"BuildConfig.Platforms":          dropped,
	"BuildConfig.Privileged":         blockedC,
	"BuildConfig.Extensions":         dropped,

	// ---- Top-level networks, volumes, secrets and configs
	"NetworkConfig.Name":              checked,
	"NetworkConfig.Driver":            checked,
	"NetworkConfig.DriverOpts":        checked,
	"NetworkConfig.Ipam":              kept,
	"NetworkConfig.External":          checked,
	"NetworkConfig.Internal":          kept,
	"NetworkConfig.Attachable":        dropped,
	"NetworkConfig.Labels":            kept,
	"NetworkConfig.CustomLabels":      dropped,
	"NetworkConfig.EnableIPv4":        kept,
	"NetworkConfig.EnableIPv6":        kept,
	"NetworkConfig.Extensions":        dropped,
	"VolumeConfig.Name":               checked,
	"VolumeConfig.Driver":             checked,
	"VolumeConfig.DriverOpts":         checked,
	"VolumeConfig.External":           checked,
	"VolumeConfig.Labels":             kept,
	"VolumeConfig.CustomLabels":       dropped,
	"VolumeConfig.Extensions":         dropped,
	"FileObjectConfig.Name":           dropped,
	"FileObjectConfig.File":           rewritten,
	"FileObjectConfig.Environment":    rewritten,
	"FileObjectConfig.Content":        kept,
	"FileObjectConfig.External":       checked,
	"FileObjectConfig.Labels":         kept,
	"FileObjectConfig.Driver":         blockedC,
	"FileObjectConfig.DriverOpts":     blockedC,
	"FileObjectConfig.TemplateDriver": blockedC,
	"FileObjectConfig.Extensions":     dropped,
}
