-- People who can log in. The owner logs in with GitHub (github_id set, no
-- password). Everyone else is invited by link and sets a password.

CREATE TABLE users (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  username       TEXT NOT NULL UNIQUE COLLATE NOCASE,
  github_id      INTEGER UNIQUE,                 -- only the owner has one
  role           TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'developer')),
  all_projects   INTEGER NOT NULL DEFAULT 0,     -- developers: every project, not only user_projects
  password_hash  TEXT NOT NULL DEFAULT '',       -- bcrypt; '' until the invite is accepted
  invite_hash    BLOB,                           -- SHA-256 of the invite token
  invite_expires INTEGER NOT NULL DEFAULT 0,
  disabled       INTEGER NOT NULL DEFAULT 0,
  created_by     INTEGER NOT NULL DEFAULT 0,
  created_at     INTEGER NOT NULL,
  last_login_at  INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE UNIQUE INDEX users_invite ON users (invite_hash) WHERE invite_hash IS NOT NULL;

CREATE TABLE user_projects (
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  PRIMARY KEY (user_id, project_id)
) STRICT;

-- The owner of an existing install becomes the first user.
INSERT INTO users (username, github_id, role, all_projects, created_at)
SELECT COALESCE((SELECT CAST(value AS TEXT) FROM settings WHERE key = 'auth.owner_login'), 'owner'),
       CAST(CAST(value AS TEXT) AS INTEGER), 'owner', 1,
       CAST(unixepoch('subsec') * 1000 AS INTEGER)
FROM settings WHERE key = 'auth.owner_id';

-- Sessions now point at a user. Old sessions are dropped: everyone logs in
-- once more after the upgrade.
DROP TABLE sessions;
CREATE TABLE sessions (
  token_hash BLOB PRIMARY KEY,           -- SHA-256 of the cookie value
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX sessions_user ON sessions (user_id);

ALTER TABLE deployments ADD COLUMN triggered_by TEXT NOT NULL DEFAULT '';
