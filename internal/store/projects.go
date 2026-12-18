package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// NewProject is everything CreateProject stores in one transaction.
// DefaultBranch becomes the branch of the prod environment.
type NewProject struct {
	Slug          string
	RepoID        int64
	RepoFullName  string
	DefaultBranch string
	BuildMode     core.BuildMode
	ComposeFile   string
	Services      []core.Service // ID, ProjectID and UpdatedAt are ignored
	Routes        []NewRoute
	EnvVars       []NewEnvVar
	// GrantUserID, when set, is assigned the new project, so a developer
	// who is limited to assigned projects can use what they just imported.
	GrantUserID int64
}

// NewRoute is a route given by service name, since IDs do not exist yet.
type NewRoute struct {
	Env     core.EnvName
	Service string
	Host    string
	Path    string
	Custom  bool
}

// NewEnvVar is an env value given by service name. Service "" means shared.
type NewEnvVar struct {
	Env        core.EnvName
	Service    string
	Key        string
	Ciphertext []byte
	BuildTime  bool
}

const projectCols = "id, slug, repo_id, repo_full_name, default_branch, build_mode, compose_file, created_at"

func scanProject(r scanner) (core.Project, error) {
	var p core.Project
	var created int64
	err := r.Scan(&p.ID, &p.Slug, &p.RepoID, &p.RepoFullName, &p.DefaultBranch, &p.BuildMode, &p.ComposeFile, &created)
	p.CreatedAt = fromMS(created)
	return p, err
}

// CreateProject stores a project with its services, both environments (dev is
// disabled, on branch "dev"), slots for web services, routes and env values.
// A taken slug returns ErrConflict.
func (s *Store) CreateProject(ctx context.Context, np NewProject) (core.Project, error) {
	var p core.Project
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := ms(s.now())
		res, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, repo_id, repo_full_name, default_branch, build_mode, compose_file, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			np.Slug, np.RepoID, np.RepoFullName, np.DefaultBranch, np.BuildMode, np.ComposeFile, now)
		if err != nil {
			return err
		}
		projectID, _ := res.LastInsertId()

		envIDs := map[core.EnvName]int64{}
		var envOrder []int64 // prod first, so port assignment is predictable
		for _, e := range []struct {
			name    core.EnvName
			branch  string
			enabled bool
		}{{core.EnvProd, np.DefaultBranch, true}, {core.EnvDev, "dev", false}} {
			res, err := tx.ExecContext(ctx, "INSERT INTO environments (project_id, name, branch, enabled) VALUES (?, ?, ?, ?)",
				projectID, e.name, e.branch, boolInt(e.enabled))
			if err != nil {
				return err
			}
			envIDs[e.name], _ = res.LastInsertId()
			envOrder = append(envOrder, envIDs[e.name])
		}

		svcIDs := map[string]int64{}
		for _, svc := range np.Services {
			id, err := insertService(ctx, tx, projectID, svc, now)
			if err != nil {
				return err
			}
			svcIDs[svc.Name] = id
			if svc.Type == core.ServiceWeb {
				for _, envID := range envOrder {
					if _, err := ensureSlots(ctx, tx, envID, id); err != nil {
						return err
					}
				}
			}
		}

		for _, r := range np.Routes {
			envID, svcID := envIDs[r.Env], svcIDs[r.Service]
			if envID == 0 || svcID == 0 {
				return fmt.Errorf("route %s%s: unknown environment %q or service %q", r.Host, r.Path, r.Env, r.Service)
			}
			if err := insertRoute(ctx, tx, core.Route{EnvironmentID: envID, ServiceID: svcID, Host: r.Host, Path: r.Path, Custom: r.Custom}); err != nil {
				return err
			}
		}

		for _, v := range np.EnvVars {
			svcID := int64(0)
			if v.Service != "" {
				if svcID = svcIDs[v.Service]; svcID == 0 {
					return fmt.Errorf("env var %s: unknown service %q", v.Key, v.Service)
				}
			}
			if err := upsertEnvVar(ctx, tx, core.EnvVar{ProjectID: projectID, Env: v.Env, ServiceID: svcID,
				Key: v.Key, Ciphertext: v.Ciphertext, BuildTime: v.BuildTime}, now); err != nil {
				return err
			}
		}

		if np.GrantUserID != 0 {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO user_projects (user_id, project_id) VALUES (?, ?)",
				np.GrantUserID, projectID); err != nil {
				return err
			}
		}

		p, err = scanProject(tx.QueryRowContext(ctx, "SELECT "+projectCols+" FROM projects WHERE id = ?", projectID))
		return err
	})
	if err != nil {
		return core.Project{}, fmt.Errorf("create project %q: %w", np.Slug, err)
	}
	return p, nil
}

