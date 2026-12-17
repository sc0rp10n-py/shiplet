package github

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func jsonBody(t *testing.T, r request) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatalf("body %q: %v", r.Body, err)
	}
	return m
}

func TestRemoteTokenScopeAndCache(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/api")
	e.repo(502, 11, "me/web")
	c := e.client()
	ctx := context.Background()

	r, err := c.Remote(ctx, 501, "me/api")
	if err != nil {
		t.Fatal(err)
	}
	if r.Key != "501" || r.URL != e.gh.srv.URL+"/me/api.git" || !strings.HasPrefix(r.Token, "ghs_token") || r.Local {
		t.Errorf("remote = %+v", r)
	}
	calls := e.gh.calls("POST", "/app/installations/11/access_tokens")
	if len(calls) != 1 {
		t.Fatalf("%d token requests", len(calls))
	}
	// The token can read one repository and nothing else. The fake server
	// also checked the App JWT (RS256, at most 10 minutes, issued before now).
	body := jsonBody(t, calls[0])
	ids, _ := body["repository_ids"].([]any)
	perms, _ := body["permissions"].(map[string]any)
	if len(body) != 2 || len(ids) != 1 || ids[0].(float64) != 501 || len(perms) != 1 || perms["contents"] != "read" {
		t.Errorf("token request = %s", calls[0].Body)
	}

	// Cached.
	if r2, err := c.Remote(ctx, 501, "me/api"); err != nil || r2.Token != r.Token {
		t.Errorf("second call: %v, token changed", err)
	}
	if n := len(e.gh.calls("POST", "/app/installations/")); n != 1 {
		t.Errorf("%d token requests after a cached call", n)
	}
	// Another repo gets its own token.
	r3, err := c.Remote(ctx, 502, "me/web")
	if err != nil || r3.Token == r.Token {
		t.Errorf("other repo: %v, shared token", err)
	}
	// Refreshed 5 minutes before the expiry (the token lives one hour).
	e.clk.Add(54 * time.Minute)
	if r4, _ := c.Remote(ctx, 501, "me/api"); r4.Token != r.Token {
		t.Error("token refreshed too early")
	}
	e.clk.Add(2 * time.Minute)
	if r5, err := c.Remote(ctx, 501, "me/api"); err != nil || r5.Token == r.Token {
		t.Errorf("token not refreshed near expiry: %v", err)
	}
}

func TestRemoteFollowsRenames(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/old-name")
	c := e.client()
	r, err := c.Remote(context.Background(), 501, "me/old-name")
	if err != nil || !strings.HasSuffix(r.URL, "/me/old-name.git") {
		t.Fatalf("%+v %v", r, err)
	}
	e.repo(501, 11, "me/new-name")
	// The project still says old-name; the store knows better.
	r, err = c.Remote(context.Background(), 501, "me/old-name")
	if err != nil || !strings.HasSuffix(r.URL, "/me/new-name.git") || r.Key != "501" {
		t.Errorf("after rename: %+v %v", r, err)
	}
}

func TestRemoteRefusals(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	c := e.client()
	ctx := context.Background()
	if _, err := c.Remote(ctx, 999, "me/x"); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("unknown repo: %v", err)
	}
	for _, bad := range []string{"me/x y", "me/..", "../x", "me/x/../y", "me/-x;rm", "-me/x", "me", "me/x?a=b", "me/x\n"} {
		e.repo(600, 11, bad)
		if _, err := c.Remote(ctx, 600, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if n := len(e.gh.calls("POST", "/app/installations/")); n != 0 {
		t.Errorf("%d tokens requested for refused names", n)
	}
	// Removed installation: GitHub says 404; the message says what to do.
	e.repo(601, 12, "me/gone")
	if _, err := c.Remote(ctx, 601, "me/gone"); err == nil || !strings.Contains(err.Error(), "no longer installed") {
		t.Errorf("gone installation: %v", err)
	}
}

func TestNotConfigured(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	e.repo(1, 11, "me/x")
	if _, err := c.Remote(context.Background(), 1, "me/x"); err != ErrNotConfigured {
		t.Errorf("Remote = %v", err)
	}
	if err := c.SyncRepos(context.Background()); err != ErrNotConfigured {
		t.Errorf("SyncRepos = %v", err)
	}
	if err := c.SyncTask(context.Background(), nil); err != nil {
		t.Errorf("SyncTask = %v", err)
	}
	if err := c.Reconcile(context.Background()); err != nil {
		t.Errorf("Reconcile = %v", err)
	}
}

func TestErrorsAreReadableAndLeakNothing(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	c := e.client()
	// A broken private key: the answer from GitHub is a 401.
	e.gh.installations = []installation{{ID: 11}}
	e.repo(501, 11, "me/api")
	other := newFakeGH(t, e.clk)
	c.Endpoints = other.endpoints() // knows another key
	other.installations = []installation{{ID: 11}}
	_, err := c.Remote(context.Background(), 501, "me/api")
	if err == nil || !strings.Contains(err.Error(), "did not accept the credentials") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "Bearer") || strings.Contains(err.Error(), "eyJ") {
		t.Errorf("credentials in error: %v", err)
	}
}

