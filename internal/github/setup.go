package github

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/config"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Settings keys. The private key is sealed. The client secret and webhook
// secret are stored in clear: only the web process uses them, and it could
// read them anyway (it holds the database and the session cookies they
// protect). Sealing them would add a key the worker could not use either.
const (
	KeyApp           = "github.app" // JSON of App
	KeyClientSecret  = "github.client_secret"
	KeyWebhookSecret = "github.webhook_secret"
	KeyPrivateKey    = "github.private_key" // PEM, sealed for the worker
	KeyInstalled     = "github.installed"   // "1" once the owner installed the App
)

// App is the public information about the GitHub App.
type App struct {
	ID        int64  `json:"id"`
	Slug      string `json:"slug"`
	ClientID  string `json:"clientId"`
	HTMLURL   string `json:"htmlUrl"`
	OwnerID   int64  `json:"ownerId"`
	OwnerType string `json:"ownerType"` // "User" or "Organization"
}

// LoadApp returns the App, or ErrNotConfigured.
func LoadApp(ctx context.Context, st *store.Store) (App, error) {
	raw, err := st.GetSetting(ctx, KeyApp)
	if errors.Is(err, store.ErrNotFound) {
		return App{}, ErrNotConfigured
	}
	if err != nil {
		return App{}, err
	}
	var a App
	if err := json.Unmarshal(raw, &a); err != nil || a.ID == 0 {
		return App{}, errors.New("github: stored app settings are damaged")
	}
	return a, nil
}

// Setup is the web side: App creation and the owner's login.
type Setup struct {
	Config    config.Config
	Store     *store.Store
	Sealer    core.Sealer
	Endpoints Endpoints // zero value means real GitHub
	HTTP      *http.Client
}

// Form is what the browser submits to GitHub to start the manifest flow.
type Form struct {
	Action   string `json:"action"`
	Manifest string `json:"manifest"`
}

var (
	orgRe  = regexp.MustCompile(`^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*$`)
	codeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
	slugRe = regexp.MustCompile(`^[a-z0-9-]{1,60}$`)
)

// Manifest builds the App manifest and the GitHub URL to post it to. org is
// empty for a personal App. state comes back to us on redirect_url.
func (s *Setup) Manifest(org, state string) (Form, error) {
	ep := s.Endpoints.orDefault()
	action := ep.Web + "/settings/apps/new"
	if org != "" {
		if len(org) > 39 || !orgRe.MatchString(org) {
			return Form{}, errors.New("not a valid GitHub organization name")
		}
		action = ep.Web + "/organizations/" + org + "/settings/apps/new"
	}
	suffix := make([]byte, 4)
	rand.Read(suffix)
	dash := s.Config.DashboardURL()
	m := map[string]any{
		// App names are global on GitHub and limited to 34 characters.
		"name":                     "Shiplet-" + hex.EncodeToString(suffix),
		"url":                      dash,
		"hook_attributes":          map[string]any{"url": dash + "/hooks/github", "active": true},
		"redirect_url":             dash + "/auth/app-created",
		"callback_urls":            []string{dash + "/auth/callback"},
		"setup_url":                dash + "/auth/installed",
		"setup_on_update":          true,
		"public":                   false,
		"request_oauth_on_install": false,
		"default_permissions":      map[string]string{"contents": "read", "metadata": "read", "statuses": "write"},
		"default_events":           []string{"push", "repository"},
	}
	body, err := json.Marshal(m)
	if err != nil {
		return Form{}, err
	}
	return Form{Action: action + "?state=" + url.QueryEscape(state), Manifest: string(body)}, nil
}

