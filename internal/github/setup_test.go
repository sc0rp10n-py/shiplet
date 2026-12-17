package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/store"
)

func TestManifest(t *testing.T) {
	e := newEnv(t)
	s := e.setup()
	f, err := s.Manifest("", "st&ate")
	if err != nil {
		t.Fatal(err)
	}
	if want := e.gh.srv.URL + "/settings/apps/new?state=st%26ate"; f.Action != want {
		t.Errorf("action = %q, want %q", f.Action, want)
	}
	var m struct {
		Name                  string               `json:"name"`
		URL                   string               `json:"url"`
		Hook                  struct{ URL string } `json:"hook_attributes"`
		RedirectURL           string               `json:"redirect_url"`
		Callbacks             []string             `json:"callback_urls"`
		SetupURL              string               `json:"setup_url"`
		SetupOnUpdate         bool                 `json:"setup_on_update"`
		Public                bool                 `json:"public"`
		RequestOAuthOnInstall bool                 `json:"request_oauth_on_install"`
		Permissions           map[string]string    `json:"default_permissions"`
		Events                []string             `json:"default_events"`
	}
	if err := json.Unmarshal([]byte(f.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	d := "https://shiplet.example.com"
	if !strings.HasPrefix(m.Name, "Shiplet-") || len(m.Name) > 34 {
		t.Errorf("name %q", m.Name)
	}
	if m.URL != d || m.Hook.URL != d+"/hooks/github" || m.RedirectURL != d+"/auth/app-created" ||
		len(m.Callbacks) != 1 || m.Callbacks[0] != d+"/auth/callback" || m.SetupURL != d+"/auth/installed" || !m.SetupOnUpdate {
		t.Errorf("urls wrong: %+v", m)
	}
	if m.Public || m.RequestOAuthOnInstall {
		t.Error("app must be private and not ask for OAuth on install")
	}
	if len(m.Permissions) != 3 || m.Permissions["contents"] != "read" || m.Permissions["metadata"] != "read" || m.Permissions["statuses"] != "write" {
		t.Errorf("permissions = %v", m.Permissions)
	}
	if len(m.Events) != 2 || m.Events[0] != "push" || m.Events[1] != "repository" {
		t.Errorf("events = %v", m.Events)
	}
	f2, _ := s.Manifest("", "x")
	if f2.Manifest == f.Manifest {
		t.Error("two manifests share a name")
	}

	f, err = s.Manifest("my-org", "x")
	if err != nil || !strings.HasPrefix(f.Action, e.gh.srv.URL+"/organizations/my-org/settings/apps/new?state=") {
		t.Errorf("org action = %q, %v", f.Action, err)
	}
	for _, bad := range []string{"../x", "a/b", "a b", "-a", "a-", "a--b", "a?x=1", "a#", strings.Repeat("a", 40), "a\nb", "é"} {
		if _, err := s.Manifest(bad, "x"); err == nil {
			t.Errorf("organization %q was accepted", bad)
		}
	}
}

func TestConvert(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.gh.conversion = map[string]any{
		"id": 4242, "slug": "shiplet-abc", "client_id": "Iv1.abc", "client_secret": "client-secret-value",
		"webhook_secret": "webhook-secret-value", "pem": e.gh.pem(), "html_url": "https://github.com/apps/shiplet-abc",
		"owner": map[string]any{"id": 7, "type": "User"},
	}
	s := e.setup()
	app, err := s.Convert(ctx, "good-code")
	if err != nil {
		t.Fatal(err)
	}
	if app.ID != 4242 || app.Slug != "shiplet-abc" || app.ClientID != "Iv1.abc" || app.OwnerID != 7 || app.OwnerType != "User" {
		t.Errorf("app = %+v", app)
	}
	got, err := LoadApp(ctx, e.st)
	if err != nil || got != app {
		t.Errorf("LoadApp = %+v, %v", got, err)
	}
	if v, _ := e.st.GetSetting(ctx, KeyClientSecret); string(v) != "client-secret-value" {
		t.Error("client secret not stored")
	}
	if v, _ := e.st.GetSetting(ctx, KeyWebhookSecret); string(v) != "webhook-secret-value" {
		t.Error("webhook secret not stored")
	}
	sealed, err := e.st.GetSetting(ctx, KeyPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "PRIVATE KEY") {
		t.Error("private key is stored in clear")
	}
	plain, err := e.opener.Open(sealed)
	if err != nil || string(plain) != e.gh.pem() {
		t.Errorf("the worker cannot open the key: %v", err)
	}
	if got := s.InstallURL(app); got != e.gh.srv.URL+"/apps/shiplet-abc/installations/new" {
		t.Errorf("install url = %q", got)
	}

	// The code works once; the error must not repeat it.
	_, err = s.Convert(ctx, "good-code")
	if err == nil || strings.Contains(err.Error(), "good-code") {
		t.Errorf("replayed code: %v", err)
	}
	if _, err := s.Convert(ctx, "../../etc"); err == nil {
		t.Error("odd code accepted")
	}
}

func TestConvertFailureStoresNothing(t *testing.T) {
	e := newEnv(t)
	e.gh.conversion = map[string]any{"id": 1, "slug": "x", "client_id": "c", "client_secret": "s", "webhook_secret": "w", "pem": "not a key"}
	if _, err := e.setup().Convert(context.Background(), "code1"); err == nil {
		t.Fatal("incomplete answer accepted")
	}
	if _, err := LoadApp(context.Background(), e.st); err != ErrNotConfigured {
		t.Errorf("LoadApp = %v, want ErrNotConfigured", err)
	}
	if _, err := e.st.GetSetting(context.Background(), KeyClientSecret); !errors.Is(err, store.ErrNotFound) {
		t.Error("secret stored")
	}
}

func TestLoginURLs(t *testing.T) {
	e := newEnv(t)
	s := e.setup()
	u, err := url.Parse(s.AuthorizeURL(App{ClientID: "Iv1.abc"}, "st", Challenge("verifier")))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/login/oauth/authorize" || q.Get("client_id") != "Iv1.abc" || q.Get("state") != "st" ||
		q.Get("redirect_uri") != "https://shiplet.example.com/auth/callback" || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") != Challenge("verifier") {
		t.Errorf("authorize url = %s", u)
	}
	// RFC 7636 appendix B.
	if got := Challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Errorf("challenge = %q", got)
	}
}
