package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/github"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

var owner = ghUser{ID: 7, Login: "alice"}

func TestFullSetupAndLogin(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	b := s.browser()
	if b.phase() != "locked" {
		t.Fatalf("fresh install is %q", b.phase())
	}

	// The code: readable, only its hash is stored.
	code := s.newCode()
	if !regexp.MustCompile(`^([0-9A-F]{4}-){7}[0-9A-F]{4}$`).MatchString(code) {
		t.Errorf("code = %q", code)
	}
	raw, _ := s.st.GetSetting(ctx, keySetupCode)
	if strings.Contains(string(raw), strings.ReplaceAll(code, "-", "")) {
		t.Error("the code is stored in clear")
	}
	// A new code replaces the old one.
	code2 := s.newCode()
	b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 403, "replaced code")
	// Typing is forgiving.
	loose := strings.ToLower(strings.ReplaceAll(code2, "-", " "))
	r := b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": loose}), 204, "unlock")
	if !strings.Contains(strings.Join(r.Header.Values("Set-Cookie"), "\n"), "shiplet-setup=") {
		t.Error("no setup cookie")
	}
	if b.phase() != "create_app" {
		t.Fatalf("phase %q", b.phase())
	}
	if _, err := s.st.GetSetting(ctx, keySetupCode); err == nil {
		t.Error("the code survived its use")
	}

	// Manifest, then GitHub sends us back.
	r = b.mustStatus(b.post("/api/setup/manifest", map[string]string{"organization": ""}), 200, "manifest")
	var form github.Form
	json.Unmarshal([]byte(r.Body), &form)
	if !strings.HasPrefix(form.Action, s.gh.srv.URL+"/settings/apps/new?state=") || !strings.Contains(form.Manifest, "/auth/app-created") {
		t.Errorf("form = %+v", form)
	}
	state := form.Action[strings.Index(form.Action, "state=")+6:]
	r = b.mustStatus(b.get("/auth/app-created?code=good1&state="+state), 302, "app-created")
	if r.Location() != s.gh.srv.URL+"/apps/shiplet-abc/installations/new" {
		t.Errorf("install redirect = %q", r.Location())
	}
	st := b.state()
	if st["phase"] != "install_app" || st["installUrl"] != r.Location() || st["baseDomain"] != "example.com" || st["version"] != "test" {
		t.Errorf("state = %v", st)
	}

	// Installed: the browser carries on to login.
	r = b.mustStatus(b.get("/auth/installed?installation_id=5&setup_action=install"), 302, "installed")
	if r.Location() != "/auth/login" || s.installed != 1 || b.phase() != "login" {
		t.Errorf("installed: %q, hook %d, phase %q", r.Location(), s.installed, b.phase())
	}

	// Login. The first login of this browser becomes the owner.
	r = b.mustStatus(b.get("/auth/login"), 302, "login")
	cb := s.gh.authorize(t, r.Location(), owner)
	r = b.mustStatus(b.get(cb), 302, "callback")
	if r.Location() != "/" {
		t.Errorf("after login: %q", r.Location())
	}
	st = b.state()
	if st["phase"] != "ready" || st["user"].(map[string]any)["login"] != "alice" ||
		!strings.Contains(st["user"].(map[string]any)["avatarUrl"].(string), "/u/7") {
		t.Errorf("state = %v", st)
	}
	if id, _ := ownerID(ctx, s.st); id != 7 {
		t.Errorf("owner = %d", id)
	}
	// The GitHub token is not kept anywhere, and PKCE was used.
	if len(s.gh.exchanges) != 1 || s.gh.exchanges[0].Get("code_verifier") == "" {
		t.Errorf("exchanges = %v", s.gh.exchanges)
	}
	rows, _ := s.st.DB().Query("SELECT key, value FROM settings")
	for rows.Next() {
		var k string
		var v []byte
		rows.Scan(&k, &v)
		if strings.Contains(string(v), "gho_") {
			t.Errorf("setting %s holds a GitHub token", k)
		}
	}
	rows.Close()
	// Setup leftovers are gone.
	for _, k := range []string{keySetupCode, keySetupSession} {
		if _, err := s.st.GetSetting(ctx, k); err == nil {
			t.Errorf("%s still set after setup", k)
		}
	}
	if b.cookie("shiplet-setup") != "" {
		t.Error("setup cookie still in the browser")
	}

	// The API.
	var who struct{ Login string }
	r = b.mustStatus(b.get("/api/secret"), 200, "secret")
	json.Unmarshal([]byte(r.Body), &who)
	if who.Login != "alice" {
		t.Errorf("User(ctx) = %q", who.Login)
	}
	b.mustStatus(b.post("/api/change", nil), 204, "change")
	stranger := s.browser()
	stranger.mustStatus(stranger.get("/api/secret"), 401, "no session")
	stranger.mustStatus(stranger.post("/api/change", nil), 401, "no session post")

	// Logout kills the session on the server, not only the cookie.
	old := b.cookie("shiplet")
	b.mustStatus(b.post("/api/logout", nil), 204, "logout")
	b.mustStatus(b.get("/api/secret"), 401, "after logout")
	b.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet", Value: old, Path: "/"}})
	b.mustStatus(b.get("/api/secret"), 401, "stolen cookie after logout")
	if b.phase() != "login" {
		t.Errorf("phase after logout = %q", b.phase())
	}

	// Log in again: a new session, the same owner.
	r = b.mustStatus(b.get("/auth/login"), 302, "login again")
	b.mustStatus(b.get(s.gh.authorize(t, r.Location(), owner)), 302, "callback again")
	if b.cookie("shiplet") == old || b.phase() != "ready" {
		t.Error("login did not make a fresh session")
	}
}

