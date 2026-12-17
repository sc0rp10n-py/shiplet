package compose

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
)

// Inspect reads a Compose file for the import screen and proposes one service
// per Compose service. It also reports what the file asks for that Shiplet
// would block by default. Variables have no values here; a required one
// (${X:?msg}) is given the value "1" so the file can still be read.
func Inspect(ctx context.Context, checkoutDir, file string) ([]core.Proposal, []core.Violation, error) {
	if !filepath.IsAbs(checkoutDir) {
		return nil, nil, errors.New("checkout folder must be an absolute path")
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(checkoutDir))
	if err != nil {
		return nil, nil, fmt.Errorf("checkout folder: %w", err)
	}
	abs := filepath.Join(root, filepath.FromSlash(file))
	if !within(root, abs) {
		return nil, nil, fmt.Errorf("compose file %q is outside the repository", file)
	}
	env := map[string]string{}
	var l *loaded
	for range 50 {
		l, err = loadProject(ctx, loadSpec{root: root, file: abs, env: env, projectName: "shiplet-inspect-prod"})
		var missing *template.MissingRequiredError
		if errors.As(err, &missing) {
			env[missing.Variable] = "1"
			continue
		}
		break
	}
	if err != nil {
		return nil, nil, err
	}

	r := &renderer{root: root, base: l.project, proj: "shiplet-inspect-prod",
		warns: map[string]bool{}, nets: map[string]bool{}, vols: map[string]bool{},
		secrets: map[string]bool{}, configs: map[string]bool{}}
	names := l.project.ServiceNames()
	siblings := map[string]bool{}
	for _, n := range names {
		siblings[n] = true
	}
	shared := sharedImages(l.project.Services)
	var proposals []core.Proposal
	var vios []core.Violation
	for _, name := range names {
		cs := l.project.Services[name]
		p := &plan{svc: core.Service{Name: name}, cs: cs, fromFile: true}
		c := r.check(p, siblings)
		vios = append(vios, c.vios...)
		prop, more := r.propose(root, name, cs, p.writable)
		if b := shared[name]; b != "" {
			prop.Notes = slices.DeleteFunc(prop.Notes, func(n string) bool { return strings.HasPrefix(n, "Uses the prebuilt image ") })
			prop.Notes = append(prop.Notes, "Runs the image that "+b+" builds.")
			sort.Strings(prop.Notes)
		}
		vios = append(vios, more...)
		proposals = append(proposals, prop)
	}
	sortViolations(vios)
	return proposals, vios, nil
}

// propose guesses type, framework and port of one Compose service.
func (r *renderer) propose(root, name string, cs types.ServiceConfig, writable bool) (core.Proposal, []core.Violation) {
	var notes []string
	var vios []core.Violation
	svc := core.Service{Name: name, Framework: core.FrameworkImage, Root: ".", Context: "."}
	built := cs.Build != nil
	if built {
		svc.Framework = core.FrameworkDocker
		ctxDir, dockerfile, err := buildPaths(root, cs.Build)
		if err != nil {
			vios = append(vios, core.Violation{Service: name, Option: "build", Reason: err.Error()})
		} else {
			svc.Context = repoRel(root, ctxDir)
			svc.Dockerfile = repoRel(root, dockerfile)
			svc.Root = repoRel(root, filepath.Dir(dockerfile))
		}
	}
	for _, pc := range cs.Ports {
		if svc.Port == 0 && pc.Target != 0 {
			svc.Port = int(pc.Target)
		}
		if pc.Published != "" {
			notes = append(notes, fmt.Sprintf("Published port %s is replaced by a loopback port chosen by Shiplet.", pc.Published))
		}
	}
	if svc.Port == 0 {
		for _, e := range cs.Expose {
			var n int
			if _, err := fmt.Sscanf(strings.SplitN(e, "/", 2)[0], "%d", &n); err == nil && n > 0 {
				svc.Port = n
				break
			}
		}
	}
	hasPorts := len(cs.Ports) > 0 || len(cs.Expose) > 0
	hasVolume := false
	for _, v := range cs.Volumes {
		if (v.Type == types.VolumeTypeVolume || v.Type == types.VolumeTypeBind) && !v.ReadOnly {
			hasVolume = true
		}
	}
	switch {
	case !built && hasVolume:
		svc.Type = core.ServiceData
		notes = append(notes, "Looks like a database or other stateful service; it is never replaced unless its config changes.")
	case hasPorts && (built || !hasVolume):
		svc.Type = core.ServiceWeb
	default:
		svc.Type = core.ServiceWorker
	}
	if !built && cs.Image != "" {
		notes = append(notes, "Uses the prebuilt image "+cs.Image+".")
	}
	if err := core.ValidServiceName(name); err != nil {
		notes = append(notes, "The name is not valid in Shiplet ("+err.Error()+"); rename it in the Compose file.")
	}
	sort.Strings(notes)
	return core.Proposal{Service: svc, Notes: notes}, vios
}

// buildPaths returns the real context folder and Dockerfile of a build
// section, both confined to the checkout.
func buildPaths(root string, b *types.BuildConfig) (ctxDir, dockerfile string, err error) {
	if b.Context == "" || !filepath.IsAbs(b.Context) {
		return "", "", errors.New("remote or relative build contexts are not supported")
	}
	if ctxDir, err = confine(root, b.Context); err != nil {
		return "", "", err
	}
	df := b.Dockerfile
	if df == "" {
		df = "Dockerfile"
	}
	if !filepath.IsAbs(df) {
		df = filepath.Join(b.Context, df)
	}
	if dockerfile, err = confine(root, df); err != nil {
		return "", "", err
	}
	return ctxDir, dockerfile, nil
}
