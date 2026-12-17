package auth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const goodPassword = "correct horse battery"

// send is a state-changing request as the dashboard's JavaScript sends it.
func (b *browser) send(method, path string, body any) reply {
	return b.do(method, path, body, map[string]string{"Origin": dashboard, "Sec-Fetch-Site": "same-origin"})
}

// ownerSite is a site with an owner logged in on the returned browser.
func ownerSite(t *testing.T) (*site, *browser) {
	t.Helper()
	s := newSite(t)
	b := s.browser()
	b.setUpApp()
	b.mustStatus(b.logIn(owner), 302, "owner login")
	return s, b
}

type userReply struct {
	ID              int64   `json:"id"`
	Username        string  `json:"username"`
	Role            string  `json:"role"`
	AllProjects     bool    `json:"allProjects"`
	ProjectIDs      []int64 `json:"projectIds"`
	Kind            string  `json:"kind"`
	Status          string  `json:"status"`
	InviteExpiresAt *string `json:"inviteExpiresAt"`
	LastLoginAt     *string `json:"lastLoginAt"`
	CreatedAt       string  `json:"createdAt"`
}

type inviteReply struct {
	User      userReply `json:"user"`
	InviteURL string    `json:"inviteUrl"`
	ExpiresAt string    `json:"expiresAt"`
}

func (i inviteReply) token() string { return strings.TrimPrefix(i.InviteURL, dashboard+"/invite#") }

// add creates a person as b and returns the invite.
func (b *browser) add(username, role string, extra map[string]any) inviteReply {
	b.s.t.Helper()
	body := map[string]any{"username": username, "role": role}
	for k, v := range extra {
		body[k] = v
	}
	r := b.mustStatus(b.send("POST", "/api/users", body), 201, "add "+username)
	var inv inviteReply
	if err := json.Unmarshal([]byte(r.Body), &inv); err != nil {
		b.s.t.Fatal(err)
	}
	return inv
}