func TestSetupIsClosedForGoodAfterTheOwnerExists(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.setUpApp()
	// Keep a copy of the setup cookie, as a thief or a stale tab would.
	setup := b.cookie("shiplet-setup")
	if setup == "" {
		t.Fatal("no setup cookie to keep")
	}
	b.mustStatus(b.logIn(owner), 302, "login")

	if _, err := NewSetupCode(context.Background(), s.st); err != ErrAlreadySetUp {
		t.Errorf("NewSetupCode = %v", err)
	}
	old := s.browser()
	old.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet-setup", Value: setup, Path: "/"}})
	if p := old.phase(); p != "login" {
		t.Errorf("phase with a stale setup cookie = %q", p)
	}
	old.mustStatus(old.post("/api/setup/manifest", map[string]string{}), 403, "manifest")
	old.mustStatus(old.post("/api/setup/unlock", map[string]string{"code": "0000-0000"}), 403, "unlock")
	r := old.get("/auth/app-created?code=good2&state=x")
	if r.Status != 403 {
		t.Errorf("app-created: %d", r.Status)
	}
	// installed does nothing for a stale setup cookie, and login only admits the owner.
	before := s.installed
	if r := old.get("/auth/installed"); r.Status != 302 || r.Location() != "/" || s.installed != before {
		t.Errorf("installed: %d %q hook %d", r.Status, r.Location(), s.installed)
	}
	r = old.logIn(ghUser{ID: 99, Login: "mallory"})
	if r.Status != 403 || !strings.Contains(r.Body, "not the owner") {
		t.Errorf("other user after setup: %d %s", r.Status, r.Body)
	}
	old.mustStatus(old.get("/api/secret"), 401, "mallory has no session")
	if s.gh.conversions != 1 {
		t.Errorf("%d conversions", s.gh.conversions)
	}
}

func TestFreshInstallIsLocked(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	if p := b.phase(); p != "locked" {
		t.Fatal(p)
	}
	b.mustStatus(b.post("/api/setup/manifest", map[string]string{}), 403, "manifest without code")
	if r := b.get("/auth/app-created?code=good1&state=whatever"); r.Status != 403 {
		t.Errorf("app-created: %d", r.Status)
	}
	if r := b.get("/auth/login"); r.Status != 409 && r.Status != 403 {
		t.Errorf("login: %d", r.Status)
	}
	if s.gh.conversions != 0 {
		t.Error("a stranger made us talk to GitHub")
	}
	// With no code ever issued, nothing unlocks, not even an empty or odd code.
	for _, code := range []string{"", "0000-0000-0000-0000-0000-0000-0000-0000", "-", strings.Repeat("A", 500)} {
		b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 403, "code "+code[:min(len(code), 8)])
	}
	b.mustStatus(b.post("/api/setup/unlock", "not an object"), 400, "bad body")
	if b.phase() != "locked" {
		t.Error("unlocked by a guess")
	}
	// A forged cookie does not help.
	b.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet-setup", Value: "AAAA", Path: "/"}})
	if b.phase() != "locked" {
		t.Error("a made-up setup cookie unlocked setup")
	}
}

