// Package auth is the dashboard's login and the first-run setup.
//
// Setup, in order: the server admin gets a one-time code from the CLI
// (NewSetupCode) and types it into the dashboard. That gives the browser a
// short-lived setup cookie. With it the browser may create the GitHub App
// (manifest flow), install it, and log in. The first login from a browser
// that holds the setup cookie becomes the one owner, forever; from then on
// every setup endpoint refuses, and the setup cookie is deleted.
//
// The owner logs in with GitHub only. The owner (or an admin) adds other
// people as admins or developers; each gets a one-time invite link, sets a
// password there, and logs in with username and password. Sessions point at a
// user row, so role changes apply on the very next request.
//
// Everything here assumes the web port is reachable only through the local
// Caddy, which sets X-Real-IP (see ClientIP).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const (
	sessionTTL = 30 * 24 * time.Hour
	setupTTL   = 2 * time.Hour
	flowTTL    = 10 * time.Minute // state cookies of the GitHub round trips
	appTTL     = time.Hour        // creating the App on GitHub can take a while
)

// Options configure Auth.
type Options struct {
	Config  config.Config
	Store   *store.Store
	GitHub  *github.Setup
	Version string
	// OnInstalled runs when GitHub sends the user back after installing the
	// App, so that the repo list is refreshed. Optional.
	OnInstalled func(ctx context.Context)
	// Now is for tests. Optional.
	Now func() time.Time
	// BcryptCost is for tests. Zero means 12.
	BcryptCost int
}

// Auth serves login and setup, and protects the API.
type Auth struct {
	o      Options
	origin string // the dashboard origin, e.g. https://shiplet.example.com
	secure bool

	unlockIP, unlockAll, loginIP, hookIP *Limiter
	userLogin                            *Limiter // wrong passwords, by lowercased username
	inviteIP                             *Limiter // invite tokens that did not work

	dummyOnce sync.Once
	dummyHash []byte // a bcrypt hash to compare against when there is no real one

	// mu serializes the steps that must happen once: creating the App and
	// claiming ownership. Only one web process runs, so a mutex is enough.
	mu sync.Mutex
}

// New builds an Auth.
func New(o Options) *Auth {
	a := &Auth{o: o, origin: o.Config.DashboardURL(), secure: o.Config.Scheme == "https"}
	a.unlockIP = NewLimiter(8, 15*time.Minute, true)
	a.unlockAll = NewLimiter(30, time.Hour, false)
	a.loginIP = NewLimiter(30, 10*time.Minute, true)
	a.hookIP = NewLimiter(20, 10*time.Minute, true)
	a.userLogin = NewLimiter(10, 15*time.Minute, false)
	a.inviteIP = NewLimiter(20, 15*time.Minute, true)
	for _, l := range []*Limiter{a.unlockIP, a.unlockAll, a.loginIP, a.hookIP, a.userLogin, a.inviteIP} {
		l.now = a.now
	}
	return a
}

func (a *Auth) now() time.Time {
	if a.o.Now != nil {
		return a.o.Now()
	}
	return time.Now()
}

// WebhookLimiter limits clients that send webhooks with wrong signatures.
func (a *Auth) WebhookLimiter() *Limiter { return a.hookIP }

// Routes registers the setup and login endpoints.
func (a *Auth) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/state", a.guard(a.state))
	mux.HandleFunc("POST /api/setup/unlock", a.guard(a.unlock))
	mux.HandleFunc("POST /api/setup/manifest", a.guard(a.manifest))
	mux.HandleFunc("POST /api/logout", a.guard(a.logout))
	mux.HandleFunc("POST /api/login", a.guard(a.passwordLogin))
	mux.HandleFunc("POST /api/invite/check", a.guard(a.inviteCheck))
	mux.HandleFunc("POST /api/invite/accept", a.guard(a.inviteAccept))
	mux.HandleFunc("GET /auth/app-created", a.appCreated)
	mux.HandleFunc("GET /auth/login", a.login)
	mux.HandleFunc("GET /auth/callback", a.callback)
	mux.HandleFunc("GET /auth/installed", a.installed)
}

// ProtectedRoutes registers the endpoints about the logged-in user and about
// other people. They all need a session; the /users ones also need an admin.
func (a *Auth) ProtectedRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/me", a.Require(http.HandlerFunc(a.me)))
	mux.Handle("POST /api/me/password", a.Require(http.HandlerFunc(a.changePassword)))
	mux.Handle("GET /api/users", a.Require(admins(a.listUsers)))
	mux.Handle("POST /api/users", a.Require(admins(a.createUser)))
	mux.Handle("PATCH /api/users/{id}", a.Require(admins(a.updateUser)))
	mux.Handle("DELETE /api/users/{id}", a.Require(admins(a.deleteUser)))
	mux.Handle("POST /api/users/{id}/invite", a.Require(admins(a.reinvite)))
}