// join accepts the invite in a new browser and returns it, logged in.
func (s *site) join(inv inviteReply, password string) *browser {
	s.t.Helper()
	b := s.browser()
	b.mustStatus(b.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": password}), 204, "accept")
	return b
}

// person adds and onboards someone, returning their logged-in browser.
func (s *site) person(admin *browser, username, role string, extra map[string]any) *browser {
	return s.join(admin.add(username, role, extra), goodPassword)
}

func (b *browser) login(username, password string) reply {
	return b.send("POST", "/api/login", map[string]string{"username": username, "password": password})
}

func TestOwnerGitHubLoginCreatesTheUsersRow(t *testing.T) {
	s, b := ownerSite(t)
	ctx := context.Background()
	u, err := s.st.GetUserByGitHubID(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "alice" || u.Role != core.RoleOwner || !u.AllProjects || u.Disabled || u.LastLoginAt.IsZero() {
		t.Errorf("owner row = %+v", u)
	}
	var who struct {
		Login, Role string
		OK          bool `json:"ok"`
	}
	json.Unmarshal([]byte(b.get("/api/secret").Body), &who)
	if who.Login != "alice" || who.Role != "owner" || !who.OK {
		t.Errorf("principal = %+v", who)
	}
	// A second login reuses the row.
	b2 := s.browser()
	b2.mustStatus(b2.logIn(owner), 302, "login again")
	if users, _ := s.st.ListUsers(ctx); len(users) != 1 {
		t.Errorf("%d users after two logins", len(users))
	}
}

func TestNonOwnerGitHubAccountIsRefused(t *testing.T) {
	s, _ := ownerSite(t)
	// Even a password user cannot get in through GitHub, and strangers cannot.
	b := s.browser()
	if r := b.logIn(ghUser{ID: 99, Login: "carol"}); r.Status != 403 {
		t.Errorf("stranger: %d", r.Status)
	}
	b.mustStatus(b.get("/api/secret"), 401, "no session")
}

func TestStateUser(t *testing.T) {
	s, ob := ownerSite(t)
	dev := s.person(ob, "dave", "developer", map[string]any{"allProjects": true})
	check := func(b *browser, want map[string]any) {
		t.Helper()
		st := b.state()
		if st["phase"] != "ready" {
			t.Fatalf("phase = %v", st["phase"])
		}
		got := st["user"].(map[string]any)
		for k, v := range want {
			if got[k] != v {
				t.Errorf("user.%s = %v, want %v (%v)", k, got[k], v, got)
			}
		}
	}
	check(ob, map[string]any{"login": "alice", "role": "owner", "allProjects": true, "kind": "github",
		"avatarUrl": "https://avatars.githubusercontent.com/u/7?v=4"})
	check(dev, map[string]any{"login": "dave", "role": "developer", "allProjects": true, "kind": "password"})
	if _, has := dev.state()["user"].(map[string]any)["avatarUrl"]; has {
		t.Error("a password user has an avatar")
	}
	if dev.state()["user"].(map[string]any)["id"] == nil {
		t.Error("no id")
	}
}

func TestPasswordLogin(t *testing.T) {
	s, ob := ownerSite(t)
	ctx := context.Background()
	inv := ob.add("dave", "developer", nil)
	s.join(inv, goodPassword)

	t.Run("works and starts a session", func(t *testing.T) {
		b := s.browser()
		b.mustStatus(b.login("Dave", goodPassword), 204, "login") // the name ignores case
		var who struct{ Login, Role string }
		json.Unmarshal([]byte(b.get("/api/secret").Body), &who)
		if who.Login != "dave" || who.Role != "developer" {
			t.Errorf("who = %+v", who)
		}
		if u, _ := s.st.GetUserByUsername(ctx, "dave"); u.LastLoginAt.IsZero() {
			t.Error("last login not recorded")
		}
	})
	t.Run("wrong password, unknown user, empty password", func(t *testing.T) {
		b := s.browser()
		for _, c := range [][2]string{{"dave", "nope nope nope"}, {"nobody", goodPassword}, {"dave", ""}, {"", ""}} {
			r := b.login(c[0], c[1])
			if r.Status != 401 || !strings.Contains(r.Body, "wrong username or password") {
				t.Errorf("%v: %d %s", c, r.Status, r.Body)
			}
		}
		b.mustStatus(b.get("/api/secret"), 401, "no session")
	})
	t.Run("invited user without a password", func(t *testing.T) {
		ob.add("erin", "admin", nil)
		b := s.browser()
		b.mustStatus(b.login("erin", ""), 401, "no password yet")
	})
	t.Run("disabled user", func(t *testing.T) {
		d, _ := s.st.GetUserByUsername(ctx, "dave")
		ob.mustStatus(ob.send("PATCH", "/api/users/"+itoa(d.ID), map[string]any{"disabled": true}), 200, "disable")
		b := s.browser()
		b.mustStatus(b.login("dave", goodPassword), 401, "disabled")
		ob.mustStatus(ob.send("PATCH", "/api/users/"+itoa(d.ID), map[string]any{"disabled": false}), 200, "enable")
		b.mustStatus(b.login("dave", goodPassword), 204, "enabled again")
	})
	t.Run("the owner cannot use a password", func(t *testing.T) {
		// Even if a password hash were somehow stored for the owner.
		o, _ := s.st.GetUserByGitHubID(ctx, 7)
		h, _ := s.a.hashPassword(goodPassword)
		s.st.SetPassword(ctx, o.ID, h)
		b := s.browser()
		b.mustStatus(b.login("alice", goodPassword), 401, "owner by password")
	})
	t.Run("cross-site posts are refused", func(t *testing.T) {
		b := s.browser()
		r := b.do("POST", "/api/login", map[string]string{"username": "dave", "password": goodPassword}, nil)
		if r.Status != 403 {
			t.Errorf("no origin: %d", r.Status)
		}
	})
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestPasswordLoginRateLimits(t *testing.T) {
	t.Run("per username, across IPs", func(t *testing.T) {
		s, ob := ownerSite(t)
		s.person(ob, "dave", "developer", nil)
		for i := 0; i < 10; i++ {
			b := s.browser()
			b.ip = "198.51.100." + itoa(int64(i+1)) // a new address every time
			b.mustStatus(b.login("DAVE", "wrong wrong wrong"), 401, "wrong")
		}
		b := s.browser()
		b.ip = "198.51.100.200"
		r := b.login("dave", goodPassword) // even the right password is refused now
		if r.Status != 429 || r.Header.Get("Retry-After") == "" {
			t.Errorf("11th attempt: %d %v", r.Status, r.Header)
		}
		s.clk.Add(16 * time.Minute)
		b.mustStatus(b.login("dave", goodPassword), 204, "after the window")
	})
	t.Run("per IP", func(t *testing.T) {
		s, _ := ownerSite(t)
		b := s.browser()
		b.ip = "198.51.100.150" // the owner's GitHub logins used up some of the test IP
		for i := 0; i < 30; i++ {
			b.mustStatus(b.login("user"+itoa(int64(i)), "x"), 401, "wrong")
		}
		if r := b.login("someone", "x"); r.Status != 429 {
			t.Errorf("31st: %d", r.Status)
		}
	})
}

func TestInvites(t *testing.T) {
	s, ob := ownerSite(t)
	ctx := context.Background()
	inv := ob.add("dave", "developer", map[string]any{"projectIds": []int64{}})

	if !strings.HasPrefix(inv.InviteURL, dashboard+"/invite#") || len(inv.token()) < 43 {
		t.Errorf("invite url = %q", inv.InviteURL)
	}
	if inv.User.Status != "invited" || inv.User.InviteExpiresAt == nil || inv.User.Kind != "password" {
		t.Errorf("invited user = %+v", inv.User)
	}
	exp, err := time.Parse(time.RFC3339, inv.ExpiresAt)
	if err != nil || exp.Sub(s.clk.Now()) < 7*24*time.Hour-time.Minute || exp.Sub(s.clk.Now()) > 7*24*time.Hour+time.Minute {
		t.Errorf("expires %q (%v)", inv.ExpiresAt, err)
	}
	if strings.Contains(inv.InviteURL, "?") {
		t.Error("the token must stay in the fragment")
	}
	u, _ := s.st.GetUserByUsername(ctx, "dave")
	if string(u.InviteHash) == inv.token() || len(u.InviteHash) != 32 {
		t.Error("only a hash of the token is stored")
	}

	anon := s.browser()
	t.Run("check", func(t *testing.T) {
		r := anon.mustStatus(anon.send("POST", "/api/invite/check", map[string]string{"token": inv.token()}), 200, "check")
		var got struct{ Username, Role string }
		json.Unmarshal([]byte(r.Body), &got)
		if got.Username != "dave" || got.Role != "developer" {
			t.Errorf("check = %s", r.Body)
		}
		anon.mustStatus(anon.send("POST", "/api/invite/check", map[string]string{"token": "nope"}), 404, "unknown token")
		anon.mustStatus(anon.send("POST", "/api/invite/check", map[string]string{"token": ""}), 404, "empty token")
	})
	t.Run("short password does not use up the invite", func(t *testing.T) {
		for _, pw := range []string{"short", strings.Repeat("a", 11), strings.Repeat("a", 73)} {
			r := anon.mustStatus(anon.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": pw}), 422, "weak")
			if !strings.Contains(r.Body, `"fields":{"password"`) {
				t.Errorf("body = %s", r.Body)
			}
		}
		anon.mustStatus(anon.get("/api/secret"), 401, "still logged out")
	})
	t.Run("accept works once and logs in", func(t *testing.T) {
		anon.mustStatus(anon.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": goodPassword}), 204, "accept")
		var who struct{ Login string }
		json.Unmarshal([]byte(anon.get("/api/secret").Body), &who)
		if who.Login != "dave" {
			t.Errorf("who = %+v", who)
		}
		other := s.browser()
		other.mustStatus(other.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": "another password!"}), 404, "second use")
		other.mustStatus(other.send("POST", "/api/invite/check", map[string]string{"token": inv.token()}), 404, "check after use")
		other.mustStatus(other.login("dave", goodPassword), 204, "the first password still works")
		if u, _ := s.st.GetUserByUsername(ctx, "dave"); u.PasswordHash == "" || strings.Contains(u.PasswordHash, goodPassword) {
			t.Errorf("hash = %q", u.PasswordHash)
		}
	})
	t.Run("expired invite", func(t *testing.T) {
		inv2 := ob.add("erin", "admin", nil)
		s.clk.Add(7*24*time.Hour + time.Minute)
		b := s.browser()
		b.mustStatus(b.send("POST", "/api/invite/check", map[string]string{"token": inv2.token()}), 404, "check expired")
		b.mustStatus(b.send("POST", "/api/invite/accept", map[string]string{"token": inv2.token(), "password": goodPassword}), 404, "accept expired")
	})
	t.Run("failures are limited per IP", func(t *testing.T) {
		b := s.browser()
		b.ip = "198.51.100.77"
		for i := 0; i < 20; i++ {
			b.mustStatus(b.send("POST", "/api/invite/check", map[string]string{"token": "guess" + itoa(int64(i))}), 404, "guess")
		}
		b.mustStatus(b.send("POST", "/api/invite/check", map[string]string{"token": "guess"}), 429, "21st guess")
	})
}

func TestInviteOfDisabledUserDoesNotWork(t *testing.T) {
	s, ob := ownerSite(t)
	inv := ob.add("dave", "developer", nil)
	ob.mustStatus(ob.send("PATCH", "/api/users/"+itoa(inv.User.ID), map[string]any{"disabled": true}), 200, "disable")
	b := s.browser()
	b.mustStatus(b.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": goodPassword}), 404, "accept")
}

func TestMe(t *testing.T) {
	s, ob := ownerSite(t)
	dev := s.person(ob, "dave", "developer", map[string]any{"allProjects": true})
	var me userReply
	r := dev.mustStatus(dev.get("/api/me"), 200, "me")
	if err := json.Unmarshal([]byte(r.Body), &me); err != nil {
		t.Fatal(err)
	}
	if me.Username != "dave" || me.Role != "developer" || !me.AllProjects || me.Status != "active" || me.ProjectIDs == nil || me.LastLoginAt == nil {
		t.Errorf("me = %s", r.Body)
	}
	for _, leak := range []string{"hash", "bcrypt", "token"} {
		if strings.Contains(strings.ToLower(r.Body), leak) {
			t.Errorf("/api/me mentions %q: %s", leak, r.Body)
		}
	}
	s.browser().mustStatus(s.browser().get("/api/me"), 401, "no session")
}

func TestChangePassword(t *testing.T) {
	s, ob := ownerSite(t)
	a := s.person(ob, "dave", "developer", nil)
	other := s.browser() // a second session of dave
	other.mustStatus(other.login("dave", goodPassword), 204, "second login")
	const newPw = "a brand new password"

	t.Run("wrong current", func(t *testing.T) {
		r := a.mustStatus(a.send("POST", "/api/me/password", map[string]string{"current": "wrong wrong wrong", "password": newPw}), 422, "wrong current")
		if !strings.Contains(r.Body, `"fields":{"current"`) {
			t.Errorf("body = %s", r.Body)
		}
	})
	t.Run("weak new password", func(t *testing.T) {
		r := a.mustStatus(a.send("POST", "/api/me/password", map[string]string{"current": goodPassword, "password": "short"}), 422, "weak")
		if !strings.Contains(r.Body, `"fields":{"password"`) {
			t.Errorf("body = %s", r.Body)
		}
	})
	t.Run("the owner has no password", func(t *testing.T) {
		ob.mustStatus(ob.send("POST", "/api/me/password", map[string]string{"current": "x", "password": newPw}), 403, "owner")
	})
	t.Run("works, keeps this session, ends the others", func(t *testing.T) {
		a.mustStatus(a.send("POST", "/api/me/password", map[string]string{"current": goodPassword, "password": newPw}), 204, "change")
		a.mustStatus(a.get("/api/secret"), 200, "current session")
		other.mustStatus(other.get("/api/secret"), 401, "other session")
		b := s.browser()
		b.mustStatus(b.login("dave", goodPassword), 401, "old password")
		b.mustStatus(b.login("dave", newPw), 204, "new password")
	})
}

func TestOnlyAdminsManagePeople(t *testing.T) {
	s, ob := ownerSite(t)
	dev := s.person(ob, "dave", "developer", map[string]any{"allProjects": true})
	adm := s.person(ob, "erin", "admin", nil)
	erin, _ := s.st.GetUserByUsername(context.Background(), "erin")

	calls := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/users", nil},
		{"POST", "/api/users", map[string]any{"username": "frank", "role": "developer"}},
		{"PATCH", "/api/users/" + itoa(erin.ID), map[string]any{"disabled": true}},
		{"DELETE", "/api/users/" + itoa(erin.ID), nil},
		{"POST", "/api/users/" + itoa(erin.ID) + "/invite", nil},
	}
	anon := s.browser()
	for _, c := range calls {
		r := dev.send(c.method, c.path, c.body)
		if r.Status != 403 || !strings.Contains(r.Body, "admins only") {
			t.Errorf("developer %s %s: %d %s", c.method, c.path, r.Status, r.Body)
		}
		if r := anon.send(c.method, c.path, c.body); r.Status != 401 {
			t.Errorf("anonymous %s %s: %d", c.method, c.path, r.Status)
		}
	}
	// Nothing changed, and an admin may use all of it.
	if u, _ := s.st.GetUser(context.Background(), erin.ID); u.Disabled {
		t.Error("a developer disabled an admin")
	}
	adm.mustStatus(adm.get("/api/users"), 200, "admin list")
	if r := dev.send("POST", "/api/users", map[string]any{"username": "frank", "role": "developer"}); r.Status != 403 {
		t.Errorf("developer create: %d", r.Status)
	}
}

func TestUsersCRUD(t *testing.T) {
	s, ob := ownerSite(t)
	ctx := context.Background()
	adm := s.person(ob, "erin", "admin", nil)

	t.Run("list", func(t *testing.T) {
		r := adm.mustStatus(adm.get("/api/users"), 200, "list")
		var us []userReply
		if err := json.Unmarshal([]byte(r.Body), &us); err != nil || len(us) != 2 {
			t.Fatalf("list = %s (%v)", r.Body, err)
		}
		o := us[0]
		if o.Username != "alice" || o.Role != "owner" || o.Kind != "github" || o.Status != "active" || !o.AllProjects || o.ProjectIDs == nil || o.InviteExpiresAt != nil {
			t.Errorf("owner = %+v", o)
		}
		if !strings.Contains(r.Body, `"inviteExpiresAt":null`) {
			t.Errorf("inviteExpiresAt is not null: %s", r.Body)
		}
	})
	t.Run("an admin adds admins and developers", func(t *testing.T) {
		a2 := adm.add("frank", "admin", map[string]any{"allProjects": false, "projectIds": []int64{5}})
		if a2.User.Role != "admin" || !a2.User.AllProjects || len(a2.User.ProjectIDs) != 0 {
			t.Errorf("admin = %+v", a2.User)
		}
		d := adm.add("gina", "developer", map[string]any{"allProjects": true})
		if d.User.Role != "developer" || !d.User.AllProjects {
			t.Errorf("developer = %+v", d.User)
		}
		if u, _ := s.st.GetUserByUsername(ctx, "gina"); u.CreatedBy == 0 {
			t.Error("created_by not set")
		}
	})
	t.Run("developer projects", func(t *testing.T) {
		p, err := s.st.CreateProject(ctx, store.NewProject{Slug: "web", RepoID: 1, RepoFullName: "o/web", DefaultBranch: "main", BuildMode: core.BuildServer})
		if err != nil {
			t.Fatal(err)
		}
		d := adm.add("hank", "developer", map[string]any{"projectIds": []int64{p.ID}})
		if d.User.AllProjects || len(d.User.ProjectIDs) != 1 || d.User.ProjectIDs[0] != p.ID {
			t.Errorf("developer = %+v", d.User)
		}
		r := adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(d.User.ID), map[string]any{"projectIds": []int64{}, "allProjects": true}), 200, "patch")
		var u userReply
		json.Unmarshal([]byte(r.Body), &u)
		if !u.AllProjects || len(u.ProjectIDs) != 0 || u.Role != "developer" || u.Status != "invited" {
			t.Errorf("patched = %s", r.Body)
		}
	})
	t.Run("validation", func(t *testing.T) {
		for _, c := range []struct {
			body  map[string]any
			field string
		}{
			{map[string]any{"username": "x", "role": "developer"}, "username"},
			{map[string]any{"username": "-bad", "role": "developer"}, "username"},
			{map[string]any{"username": "has space", "role": "developer"}, "username"},
			{map[string]any{"username": strings.Repeat("a", 40), "role": "developer"}, "username"},
			{map[string]any{"username": "ok-name", "role": "owner"}, "role"},
			{map[string]any{"username": "ok-name", "role": ""}, "role"},
		} {
			r := adm.mustStatus(adm.send("POST", "/api/users", c.body), 422, "validation")
			if !strings.Contains(r.Body, `"`+c.field+`"`) {
				t.Errorf("%v: %s", c.body, r.Body)
			}
		}
		adm.mustStatus(adm.send("POST", "/api/users", map[string]any{"username": "FRANK", "role": "developer"}), 409, "taken, ignoring case")
		adm.mustStatus(adm.send("POST", "/api/users", map[string]any{"username": "alice", "role": "developer"}), 409, "the owner's name")
	})
	t.Run("the owner is untouchable", func(t *testing.T) {
		o, _ := s.st.GetUserByGitHubID(ctx, 7)
		id := itoa(o.ID)
		adm.mustStatus(adm.send("PATCH", "/api/users/"+id, map[string]any{"role": "developer"}), 403, "demote owner")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+id, map[string]any{"disabled": true}), 403, "disable owner")
		adm.mustStatus(adm.send("DELETE", "/api/users/"+id, nil), 403, "delete owner")
		adm.mustStatus(adm.send("POST", "/api/users/"+id+"/invite", nil), 403, "re-invite owner")
		ob.mustStatus(ob.send("DELETE", "/api/users/"+id, nil), 403, "owner deletes self")
	})
	t.Run("nobody demotes, disables or deletes themselves", func(t *testing.T) {
		erin, _ := s.st.GetUserByUsername(ctx, "erin")
		id := itoa(erin.ID)
		adm.mustStatus(adm.send("PATCH", "/api/users/"+id, map[string]any{"role": "developer"}), 403, "demote self")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+id, map[string]any{"disabled": true}), 403, "disable self")
		adm.mustStatus(adm.send("DELETE", "/api/users/"+id, nil), 403, "delete self")
		adm.mustStatus(adm.get("/api/me"), 200, "still in")
	})
	t.Run("unknown users", func(t *testing.T) {
		adm.mustStatus(adm.send("PATCH", "/api/users/9999", map[string]any{"disabled": true}), 404, "patch")
		adm.mustStatus(adm.send("DELETE", "/api/users/9999", nil), 404, "delete")
		adm.mustStatus(adm.send("POST", "/api/users/9999/invite", nil), 404, "invite")
		adm.mustStatus(adm.send("DELETE", "/api/users/abc", nil), 404, "bad id")
	})
	t.Run("role change applies on the next request", func(t *testing.T) {
		gina, _ := s.st.GetUserByUsername(ctx, "gina")
		g := s.browser()
		// Give gina a password through a fresh invite, then log her in.
		r := adm.mustStatus(adm.send("POST", "/api/users/"+itoa(gina.ID)+"/invite", nil), 200, "invite")
		var iv inviteReply
		json.Unmarshal([]byte(r.Body), &iv)
		g.mustStatus(g.send("POST", "/api/invite/accept", map[string]string{"token": iv.token(), "password": goodPassword}), 204, "accept")
		g.mustStatus(g.get("/api/users"), 403, "developer")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(gina.ID), map[string]any{"role": "admin"}), 200, "promote")
		g.mustStatus(g.get("/api/users"), 200, "now an admin")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(gina.ID), map[string]any{"role": "developer"}), 200, "demote")
		g.mustStatus(g.get("/api/users"), 403, "developer again")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(gina.ID), map[string]any{"role": "boss"}), 422, "bad role")
	})
	t.Run("disable logs the person out, delete removes them", func(t *testing.T) {
		d := s.person(adm, "ivan", "developer", nil)
		ivan, _ := s.st.GetUserByUsername(ctx, "ivan")
		adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(ivan.ID), map[string]any{"disabled": true}), 200, "disable")
		d.mustStatus(d.get("/api/secret"), 401, "disabled session")
		adm.mustStatus(adm.send("DELETE", "/api/users/"+itoa(ivan.ID), nil), 204, "delete")
		if _, err := s.st.GetUser(ctx, ivan.ID); err == nil {
			t.Error("user still there")
		}
		b := s.browser()
		b.mustStatus(b.login("ivan", goodPassword), 401, "deleted user")
	})
}