// Convert trades the one-time code from GitHub's redirect for the App's
// credentials and stores them. The public info is written last, so a failure
// halfway leaves the App "not created". (The code is then used up, so the
// App must be deleted on GitHub before trying again.)
func (s *Setup) Convert(ctx context.Context, code string) (App, error) {
	if !codeRe.MatchString(code) {
		return App{}, errors.New("github: the code from GitHub looks wrong")
	}
	ep := s.Endpoints.orDefault()
	var out struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		ClientID      string `json:"client_id"`
		ClientSecret  string `json:"client_secret"`
		WebhookSecret string `json:"webhook_secret"`
		PEM           string `json:"pem"`
		HTMLURL       string `json:"html_url"`
		Owner         struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"owner"`
	}
	err := call(ctx, s.HTTP, "create app", http.MethodPost,
		ep.API+"/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &out)
	if err != nil {
		return App{}, err
	}
	if out.ID == 0 || !slugRe.MatchString(out.Slug) || out.ClientID == "" || out.ClientSecret == "" ||
		out.WebhookSecret == "" || !strings.Contains(out.PEM, "PRIVATE KEY") {
		return App{}, errors.New("github: create app: GitHub's answer is missing fields")
	}
	sealed, err := s.Sealer.Seal([]byte(out.PEM))
	if err != nil {
		return App{}, err
	}
	app := App{ID: out.ID, Slug: out.Slug, ClientID: out.ClientID, HTMLURL: out.HTMLURL,
		OwnerID: out.Owner.ID, OwnerType: out.Owner.Type}
	info, _ := json.Marshal(app)
	for _, kv := range []struct {
		key string
		val []byte
	}{
		{KeyPrivateKey, sealed},
		{KeyClientSecret, []byte(out.ClientSecret)},
		{KeyWebhookSecret, []byte(out.WebhookSecret)},
		{KeyApp, info},
	} {
		if err := s.Store.SetSetting(ctx, kv.key, kv.val); err != nil {
			return App{}, err
		}
	}
	return app, nil
}

// InstallURL is GitHub's page to install the App on repositories.
func (s *Setup) InstallURL(app App) string {
	return s.Endpoints.orDefault().Web + "/apps/" + app.Slug + "/installations/new"
}

// AuthorizeURL is where the browser goes to log in. challenge is the PKCE
// S256 challenge.
func (s *Setup) AuthorizeURL(app App, state, challenge string) string {
	q := url.Values{
		"client_id":             {app.ClientID},
		"redirect_uri":          {s.Config.DashboardURL() + "/auth/callback"},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	return s.Endpoints.orDefault().Web + "/login/oauth/authorize?" + q.Encode()
}

// Challenge returns the PKCE S256 challenge of a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// User is a GitHub account.
type User struct {
	ID    int64
	Login string
}

// ExchangeUser finishes the login: it trades the code for a user token, asks
// GitHub who that is, and forgets the token.
func (s *Setup) ExchangeUser(ctx context.Context, code, verifier string) (User, error) {
	app, err := LoadApp(ctx, s.Store)
	if err != nil {
		return User{}, err
	}
	secret, err := s.Store.GetSetting(ctx, KeyClientSecret)
	if err != nil {
		return User{}, err
	}
	ep := s.Endpoints.orDefault()
	form := url.Values{
		"client_id":     {app.ClientID},
		"client_secret": {string(secret)},
		"code":          {code},
		"redirect_uri":  {s.Config.DashboardURL() + "/auth/callback"},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.Web+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return User{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json") // the default answer is a query string
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := do(s.HTTP, "log in", req, &tok); err != nil {
		return User{}, err
	}
	if tok.AccessToken == "" {
		// GitHub answers 200 with an error code, e.g. bad_verification_code.
		return User{}, fmt.Errorf("github: log in: GitHub refused the code (%.40s)", tok.Error)
	}
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := call(ctx, s.HTTP, "read user", http.MethodGet, ep.API+"/user", tok.AccessToken, nil, &u); err != nil {
		return User{}, err
	}
	if u.ID <= 0 {
		return User{}, errors.New("github: read user: no user ID in the answer")
	}
	return User{ID: u.ID, Login: u.Login}, nil
}