// GetProject returns a project by ID, or ErrNotFound.
func (s *Store) GetProject(ctx context.Context, id int64) (core.Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, "SELECT "+projectCols+" FROM projects WHERE id = ?", id))
	if err != nil {
		return core.Project{}, fmt.Errorf("get project %d: %w", id, mapErr(err))
	}
	return p, nil
}

// GetProjectBySlug returns a project by slug, or ErrNotFound.
func (s *Store) GetProjectBySlug(ctx context.Context, slug string) (core.Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, "SELECT "+projectCols+" FROM projects WHERE slug = ?", slug))
	if err != nil {
		return core.Project{}, fmt.Errorf("get project %q: %w", slug, mapErr(err))
	}
	return p, nil
}

func (s *Store) queryProjects(ctx context.Context, where string, args ...any) ([]core.Project, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+projectCols+" FROM projects "+where+" ORDER BY slug", args...)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	var out []core.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListProjects returns all projects ordered by slug.
func (s *Store) ListProjects(ctx context.Context) ([]core.Project, error) {
	return s.queryProjects(ctx, "")
}

// ListProjectsByRepo returns the projects imported from a repo.
func (s *Store) ListProjectsByRepo(ctx context.Context, repoID int64) ([]core.Project, error) {
	return s.queryProjects(ctx, "WHERE repo_id = ?", repoID)
}

// UpdateProject changes the repo fields, default branch, build mode and
// Compose file. The slug never changes.
func (s *Store) UpdateProject(ctx context.Context, p core.Project) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, `UPDATE projects SET repo_id = ?, repo_full_name = ?, default_branch = ?,
			build_mode = ?, compose_file = ? WHERE id = ?`,
			p.RepoID, p.RepoFullName, p.DefaultBranch, p.BuildMode, p.ComposeFile, p.ID))
	})
}

// DeleteProject removes a project with everything under it: environments,
// services, routes, slots, env values, deployments and job runs.
func (s *Store) DeleteProject(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// env_vars cascade from the project; deleting them first keeps this
		// correct even if the schema changes.
		if _, err := tx.ExecContext(ctx, "DELETE FROM env_vars WHERE project_id = ?", id); err != nil {
			return err
		}
		return mustAffect(tx.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", id))
	})
}

// ---------------------------------------------------------------- environments

const envCols = "id, project_id, name, branch, enabled, auth_user, auth_hash, live_deployment_id, env_sync_sha"

func scanEnv(r scanner) (core.Environment, error) {
	var e core.Environment
	var enabled int
	err := r.Scan(&e.ID, &e.ProjectID, &e.Name, &e.Branch, &enabled, &e.AuthUser, &e.AuthHash, &e.LiveDeploymentID, &e.EnvSyncSHA)
	e.Enabled = enabled != 0
	return e, err
}

// GetEnvironment returns an environment by ID, or ErrNotFound.
func (s *Store) GetEnvironment(ctx context.Context, id int64) (core.Environment, error) {
	e, err := scanEnv(s.db.QueryRowContext(ctx, "SELECT "+envCols+" FROM environments WHERE id = ?", id))
	if err != nil {
		return core.Environment{}, fmt.Errorf("get environment %d: %w", id, mapErr(err))
	}
	return e, nil
}