func TestReinviteKillsSessionsAndPassword(t *testing.T) {
	s, ob := ownerSite(t)
	d := s.person(ob, "dave", "developer", nil)
	dave, _ := s.st.GetUserByUsername(context.Background(), "dave")
	d.mustStatus(d.get("/api/secret"), 200, "logged in")

	r := ob.mustStatus(ob.send("POST", "/api/users/"+itoa(dave.ID)+"/invite", nil), 200, "reinvite")
	var inv inviteReply
	json.Unmarshal([]byte(r.Body), &inv)
	if inv.User.Status != "invited" || inv.InviteURL == "" || inv.ExpiresAt == "" {
		t.Errorf("reinvite = %s", r.Body)
	}
	d.mustStatus(d.get("/api/secret"), 401, "old session")
	b := s.browser()
	b.mustStatus(b.login("dave", goodPassword), 401, "old password")
	b.mustStatus(b.send("POST", "/api/invite/accept", map[string]string{"token": inv.token(), "password": "my second password"}), 204, "accept")
	c := s.browser()
	c.mustStatus(c.login("dave", "my second password"), 204, "new password")
}

func TestUsersCRUDNeedsTheDashboardOrigin(t *testing.T) {
	s, ob := ownerSite(t)
	r := ob.do("POST", "/api/users", map[string]any{"username": "x1", "role": "developer"}, map[string]string{"Origin": "http://evil.example.com"})
	if r.Status != 403 {
		t.Errorf("foreign origin: %d", r.Status)
	}
	if _, err := s.st.GetUserByUsername(context.Background(), "x1"); err == nil {
		t.Error("created from a foreign origin")
	}
}

