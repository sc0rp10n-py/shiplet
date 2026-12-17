package compose

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"github.com/compose-spec/compose-go/v2/types"
)

const jobProfile = "shiplet-job"

// plan is everything known about one service while rendering.
type plan struct {
	svc      core.Service
	cs       types.ServiceConfig
	env      map[string]string // variables for ${...}: Shared plus PerSvc
	fromFile bool              // false in generated mode
	built    bool              // the image comes from a Shiplet build
	shares   string            // service whose Shiplet build provides this image
	build    *core.ComposeBuild
	mounts   []mountInfo
	writable bool
	strategy core.Strategy
	port     int
	hostPort int
	image    string
	color    core.Color // slot this deploy starts
}

type renderer struct {
	in       core.RenderInput
	root     string // real checkout path, "" in generated mode
	proj     string // Compose project name
	base     *types.Project
	warns    map[string]bool
	vios     []core.Violation
	binds    map[string]core.BindCopy
	dataDirs map[string]bool
	nets     map[string]bool
	vols     map[string]bool
	secrets  map[string]bool
	configs  map[string]bool
	realData string            // DataDir with symlinks resolved
	owners   map[string]string // data folder -> service that mounts it
}

// Render turns the repo's Compose file, or just the service list, into the
// final Compose file. It reads the checkout but writes nothing. When the file
// asks for something the policy does not allow, the error is a *PolicyError.
func Render(ctx context.Context, in core.RenderInput) (core.RenderOutput, error) {
	r := &renderer{
		in:       in,
		warns:    map[string]bool{},
		binds:    map[string]core.BindCopy{},
		dataDirs: map[string]bool{},
		nets:     map[string]bool{},
		vols:     map[string]bool{},
		secrets:  map[string]bool{},
		configs:  map[string]bool{},
	}
	return r.run(ctx)
}

func (r *renderer) warn(format string, args ...any) {
	r.warns[fmt.Sprintf(format, args...)] = true
}

func (r *renderer) run(ctx context.Context) (core.RenderOutput, error) {
	in := r.in
	if err := r.validate(); err != nil {
		return core.RenderOutput{}, err
	}
	r.proj = core.ComposeProject(in.Project.Slug, in.Environment.Name)
	var err error
	if r.realData, err = realPath(in.DataDir); err != nil {
		return core.RenderOutput{}, fmt.Errorf("data folder: %w", err)
	}
	r.owners = map[string]string{}

	plans, err := r.collect(ctx)
	if err != nil {
		return core.RenderOutput{}, err
	}
	siblings := map[string]bool{}
	for _, p := range plans {
		siblings[p.svc.Name] = true
	}
	r.linkSharedImages(plans)
	for _, p := range plans {
		if err := r.analyze(p, siblings); err != nil {
			return core.RenderOutput{}, err
		}
	}
	r.checkSwapRefs(plans)
	if len(r.vios) > 0 {
		sortViolations(r.vios)
		return core.RenderOutput{}, &PolicyError{Violations: r.vios}
	}

	out := core.RenderOutput{ProjectName: r.proj}
	project := &types.Project{
		Name:     r.proj,
		Services: types.Services{},
		Networks: types.Networks{},
		Volumes:  types.Volumes{},
		Secrets:  types.Secrets{},
		Configs:  types.Configs{},
	}
	for _, p := range plans {
		def, err := r.finish(p)
		if err != nil {
			return core.RenderOutput{}, err
		}
		for _, name := range sortedKeys(def) {
			project.Services[name] = def[name]
		}
		out.Services = append(out.Services, core.RenderedService{
			Name:     p.svc.Name,
			Compose:  composeName(p, p.color),
			Type:     p.svc.Type,
			Strategy: p.strategy,
			HostPort: p.hostPort,
			Build:    p.build,
		})
	}
	if err := r.topLevel(project); err != nil {
		return core.RenderOutput{}, err
	}
	r.checkDataDirs(r.owners)
	if len(r.vios) > 0 {
		sortViolations(r.vios)
		return core.RenderOutput{}, &PolicyError{Violations: r.vios}
	}

	out.YAML, out.MaskedYAML, err = r.encode(project)
	if err != nil {
		return core.RenderOutput{}, err
	}
	for _, d := range sortedKeys(r.binds) {
		out.Binds = append(out.Binds, r.binds[d])
	}
	out.DataDirs = sortedKeys(r.dataDirs)
	out.Warnings = sortedKeys(r.warns)
	return out, nil
}