// GetEnvironmentByName returns the prod or dev environment of a project.
func (s *Store) GetEnvironmentByName(ctx context.Context, projectID int64, name core.EnvName) (core.Environment, error) {
	e, err := scanEnv(s.db.QueryRowContext(ctx, "SELECT "+envCols+" FROM environments WHERE project_id = ? AND name = ?", projectID, name))
	if err != nil {
		return core.Environment{}, fmt.Errorf("get environment %s of project %d: %w", name, projectID, mapErr(err))
	}
	return e, nil
}

// ListEnvironments returns the environments of a project, prod first.
func (s *Store) ListEnvironments(ctx context.Context, projectID int64) ([]core.Environment, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+envCols+" FROM environments WHERE project_id = ? ORDER BY id", projectID)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	defer rows.Close()
	var out []core.Environment
	for rows.Next() {
		e, err := scanEnv(rows)
		if err != nil {
			return nil, fmt.Errorf("list environments: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpdateEnvironment changes branch, enabled flag and basic auth. It does not
// touch the live deployment; use SetLive or Promote for that.
func (s *Store) UpdateEnvironment(ctx context.Context, e core.Environment) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE environments SET branch = ?, enabled = ?, auth_user = ?, auth_hash = ? WHERE id = ?",
			e.Branch, boolInt(e.Enabled), e.AuthUser, e.AuthHash, e.ID))
	})
}

// SetEnvSyncSHA records the commit whose .env files were last compared with
// the stored values of an environment.
func (s *Store) SetEnvSyncSHA(ctx context.Context, environmentID int64, sha string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE environments SET env_sync_sha = ? WHERE id = ?", sha, environmentID))
	})
}

// SetLive sets the live deployment of an environment. Promote does this as
// part of a full switch; SetLive is for clearing it (0) or manual repair.
func (s *Store) SetLive(ctx context.Context, environmentID, deploymentID int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE environments SET live_deployment_id = ? WHERE id = ?", deploymentID, environmentID))
	})
}

// ---------------------------------------------------------------- services

const serviceCols = `id, project_id, name, type, framework, root, context, dockerfile, build_command,
  start_command, release_command, port, health_path, schedule, watch_paths, memory_mb, cpus, updated_at`

func scanService(r scanner) (core.Service, error) {
	var v core.Service
	var watch string
	var updated int64
	err := r.Scan(&v.ID, &v.ProjectID, &v.Name, &v.Type, &v.Framework, &v.Root, &v.Context, &v.Dockerfile,
		&v.BuildCommand, &v.StartCommand, &v.ReleaseCommand, &v.Port, &v.HealthPath, &v.Schedule,
		&watch, &v.MemoryMB, &v.CPUs, &updated)
	if err != nil {
		return v, err
	}
	v.UpdatedAt = fromMS(updated)
	if err := json.Unmarshal([]byte(watch), &v.WatchPaths); err != nil {
		return v, fmt.Errorf("bad watch_paths: %w", err)
	}
	return v, nil
}

func watchJSON(paths []string) string {
	if paths == nil {
		paths = []string{}
	}
	b, _ := json.Marshal(paths)
	return string(b)
}

