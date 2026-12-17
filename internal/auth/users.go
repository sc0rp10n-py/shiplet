package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const (
	inviteTTL   = 7 * 24 * time.Hour
	minPassword = 12 // characters
	maxPassword = 72 // bytes, the most bcrypt reads
	defaultCost = 12
	retryAfter  = "900"
)

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,38}$`)

// ---------------------------------------------------------------- helpers

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return false
	}
	return true
}

func writeFields(w http.ResponseWriter, fields map[string]string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "some fields need attention", "fields": fields})
}

// admins lets only admins and the owner through. It runs after Require.
func admins(h func(http.ResponseWriter, *http.Request, core.Principal)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := core.PrincipalFrom(r.Context())
		if !ok || !p.CanAdmin() {
			writeError(w, http.StatusForbidden, "admins only")
			return
		}
		h(w, r, p)
	})
}

func (a *Auth) cost() int {
	if a.o.BcryptCost > 0 {
		return a.o.BcryptCost
	}
	return defaultCost
}

func (a *Auth) hashPassword(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), a.cost())
	return string(h), err
}

// checkPassword compares pw with hash. With no hash it still spends the same
// time against a dummy one, so that the answer time does not tell which
// usernames exist.
func (a *Auth) checkPassword(hash, pw string) bool {
	a.dummyOnce.Do(func() { a.dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not a real password"), a.cost()) })
	if hash == "" {
		bcrypt.CompareHashAndPassword(a.dummyHash, []byte(pw))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

func passwordProblem(pw string) string {
	switch {
	case utf8.RuneCountInString(pw) < minPassword:
		return "use at least 12 characters"
	case len(pw) > maxPassword:
		return "use at most 72 bytes"
	}
	return ""
}

func isGitHubUser(u store.User) bool { return u.GitHubID != 0 || u.Role == core.RoleOwner }

func userKind(u store.User) string {
	if u.GitHubID != 0 {
		return "github"
	}
	return "password"
}

// ---------------------------------------------------------------- user JSON

type userJSON struct {
	ID              int64      `json:"id"`
	Username        string     `json:"username"`
	Role            core.Role  `json:"role"`
	AllProjects     bool       `json:"allProjects"`
	ProjectIDs      []int64    `json:"projectIds"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	InviteExpiresAt *time.Time `json:"inviteExpiresAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	LastLoginAt     *time.Time `json:"lastLoginAt"`
}

type inviteJSON struct {
	User      userJSON  `json:"user"`
	InviteURL string    `json:"inviteUrl"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func toUserJSON(u store.User) userJSON {
	out := userJSON{
		ID: u.ID, Username: u.Username, Role: u.Role, AllProjects: u.Principal().SeesAllProjects(),
		ProjectIDs: u.ProjectIDs, Kind: userKind(u), Status: "active", CreatedAt: u.CreatedAt.UTC(),
	}
	if out.ProjectIDs == nil {
		out.ProjectIDs = []int64{}
	}
	switch {
	case u.Disabled:
		out.Status = "disabled"
	case u.PasswordHash == "" && out.Kind == "password":
		out.Status = "invited"
		if !u.InviteExpires.IsZero() {
			t := u.InviteExpires.UTC()
			out.InviteExpiresAt = &t
		}
	}
	if !u.LastLoginAt.IsZero() {
		t := u.LastLoginAt.UTC()
		out.LastLoginAt = &t
	}
	return out
}

// ---------------------------------------------------------------- password login