func sortViolations(v []core.Violation) {
	sort.SliceStable(v, func(i, j int) bool {
		if v[i].Service != v[j].Service {
			return v[i].Service < v[j].Service
		}
		if v[i].Option != v[j].Option {
			return v[i].Option < v[j].Option
		}
		return v[i].Reason < v[j].Reason
	})
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (r *renderer) validate() error {
	in := r.in
	if err := core.ValidSlug(in.Project.Slug); err != nil {
		return fmt.Errorf("project slug: %w", err)
	}
	if in.Environment.Name != core.EnvProd && in.Environment.Name != core.EnvDev {
		return fmt.Errorf("unknown environment %q", in.Environment.Name)
	}
	if in.Limits.MemoryMB <= 0 || in.Limits.CPUs <= 0 || in.Limits.PIDs <= 0 {
		return errors.New("limits must set memory, cpus and pids")
	}
	if !filepath.IsAbs(in.BindsDir) || !filepath.IsAbs(in.DataDir) {
		return errors.New("BindsDir and DataDir must be absolute paths")
	}
	if len(in.Services) == 0 {
		return errors.New("no services to render")
	}
	seen := map[string]bool{}
	for _, s := range in.Services {
		if err := core.ValidServiceName(s.Name); err != nil {
			return fmt.Errorf("service %q: %w", s.Name, err)
		}
		if seen[s.Name] {
			return fmt.Errorf("service %q is listed twice", s.Name)
		}
		seen[s.Name] = true
		switch s.Type {
		case core.ServiceWeb, core.ServiceWorker, core.ServiceJob, core.ServiceData:
		default:
			return fmt.Errorf("service %q has unknown type %q", s.Name, s.Type)
		}
	}
	for _, m := range []map[string]string{in.Shared} {
		for k := range m {
			if err := core.ValidEnvKey(k); err != nil {
				return fmt.Errorf("shared env name %q: %w", k, err)
			}
		}
	}
	for svc, m := range in.PerSvc {
		for k := range m {
			if err := core.ValidEnvKey(k); err != nil {
				return fmt.Errorf("env name %q of service %q: %w", k, svc, err)
			}
		}
	}
	return nil
}

// interpEnv is what ${VAR} may see for one service.
func (r *renderer) interpEnv(name string) map[string]string {
	env := map[string]string{}
	for k, v := range r.in.Shared {
		env[k] = v
	}
	for k, v := range r.in.PerSvc[name] {
		env[k] = v
	}
	return env
}

// collect loads the Compose file, or builds services from the list.
func (r *renderer) collect(ctx context.Context) ([]*plan, error) {
	in := r.in
	var plans []*plan
	if in.Project.ComposeFile == "" {
		for _, s := range in.Services {
			plans = append(plans, &plan{
				svc: s,
				cs:  types.ServiceConfig{Name: s.Name},
				env: r.interpEnv(s.Name),
			})
		}
		return plans, nil
	}

	if !filepath.IsAbs(in.CheckoutDir) {
		return nil, errors.New("CheckoutDir must be an absolute path")
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(in.CheckoutDir))
	if err != nil {
		return nil, fmt.Errorf("checkout folder: %w", err)
	}
	r.root = root
	file := filepath.Join(root, filepath.FromSlash(in.Project.ComposeFile))
	if !within(root, file) {
		return nil, fmt.Errorf("compose file %q is outside the repository", in.Project.ComposeFile)
	}

	// One load with the shared values for the project as a whole, plus one
	// per service that has values of its own.
	loads := map[string]*loaded{}
	load := func(name string) (*loaded, error) {
		key := ""
		if len(in.PerSvc[name]) > 0 {
			key = name
		}
		if l, ok := loads[key]; ok {
			return l, nil
		}
		l, err := loadProject(ctx, loadSpec{root: root, file: file, env: r.interpEnv(key), projectName: r.proj})
		if err != nil {
			return nil, err
		}
		loads[key] = l
		return l, nil
	}
	baseLoad, err := load("")
	if err != nil {
		return nil, err
	}
	r.base = baseLoad.project
	r.addLoadWarnings(baseLoad)

	listed := map[string]bool{}
	for _, s := range in.Services {
		listed[s.Name] = true
		l, err := load(s.Name)
		if err != nil {
			return nil, err
		}
		if l != baseLoad {
			r.addLoadWarnings(l)
		}
		cs, ok := l.project.Services[s.Name]
		if !ok {
			return nil, fmt.Errorf("service %q is not in %s", s.Name, in.Project.ComposeFile)
		}
		plans = append(plans, &plan{svc: s, cs: cs, env: r.interpEnv(s.Name), fromFile: true})
	}
	for name := range r.base.Services {
		if !listed[name] {
			r.warn("service %q of the Compose file is not used by this project", name)
		}
	}
	if len(r.base.Jobs) > 0 || len(r.base.DisabledJobs) > 0 {
		r.warn("the Compose jobs section is not supported and was ignored")
	}
	return plans, nil
}

func (r *renderer) addLoadWarnings(l *loaded) {
	for _, w := range l.warnings {
		r.warn("%s", w)
	}
	for _, k := range l.unset {
		r.warn("variable %s is not set; Compose uses an empty value", k)
	}
}

// check runs the policy on one service and its volumes and notes whether it
// has a writable volume.
func (r *renderer) check(p *plan, siblings map[string]bool) *checker {
	c := &checker{service: p.svc.Name, policy: r.in.Policy, root: r.root, siblings: siblings}
	c.checkService(p.cs)
	p.mounts = make([]mountInfo, len(p.cs.Volumes))
	for i, v := range p.cs.Volumes {
		p.mounts[i] = c.mount(i, v)
		switch p.mounts[i].kind {
		case mountOther:
			if v.Type == types.VolumeTypeVolume && !v.ReadOnly {
				p.writable = true
			}
		case mountData, mountHost:
			if !v.ReadOnly {
				p.writable = true
			}
		}
	}
	for _, vf := range p.cs.VolumesFrom {
		if !strings.HasSuffix(vf, ":ro") {
			p.writable = true
		}
	}
	r.checkRefs(c, p)
	return c
}

// linkSharedImages points a service that only names an image at the service
// whose build produces that image. Only services that Shiplet does not build
// itself are linked, and only to a service this project builds.
func (r *renderer) linkSharedImages(plans []*plan) {
	if r.base == nil {
		return
	}
	cs := map[string]types.ServiceConfig{}
	byName := map[string]*plan{}
	for _, p := range plans {
		cs[p.svc.Name] = p.cs
		byName[p.svc.Name] = p
	}
	for name, builder := range sharedImages(cs) {
		p, b := byName[name], byName[builder]
		if p.svc.Framework == core.FrameworkImage && b.svc.Framework != core.FrameworkImage {
			p.shares = builder
		}
	}
}

// analyze checks one service against the policy and works out its strategy.
func (r *renderer) analyze(p *plan, siblings map[string]bool) error {
	s := p.svc
	c := r.check(p, siblings)

	// Strategy.
	switch {
	case s.Type == core.ServiceJob:
		p.strategy = core.StrategyJob
	case s.Type == core.ServiceWeb && !p.writable:
		p.strategy = core.StrategySwap
	default:
		p.strategy = core.StrategyRecreate
	}

	if err := r.analyzeBuild(c, p); err != nil {
		return err
	}
	if err := r.analyzeWeb(p); err != nil {
		return err
	}
	r.vios = append(r.vios, c.vios...)
	return nil
}

// checkRefs checks the top-level resources a service uses and remembers them.
func (r *renderer) checkRefs(c *checker, p *plan) {
	for name := range p.cs.Networks {
		r.nets[name] = true
		if r.base != nil {
			if n, ok := r.base.Networks[name]; ok {
				c.topNetwork(name, n, r.proj)
			} else if name != "default" {
				c.block("networks."+name, "network is not defined")
			}
		}
	}
	for _, v := range p.cs.Volumes {
		if v.Type != types.VolumeTypeVolume || v.Source == "" {
			continue
		}
		r.vols[v.Source] = true
		if r.base == nil {
			continue
		}
		if vol, ok := r.base.Volumes[v.Source]; ok {
			c.topVolume(v.Source, vol, r.proj)
		} else {
			c.block("volumes."+v.Source, "volume is not defined")
		}
	}
	for _, s := range p.cs.Secrets {
		r.secrets[s.Source] = true
		if r.base != nil {
			if f, ok := r.base.Secrets[s.Source]; ok {
				c.topFile("secrets", s.Source, types.FileObjectConfig(f), r.proj)
			}
		}
	}
	for _, s := range p.cs.Configs {
		r.configs[s.Source] = true
		if r.base != nil {
			if f, ok := r.base.Configs[s.Source]; ok {
				c.topFile("configs", s.Source, types.FileObjectConfig(f), r.proj)
			}
		}
	}
}

// analyzeWeb picks ports and slots.
func (r *renderer) analyzeWeb(p *plan) error {
	p.color = core.Blue
	if p.svc.Type != core.ServiceWeb {
		return nil
	}
	p.port = p.svc.Port
	if p.port == 0 {
		for _, pc := range p.cs.Ports {
			if pc.Target != 0 {
				p.port = int(pc.Target)
				break
			}
		}
	}
	if p.port == 0 && len(p.cs.Expose) > 0 {
		if n, err := strconv.Atoi(strings.SplitN(p.cs.Expose[0], "/", 2)[0]); err == nil {
			p.port = n
		}
	}
	if p.port <= 0 || p.port > 65535 {
		return fmt.Errorf("web service %q has no container port", p.svc.Name)
	}
	slots, ok := r.in.Slots[p.svc.Name]
	if !ok {
		return fmt.Errorf("web service %q has no slot ports", p.svc.Name)
	}
	if p.strategy == core.StrategySwap {
		c, ok := r.in.Target[p.svc.Name]
		if !ok || (c != core.Blue && c != core.Green) {
			return fmt.Errorf("web service %q needs a target color", p.svc.Name)
		}
		p.color = c
	}
	p.hostPort = slots.Port(p.color)
	if p.hostPort <= 0 || p.hostPort > 65535 {
		return fmt.Errorf("web service %q has an invalid slot port", p.svc.Name)
	}
	return nil
}

func composeName(p *plan, c core.Color) string {
	if p.strategy == core.StrategySwap {
		return p.svc.Name + "-" + string(c)
	}
	return p.svc.Name
}

// finish builds the final definition. Swap services give two entries: the
// color this deploy starts and the other one, so stop and rm work on it.
func (r *renderer) finish(p *plan) (map[string]types.ServiceConfig, error) {
	def := map[string]types.ServiceConfig{}
	colors := []core.Color{p.color}
	if p.strategy == core.StrategySwap {
		colors = append(colors, p.color.Other())
	}
	for _, c := range colors {
		sc, err := r.service(p, c)
		if err != nil {
			return nil, err
		}
		def[composeName(p, c)] = sc
	}
	return def, nil
}

func (r *renderer) secretValues() []string {
	seen := map[string]bool{}
	var vals []string
	add := func(m map[string]string) {
		for _, v := range m {
			if v != "" && !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
	}
	add(r.in.Shared)
	for _, m := range r.in.PerSvc {
		add(m)
	}
	return vals
}

// dataDir is where a bind source that the repo lacks is created. The path is
// built from the real DataDir so that Materialize can insist on no symlinks.
func (r *renderer) dataDir(rel string) string {
	return filepath.Join(r.realData, filepath.FromSlash(rel))
}

// checkDataDirs guards the folders that containers can write to. Docker
// follows symlinks in a bind source, so a container that planted a link in its
// data folder could get the host mounted by a later deploy that names the
// link as a source. Links are refused, and so is mounting a folder inside
// another data folder.
func (r *renderer) checkDataDirs(owners map[string]string) {
	dirs := sortedKeys(r.dataDirs)
	for _, d := range dirs {
		svc := owners[d]
		real, err := realPath(d)
		if err != nil || real != d {
			r.vios = append(r.vios, core.Violation{Service: svc, Option: "volumes",
				Reason: fmt.Sprintf("data folder %s goes through a symlink", repoRelData(r.realData, d))})
			continue
		}
		for _, other := range dirs {
			if other != d && within(other, d) {
				r.vios = append(r.vios, core.Violation{Service: svc, Option: "volumes",
					Reason: fmt.Sprintf("data folder %s is inside data folder %s, which a container can write to", repoRelData(r.realData, d), repoRelData(r.realData, other))})
			}
		}
	}
}

func repoRelData(base, p string) string {
	if rel, err := filepath.Rel(base, p); err == nil {
		return rel
	}
	return p
}

// copyBind registers a repo file or folder for copying and returns where the
// container will find it.
func (r *renderer) copyBind(src string) (string, error) {
	name := filepath.Base(src)
	if src == r.root {
		name = "repo" // the checkout folder's name changes with every deploy
	}
	digest, skipped, err := digestTree(src, name)
	if err != nil {
		return "", fmt.Errorf("bind %s: %w", repoRel(r.root, src), err)
	}
	if skipped > 0 {
		r.warn("%s: %d special files (sockets, devices, pipes) are not copied", repoRel(r.root, src), skipped)
	}
	dst := bindDst(r.in.BindsDir, digest, name)
	r.binds[dst] = core.BindCopy{Src: src, Dst: dst}
	return dst, nil
}

// checkSwapRefs refuses references to a service that is renamed for blue/green
// swaps: the name in the final file would not exist.
func (r *renderer) checkSwapRefs(plans []*plan) {
	swapped := map[string]bool{}
	for _, p := range plans {
		if p.strategy == core.StrategySwap {
			swapped[p.svc.Name] = true
		}
	}
	for _, p := range plans {
		refs := map[string]string{
			"network_mode": p.cs.NetworkMode, "pid": p.cs.Pid, "ipc": p.cs.Ipc,
			"uts": p.cs.Uts, "userns_mode": p.cs.UserNSMode, "cgroup": p.cs.Cgroup,
		}
		for opt, v := range refs {
			if name, ok := strings.CutPrefix(v, "service:"); ok && swapped[name] {
				r.vios = append(r.vios, core.Violation{Service: p.svc.Name, Option: opt, Reason: fmt.Sprintf("service %q is replaced by blue/green slots and cannot be shared", name)})
			}
		}
		for i, v := range p.cs.VolumesFrom {
			name := strings.TrimPrefix(strings.SplitN(v, ":", 3)[0], "")
			if name == "service" {
				if parts := strings.Split(v, ":"); len(parts) > 1 {
					name = parts[1]
				}
			}
			if swapped[name] {
				r.vios = append(r.vios, core.Violation{Service: p.svc.Name, Option: fmt.Sprintf("volumes_from[%d]", i), Reason: fmt.Sprintf("service %q is replaced by blue/green slots and cannot be shared", name)})
			}
		}
	}
}
