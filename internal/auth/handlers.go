package auth

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// ---------------------------------------------------------------- setup

// unlock trades the setup code for a setup cookie. The code works once.
func (a *Auth) unlock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.unlockIP.Over(r) || a.unlockAll.Over(r) {
		w.Header().Set("Retry-After", "900")
		writeError(w, http.StatusTooManyRequests, "too many wrong codes, try again later")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in) != nil {
		writeError(w, http.StatusBadRequest, "send {\"code\": \"...\"}")
		return
	}
	if id, err := ownerID(ctx, a.o.Store); err != nil || id != 0 {
		writeError(w, http.StatusForbidden, "setup is finished")
		return
	}
	if !matchStamp(ctx, a.o.Store, keySetupCode, normalizeCode(in.Code), a.now()) {
		a.unlockIP.Hit(r)
		a.unlockAll.Hit(r)
		writeError(w, http.StatusForbidden, "wrong or expired setup code")
		return
	}
	token := random(32)
	if err := putStamp(ctx, a.o.Store, keySetupSession, token, a.now().Add(setupTTL)); err != nil {
		writeError(w, http.StatusInternalServerError, "could not start setup")
		return
	}
	a.o.Store.DeleteSetting(ctx, keySetupCode) // one use
	a.setCookie(w, "-setup", token, setupTTL)
	w.WriteHeader(http.StatusNoContent)
}

