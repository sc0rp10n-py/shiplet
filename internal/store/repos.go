package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Scan states.
const (
	ScanPending = "pending"
	ScanDone    = "done"
	ScanFailed  = "failed"
)

// Scan is the stored state of a repo scan for one branch.
type Scan struct {
	RepoID    int64
	Branch    string
	Status    string
	Result    *core.ScanReport // nil unless Status is ScanDone
	Error     string
	UpdatedAt time.Time
}

const repoCols = "id, installation_id, full_name, private, archived, default_branch, pushed_at"

func scanRepo(r scanner) (core.Repo, error) {
	var repo core.Repo
	var private, archived int
	var pushed int64
	err := r.Scan(&repo.ID, &repo.InstallationID, &repo.FullName, &private, &archived, &repo.DefaultBranch, &pushed)
	repo.Private, repo.Archived, repo.PushedAt = private != 0, archived != 0, fromMS(pushed)
	return repo, err
}

func upsertRepo(ctx context.Context, tx querier, r core.Repo) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO repos (`+repoCols+`) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET installation_id = excluded.installation_id,
		  full_name = excluded.full_name, private = excluded.private, archived = excluded.archived,
		  default_branch = excluded.default_branch, pushed_at = excluded.pushed_at`,
		r.ID, r.InstallationID, r.FullName, boolInt(r.Private), boolInt(r.Archived), r.DefaultBranch, ms(r.PushedAt))
	return err
}

// UpsertRepos inserts or updates repos by ID.
func (s *Store) UpsertRepos(ctx context.Context, repos []core.Repo) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, r := range repos {
			if err := upsertRepo(ctx, tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReplaceInstallationRepos makes repos the complete list of one installation:
// it upserts them and removes the installation's repos that are not listed,
// together with their scans.
func (s *Store) ReplaceInstallationRepos(ctx context.Context, installationID int64, repos []core.Repo) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		ids := make([]any, 0, len(repos)+1)
		ids = append(ids, installationID)
		marks := make([]string, 0, len(repos))
		for _, r := range repos {
			r.InstallationID = installationID
			if err := upsertRepo(ctx, tx, r); err != nil {
				return err
			}
			ids = append(ids, r.ID)
			marks = append(marks, "?")
		}
		cond := "installation_id = ?"
		if len(marks) > 0 {
			cond += " AND id NOT IN (" + strings.Join(marks, ",") + ")"
		}
		return deleteRepoWhere(ctx, tx, cond, ids...)
	})
}

// DeleteInstallation removes all repos of an installation, and their scans.
func (s *Store) DeleteInstallation(ctx context.Context, installationID int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return deleteRepoWhere(ctx, tx, "installation_id = ?", installationID)
	})
}

func deleteRepoWhere(ctx context.Context, tx querier, cond string, args ...any) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM scans WHERE repo_id IN (SELECT id FROM repos WHERE "+cond+")", args...); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM repos WHERE "+cond, args...)
	return err
}

// ListRepos returns all repos, most recently pushed first.
func (s *Store) ListRepos(ctx context.Context) ([]core.Repo, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+repoCols+" FROM repos ORDER BY pushed_at DESC, id")
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	defer rows.Close()
	var out []core.Repo
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, fmt.Errorf("list repos: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRepo returns one repo, or ErrNotFound.
func (s *Store) GetRepo(ctx context.Context, id int64) (core.Repo, error) {
	r, err := scanRepo(s.db.QueryRowContext(ctx, "SELECT "+repoCols+" FROM repos WHERE id = ?", id))
	if err != nil {
		return core.Repo{}, fmt.Errorf("get repo %d: %w", id, mapErr(err))
	}
	return r, nil
}

// SetScan stores the state of a scan. result is only kept for ScanDone.
func (s *Store) SetScan(ctx context.Context, repoID int64, branch, status string, result *core.ScanReport, errMsg string) error {
	var body []byte
	if result != nil {
		var err error
		if body, err = json.Marshal(result); err != nil {
			return fmt.Errorf("set scan: %w", err)
		}
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO scans (repo_id, branch, status, result, error, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(repo_id, branch) DO UPDATE SET status = excluded.status,
			  result = excluded.result, error = excluded.error, updated_at = excluded.updated_at`,
			repoID, branch, status, string(body), errMsg, ms(s.now()))
		return err
	})
}

// GetScan returns the scan of a repo branch, or ErrNotFound.
func (s *Store) GetScan(ctx context.Context, repoID int64, branch string) (Scan, error) {
	sc := Scan{RepoID: repoID, Branch: branch}
	var result string
	var updated int64
	err := s.db.QueryRowContext(ctx, "SELECT status, result, error, updated_at FROM scans WHERE repo_id = ? AND branch = ?",
		repoID, branch).Scan(&sc.Status, &result, &sc.Error, &updated)
	if err != nil {
		return Scan{}, fmt.Errorf("get scan: %w", mapErr(err))
	}
	sc.UpdatedAt = fromMS(updated)
	if result != "" {
		sc.Result = new(core.ScanReport)
		if err := json.Unmarshal([]byte(result), sc.Result); err != nil {
			return Scan{}, fmt.Errorf("get scan: bad stored result: %w", err)
		}
	}
	return sc, nil
}