func TestSetupCodeLimits(t *testing.T) {
	t.Run("code expires after 24 hours", func(t *testing.T) {
		s := newSite(t)
		code := s.newCode()
		s.clk.Add(24*time.Hour + time.Minute)
		b := s.browser()
		b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 403, "late code")
	})
	t.Run("code works once", func(t *testing.T) {
		s := newSite(t)
		code := s.newCode()
		b1, b2 := s.browser(), s.browser()
		b1.mustStatus(b1.post("/api/setup/unlock", map[string]string{"code": code}), 204, "first")
		b2.mustStatus(b2.post("/api/setup/unlock", map[string]string{"code": code}), 403, "second")
	})
	t.Run("per IP limit, even for the right code", func(t *testing.T) {
		s := newSite(t)
		code := s.newCode()
		b := s.browser()
		for i := 0; i < 8; i++ {
			b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": "BAD"}), 403, "bad")
		}
		r := b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 429, "limited")
		if r.Header.Get("Retry-After") == "" {
			t.Error("no Retry-After")
		}
		// Another address is not affected; this one recovers later.
		other := s.browser()
		other.ip = "198.51.100.1"
		other.mustStatus(other.post("/api/setup/unlock", map[string]string{"code": "BAD"}), 403, "other ip")
		s.clk.Add(16 * time.Minute)
		b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 204, "after the wait")
	})
	t.Run("global limit across addresses", func(t *testing.T) {
		s := newSite(t)
		code := s.newCode()
		for i := 0; i < 30; i++ {
			b := s.browser()
			b.ip = fmt.Sprintf("10.0.0.%d", i+1)
			b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": "BAD"}), 403, "bad")
		}
		b := s.browser()
		b.ip = "192.0.2.77"
		b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": code}), 429, "global limit")
	})
	t.Run("setup cookie expires", func(t *testing.T) {
		s := newSite(t)
		b := s.browser()
		b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": s.newCode()}), 204, "unlock")
		s.clk.Add(2*time.Hour + time.Minute)
		if p := b.phase(); p != "locked" {
			t.Errorf("phase after 2h = %q", p)
		}
		b.mustStatus(b.post("/api/setup/manifest", map[string]string{}), 403, "manifest")
	})
}

func TestAppCreationStateIsBoundToTheBrowser(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": s.newCode()}), 204, "unlock")
	manifest := func(br *browser) string {
		r := br.mustStatus(br.post("/api/setup/manifest", map[string]string{}), 200, "manifest")
		var f github.Form
		json.Unmarshal([]byte(r.Body), &f)
		return f.Action[strings.Index(f.Action, "state=")+6:]
	}
	state := manifest(b)

	// Forged, empty and missing state; an attacker's code with the victim's browser.
	for _, q := range []string{"code=good1&state=forged", "code=good1&state=", "code=good1", "code=good1&state=" + state + "x", "state=" + state} {
		if r := b.get("/auth/app-created?" + q); r.Status != 400 {
			t.Errorf("?%s -> %d", q, r.Status)
		}
		state = manifest(b) // the failed try used up the state; start again
	}
	if s.gh.conversions != 0 {
		t.Fatal("a request with a bad state reached GitHub")
	}

	// The real state works once; replaying the link does not.
	r := b.get("/auth/app-created?code=good1&state=" + state)
	if r.Status != 302 {
		t.Fatalf("real callback: %d %s", r.Status, r.Body)
	}
	if r := b.get("/auth/app-created?code=good1&state=" + state); r.Status != 409 && r.Status != 400 {
		t.Errorf("replay: %d", r.Status)
	}
	if s.gh.conversions != 1 {
		t.Errorf("%d conversions", s.gh.conversions)
	}
	b.mustStatus(b.post("/api/setup/manifest", map[string]string{}), 409, "second app")
}

