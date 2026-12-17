package scan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// config is shiplet.json in the repo root. Field names match the services
// API, so a config reads like what the dashboard would send.
type config struct {
	Schema   string          `json:"$schema"`
	Compose  string          `json:"compose"`
	Services []configService `json:"services"`
}

type configService struct {
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Framework      string   `json:"framework"`
	Root           string   `json:"root"`
	Context        string   `json:"context"`
	Dockerfile     string   `json:"dockerfile"`
	BuildCommand   string   `json:"buildCommand"`
	StartCommand   string   `json:"startCommand"`
	ReleaseCommand string   `json:"releaseCommand"`
	Port           int      `json:"port"`
	HealthPath     string   `json:"healthPath"`
	Schedule       string   `json:"schedule"`
	WatchPaths     []string `json:"watchPaths"`
	MemoryMB       int      `json:"memoryMb"`
	CPUs           float64  `json:"cpus"`
}

var (
	configTypes = map[string]core.ServiceType{
		"web": core.ServiceWeb, "worker": core.ServiceWorker, "job": core.ServiceJob, "data": core.ServiceData,
	}
	configFrameworks = []core.Framework{
		core.FrameworkNext, core.FrameworkReact, core.FrameworkFlask, core.FrameworkFastAPI, core.FrameworkFastify,
		core.FrameworkNode, core.FrameworkPython, core.FrameworkDocker, core.FrameworkImage,
	}
)

// readConfig loads shiplet.json. It returns nil without an error when the
// repo has none. A broken file is an error, so it is fixed instead of being
// silently ignored.
func readConfig(fsys fs.FS) (*config, error) {
	data, err := readFile(fsys, core.ConfigFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", core.ConfigFileName, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", core.ConfigFileName, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("%s: unexpected text after the closing brace", core.ConfigFileName)
	}
	if c.Compose != "" && len(c.Services) > 0 {
		return nil, fmt.Errorf(`%s: use either "compose" or "services", not both`, core.ConfigFileName)
	}
	if c.Compose == "" && len(c.Services) == 0 {
		return nil, fmt.Errorf(`%s: add "services" or "compose"`, core.ConfigFileName)
	}
	seen := map[string]bool{}
	for i, cs := range c.Services {
		where := fmt.Sprintf("%s: services[%d]", core.ConfigFileName, i)
		if cs.Name == "" {
			return nil, fmt.Errorf("%s: name is missing", where)
		}
		if err := core.ValidServiceName(cs.Name); err != nil {
			return nil, fmt.Errorf("%s: name %q: %w", where, cs.Name, err)
		}
		if seen[cs.Name] {
			return nil, fmt.Errorf("%s: name %q is used twice", where, cs.Name)
		}
		seen[cs.Name] = true
	}
	return &c, nil
}

// applyConfig puts the config's services in place of the detected ones. A
// config service that points at a folder Shiplet recognized starts from that
// detection, so it only has to say what differs.
func applyConfig(c *config, detected []core.Proposal) ([]core.Proposal, error) {
	out := make([]core.Proposal, 0, len(c.Services))
	for i, cs := range c.Services {
		root := cs.Root
		if root == "" {
			root = "."
		}
		root = path.Clean(root)
		where := fmt.Sprintf("%s: services[%d]", core.ConfigFileName, i)
		base := core.Service{Type: core.ServiceWeb, Root: root, Context: root}
		var notes []string
		found := false
		for _, d := range detected {
			if d.Service.Root == root {
				base, notes, found = d.Service, slices.Clone(d.Notes), true
				break
			}
		}
		svc, err := overlay(base, cs)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", where, cs.Name, err)
		}
		if svc.Framework == "" {
			return nil, fmt.Errorf(`%s: %q: add "framework"; nothing was detected in %q`, where, cs.Name, root)
		}
		if svc.Type == core.ServiceWeb && svc.HealthPath == "" {
			svc.HealthPath = "/"
		}
		if found && cs.Root == "" {
			notes = append(notes, "Matched the app found at the repo root.")
		}
		out = append(out, core.Proposal{Service: svc, Notes: append(notes, "Settings from "+core.ConfigFileName+".")})
	}
	return out, nil
}

