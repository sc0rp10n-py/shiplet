-- Times are unix milliseconds. Booleans are 0/1. Lists are JSON text.

CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value BLOB NOT NULL          -- secret settings are sealed before storing
) STRICT;

CREATE TABLE repos (
  id              INTEGER PRIMARY KEY,   -- GitHub repository ID
  installation_id INTEGER NOT NULL,
  full_name       TEXT NOT NULL,
  private         INTEGER NOT NULL DEFAULT 0,
  archived        INTEGER NOT NULL DEFAULT 0,
  default_branch  TEXT NOT NULL,
  pushed_at       INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE scans (
  repo_id    INTEGER NOT NULL,
  branch     TEXT NOT NULL,
  status     TEXT NOT NULL,              -- pending | done | failed
  result     TEXT NOT NULL DEFAULT '',   -- core.ScanResult as JSON
  error      TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (repo_id, branch)
) STRICT;

CREATE TABLE projects (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  slug           TEXT NOT NULL UNIQUE,
  repo_id        INTEGER NOT NULL,       -- no foreign key: repo access can be revoked
  repo_full_name TEXT NOT NULL,
  default_branch TEXT NOT NULL,
  build_mode     TEXT NOT NULL CHECK (build_mode IN ('server', 'actions')),
  compose_file   TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL
) STRICT;

CREATE TABLE environments (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id         INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name               TEXT NOT NULL CHECK (name IN ('prod', 'dev')),
  branch             TEXT NOT NULL,
  enabled            INTEGER NOT NULL DEFAULT 1,
  auth_user          TEXT NOT NULL DEFAULT '',
  auth_hash          TEXT NOT NULL DEFAULT '',
  live_deployment_id INTEGER NOT NULL DEFAULT 0,
  UNIQUE (project_id, name)
) STRICT;

CREATE TABLE services (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id      INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name            TEXT NOT NULL,
  type            TEXT NOT NULL CHECK (type IN ('web', 'worker', 'job', 'data')),
  framework       TEXT NOT NULL,
  root            TEXT NOT NULL DEFAULT '.',
  context         TEXT NOT NULL DEFAULT '.',
  dockerfile      TEXT NOT NULL DEFAULT '',
  build_command   TEXT NOT NULL DEFAULT '',
  start_command   TEXT NOT NULL DEFAULT '',
  release_command TEXT NOT NULL DEFAULT '',
  port            INTEGER NOT NULL DEFAULT 0,
  health_path     TEXT NOT NULL DEFAULT '/',
  schedule        TEXT NOT NULL DEFAULT '',
  watch_paths     TEXT NOT NULL DEFAULT '[]',
  memory_mb       INTEGER NOT NULL DEFAULT 0,
  cpus            REAL NOT NULL DEFAULT 0,
  updated_at      INTEGER NOT NULL,
  UNIQUE (project_id, name)
) STRICT;

CREATE TABLE routes (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  service_id     INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  host           TEXT NOT NULL,
  path           TEXT NOT NULL DEFAULT '',
  custom         INTEGER NOT NULL DEFAULT 0,
  UNIQUE (host, path)
) STRICT;

CREATE TABLE slots (
  environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  service_id     INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  blue_port      INTEGER NOT NULL UNIQUE,
  green_port     INTEGER NOT NULL UNIQUE,
  active         TEXT NOT NULL DEFAULT '' CHECK (active IN ('', 'blue', 'green')),
  PRIMARY KEY (environment_id, service_id)
) STRICT;

CREATE TABLE env_vars (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  env        TEXT NOT NULL CHECK (env IN ('prod', 'dev')),
  service_id INTEGER NOT NULL DEFAULT 0,  -- 0 = shared; cleaned up in code
  key        TEXT NOT NULL,
  ciphertext BLOB NOT NULL,
  build_time INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  UNIQUE (project_id, env, service_id, key)
) STRICT;

CREATE TABLE deployments (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  commit_sha     TEXT NOT NULL,
  commit_message TEXT NOT NULL DEFAULT '',
  commit_author  TEXT NOT NULL DEFAULT '',
  trigger        TEXT NOT NULL,
  status         TEXT NOT NULL,
  error          TEXT NOT NULL DEFAULT '',
  rollback_of    INTEGER NOT NULL DEFAULT 0,
  created_at     INTEGER NOT NULL,
  started_at     INTEGER,
  finished_at    INTEGER,
  compose_sealed BLOB,
  compose_masked TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX deployments_env ON deployments (environment_id, id DESC);

CREATE TABLE deployment_images (
  deployment_id INTEGER NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
  service_id    INTEGER NOT NULL,
  image         TEXT NOT NULL,
  reused        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (deployment_id, service_id)
) STRICT;

CREATE TABLE job_runs (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  service_id     INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  trigger        TEXT NOT NULL,
  exit_code      INTEGER,
  started_at     INTEGER NOT NULL,
  finished_at    INTEGER
) STRICT;
CREATE INDEX job_runs_service ON job_runs (environment_id, service_id, id DESC);

-- Work queue, drained by the worker.
CREATE TABLE tasks (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  kind        TEXT NOT NULL,
  -- Tasks sharing a lock never run at the same time, e.g. "env:12".
  lock        TEXT NOT NULL DEFAULT '',
  payload     TEXT NOT NULL DEFAULT '{}',
  state       TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'failed')),
  attempts    INTEGER NOT NULL DEFAULT 0,
  error       TEXT NOT NULL DEFAULT '',
  run_after   INTEGER NOT NULL DEFAULT 0,
  lease_until INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL
) STRICT;
CREATE INDEX tasks_queue ON tasks (state, run_after, id);

CREATE TABLE sessions (
  token_hash BLOB PRIMARY KEY,           -- SHA-256 of the cookie value
  github_id  INTEGER NOT NULL,
  login      TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
) STRICT;

CREATE TABLE webhook_deliveries (
  id          TEXT PRIMARY KEY,          -- X-GitHub-Delivery
  received_at INTEGER NOT NULL
) STRICT;