func insertService(ctx context.Context, tx querier, projectID int64, v core.Service, now int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO services (project_id, name, type, framework, root, context, dockerfile,
		build_command, start_command, release_command, port, health_path, schedule, watch_paths, memory_mb, cpus, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		projectID, v.Name, v.Type, v.Framework, v.Root, v.Context, v.Dockerfile, v.BuildCommand, v.StartCommand,
		v.ReleaseCommand, v.Port, v.HealthPath, v.Schedule, watchJSON(v.WatchPaths), v.MemoryMB, v.CPUs, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ensureSlotsForProject gives a web service slots in every environment.
func ensureSlotsForProject(ctx context.Context, tx querier, projectID, serviceID int64) error {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM environments WHERE project_id = ?", projectID)
	if err != nil {
		return err
	}
	var envIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		envIDs = append(envIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range envIDs {
		if _, err := ensureSlots(ctx, tx, id, serviceID); err != nil {
			return err
		}
	}
	return nil
}

// CreateService adds a service to a project. A web service also gets slots in
// every environment. A taken name returns ErrConflict.
func (s *Store) CreateService(ctx context.Context, projectID int64, v core.Service) (core.Service, error) {
	var out core.Service
	err := s.write(ctx, func(tx *sql.Tx) error {
		id, err := insertService(ctx, tx, projectID, v, ms(s.now()))
		if err != nil {
			return err
		}
		if v.Type == core.ServiceWeb {
			if err := ensureSlotsForProject(ctx, tx, projectID, id); err != nil {
				return err
			}
		}
		out, err = scanService(tx.QueryRowContext(ctx, "SELECT "+serviceCols+" FROM services WHERE id = ?", id))
		return err
	})
	if err != nil {
		return core.Service{}, fmt.Errorf("create service %q: %w", v.Name, err)
	}
	return out, nil
}

// UpdateService replaces every editable field of a service and sets
// UpdatedAt. If it became a web service it gets slots.
func (s *Store) UpdateService(ctx context.Context, v core.Service) (core.Service, error) {
	var out core.Service
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, `UPDATE services SET name = ?, type = ?, framework = ?, root = ?, context = ?,
			dockerfile = ?, build_command = ?, start_command = ?, release_command = ?, port = ?, health_path = ?,
			schedule = ?, watch_paths = ?, memory_mb = ?, cpus = ?, updated_at = ? WHERE id = ?`,
			v.Name, v.Type, v.Framework, v.Root, v.Context, v.Dockerfile, v.BuildCommand, v.StartCommand,
			v.ReleaseCommand, v.Port, v.HealthPath, v.Schedule, watchJSON(v.WatchPaths), v.MemoryMB, v.CPUs,
			ms(s.now()), v.ID))
		if err != nil {
			return err
		}
		out, err = scanService(tx.QueryRowContext(ctx, "SELECT "+serviceCols+" FROM services WHERE id = ?", v.ID))
		if err != nil {
			return err
		}
		if out.Type == core.ServiceWeb {
			return ensureSlotsForProject(ctx, tx, out.ProjectID, out.ID)
		}
		return nil
	})
	if err != nil {
		return core.Service{}, fmt.Errorf("update service %d: %w", v.ID, err)
	}
	return out, nil
}

// DeleteService removes a service with its env values, routes and slots.
func (s *Store) DeleteService(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// env_vars.service_id has no foreign key.
		if _, err := tx.ExecContext(ctx, "DELETE FROM env_vars WHERE service_id = ?", id); err != nil {
			return err
		}
		return mustAffect(tx.ExecContext(ctx, "DELETE FROM services WHERE id = ?", id))
	})
}

// GetService returns a service by ID, or ErrNotFound.
func (s *Store) GetService(ctx context.Context, id int64) (core.Service, error) {
	v, err := scanService(s.db.QueryRowContext(ctx, "SELECT "+serviceCols+" FROM services WHERE id = ?", id))
	if err != nil {
		return core.Service{}, fmt.Errorf("get service %d: %w", id, mapErr(err))
	}
	return v, nil
}