func TestAppCreationStateSingleUseAndExpiry(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.mustStatus(b.post("/api/setup/unlock", map[string]string{"code": s.newCode()}), 204, "unlock")
	manifest := func() string {
		r := b.mustStatus(b.post("/api/setup/manifest", map[string]string{}), 200, "manifest")
		var f github.Form
		json.Unmarshal([]byte(r.Body), &f)
		return f.Action[strings.Index(f.Action, "state=")+6:]
	}
	// A failed conversion burns the state: the same link cannot be retried.
	state := manifest()
	if r := b.get("/auth/app-created?code=bad&state=" + state); r.Status != 502 {
		t.Errorf("bad code: %d", r.Status)
	}
	if r := b.get("/auth/app-created?code=good1&state=" + state); r.Status != 400 {
		t.Errorf("retry with the used state: %d", r.Status)
	}
	// Too slow.
	state = manifest()
	s.clk.Add(61 * time.Minute)
	if r := b.get("/auth/app-created?code=good1&state=" + state); r.Status != 400 {
		t.Errorf("expired state: %d", r.Status)
	}
	// Another browser, even with a copy of the setup cookie, has no state cookie.
	state = manifest()
	thief := s.browser()
	thief.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet-setup", Value: b.cookie("shiplet-setup"), Path: "/"}})
	if r := thief.get("/auth/app-created?code=good1&state=" + state); r.Status != 400 {
		t.Errorf("second browser: %d", r.Status)
	}
	if s.gh.conversions != 1 {
		t.Errorf("%d conversions", s.gh.conversions)
	}
	// An organization name is checked before GitHub sees it.
	b.mustStatus(b.post("/api/setup/manifest", map[string]string{"organization": "../evil"}), 422, "bad org")
	r := b.mustStatus(b.post("/api/setup/manifest", map[string]string{"organization": "my-org"}), 200, "org")
	if !strings.Contains(r.Body, "/organizations/my-org/settings/apps/new") {
		t.Errorf("org manifest: %s", r.Body)
	}
}