// passwordLogin logs in everyone except the owner, who uses GitHub.
func (a *Auth) passwordLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	// A name that could never be a username needs no lookup and no limiter
	// key, so long junk names cannot fill the limiter's memory. The password
	// is still checked against the dummy hash to keep the timing the same.
	if !usernameRE.MatchString(in.Username) {
		if a.loginIP.Over(r) {
			w.Header().Set("Retry-After", retryAfter)
			writeError(w, http.StatusTooManyRequests, "too many login attempts, try again later")
			return
		}
		a.checkPassword("", in.Password)
		a.loginIP.Hit(r)
		writeError(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	key := strings.ToLower(in.Username)
	if a.loginIP.Over(r) || a.userLogin.OverKey(key) {
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusTooManyRequests, "too many login attempts, try again later")
		return
	}
	hash := ""
	user, err := a.o.Store.GetUserByUsername(r.Context(), in.Username)
	if err == nil && !user.Disabled && !isGitHubUser(user) {
		hash = user.PasswordHash
	}
	if !a.checkPassword(hash, in.Password) {
		a.loginIP.Hit(r)
		a.userLogin.HitKey(key)
		writeError(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	a.o.Store.TouchLogin(r.Context(), user.ID)
	if err := a.startSession(w, r, user.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "could not start the session")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- invites

// inviteURL is the link a person opens to set a password.
func (a *Auth) inviteURL(token string) string { return a.origin + "/invite#" + token }

// openInvite finds the user an invite token belongs to. Expired, closed and
// disabled invites count as unknown.
func (a *Auth) openInvite(r *http.Request, token string) (store.User, bool) {
	if token == "" || len(token) > 200 {
		return store.User{}, false
	}
	u, err := a.o.Store.GetUserByInviteHash(r.Context(), hashToken(token))
	if err != nil || u.Disabled || !a.now().Before(u.InviteExpires) {
		return store.User{}, false
	}
	return u, true
}

func (a *Auth) inviteCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	if a.inviteIP.Over(r) {
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	u, ok := a.openInvite(r, in.Token)
	if !ok {
		a.inviteIP.Hit(r)
		writeError(w, http.StatusNotFound, "this invite link does not work any more")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"username": u.Username, "role": u.Role})
}

func (a *Auth) inviteAccept(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if a.inviteIP.Over(r) {
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	notFound := func() {
		a.inviteIP.Hit(r)
		writeError(w, http.StatusNotFound, "this invite link does not work any more")
	}
	if _, ok := a.openInvite(r, in.Token); !ok {
		notFound()
		return
	}
	if msg := passwordProblem(in.Password); msg != "" {
		writeFields(w, map[string]string{"password": msg})
		return
	}
	hash, err := a.hashPassword(in.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not store the password")
		return
	}
	// Look again under the lock, so that two requests with one token cannot
	// both set a password.
	a.mu.Lock()
	u, ok := a.openInvite(r, in.Token)
	if ok {
		err = a.o.Store.SetPassword(r.Context(), u.ID, hash)
	}
	a.mu.Unlock()
	switch {
	case !ok:
		notFound()
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not store the password")
	default:
		a.o.Store.TouchLogin(r.Context(), u.ID)
		if err := a.startSession(w, r, u.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "could not start the session")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------------------------------------------------------------- me

func (a *Auth) me(w http.ResponseWriter, r *http.Request) {
	p, _ := core.PrincipalFrom(r.Context())
	u, err := a.o.Store.GetUser(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read your account")
		return
	}
	writeJSON(w, http.StatusOK, toUserJSON(u))
}

func (a *Auth) changePassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := core.PrincipalFrom(ctx)
	var in struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := a.o.Store.GetUser(ctx, p.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read your account")
		return
	}
	if isGitHubUser(u) {
		writeError(w, http.StatusForbidden, "this account logs in with GitHub and has no password")
		return
	}
	key := strings.ToLower(u.Username)
	if a.userLogin.OverKey(key) {
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusTooManyRequests, "too many wrong passwords, try again later")
		return
	}
	if !a.checkPassword(u.PasswordHash, in.Current) {
		a.userLogin.HitKey(key)
		writeFields(w, map[string]string{"current": "wrong password"})
		return
	}
	if msg := passwordProblem(in.Password); msg != "" {
		writeFields(w, map[string]string{"password": msg})
		return
	}
	hash, err := a.hashPassword(in.Password)
	if err == nil {
		err = a.o.Store.SetPassword(ctx, u.ID, hash)
	}
	if err == nil {
		err = a.o.Store.DeleteUserSessions(ctx, u.ID, hashToken(a.cookie(r, "")))
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not change the password")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- people

func (a *Auth) listUsers(w http.ResponseWriter, r *http.Request, _ core.Principal) {
	users, err := a.o.Store.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list people")
		return
	}
	out := make([]userJSON, len(users))
	for i, u := range users {
		out[i] = toUserJSON(u)
	}
	writeJSON(w, http.StatusOK, out)
}

func adminOrDeveloper(role string) (core.Role, bool) {
	switch core.Role(role) {
	case core.RoleAdmin, core.RoleDeveloper:
		return core.Role(role), true
	}
	return "", false
}

// answerInvite writes the user together with the invite link for token.
func (a *Auth) answerInvite(w http.ResponseWriter, r *http.Request, status int, id int64, token string, expires time.Time) {
	u, err := a.o.Store.GetUser(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the user")
		return
	}
	writeJSON(w, status, inviteJSON{User: toUserJSON(u), InviteURL: a.inviteURL(token), ExpiresAt: expires.UTC()})
}

func (a *Auth) createUser(w http.ResponseWriter, r *http.Request, caller core.Principal) {
	var in struct {
		Username    string  `json:"username"`
		Role        string  `json:"role"`
		AllProjects bool    `json:"allProjects"`
		ProjectIDs  []int64 `json:"projectIds"`
	}
	if !decode(w, r, &in) {
		return
	}
	errs := map[string]string{}
	if !usernameRE.MatchString(in.Username) {
		errs["username"] = "use 2 to 39 letters, digits, '-', '_' or '.', starting with a letter or digit"
	}
	role, ok := adminOrDeveloper(in.Role)
	if !ok {
		errs["role"] = "must be admin or developer"
	}
	if len(errs) > 0 {
		writeFields(w, errs)
		return
	}
	if role == core.RoleAdmin {
		in.AllProjects, in.ProjectIDs = true, nil
	}
	token := random(32)
	expires := a.now().Add(inviteTTL)
	u, err := a.o.Store.CreateUser(r.Context(), store.User{
		Username: in.Username, Role: role, AllProjects: in.AllProjects, ProjectIDs: in.ProjectIDs,
		InviteHash: hashToken(token), InviteExpires: expires, CreatedBy: caller.UserID,
	})
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "username taken")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not add the person")
		return
	}
	a.answerInvite(w, r, http.StatusCreated, u.ID, token, expires)
}

// target loads the user named in the path, or answers 404.
func (a *Auth) target(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if perr != nil {
		writeError(w, http.StatusNotFound, "no such user")
		return store.User{}, false
	}
	u, err := a.o.Store.GetUser(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such user")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not read the user")
	default:
		return u, true
	}
	return store.User{}, false
}

func (a *Auth) updateUser(w http.ResponseWriter, r *http.Request, caller core.Principal) {
	var in struct {
		Role        *string  `json:"role"`
		AllProjects *bool    `json:"allProjects"`
		ProjectIDs  *[]int64 `json:"projectIds"`
		Disabled    *bool    `json:"disabled"`
	}
	u, ok := a.target(w, r)
	if !ok || !decode(w, r, &in) {
		return
	}
	switch {
	case u.Role == core.RoleOwner:
		writeError(w, http.StatusForbidden, "the owner cannot be changed")
		return
	case u.ID == caller.UserID && (in.Role != nil || in.Disabled != nil):
		writeError(w, http.StatusForbidden, "you cannot change your own role or disable yourself")
		return
	}
	if in.Role != nil {
		role, ok := adminOrDeveloper(*in.Role)
		if !ok {
			writeFields(w, map[string]string{"role": "must be admin or developer"})
			return
		}
		// An admin who becomes a developer starts with no projects unless the
		// request says otherwise; keeping "all projects" would be a silent grant.
		if u.Role == core.RoleAdmin && role == core.RoleDeveloper && in.AllProjects == nil {
			u.AllProjects, u.ProjectIDs = false, nil
		}
		u.Role = role
	}
	if in.AllProjects != nil {
		u.AllProjects = *in.AllProjects
	}
	if in.ProjectIDs != nil {
		u.ProjectIDs = *in.ProjectIDs
	}
	if in.Disabled != nil {
		u.Disabled = *in.Disabled
	}
	if u.Role == core.RoleAdmin {
		u.AllProjects, u.ProjectIDs = true, nil
	}
	updated, err := a.o.Store.UpdateUser(r.Context(), u)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not change the person")
		return
	}
	writeJSON(w, http.StatusOK, toUserJSON(updated))
}

