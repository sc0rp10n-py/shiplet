package core

import (
	"context"
	"slices"
)

// Role is what a user may do.
type Role string

const (
	// RoleOwner is the GitHub account that set Shiplet up. There is exactly
	// one, and nobody can change or remove it.
	RoleOwner Role = "owner"
	// RoleAdmin may do everything the owner can, including managing people.
	RoleAdmin Role = "admin"
	// RoleDeveloper may import repos, and deploy and edit projects, either all
	// of them or the ones assigned. A developer who is limited to assigned
	// projects is assigned each project they import. Developers cannot delete
	// projects, clean up the server or manage people.
	RoleDeveloper Role = "developer"
)

// ValidRole reports whether r is one of the roles above.
func ValidRole(r Role) bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleDeveloper
}

// Principal is the logged-in user behind a request.
type Principal struct {
	UserID      int64
	Username    string
	Role        Role
	AllProjects bool    // developers only; admins and the owner see everything anyway
	ProjectIDs  []int64 // assigned projects, for developers without AllProjects
	GitHubID    int64   // 0 for password users
}

// CanAdmin reports whether p may delete projects, clean up the server and
// manage people. Importing a repo does not need it.
func (p Principal) CanAdmin() bool { return p.Role == RoleOwner || p.Role == RoleAdmin }

// CanProject reports whether p may see and change the project.
func (p Principal) CanProject(projectID int64) bool {
	return p.CanAdmin() || p.AllProjects || slices.Contains(p.ProjectIDs, projectID)
}

// SeesAllProjects reports whether p can see every project.
func (p Principal) SeesAllProjects() bool { return p.CanAdmin() || p.AllProjects }

type principalKey struct{}

// WithPrincipal returns a context that carries p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the principal stored by WithPrincipal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
