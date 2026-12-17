package caddy

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

var update = flag.Bool("update", false, "rewrite golden files")

// A real bcrypt hash of "pw" at cost 4.
const testHash = "$2a$04$5yLJBQhBU/e./VJU1yDbH.ngbdGuj7d1GSv3zKYDu6TGgJOFHX4Cu"

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from golden file.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func route(path string, port int) core.SiteRoute { return core.SiteRoute{Path: path, Port: port} }

func TestRenderGolden(t *testing.T) {
	cases := []struct {
		name string
		site core.Site
		opts RenderOptions
	}{
		{"single", core.Site{Name: "myapp-prod", Hosts: []core.SiteHost{
			{Host: "myapp.example.com", Routes: []core.SiteRoute{route("", 20000)}},
		}}, RenderOptions{}},
		{"single_http", core.Site{Name: "myapp-prod", Hosts: []core.SiteHost{
			{Host: "myapp.example.com", Routes: []core.SiteRoute{route("", 20000)}},
		}}, RenderOptions{Scheme: "http"}},
		{"paths_and_hosts", core.Site{Name: "shop-prod", Hosts: []core.SiteHost{
			{Host: "shop.example.com", Routes: []core.SiteRoute{
				route("", 20000), route("/api/*", 20001), route("/api/v2/*", 20002), route("/static/*", 20003),
			}},
			{Host: "admin.example.com", Routes: []core.SiteRoute{route("", 20004)}},
		}}, RenderOptions{}},
		{"auth", core.Site{Name: "myapp-dev", Hosts: []core.SiteHost{
			{Host: "myapp-dev.example.com", AuthUser: "dev.user_1", AuthHash: testHash, Routes: []core.SiteRoute{
				route("/api/*", 20011), route("", 20010),
			}},
		}}, RenderOptions{Scheme: "http"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Render(c.site, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, c.name, got)
		})
	}
}

func TestRenderIsDeterministicWhateverTheOrder(t *testing.T) {
	routes := []core.SiteRoute{
		route("", 1), route("/a/*", 2), route("/a/b/*", 3), route("/a/b/c/*", 4), route("/z/*", 5), route("/api/*", 6), route("/api/v2/*", 7),
	}
	hosts := []string{"b.example.com", "a.example.com", "c.example.com"}
	var first []byte
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		site := core.Site{Name: "x"}
		for _, h := range rng.Perm(len(hosts)) {
			rs := append([]core.SiteRoute(nil), routes...)
			rng.Shuffle(len(rs), func(a, b int) { rs[a], rs[b] = rs[b], rs[a] })
			site.Hosts = append(site.Hosts, core.SiteHost{Host: hosts[h], Routes: rs})
		}
		got, err := Render(site, RenderOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = got
		} else if string(first) != string(got) {
			t.Fatalf("output depends on input order:\n%s\n---\n%s", first, got)
		}
	}
	// Longest path first, catch-all last.
	out := string(first)
	iV2 := strings.Index(out, "/api/v2/*")
	iAPI := strings.Index(out, "/api/*")
	iAll := strings.Index(out, "import app 127.0.0.1:1\n")
	if !(iV2 < iAPI && iAPI < iAll) {
		t.Errorf("routes not ordered by specificity:\n%s", out)
	}
}

func TestRenderDoesNotChangeInput(t *testing.T) {
	site := core.Site{Name: "x", Hosts: []core.SiteHost{
		{Host: "b.example.com", Routes: []core.SiteRoute{route("", 1), route("/a/*", 2)}},
		{Host: "a.example.com", Routes: []core.SiteRoute{route("", 1)}},
	}}
	if _, err := Render(site, RenderOptions{}); err != nil {
		t.Fatal(err)
	}
	if site.Hosts[0].Host != "b.example.com" || site.Hosts[0].Routes[0].Path != "" {
		t.Error("Render reordered its input")
	}
}

func okSite() core.Site {
	return core.Site{Name: "app-prod", Hosts: []core.SiteHost{
		{Host: "app.example.com", Routes: []core.SiteRoute{route("", 3000)}},
	}}
}

func TestRenderRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*core.Site)
	}{
		{"no hosts", func(s *core.Site) { s.Hosts = nil }},
		{"host without routes", func(s *core.Site) { s.Hosts[0].Routes = nil }},
		{"empty name", func(s *core.Site) { s.Name = "" }},
		{"uppercase name", func(s *core.Site) { s.Name = "App" }},
		{"name with slash", func(s *core.Site) { s.Name = "a/b" }},
		{"name with dot dot", func(s *core.Site) { s.Name = "../x" }},
		{"name with dot", func(s *core.Site) { s.Name = "a.b" }},
		{"name with newline", func(s *core.Site) { s.Name = "a\nb" }},
		{"name with trailing newline", func(s *core.Site) { s.Name = "ab\n" }},
		{"name with dash edge", func(s *core.Site) { s.Name = "-ab" }},
		{"name too long", func(s *core.Site) { s.Name = strings.Repeat("a", 61) }},
		{"port 0", func(s *core.Site) { s.Hosts[0].Routes[0].Port = 0 }},
		{"port negative", func(s *core.Site) { s.Hosts[0].Routes[0].Port = -1 }},
		{"port too big", func(s *core.Site) { s.Hosts[0].Routes[0].Port = 65536 }},
		{"duplicate host", func(s *core.Site) { s.Hosts = append(s.Hosts, s.Hosts[0]) }},
		{"duplicate catch-all", func(s *core.Site) {
			s.Hosts[0].Routes = append(s.Hosts[0].Routes, route("", 3001))
		}},
		{"duplicate path", func(s *core.Site) {
			s.Hosts[0].Routes = append(s.Hosts[0].Routes, route("/api/*", 1), route("/api/*", 2))
		}},
		{"auth user only", func(s *core.Site) { s.Hosts[0].AuthUser = "bob" }},
		{"auth hash only", func(s *core.Site) { s.Hosts[0].AuthHash = testHash }},
		{"auth hash too short", func(s *core.Site) { s.Hosts[0].AuthUser = "bob"; s.Hosts[0].AuthHash = testHash[:59] }},
		{"auth hash plaintext", func(s *core.Site) { s.Hosts[0].AuthUser = "bob"; s.Hosts[0].AuthHash = "hunter2" }},
		{"auth hash 2y", func(s *core.Site) {
			s.Hosts[0].AuthUser = "bob"
			s.Hosts[0].AuthHash = "$2y" + testHash[3:]
		}},
		{"auth hash trailing newline", func(s *core.Site) { s.Hosts[0].AuthUser = "bob"; s.Hosts[0].AuthHash = testHash + "\n" }},
		{"auth hash with brace", func(s *core.Site) {
			s.Hosts[0].AuthUser = "bob"
			s.Hosts[0].AuthHash = testHash[:59] + "}"
		}},
		{"auth hash cost too high", func(s *core.Site) {
			s.Hosts[0].AuthUser = "bob"
			s.Hosts[0].AuthHash = "$2a$31" + testHash[6:]
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			site := okSite()
			tc.mutate(&site)
			if out, err := Render(site, RenderOptions{}); err == nil {
				t.Fatalf("expected an error, got:\n%s", out)
			}
		})
	}
	if _, err := Render(okSite(), RenderOptions{Scheme: "https"}); err == nil {
		t.Error("scheme https should be rejected")
	}
	if _, err := Render(okSite(), RenderOptions{Scheme: "http://evil"}); err == nil {
		t.Error("odd scheme should be rejected")
	}
}

// Hostile text in every field. None of it may reach the output: Render must
// return an error and no bytes.
var hostile = []string{
	"a.example.com\nevil.com",
	"a.example.com\r\nevil.com",
	"a.example.com }\nevil.com {",
	"a.example.com {",
	"a.example.com}",
	"{env.SECRET}",
	"{$SECRET}",
	"a.{env.X}.com",
	"a.{$X}.com",
	"a.example.com {$X}",
	"a b.example.com",
	"a.example.com ",
	" a.example.com",
	"a.example.com\t",
	"a.example.com\n",
	"a.example.com#",
	"a.example.com\"",
	"a.example.com'",
	"a.example.com`",
	"`a.example.com`",
	"a.example.com\\",
	"a.example.com:8080",
	"a.example.com/",
	"http://a.example.com",
	"*.example.com",
	"a.example.com,b.example.com",
	"a.example.com;",
	"a.example.com\x00",
	"а.example.com",  // Cyrillic a
	"a.examplе.com",  // Cyrillic e
	"a.example.com​", // zero width space
	"a.example.com ", // line separator
	"a.example.com ", // no-break space
	"ａ.example.com",  // fullwidth a
	"a․example.com",  // one dot leader
	"a.example.com︀", // variation selector
	"‮a.example.com", // right-to-left override
	"xn--e1awd7f.example.com\n",
	"",
	".",
	"localhost",
	"a..example.com",
	"-a.example.com",
	strings.Repeat("a", 64) + ".example.com",
}

