package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// User is a person who can log in. The owner has a GitHubID and no password;
// everyone else has a password once they accepted their invite.
type User struct {
	ID            int64
	Username      string
	GitHubID      int64 // 0 when not a GitHub user
	Role          core.Role
	AllProjects   bool
	ProjectIDs    []int64 // filled by GetUser, ListUsers and GetSession
	PasswordHash  string
	InviteHash    []byte // nil when there is no open invite
	InviteExpires time.Time
	Disabled      bool
	CreatedBy     int64
	CreatedAt     time.Time
	LastLoginAt   time.Time
}

// Principal is the view of u that request handlers use.
func (u User) Principal() core.Principal {
	return core.Principal{
		UserID: u.ID, Username: u.Username, Role: u.Role, AllProjects: u.AllProjects,
		ProjectIDs: u.ProjectIDs, GitHubID: u.GitHubID,
	}
}

const userCols = `id, username, github_id, role, all_projects, password_hash, invite_hash, invite_expires,
  disabled, created_by, created_at, last_login_at`

// userColsU is userCols for a query that names the users table "u".
const userColsU = `u.id, u.username, u.github_id, u.role, u.all_projects, u.password_hash, u.invite_hash,
  u.invite_expires, u.disabled, u.created_by, u.created_at, u.last_login_at`

// scanUser reads userCols, after any extra leading columns given in pre.
func scanUser(r scanner, pre ...any) (User, error) {
	var u User
	var gh sql.NullInt64
	var inviteExp, created, lastLogin int64
	dest := append(pre, &u.ID, &u.Username, &gh, &u.Role, &u.AllProjects, &u.PasswordHash, &u.InviteHash,
		&inviteExp, &u.Disabled, &u.CreatedBy, &created, &lastLogin)
	if err := r.Scan(dest...); err != nil {
		return User{}, err
	}
	u.GitHubID = gh.Int64
	u.InviteExpires, u.CreatedAt, u.LastLoginAt = fromMS(inviteExp), fromMS(created), fromMS(lastLogin)
	return u, nil
}

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

func (s *Store) userProjects(ctx context.Context, q querier, userID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT project_id FROM user_projects WHERE user_id = ? ORDER BY project_id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func setUserProjects(ctx context.Context, tx *sql.Tx, userID int64, projectIDs []int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM user_projects WHERE user_id = ?", userID); err != nil {
		return err
	}
	for _, pid := range projectIDs {
		// INSERT ... SELECT skips project IDs that do not exist.
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_projects (user_id, project_id)
			SELECT ?, id FROM projects WHERE id = ?`, userID, pid); err != nil {
			return err
		}
	}
	return nil
}

// CreateUser stores a user with its assigned projects and returns it.
// Username, Role, GitHubID, AllProjects, ProjectIDs, PasswordHash,
// InviteHash, InviteExpires and CreatedBy are used. A taken username or
// GitHub ID gives ErrConflict.
func (s *Store) CreateUser(ctx context.Context, u User) (User, error) {
	var id int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO users (username, github_id, role, all_projects, password_hash,
			invite_hash, invite_expires, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			u.Username, nullID(u.GitHubID), u.Role, boolInt(u.AllProjects), u.PasswordHash, u.InviteHash,
			ms(u.InviteExpires), u.CreatedBy, ms(s.now()))
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return setUserProjects(ctx, tx, id, u.ProjectIDs)
	})
	if err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	return s.GetUser(ctx, id)
}

func (s *Store) getUser(ctx context.Context, where string, arg any) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE "+where, arg))
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", mapErr(err))
	}
	if u.ProjectIDs, err = s.userProjects(ctx, s.db, u.ID); err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

// GetUser returns a user by ID, or ErrNotFound.
func (s *Store) GetUser(ctx context.Context, id int64) (User, error) {
	return s.getUser(ctx, "id = ?", id)
}

// GetUserByUsername returns a user by username, ignoring case, or ErrNotFound.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (User, error) {
	return s.getUser(ctx, "username = ?", username)
}

// GetUserByGitHubID returns the user with this GitHub ID, or ErrNotFound.
func (s *Store) GetUserByGitHubID(ctx context.Context, githubID int64) (User, error) {
	return s.getUser(ctx, "github_id = ?", githubID)
}

// GetUserByInviteHash returns the user whose open invite has this hash, or
// ErrNotFound. The caller checks InviteExpires.
func (s *Store) GetUserByInviteHash(ctx context.Context, hash []byte) (User, error) {
	return s.getUser(ctx, "invite_hash = ?", hash)
}

// ListUsers returns every user: the owner first, then by username.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+" FROM users ORDER BY role != 'owner', username")
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("list users: %w", err)
		}
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	for i := range out {
		if out[i].ProjectIDs, err = s.userProjects(ctx, s.db, out[i].ID); err != nil {
			return nil, fmt.Errorf("list users: %w", err)
		}
	}
	return out, nil
}

// UpdateUser changes Role, AllProjects, Disabled and the assigned
// ProjectIDs of the user u.ID.
func (s *Store) UpdateUser(ctx context.Context, u User) (User, error) {
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx, "UPDATE users SET role = ?, all_projects = ?, disabled = ? WHERE id = ?",
			u.Role, boolInt(u.AllProjects), boolInt(u.Disabled), u.ID)); err != nil {
			return err
		}
		if u.Disabled {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", u.ID); err != nil {
				return err
			}
		}
		return setUserProjects(ctx, tx, u.ID, u.ProjectIDs)
	})
	if err != nil {
		return User{}, fmt.Errorf("update user: %w", err)
	}
	return s.GetUser(ctx, u.ID)
}

// DeleteUser removes a user and its sessions.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id))
	})
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return nil
}

// SetPassword stores a new bcrypt hash and closes any open invite.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		return mustAffect(tx.ExecContext(ctx,
			"UPDATE users SET password_hash = ?, invite_hash = NULL, invite_expires = 0 WHERE id = ?", hash, id))
	})
	if err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	return nil
}

// SetInvite opens a new invite for the user (replacing any earlier one),
// clears the password and logs the user out everywhere.
func (s *Store) SetInvite(ctx context.Context, id int64, hash []byte, expires time.Time) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx,
			"UPDATE users SET invite_hash = ?, invite_expires = ?, password_hash = '' WHERE id = ?",
			hash, ms(expires), id)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id)
		return err
	})
	if err != nil {
		return fmt.Errorf("set invite: %w", err)
	}
	return nil
}

// TouchLogin records the time of a successful login.
func (s *Store) TouchLogin(ctx context.Context, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET last_login_at = ? WHERE id = ?", ms(s.now()), id)
		return err
	})
}
