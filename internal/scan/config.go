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
	return &c, nil
}

// applyConfig puts the config's services in place of the detected ones. A
// config service that points at a folder Shiplet recognized starts from that
// detection, so it only has to say what differs.
func applyConfig(c *config, detected []core.Proposal) ([]core.Proposal, error) {
	out := make([]core.Proposal, 0, len(c.Services))
	seen := map[string]bool{}
	for i, cs := range c.Services {
		root := cs.Root
		if root == "" {
			root = "."
		}
		root = path.Clean(root)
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