func TestSyncRepos(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	ctx := context.Background()
	c := e.client()

	var big []apiRepo
	for i := 1; i <= 230; i++ {
		big = append(big, apiRepo{ID: int64(1000 + i), FullName: "me/r" + sha(i)[36:], DefaultBranch: "main", Private: i%2 == 0})
	}
	pushed := time.Date(2029, 5, 1, 0, 0, 0, 0, time.UTC)
	big[0] = apiRepo{ID: 1001, FullName: "me/renamed", DefaultBranch: "trunk", Archived: true, PushedAt: &pushed}
	suspended := time.Now()
	e.gh.installations = []installation{{ID: 11}, {ID: 12, SuspendedAt: &suspended}}
	e.gh.repos[11] = big

	// Before: the repo was called old-name; one repo is gone; an installation
	// is gone; a suspended installation has repos we keep.
	e.repo(1001, 11, "me/old-name")
	e.repo(7777, 11, "me/removed-from-app")
	e.repo(8888, 13, "me/uninstalled")
	e.repo(9999, 12, "me/suspended-repo")
	p := e.project("renamed", 1001, core.BuildServer)
	p.RepoFullName = "me/old-name"
	if err := e.st.UpdateProject(ctx, p); err != nil {
		t.Fatal(err)
	}

	if err := c.SyncRepos(ctx); err != nil {
		t.Fatal(err)
	}
	repos, _ := e.st.ListRepos(ctx)
	byID := map[int64]core.Repo{}
	for _, r := range repos {
		byID[r.ID] = r
	}
	if len(repos) != 231 { // 230 + the suspended one
		t.Errorf("%d repos", len(repos))
	}
	if _, ok := byID[7777]; ok {
		t.Error("repo removed from the App is still listed")
	}
	if _, ok := byID[8888]; ok {
		t.Error("repos of an uninstalled installation are still listed")
	}
	if _, ok := byID[9999]; !ok {
		t.Error("repos of a suspended installation were dropped")
	}
	r := byID[1001]
	if r.FullName != "me/renamed" || r.DefaultBranch != "trunk" || !r.Archived || !r.PushedAt.Equal(pushed) || r.InstallationID != 11 {
		t.Errorf("repo = %+v", r)
	}
	if !byID[1002].Private {
		t.Error("private flag lost")
	}
	got, _ := e.st.GetProject(ctx, p.ID)
	if got.RepoFullName != "me/renamed" {
		t.Errorf("project still points at %q", got.RepoFullName)
	}
	// 230 repos = 3 pages; the suspended installation is not listed at all.
	if n := len(e.gh.calls("GET", "/installation/repositories")); n != 3 {
		t.Errorf("%d repository pages", n)
	}
	if n := len(e.gh.calls("POST", "/app/installations/12")); n != 0 {
		t.Errorf("a token was requested for the suspended installation")
	}
	// The listing token cannot do more than read metadata.
	calls := e.gh.calls("POST", "/app/installations/11/access_tokens")
	if len(calls) != 1 || calls[0].Body != `{"permissions":{"metadata":"read"}}` {
		t.Errorf("listing token request = %v", calls)
	}
}

func TestSyncPagesInstallations(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	for i := 1; i <= 101; i++ {
		e.gh.installations = append(e.gh.installations, installation{ID: int64(i)})
	}
	e.gh.repos[101] = []apiRepo{{ID: 5, FullName: "me/last", DefaultBranch: "main"}}
	if err := e.client().SyncRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.GetRepo(context.Background(), 5); err != nil {
		t.Errorf("repo of the 101st installation: %v", err)
	}
}

func TestSyncKeepsRowsWhenListingFails(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.gh.reposStatus = 502
	e.repo(1, 11, "me/keep")
	err := e.client().SyncRepos(context.Background())
	if err == nil || !strings.Contains(err.Error(), "having problems") {
		t.Errorf("err = %v", err)
	}
	if _, err := e.st.GetRepo(context.Background(), 1); err != nil {
		t.Errorf("repo dropped after a GitHub outage: %v", err)
	}
}

func TestRateLimitMessage(t *testing.T) {
	e := newEnv(t)
	e.seedApp()
	e.gh.installations = []installation{{ID: 11}}
	e.gh.reposStatus = 403
	e.gh.rateLimited = true
	err := e.client().SyncRepos(context.Background())
	if err == nil || !strings.Contains(err.Error(), "rate limit reached, resets at") {
		t.Errorf("err = %v", err)
	}
}