func TestRenderRejectsHostileHosts(t *testing.T) {
	for _, h := range hostile {
		site := okSite()
		site.Hosts[0].Host = h
		if out, err := Render(site, RenderOptions{}); err == nil {
			t.Errorf("host %q accepted:\n%s", h, out)
		}
	}
}

var hostilePaths = []string{
	"/api/*\nimport evil",
	"/api/*\n",
	"/api/* {",
	"/api/*}",
	"/{env.X}/*",
	"/{$X}/*",
	"/a b/*",
	"/a\tb/*",
	"/a\"b/*",
	"/a'b/*",
	"/a`b/*",
	"/a\\b/*",
	"/a#b/*",
	"/a;b/*",
	"/a%2fb/*",
	"/a?b/*",
	"/a/../*",
	"/a/./*",
	"/a//b/*",
	"//a/*",
	"/аpi/*",
	"/api/*​",
	"/api/＊",
	"/api",
	"/api/",
	"api/*",
	"/*",
	"*",
	"@evil",
	"/api/* 127.0.0.1:1\n\timport app 127.0.0.1:2",
	"/" + strings.Repeat("a", 250) + "/*",
}

func TestRenderRejectsHostilePaths(t *testing.T) {
	for _, p := range hostilePaths {
		site := okSite()
		site.Hosts[0].Routes = append(site.Hosts[0].Routes, route(p, 3001))
		if out, err := Render(site, RenderOptions{}); err == nil {
			t.Errorf("path %q accepted:\n%s", p, out)
		}
	}
}

func TestRenderRejectsHostileNamesUsersAndHashes(t *testing.T) {
	for _, s := range hostile {
		site := okSite()
		site.Name = s
		if out, err := Render(site, RenderOptions{}); err == nil && !siteNameRe.MatchString(s) {
			t.Errorf("name %q accepted:\n%s", s, out)
		}
		site = okSite()
		site.Hosts[0].AuthUser = s
		site.Hosts[0].AuthHash = testHash
		if out, err := Render(site, RenderOptions{}); err == nil && !authUserRe.MatchString(s) {
			t.Errorf("auth user %q accepted:\n%s", s, out)
		}
		site = okSite()
		site.Hosts[0].AuthUser = "bob"
		site.Hosts[0].AuthHash = s
		if out, err := Render(site, RenderOptions{}); err == nil {
			t.Errorf("auth hash %q accepted:\n%s", s, out)
		}
	}
	for _, u := range []string{"a b", "a:b", "a\"b", "a{b", "$x", "a\\b", "usér", "a,b", "bob;", strings.Repeat("a", 65)} {
		site := okSite()
		site.Hosts[0].AuthUser = u
		site.Hosts[0].AuthHash = testHash
		if out, err := Render(site, RenderOptions{}); err == nil {
			t.Errorf("auth user %q accepted:\n%s", u, out)
		}
	}
}

// A sweep over every single-byte substitution in a good hash: the output may
// only ever contain characters bcrypt uses.
func TestRenderAcceptsOnlyWellFormedHash(t *testing.T) {
	accepted := 0
	for i := 0; i < len(testHash); i++ {
		for _, c := range []byte("{}\"` \n$;#\\@x") {
			h := []byte(testHash)
			h[i] = c
			site := okSite()
			site.Hosts[0].AuthUser = "bob"
			site.Hosts[0].AuthHash = string(h)
			out, err := Render(site, RenderOptions{})
			if err != nil {
				continue
			}
			accepted++
			if strings.ContainsAny(string(h), "{}\"` \n;#\\@") {
				t.Fatalf("hash %q accepted:\n%s", h, out)
			}
		}
	}
	t.Logf("%d harmless substitutions accepted", accepted)
}

func TestRenderOutputHasNoSurprises(t *testing.T) {
	site := core.Site{Name: "shop", Hosts: []core.SiteHost{{
		Host: "shop.example.com", AuthUser: "bob", AuthHash: testHash,
		Routes: []core.SiteRoute{route("", 1), route("/api/*", 2)},
	}}}
	out, err := Render(site, RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Every line must be one of the shapes we write.
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		l := strings.TrimSpace(line)
		switch {
		case l == "", l == "}", l == "encode zstd gzip", l == "basic_auth {",
			strings.HasPrefix(l, "# Managed by Shiplet"),
			l == "shop.example.com {", l == "bob "+testHash,
			strings.HasPrefix(l, "import app "):
		default:
			t.Errorf("unexpected line %q", line)
		}
	}
	if fmt.Sprint(strings.Count(string(out), "\n")) == "0" {
		t.Error("empty output")
	}
}