func TestLoginAttacks(t *testing.T) {
	s := newSite(t)
	owner1 := s.browser()
	owner1.setUpApp()
	owner1.mustStatus(owner1.logIn(owner), 302, "owner login")

	t.Run("callback without a login started here (login CSRF)", func(t *testing.T) {
		attacker := s.browser()
		r := attacker.mustStatus(attacker.get("/auth/login"), 302, "attacker starts")
		cb := s.gh.authorize(t, r.Location(), ghUser{ID: 66, Login: "attacker"})
		victim := s.browser()
		if r := victim.get(cb); r.Status != 400 {
			t.Errorf("victim callback: %d", r.Status)
		}
		victim.mustStatus(victim.get("/api/secret"), 401, "victim must not be logged in")
	})
	t.Run("wrong state", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		cb := s.gh.authorize(t, r.Location(), owner)
		if r := b.get(strings.Replace(cb, "state=", "state=x", 1)); r.Status != 400 {
			t.Errorf("wrong state: %d", r.Status)
		}
		// The state is spent even after a failure.
		if r := b.get(cb); r.Status != 400 {
			t.Errorf("good state after a failed try: %d", r.Status)
		}
	})
	t.Run("replayed callback", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		cb := s.gh.authorize(t, r.Location(), owner)
		b.mustStatus(b.get(cb), 302, "first")
		if r := b.get(cb); r.Status != 400 {
			t.Errorf("replay: %d", r.Status)
		}
	})
	t.Run("expired state", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		cb := s.gh.authorize(t, r.Location(), owner)
		s.clk.Add(11 * time.Minute)
		if r := b.get(cb); r.Status != 400 {
			t.Errorf("expired: %d", r.Status)
		}
	})
	t.Run("wrong GitHub user", func(t *testing.T) {
		b := s.browser()
		r := b.logIn(ghUser{ID: 8, Login: "bob"})
		if r.Status != 403 || strings.Contains(strings.Join(r.Header.Values("Set-Cookie"), ";"), "shiplet=") && b.cookie("shiplet") != "" {
			t.Errorf("wrong user: %d", r.Status)
		}
		b.mustStatus(b.get("/api/secret"), 401, "bob")
	})
	t.Run("renamed owner still matches by number", func(t *testing.T) {
		b := s.browser()
		b.mustStatus(b.logIn(ghUser{ID: 7, Login: "alice-renamed"}), 302, "login")
		// The users row keeps the name it had; the number is what matches.
		var who struct{ Login, Role string }
		json.Unmarshal([]byte(b.get("/api/secret").Body), &who)
		if who.Login != "alice" || who.Role != "owner" {
			t.Errorf("who = %+v", who)
		}
	})
	t.Run("a login with the owner's name but another number", func(t *testing.T) {
		b := s.browser()
		if r := b.logIn(ghUser{ID: 70, Login: "alice"}); r.Status != 403 {
			t.Errorf("same name, other id: %d", r.Status)
		}
	})
	t.Run("GitHub error, page is escaped", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		u := mustURL(r.Location())
		cb := b.get("/auth/callback?error=" + "%3Cscript%3Ealert(1)%3C/script%3E" + "&state=" + u.Query().Get("state"))
		if cb.Status != 403 || strings.Contains(cb.Body, "<script>") || !strings.Contains(cb.Body, "&lt;script&gt;") {
			t.Errorf("error page: %d %s", cb.Status, cb.Body)
		}
		if !strings.Contains(cb.Header.Get("Content-Type"), "text/html") || cb.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("headers = %v", cb.Header)
		}
	})
	t.Run("no open redirect", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login?next=https://evil.example&redirect_uri=https://evil.example&return_to=//evil.example"), 302, "login")
		if !strings.HasPrefix(r.Location(), s.gh.srv.URL+"/login/oauth/authorize?") || strings.Contains(r.Location(), "evil") {
			t.Errorf("login redirects to %q", r.Location())
		}
		cb := s.gh.authorize(t, r.Location(), owner)
		r = b.mustStatus(b.get(cb+"&next=https://evil.example&redirect=//evil.example"), 302, "callback")
		if r.Location() != "/" {
			t.Errorf("callback redirects to %q", r.Location())
		}
	})
	t.Run("missing code", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		st := mustURL(r.Location()).Query().Get("state")
		if r := b.get("/auth/callback?state=" + st); r.Status != 400 {
			t.Errorf("no code: %d", r.Status)
		}
	})
	t.Run("a code bound to another PKCE challenge", func(t *testing.T) {
		b := s.browser()
		r := b.mustStatus(b.get("/auth/login"), 302, "login")
		st := mustURL(r.Location()).Query().Get("state")
		s.gh.mu.Lock()
		s.gh.codes["stolen"] = grant{owner, github.Challenge("the attacker's verifier")}
		s.gh.mu.Unlock()
		if r := b.get("/auth/callback?code=stolen&state=" + st); r.Status != 502 {
			t.Errorf("stolen code: %d", r.Status)
		}
		b.mustStatus(b.get("/api/secret"), 401, "no session")
	})
	t.Run("login rate limit", func(t *testing.T) {
		b := s.browser()
		b.ip = "198.51.100.200"
		for i := 0; i < 30; i++ {
			b.mustStatus(b.get("/auth/login"), 302, "login")
		}
		if r := b.get("/auth/login"); r.Status != 429 {
			t.Errorf("31st login: %d", r.Status)
		}
		if r := b.get("/auth/callback?code=x&state=y"); r.Status != 429 {
			t.Errorf("callback while limited: %d", r.Status)
		}
	})
}

func TestFirstLoginMustBeTheAppCreator(t *testing.T) {
	t.Run("personal App", func(t *testing.T) {
		s := newSite(t)
		b := s.browser()
		b.setUpApp()
		r := b.logIn(ghUser{ID: 8, Login: "someone-else"})
		if r.Status != 403 || !strings.Contains(r.Body, "created the App") {
			t.Errorf("%d %s", r.Status, r.Body)
		}
		if id, _ := ownerID(context.Background(), s.st); id != 0 {
			t.Error("the wrong person became the owner")
		}
		if b.phase() != "login" {
			t.Errorf("setup should stay open: %q", b.phase())
		}
		b.mustStatus(b.logIn(owner), 302, "the creator")
	})
	t.Run("organization App", func(t *testing.T) {
		s := newSite(t)
		s.gh.ownerType, s.gh.ownerID = "Organization", 500
		b := s.browser()
		b.setUpApp()
		b.mustStatus(b.logIn(ghUser{ID: 8, Login: "member"}), 302, "member")
		if id, _ := ownerID(context.Background(), s.st); id != 8 {
			t.Errorf("owner = %d", id)
		}
	})
}