func (a *Auth) deleteUser(w http.ResponseWriter, r *http.Request, caller core.Principal) {
	u, ok := a.target(w, r)
	if !ok {
		return
	}
	switch {
	case u.Role == core.RoleOwner:
		writeError(w, http.StatusForbidden, "the owner cannot be removed")
		return
	case u.ID == caller.UserID:
		writeError(w, http.StatusForbidden, "you cannot remove yourself")
		return
	}
	if err := a.o.Store.DeleteUser(r.Context(), u.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "could not remove the person")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) reinvite(w http.ResponseWriter, r *http.Request, caller core.Principal) {
	u, ok := a.target(w, r)
	if !ok {
		return
	}
	if u.ID == caller.UserID {
		writeError(w, http.StatusForbidden, "change your own password on the Account page instead")
		return
	}
	if isGitHubUser(u) {
		writeError(w, http.StatusForbidden, "this account logs in with GitHub and has no password")
		return
	}
	token := random(32)
	expires := a.now().Add(inviteTTL)
	if err := a.o.Store.SetInvite(r.Context(), u.ID, hashToken(token), expires); err != nil {
		writeError(w, http.StatusInternalServerError, "could not make a new invite")
		return
	}
	a.answerInvite(w, r, http.StatusOK, u.ID, token, expires)
}