// ListServices returns the services of a project ordered by name.
func (s *Store) ListServices(ctx context.Context, projectID int64) ([]core.Service, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+serviceCols+" FROM services WHERE project_id = ? ORDER BY name", projectID)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	defer rows.Close()
	var out []core.Service
	for rows.Next() {
		v, err := scanService(rows)
		if err != nil {
			return nil, fmt.Errorf("list services: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- routes

func insertRoute(ctx context.Context, tx querier, r core.Route) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO routes (environment_id, service_id, host, path, custom) VALUES (?, ?, ?, ?, ?)",
		r.EnvironmentID, r.ServiceID, r.Host, r.Path, boolInt(r.Custom))
	return err
}

// ListRoutes returns the routes of an environment.
func (s *Store) ListRoutes(ctx context.Context, environmentID int64) ([]core.Route, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, environment_id, service_id, host, path, custom
		FROM routes WHERE environment_id = ? ORDER BY host, path, id`, environmentID)
	if err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}
	defer rows.Close()
	var out []core.Route
	for rows.Next() {
		var r core.Route
		var custom int
		if err := rows.Scan(&r.ID, &r.EnvironmentID, &r.ServiceID, &r.Host, &r.Path, &custom); err != nil {
			return nil, fmt.Errorf("list routes: %w", err)
		}
		r.Custom = custom != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateRoute adds a route. A host and path already in use (by any project)
// returns ErrConflict.
func (s *Store) CreateRoute(ctx context.Context, r core.Route) (core.Route, error) {
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO routes (environment_id, service_id, host, path, custom) VALUES (?, ?, ?, ?, ?)",
			r.EnvironmentID, r.ServiceID, r.Host, r.Path, boolInt(r.Custom))
		if err != nil {
			return err
		}
		r.ID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return core.Route{}, fmt.Errorf("create route %s%s: %w", r.Host, r.Path, err)
	}
	return r, nil
}

// DeleteRoute removes a route, or returns ErrNotFound.
func (s *Store) DeleteRoute(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "DELETE FROM routes WHERE id = ?", id))
	})
}

// ---------------------------------------------------------------- slots

// EnsureSlots gives a web service in an environment its two loopback ports,
// the lowest free ones in 20000-21999. If it already has slots they are
// returned unchanged. Allocation runs in one write transaction, so two
// callers (even in different processes) never get the same port.
func (s *Store) EnsureSlots(ctx context.Context, environmentID, serviceID int64) (core.Slots, error) {
	var out core.Slots
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = ensureSlots(ctx, tx, environmentID, serviceID)
		return err
	})
	if err != nil {
		return core.Slots{}, fmt.Errorf("ensure slots: %w", err)
	}
	return out, nil
}

func scanSlots(r scanner) (core.Slots, error) {
	var sl core.Slots
	err := r.Scan(&sl.EnvironmentID, &sl.ServiceID, &sl.BluePort, &sl.GreenPort, &sl.Active)
	return sl, err
}

const slotCols = "environment_id, service_id, blue_port, green_port, active"

func ensureSlots(ctx context.Context, tx querier, environmentID, serviceID int64) (core.Slots, error) {
	sl, err := scanSlots(tx.QueryRowContext(ctx, "SELECT "+slotCols+" FROM slots WHERE environment_id = ? AND service_id = ?",
		environmentID, serviceID))
	if err == nil {
		return sl, nil
	}
	if err != sql.ErrNoRows {
		return core.Slots{}, err
	}

	used := map[int]bool{}
	rows, err := tx.QueryContext(ctx, "SELECT blue_port, green_port FROM slots")
	if err != nil {
		return core.Slots{}, err
	}
	for rows.Next() {
		var b, g int
		if err := rows.Scan(&b, &g); err != nil {
			rows.Close()
			return core.Slots{}, err
		}
		used[b], used[g] = true, true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return core.Slots{}, err
	}

	var free []int
	for p := core.MinHostPort; p <= core.MaxHostPort && len(free) < 2; p++ {
		if !used[p] {
			free = append(free, p)
		}
	}
	if len(free) < 2 {
		return core.Slots{}, fmt.Errorf("no free ports left in %d-%d", core.MinHostPort, core.MaxHostPort)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO slots (environment_id, service_id, blue_port, green_port) VALUES (?, ?, ?, ?)",
		environmentID, serviceID, free[0], free[1]); err != nil {
		return core.Slots{}, err
	}
	return core.Slots{EnvironmentID: environmentID, ServiceID: serviceID, BluePort: free[0], GreenPort: free[1]}, nil
}

// GetSlots returns the slots of every web service in an environment.
func (s *Store) GetSlots(ctx context.Context, environmentID int64) ([]core.Slots, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+slotCols+" FROM slots WHERE environment_id = ? ORDER BY service_id", environmentID)
	if err != nil {
		return nil, fmt.Errorf("get slots: %w", err)
	}
	defer rows.Close()
	var out []core.Slots
	for rows.Next() {
		sl, err := scanSlots(rows)
		if err != nil {
			return nil, fmt.Errorf("get slots: %w", err)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// SetActive records which color of a service is serving.
func (s *Store) SetActive(ctx context.Context, environmentID, serviceID int64, active core.Color) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "UPDATE slots SET active = ? WHERE environment_id = ? AND service_id = ?",
			active, environmentID, serviceID))
	})
}

// ---------------------------------------------------------------- env vars

func upsertEnvVar(ctx context.Context, tx querier, v core.EnvVar, now int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO env_vars (project_id, env, service_id, key, ciphertext, build_time, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, env, service_id, key) DO UPDATE SET ciphertext = excluded.ciphertext,
		  build_time = excluded.build_time, updated_at = excluded.updated_at`,
		v.ProjectID, v.Env, v.ServiceID, v.Key, v.Ciphertext, boolInt(v.BuildTime), now)
	return err
}

