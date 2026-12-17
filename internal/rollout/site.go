package rollout

import (
	"context"
	"errors"
	"fmt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func (r *run) siteName() string { return siteName(r.project.Slug, r.env.Name) }

func siteName(slug string, env core.EnvName) string { return slug + "-" + string(env) }

// applySite publishes the environment's routes. colors overrides the active
// slots; nil means what is live now.
func (r *run) applySite(ctx context.Context, colors map[int64]core.Color) error {
	return r.Engine.applySite(ctx, r.project, r.env, colors)
}

func (e *Engine) applySite(ctx context.Context, p core.Project, env core.Environment, colors map[int64]core.Color) error {
	routes, err := e.Store.ListRoutes(ctx, env.ID)
	if err != nil {
		return err
	}
	slots, err := e.Store.GetSlots(ctx, env.ID)
	if err != nil {
		return err
	}
	// The dashboard can write to the database. Never let it point a public
	// host at some other service that listens on loopback.
	for _, s := range slots {
		for _, port := range []int{s.BluePort, s.GreenPort} {
			if port < core.MinHostPort || port > core.MaxHostPort {
				return fmt.Errorf("port %d is outside %d-%d", port, core.MinHostPort, core.MaxHostPort)
			}
		}
	}
	site := buildSite(siteName(p.Slug, env.Name), env, routes, slots, colors)
	if len(site.Hosts) == 0 {
		return e.Proxy.Remove(ctx, site.Name)
	}
	return e.Proxy.Apply(ctx, site)
}

func buildSite(name string, env core.Environment, routes []core.Route, slots []core.Slots, colors map[int64]core.Color) core.Site {
	ports := map[int64]int{}
	for _, s := range slots {
		c := s.Active
		if colors != nil {
			c = colors[s.ServiceID]
		}
		if c != "" {
			ports[s.ServiceID] = s.Port(c)
		}
	}
	site := core.Site{Name: name}
	index := map[string]int{}
	for _, rt := range routes {
		port := ports[rt.ServiceID]
		if port == 0 {
			continue // not deployed yet
		}
		i, ok := index[rt.Host]
		if !ok {
			i = len(site.Hosts)
			index[rt.Host] = i
			site.Hosts = append(site.Hosts, core.SiteHost{Host: rt.Host, AuthUser: env.AuthUser, AuthHash: env.AuthHash})
		}
		site.Hosts[i].Routes = append(site.Hosts[i].Routes, core.SiteRoute{Path: rt.Path, Port: port})
	}
	return site
}

func (r *run) publicHost(ctx context.Context, serviceID int64) string {
	routes, err := r.Store.ListRoutes(ctx, r.env.ID)
	if err != nil {
		return ""
	}
	for _, rt := range routes {
		if rt.ServiceID == serviceID {
			return rt.Host
		}
	}
	return ""
}

// Reroute applies route or password changes to what is live now.
func (e *Engine) Reroute(ctx context.Context, environmentID int64) error {
	env, err := e.Store.GetEnvironment(ctx, environmentID)
	if err != nil {
		return err
	}
	if env.LiveDeploymentID == 0 {
		return nil
	}
	p, err := e.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	return e.applySite(ctx, p, env, nil)
}

// RemoveEnv stops an environment and takes it off the internet. Volumes and
// data folders are deleted only when deleteData is set.
func (e *Engine) RemoveEnv(ctx context.Context, slug string, env core.EnvName, deleteData bool) error {
	if err := core.ValidSlug(slug); err != nil {
		return fmt.Errorf("project %q: %w", slug, err)
	}
	if env != core.EnvProd && env != core.EnvDev {
		return fmt.Errorf("unknown environment %q", env)
	}
	name := core.ComposeProject(slug, env)
	args := []string{"compose", "--project-name", name, "down", "--remove-orphans", "--timeout", "30"}
	if deleteData {
		args = append(args, "--volumes")
	}
	err := e.Proxy.Remove(ctx, siteName(slug, env))
	_, downErr := e.Docker.Output(ctx, args...)
	return errors.Join(err, downErr, e.removeFiles(ctx, slug, env, deleteData))
}
