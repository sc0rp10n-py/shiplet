package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func TestUsers(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	p1 := newProject(t, s, "one", "web")
	p2 := newProject(t, s, "two", "web")

	owner, err := s.CreateUser(ctx, User{Username: "Boss", Role: core.RoleOwner, GitHubID: 42})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	dev, err := s.CreateUser(ctx, User{Username: "dev", Role: core.RoleDeveloper, ProjectIDs: []int64{p1.ID, 999},
		InviteHash: []byte("inv"), InviteExpires: exp, CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dev.ProjectIDs, []int64{p1.ID}) || !dev.InviteExpires.Equal(exp) || dev.CreatedBy != owner.ID {
		t.Fatalf("dev = %+v", dev)
	}
	if _, err := s.CreateUser(ctx, User{Username: "DEV", Role: core.RoleAdmin}); !errors.Is(err, ErrConflict) {
		t.Fatalf("username must be unique ignoring case: %v", err)
	}
	if _, err := s.CreateUser(ctx, User{Username: "x", Role: "root"}); err == nil {
		t.Fatal("bad role accepted")
	}
	if u, err := s.GetUserByUsername(ctx, "boss"); err != nil || u.ID != owner.ID || u.GitHubID != 42 {
		t.Fatalf("by username = %+v, %v", u, err)
	}
	if u, err := s.GetUserByGitHubID(ctx, 42); err != nil || u.ID != owner.ID {
		t.Fatalf("by github = %+v, %v", u, err)
	}
	if u, err := s.GetUserByInviteHash(ctx, []byte("inv")); err != nil || u.ID != dev.ID {
		t.Fatalf("by invite = %+v, %v", u, err)
	}

	// Accepting the invite closes it.
	if err := s.SetPassword(ctx, dev.ID, "hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetUserByInviteHash(ctx, []byte("inv")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invite still open: %v", err)
	}

	// Sessions: disabling or re-inviting a user logs it out.
	sess := func(tok string) {
		if err := s.CreateSession(ctx, Session{TokenHash: []byte(tok), UserID: dev.ID, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	sess("a")
	sess("b")
	if err := s.DeleteUserSessions(ctx, dev.ID, []byte("a")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetSession(ctx, []byte("a")); err != nil {
		t.Fatalf("kept session gone: %v", err)
	}
	if _, _, err := s.GetSession(ctx, []byte("b")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other session kept: %v", err)
	}

	dev.Role, dev.AllProjects, dev.ProjectIDs = core.RoleDeveloper, false, []int64{p2.ID}
	dev, err = s.UpdateUser(ctx, dev)
	if err != nil || !slices.Equal(dev.ProjectIDs, []int64{p2.ID}) {
		t.Fatalf("update = %+v, %v", dev, err)
	}
	if _, u, err := s.GetSession(ctx, []byte("a")); err != nil || !slices.Equal(u.ProjectIDs, []int64{p2.ID}) {
		t.Fatalf("session user = %+v, %v", u, err)
	}
	dev.Disabled = true
	if _, err := s.UpdateUser(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetSession(ctx, []byte("a")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled user still has a session: %v", err)
	}
	dev.Disabled = false
	s.UpdateUser(ctx, dev)
	sess("c")
	if err := s.SetInvite(ctx, dev.ID, []byte("inv2"), exp); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.GetUser(ctx, dev.ID); u.PasswordHash != "" || string(u.InviteHash) != "inv2" {
		t.Fatalf("after invite = %+v", u)
	}
	if _, _, err := s.GetSession(ctx, []byte("c")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("re-invited user still has a session: %v", err)
	}

	// Deleting a project removes its assignments.
	if err := s.DeleteProject(ctx, p2.ID); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.GetUser(ctx, dev.ID); len(u.ProjectIDs) != 0 {
		t.Fatalf("assignment kept: %v", u.ProjectIDs)
	}

	list, err := s.ListUsers(ctx)
	if err != nil || len(list) != 2 || list[0].Role != core.RoleOwner {
		t.Fatalf("list = %+v, %v", list, err)
	}
	sess("d")
	if err := s.DeleteUser(ctx, dev.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetSession(ctx, []byte("d")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted user still has a session: %v", err)
	}
	if err := s.DeleteUser(ctx, dev.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// An install from before users existed keeps its owner.
func TestMigrationCopiesOwner(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := migrationFS.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		string(body),
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL) STRICT`,
		`INSERT INTO schema_migrations VALUES (1, '0001_init.sql', 0)`,
		`INSERT INTO settings VALUES ('auth.owner_login', CAST('octo' AS BLOB)), ('auth.owner_id', CAST('583231' AS BLOB))`,
		`INSERT INTO sessions VALUES (x'00', 583231, 'octo', 0, 9999999999999)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, err := s.GetUserByGitHubID(ctx, 583231)
	if err != nil || u.Username != "octo" || u.Role != core.RoleOwner || !u.AllProjects {
		t.Fatalf("owner = %+v, %v", u, err)
	}
	if _, _, err := s.GetSession(ctx, []byte{0}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old session survived: %v", err)
	}
}