// UpsertEnvVars stores many values in one transaction. A value is identified
// by (project, env, service, key).
func (s *Store) UpsertEnvVars(ctx context.Context, vars []core.EnvVar) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		now := ms(s.now())
		for _, v := range vars {
			if err := upsertEnvVar(ctx, tx, v, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEnvVar removes one value, or returns ErrNotFound.
func (s *Store) DeleteEnvVar(ctx context.Context, projectID int64, env core.EnvName, serviceID int64, key string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "DELETE FROM env_vars WHERE project_id = ? AND env = ? AND service_id = ? AND key = ?",
			projectID, env, serviceID, key))
	})
}

// GetEnvVar returns one value with its ciphertext, or ErrNotFound.
func (s *Store) GetEnvVar(ctx context.Context, id int64) (core.EnvVar, error) {
	var v core.EnvVar
	var build int
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT id, project_id, env, service_id, key, ciphertext, build_time, updated_at
		FROM env_vars WHERE id = ?`, id).Scan(&v.ID, &v.ProjectID, &v.Env, &v.ServiceID, &v.Key, &v.Ciphertext, &build, &updated)
	if err != nil {
		return core.EnvVar{}, fmt.Errorf("get env var %d: %w", id, mapErr(err))
	}
	v.BuildTime, v.UpdatedAt = build != 0, fromMS(updated)
	return v, nil
}

// ListEnvVars returns all values of a project for one environment, shared and
// per service, with their ciphertext.
func (s *Store) ListEnvVars(ctx context.Context, projectID int64, env core.EnvName) ([]core.EnvVar, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, env, service_id, key, ciphertext, build_time, updated_at
		FROM env_vars WHERE project_id = ? AND env = ? ORDER BY service_id, key`, projectID, env)
	if err != nil {
		return nil, fmt.Errorf("list env vars: %w", err)
	}
	defer rows.Close()
	var out []core.EnvVar
	for rows.Next() {
		var v core.EnvVar
		var build int
		var updated int64
		if err := rows.Scan(&v.ID, &v.ProjectID, &v.Env, &v.ServiceID, &v.Key, &v.Ciphertext, &build, &updated); err != nil {
			return nil, fmt.Errorf("list env vars: %w", err)
		}
		v.BuildTime, v.UpdatedAt = build != 0, fromMS(updated)
		out = append(out, v)
	}
	return out, rows.Err()
}