func TestReviewFixes(t *testing.T) {
	s, ob := ownerSite(t)
	adm := s.person(ob, "erin", "admin", nil)
	erin, _ := s.st.GetUserByUsername(context.Background(), "erin")
	other := adm.add("ivan", "admin", nil)

	t.Run("demoting an admin leaves no project access", func(t *testing.T) {
		r := adm.mustStatus(adm.send("PATCH", "/api/users/"+itoa(other.User.ID), map[string]any{"role": "developer"}), 200, "demote")
		var u userReply
		json.Unmarshal([]byte(r.Body), &u)
		if u.Role != "developer" || u.AllProjects || len(u.ProjectIDs) != 0 {
			t.Errorf("demoted = %s", r.Body)
		}
	})
	t.Run("nobody re-invites themselves", func(t *testing.T) {
		adm.mustStatus(adm.send("POST", "/api/users/"+itoa(erin.ID)+"/invite", nil), 403, "self reinvite")
		adm.mustStatus(adm.get("/api/secret"), 200, "still logged in")
	})
	t.Run("a name that cannot be a username uses no limiter key", func(t *testing.T) {
		b := s.browser()
		b.mustStatus(b.login(strings.Repeat("x", 5000), "whatever password"), 401, "junk name")
		s.a.userLogin.mu.Lock()
		n := len(s.a.userLogin.hits)
		s.a.userLogin.mu.Unlock()
		if n != 0 {
			t.Errorf("limiter keys = %d", n)
		}
	})
}