// manifest returns the form for GitHub's App creation page. The state in it
// is tied to this browser by a cookie.
func (a *Auth) manifest(w http.ResponseWriter, r *http.Request) {
	if !a.inSetup(r) {
		writeError(w, http.StatusForbidden, "unlock setup first")
		return
	}
	if _, err := github.LoadApp(r.Context(), a.o.Store); err == nil {
		writeError(w, http.StatusConflict, "the GitHub App already exists")
		return
	}
	var in struct {
		Organization string `json:"organization"`
	}
	if r.ContentLength != 0 {
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	state := random(16)
	form, err := a.o.GitHub.Manifest(in.Organization, state)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	a.setFlow(w, "-app", appTTL, state)
	writeJSON(w, http.StatusOK, form)
}

// appCreated is where GitHub sends the browser after the App was created.
func (a *Auth) appCreated(w http.ResponseWriter, r *http.Request) {
	if !a.inSetup(r) {
		page(w, http.StatusForbidden, "Setup is closed in this browser. Ask for a new setup code on the server and start again.")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := github.LoadApp(r.Context(), a.o.Store); err == nil {
		page(w, http.StatusConflict, "The GitHub App was already created.")
		return
	}
	// The state must be the one we gave this browser. Without that check an
	// attacker could make the admin's browser store the attacker's App.
	got := a.flow(r, "-app", 1)
	a.clearCookie(w, "-app")
	q := r.URL.Query()
	if got == nil || subtle.ConstantTimeCompare([]byte(got[0]), []byte(q.Get("state"))) != 1 {
		page(w, http.StatusBadRequest, "This link does not belong to the setup in this browser, or it expired. Start the App creation again.")
		return
	}
	app, err := a.o.GitHub.Convert(r.Context(), q.Get("code"))
	if err != nil {
		page(w, http.StatusBadGateway, "Could not finish creating the GitHub App: "+err.Error())
		return
	}
	http.Redirect(w, r, a.o.GitHub.InstallURL(app), http.StatusFound)
}

// installed is where GitHub sends the browser after installing the App.
func (a *Auth) installed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.inSetup(r) {
		a.o.Store.SetSetting(ctx, github.KeyInstalled, []byte("1"))
		a.sync(r)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	if _, ok := a.session(r); ok {
		a.sync(r)
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (a *Auth) sync(r *http.Request) {
	if a.o.OnInstalled != nil {
		a.o.OnInstalled(r.Context())
	}
}

// ---------------------------------------------------------------- login

// login sends the browser to GitHub. The state and the PKCE verifier stay in
// a cookie of this browser; the redirect target is built from stored
// settings only, never from the request.
func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.loginIP.Over(r) {
		page(w, http.StatusTooManyRequests, "Too many login attempts. Try again in a few minutes.")
		return
	}
	a.loginIP.Hit(r)
	app, err := github.LoadApp(ctx, a.o.Store)
	if err != nil {
		page(w, http.StatusConflict, "The GitHub App is not created yet.")
		return
	}
	if id, err := ownerID(ctx, a.o.Store); err != nil {
		page(w, http.StatusInternalServerError, "Could not read the setup state.")
		return
	} else if id == 0 && !a.inSetup(r) {
		page(w, http.StatusForbidden, "Setup is locked. Ask for a setup code on the server and unlock it first.")
		return
	}
	state, verifier := random(16), random(32)
	a.setFlow(w, "-login", flowTTL, state, verifier)
	http.Redirect(w, r, a.o.GitHub.AuthorizeURL(app, state, github.Challenge(verifier)), http.StatusFound)
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.loginIP.Over(r) {
		page(w, http.StatusTooManyRequests, "Too many login attempts. Try again in a few minutes.")
		return
	}
	fail := func(status int, msg string) {
		a.loginIP.Hit(r)
		page(w, status, msg)
	}
	got := a.flow(r, "-login", 2)
	a.clearCookie(w, "-login") // the state is good for one try
	q := r.URL.Query()
	if got == nil || subtle.ConstantTimeCompare([]byte(got[0]), []byte(q.Get("state"))) != 1 {
		fail(http.StatusBadRequest, "The login did not start in this browser, or it took too long. Try again.")
		return
	}
	if e := q.Get("error"); e != "" {
		fail(http.StatusForbidden, "GitHub did not let you in ("+e+").")
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 200 {
		fail(http.StatusBadRequest, "GitHub sent no login code.")
		return
	}
	user, err := a.o.GitHub.ExchangeUser(ctx, code, got[1])
	if err != nil {
		fail(http.StatusBadGateway, "Could not log in with GitHub: "+err.Error())
		return
	}
	if status, msg := a.admit(r, w, user); status != 0 {
		fail(status, msg)
		return
	}
	if err := a.startSession(w, r, user); err != nil {
		page(w, http.StatusInternalServerError, "Could not start the session.")
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// admit decides whether this GitHub user may have a session. The first user
// to log in from a browser holding the setup cookie becomes the owner.
func (a *Auth) admit(r *http.Request, w http.ResponseWriter, user github.User) (status int, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx := r.Context()
	owner, err := ownerID(ctx, a.o.Store)
	if err != nil {
		return http.StatusInternalServerError, "Could not read the setup state."
	}
	if owner != 0 {
		if user.ID != owner {
			return http.StatusForbidden, "This GitHub account is not the owner of this Shiplet."
		}
		return 0, ""
	}
	if !a.inSetup(r) {
		return http.StatusForbidden, "Setup is locked. Ask for a setup code on the server and unlock it first."
	}
	app, err := github.LoadApp(ctx, a.o.Store)
	if err != nil {
		return http.StatusConflict, "The GitHub App is not created yet."
	}
	// An App on a personal account was created by that person, so only that
	// person may own this Shiplet. (An organization's App can be created by any
	// member, so for those the setup cookie decides.)
	if app.OwnerType == "User" && app.OwnerID != user.ID {
		return http.StatusForbidden, "Log in with the GitHub account that created the App."
	}
	owned := a.o.Store.SetSetting(ctx, keyOwnerLogin, []byte(user.Login))
	if owned == nil {
		owned = a.o.Store.SetSetting(ctx, keyOwnerID, []byte(strconv.FormatInt(user.ID, 10))) // the marker, last
	}
	if owned != nil {
		return http.StatusInternalServerError, "Could not save the owner."
	}
	a.o.Store.DeleteSetting(ctx, keySetupSession)
	a.o.Store.DeleteSetting(ctx, keySetupCode)
	return 0, ""
}

func (a *Auth) startSession(w http.ResponseWriter, r *http.Request, user github.User) error {
	ctx := r.Context()
	if old := a.cookie(r, ""); old != "" {
		a.o.Store.DeleteSession(ctx, hashToken(old))
	}
	a.o.Store.DeleteExpiredSessions(ctx)
	token := random(32)
	now := a.now()
	err := a.o.Store.CreateSession(ctx, store.Session{
		TokenHash: hashToken(token), GitHubID: user.ID, Login: user.Login, CreatedAt: now, ExpiresAt: now.Add(sessionTTL),
	})
	if err != nil {
		return err
	}
	a.clearCookie(w, "-setup")
	a.setCookie(w, "", token, sessionTTL)
	return nil
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	if v := a.cookie(r, ""); v != "" {
		a.o.Store.DeleteSession(r.Context(), hashToken(v))
	}
	a.clearCookie(w, "")
	w.WriteHeader(http.StatusNoContent)
}