// Require lets a request through only with a valid session. Requests that
// change anything must also come from the dashboard's own origin.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(a.guard(func(w http.ResponseWriter, r *http.Request) {
		_, user, ok := a.session(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "log in first")
			return
		}
		ctx := core.WithPrincipal(r.Context(), user.Principal())
		next.ServeHTTP(w, r.WithContext(ctx))
	}))
}

// guard is the cross-site protection of /api. SameSite=Lax cookies already
// stay home on cross-site POSTs; this also covers sibling subdomains (the
// deployed apps live next to the dashboard) and old browsers.
func (a *Auth) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		site := r.Header.Get("Sec-Fetch-Site")
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if site == "cross-site" {
				writeError(w, http.StatusForbidden, "cross-site request refused")
				return
			}
		} else if r.Header.Get("Origin") != a.origin || (site != "" && site != "same-origin") {
			writeError(w, http.StatusForbidden, "request must come from the dashboard")
			return
		}
		h(w, r)
	}
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// page answers a browser navigation with a tiny HTML page, since JSON would
// be useless there.
func page(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>Shiplet</title>` +
		`<body style="font:16px system-ui;max-width:34rem;margin:4rem auto;padding:0 1rem">` +
		`<h1>Shiplet</h1><p>` + html.EscapeString(msg) + `</p><p><a href="/">Back to the dashboard</a></p></body>`))
}

func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("auth: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) []byte {
	sum := sha256.Sum256([]byte(t))
	return sum[:]
}

// cookieName adds the __Host- prefix on https, which stops other subdomains
// from setting or replacing the cookie.
func (a *Auth) cookieName(n string) string {
	if a.secure {
		return "__Host-shiplet" + n
	}
	return "shiplet" + n
}

func (a *Auth) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: a.cookieName(name), Value: value, Path: "/", MaxAge: int(ttl / time.Second),
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) clearCookie(w http.ResponseWriter, name string) {
	a.setCookie(w, name, "", -time.Second)
}

func (a *Auth) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(a.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

// setFlow stores short-lived values (state, PKCE verifier) in one cookie, with
// the expiry inside so the server enforces it too. Values never contain ".".
func (a *Auth) setFlow(w http.ResponseWriter, name string, ttl time.Duration, parts ...string) {
	exp := strconv.FormatInt(a.now().Add(ttl).Unix(), 10)
	a.setCookie(w, name, strings.Join(append(parts, exp), "."), ttl)
}

// flow reads what setFlow stored, or nil when missing, malformed or expired.
func (a *Auth) flow(r *http.Request, name string, n int) []string {
	parts := strings.Split(a.cookie(r, name), ".")
	if len(parts) != n+1 {
		return nil
	}
	exp, err := strconv.ParseInt(parts[n], 10, 64)
	if err != nil || a.now().Unix() >= exp {
		return nil
	}
	return parts[:n]
}

// ---------------------------------------------------------------- state

// session returns the session of the request and the user behind it. The
// store refuses sessions of disabled users.
func (a *Auth) session(r *http.Request) (store.Session, store.User, bool) {
	v := a.cookie(r, "")
	if v == "" {
		return store.Session{}, store.User{}, false
	}
	sess, user, err := a.o.Store.GetSession(r.Context(), hashToken(v))
	return sess, user, err == nil
}

// inSetup is true while there is no owner and the browser holds the setup
// cookie.
func (a *Auth) inSetup(r *http.Request) bool {
	v := a.cookie(r, "-setup")
	if v == "" {
		return false
	}
	id, err := ownerID(r.Context(), a.o.Store)
	return err == nil && id == 0 && matchStamp(r.Context(), a.o.Store, keySetupSession, v, a.now())
}

func (a *Auth) state(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{"baseDomain": a.o.Config.BaseDomain, "version": a.o.Version}
	owner, err := ownerID(ctx, a.o.Store)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the setup state")
		return
	}
	switch _, user, ok := a.session(r); {
	case ok:
		out["phase"] = "ready"
		out["user"] = stateUser(user)
	case owner != 0:
		out["phase"] = "login"
	case !a.inSetup(r):
		out["phase"] = "locked"
	default:
		app, err := github.LoadApp(ctx, a.o.Store)
		switch {
		case errors.Is(err, github.ErrNotConfigured):
			out["phase"] = "create_app"
		case err != nil:
			writeError(w, http.StatusInternalServerError, "could not read the setup state")
			return
		default:
			out["phase"] = "login"
			if _, err := a.o.Store.GetSetting(ctx, github.KeyInstalled); err != nil {
				out["phase"] = "install_app"
				out["installUrl"] = a.o.GitHub.InstallURL(app)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func stateUser(u store.User) map[string]any {
	m := map[string]any{
		"id": u.ID, "login": u.Username, "role": u.Role,
		"allProjects": u.Principal().SeesAllProjects(), "kind": userKind(u),
	}
	if u.GitHubID != 0 {
		m["avatarUrl"] = "https://avatars.githubusercontent.com/u/" + strconv.FormatInt(u.GitHubID, 10) + "?v=4"
	}
	return m
}