func TestOnlyOneOwnerWhenTwoLoginsRace(t *testing.T) {
	s := newSite(t)
	s.gh.ownerType = "Organization"
	b1 := s.browser()
	b1.setUpApp()
	b2 := s.browser()
	b2.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet-setup", Value: b1.cookie("shiplet-setup"), Path: "/"}})
	// Both start before either finishes.
	var cbs [2]string
	for i, p := range []struct {
		b *browser
		u ghUser
	}{{b1, ghUser{ID: 1, Login: "one"}}, {b2, ghUser{ID: 2, Login: "two"}}} {
		r := p.b.mustStatus(p.b.get("/auth/login"), 302, "login")
		cbs[i] = s.gh.authorize(t, r.Location(), p.u)
	}
	var wg sync.WaitGroup
	var codes [2]int
	for i, b := range []*browser{b1, b2} {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i] = b.get(cbs[i]).Status }()
	}
	wg.Wait()
	if !(codes[0] == 302 && codes[1] == 403) && !(codes[0] == 403 && codes[1] == 302) {
		t.Errorf("statuses = %v, want exactly one 302", codes)
	}
}

func TestRequireCrossSiteRules(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.setUpApp()
	b.mustStatus(b.logIn(owner), 302, "login")

	cases := []struct {
		name, method, path string
		h                  map[string]string
		want               int
	}{
		{"GET plain", "GET", "/api/secret", nil, 200},
		{"GET same-origin", "GET", "/api/secret", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},
		{"GET navigation", "GET", "/api/secret", map[string]string{"Sec-Fetch-Site": "none"}, 200},
		{"GET cross-site", "GET", "/api/secret", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"GET same-site sibling", "GET", "/api/secret", map[string]string{"Sec-Fetch-Site": "same-site"}, 200},
		{"POST right origin", "POST", "/api/change", map[string]string{"Origin": dashboard}, 204},
		{"POST right origin, same-origin", "POST", "/api/change", map[string]string{"Origin": dashboard, "Sec-Fetch-Site": "same-origin"}, 204},
		{"POST no origin", "POST", "/api/change", nil, 403},
		{"POST other origin", "POST", "/api/change", map[string]string{"Origin": "https://evil.example"}, 403},
		{"POST null origin", "POST", "/api/change", map[string]string{"Origin": "null"}, 403},
		{"POST sibling subdomain", "POST", "/api/change", map[string]string{"Origin": "http://app.example.com"}, 403},
		{"POST origin with suffix", "POST", "/api/change", map[string]string{"Origin": dashboard + ".evil.example"}, 403},
		{"POST right origin but cross-site fetch", "POST", "/api/change", map[string]string{"Origin": dashboard, "Sec-Fetch-Site": "cross-site"}, 403},
		{"POST right origin but same-site fetch", "POST", "/api/change", map[string]string{"Origin": dashboard, "Sec-Fetch-Site": "same-site"}, 403},
		{"DELETE no origin", "DELETE", "/api/change", nil, 403},
	}
	for _, c := range cases {
		if r := b.do(c.method, c.path, nil, c.h); r.Status != c.want && !(c.method == "DELETE" && r.Status == 405) {
			t.Errorf("%s: %d, want %d", c.name, r.Status, c.want)
		}
	}
	// The check comes before the session check, and both answer in JSON.
	anon := s.browser()
	r := anon.do("POST", "/api/change", nil, map[string]string{"Origin": "https://evil.example"})
	if r.Status != 403 || !strings.Contains(r.Header.Get("Content-Type"), "json") {
		t.Errorf("anonymous cross-origin: %d", r.Status)
	}
	// Setup and logout endpoints have the same protection.
	for _, path := range []string{"/api/setup/unlock", "/api/setup/manifest", "/api/logout"} {
		if r := b.do("POST", path, map[string]string{}, map[string]string{"Origin": "https://evil.example"}); r.Status != 403 {
			t.Errorf("%s from another origin: %d", path, r.Status)
		}
	}
	if r := b.do("GET", "/api/state", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.Status != 403 {
		t.Errorf("state cross-site: %d", r.Status)
	}
	b.mustStatus(b.get("/api/secret"), 200, "logout was refused, session lives")
}

func TestSessions(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.setUpApp()
	b.mustStatus(b.logIn(owner), 302, "login")
	ctx := context.Background()

	tok := b.cookie("shiplet")
	if len(tok) < 43 { // 32 bytes
		t.Errorf("session token has %d characters", len(tok))
	}
	if _, _, err := s.st.GetSession(ctx, []byte(tok)); err == nil {
		t.Error("the token itself is a key in the sessions table")
	}
	sess, _, err := s.st.GetSession(ctx, hashToken(tok))
	if err != nil {
		t.Fatal(err)
	}
	if d := sess.ExpiresAt.Sub(sess.CreatedAt); d != 30*24*time.Hour {
		t.Errorf("session lives %v", d)
	}
	// Garbage and expired sessions.
	for _, v := range []string{"", "x", strings.Repeat("A", 4000), tok + "x", "' OR 1=1 --"} {
		g := s.browser()
		g.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet", Value: v, Path: "/"}})
		if r := g.get("/api/secret"); r.Status != 401 {
			t.Errorf("cookie %.10q: %d", v, r.Status)
		}
	}
	ownerRow, err := s.st.GetUserByGitHubID(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.CreateSession(ctx, store.Session{TokenHash: hashToken("old"), UserID: ownerRow.ID, ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	g := s.browser()
	g.jar.SetCookies(mustURL(s.srv.URL), []*http.Cookie{{Name: "shiplet", Value: "old", Path: "/"}})
	g.mustStatus(g.get("/api/secret"), 401, "expired session")
}

func TestCookieAttributes(t *testing.T) {
	for _, scheme := range []string{"https", "http"} {
		s := newSite(t)
		s.a.o.Config.Scheme = scheme
		s.a.secure = scheme == "https"
		s.a.origin = s.a.o.Config.DashboardURL()
		rec := httptest.NewRecorder()
		s.a.setCookie(rec, "", "value", sessionTTL)
		s.a.setCookie(rec, "-setup", "value", setupTTL)
		s.a.clearCookie(rec, "-login")
		got := strings.Join(rec.Header().Values("Set-Cookie"), "\n")
		if scheme == "https" {
			for _, want := range []string{"__Host-shiplet=value;", "__Host-shiplet-setup=value;", "__Host-shiplet-login=;", "Secure", "HttpOnly", "SameSite=Lax", "Path=/", "Max-Age=2592000"} {
				if !strings.Contains(got, want) {
					t.Errorf("https cookies lack %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "Domain") {
				t.Error("a __Host- cookie must not set Domain")
			}
		} else {
			if strings.Contains(got, "__Host-") || strings.Contains(got, "Secure") {
				t.Errorf("http cookies must have no __Host- and no Secure:\n%s", got)
			}
			if !strings.Contains(got, "HttpOnly") || !strings.Contains(got, "SameSite=Lax") {
				t.Errorf("http cookies lack flags:\n%s", got)
			}
		}
	}
}

func TestLimiter(t *testing.T) {
	now := time.Now()
	l := NewLimiter(3, time.Minute, true)
	l.now = func() time.Time { return now }
	req := func(ip string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "10.9.9.9:1234"
		if ip != "" {
			r.Header.Set("X-Real-IP", ip)
		}
		return r
	}
	a, b := req("1.1.1.1"), req("2.2.2.2")
	for i := 0; i < 3; i++ {
		if l.Over(a) {
			t.Fatal("over too early")
		}
		l.Hit(a)
	}
	if !l.Over(a) || l.Over(b) {
		t.Error("limit not per address")
	}
	now = now.Add(61 * time.Second)
	if l.Over(a) {
		t.Error("window did not slide")
	}
	// A spoofed or broken X-Real-IP falls back to the connection address.
	if ClientIP(req("")) != "10.9.9.9" || ClientIP(req("not an ip")) != "10.9.9.9" || ClientIP(req(" 2001:db8::1 ")) != "2001:db8::1" {
		t.Error("ClientIP")
	}
	g := NewLimiter(2, time.Minute, false)
	g.Hit(a)
	g.Hit(b)
	if !g.Over(req("3.3.3.3")) {
		t.Error("global limiter is per address")
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