// overlay applies every field the config sets on top of base.
func overlay(base core.Service, cs configService) (core.Service, error) {
	s := base
	s.Name = cs.Name
	if cs.Type != "" {
		t, ok := configTypes[cs.Type]
		if !ok {
			return s, fmt.Errorf(`type %q: use web, worker, job or data`, cs.Type)
		}
		s.Type = t
	}
	if cs.Framework != "" {
		if !slices.Contains(configFrameworks, core.Framework(cs.Framework)) {
			return s, fmt.Errorf("framework %q is not known", cs.Framework)
		}
		s.Framework = core.Framework(cs.Framework)
		if base.Framework == core.FrameworkDocker && s.Framework != core.FrameworkDocker {
			// The base came from a detected Dockerfile. Leaving docker means
			// that Dockerfile no longer applies, and a service the config makes
			// a non-web one should not keep the port the Dockerfile exposed.
			s.Dockerfile = ""
			if cs.Port == 0 && cs.Type != "" && s.Type != core.ServiceWeb {
				s.Port = 0
			}
		}
	}
	if cs.Root != "" {
		s.Root = path.Clean(cs.Root)
		if cs.Context == "" && base.Context == base.Root {
			s.Context = s.Root
		}
	}
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&s.Context, cs.Context)
	set(&s.Dockerfile, cs.Dockerfile)
	set(&s.BuildCommand, cs.BuildCommand)
	set(&s.StartCommand, cs.StartCommand)
	set(&s.ReleaseCommand, cs.ReleaseCommand)
	set(&s.HealthPath, cs.HealthPath)
	set(&s.Schedule, cs.Schedule)
	if cs.Port != 0 {
		s.Port = cs.Port
	}
	if cs.WatchPaths != nil {
		s.WatchPaths = cs.WatchPaths
	}
	if cs.MemoryMB != 0 {
		s.MemoryMB = cs.MemoryMB
	}
	if cs.CPUs != 0 {
		s.CPUs = cs.CPUs
	}
	return s, nil
}

// Synced is the result of applying shiplet.json to a project's services.
type Synced struct {
	// Found is false when the repo has no shiplet.json.
	Found bool
	// Services are the project's services with the file's settings applied,
	// in the order given. Nothing is listed here when the file picks a
	// Compose file.
	Services []core.Service
	// Notes say what was left alone and why.
	Notes []string
}

// Sync applies the settings in a repo's shiplet.json to services that already
// exist. It is gentler than the import: only fields the file sets change, a
// service's type is never changed, and services the project does not have are
// reported, not created or removed. Callers must check the result with
// core.CheckService.
func Sync(fsys fs.FS, existing []core.Service) (Synced, error) {
	c, err := readConfig(fsys)
	if err != nil || c == nil {
		return Synced{}, err
	}
	out := Synced{Found: true, Services: slices.Clone(existing)}
	if c.Compose != "" {
		out.Notes = append(out.Notes, core.ConfigFileName+" picks a Compose file, so there are no service settings to apply.")
		return out, nil
	}
	listed := map[string]bool{}
	for _, cs := range c.Services {
		listed[cs.Name] = true
		i := slices.IndexFunc(existing, func(s core.Service) bool { return s.Name == cs.Name })
		if i < 0 {
			out.Notes = append(out.Notes, fmt.Sprintf("%s lists %q, which this project does not have. Add it in the dashboard.", core.ConfigFileName, cs.Name))
			continue
		}
		old := existing[i]
		if cs.Type != "" && configTypes[cs.Type] != old.Type {
			out.Notes = append(out.Notes, fmt.Sprintf("%s: the type of %q stays %s. It is set when the service is created.", core.ConfigFileName, cs.Name, old.Type))
			cs.Type = ""
		}
		s, err := overlay(old, cs)
		if err != nil {
			return Synced{}, fmt.Errorf("%s: %q: %w", core.ConfigFileName, cs.Name, err)
		}
		out.Services[i] = s
	}
	for _, s := range existing {
		if !listed[s.Name] {
			out.Notes = append(out.Notes, fmt.Sprintf("%q is not in %s and keeps its dashboard settings.", s.Name, core.ConfigFileName))
		}
	}
	return out, nil
}
