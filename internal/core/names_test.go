package core

import "testing"

func TestValidators(t *testing.T) {
	cases := []struct {
		name string
		fn   func(string) error
		ok   []string
		bad  []string
	}{
		{"slug", ValidSlug, []string{"a", "my-app", "app2"}, []string{"", "-a", "a-", "A", "a--b", "x-dev", "x-prod", "a.b", "a\nb"}},
		{"service", ValidServiceName, []string{"web", "api-v2"}, []string{"", "web-blue", "web-green", "a_b", "a b"}},
		{"env", ValidEnvKey, []string{"A", "_x", "NEXT_PUBLIC_1"}, []string{"", "1A", "A-B", "A=B", "A\n"}},
		{"host", ValidHost, []string{"a.example.com", "app.localhost"}, []string{"", "localhost", "a..b", "a.com {", "A.com", "a.com\n", "*.a.com", "http://a.com"}},
		{"path", ValidRoutePath, []string{"", "/api/*", "/v1/x/*"}, []string{"/", "/api", "api/*", "/a b/*", "/*", "/{x}/*", "/api/*\n"}},
	}
	for _, c := range cases {
		for _, s := range c.ok {
			if err := c.fn(s); err != nil {
				t.Errorf("%s(%q) = %v, want ok", c.name, s, err)
			}
		}
		for _, s := range c.bad {
			if c.fn(s) == nil {
				t.Errorf("%s(%q) accepted, want error", c.name, s)
			}
		}
	}
}

func TestDefaultHost(t *testing.T) {
	for _, c := range []struct {
		env  EnvName
		main bool
		want string
	}{
		{EnvProd, true, "app.x.com"}, {EnvDev, true, "app-dev.x.com"},
		{EnvProd, false, "app-api.x.com"}, {EnvDev, false, "app-api-dev.x.com"},
	} {
		if got := DefaultHost("app", c.env, "api", c.main, "x.com"); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestMainService(t *testing.T) {
	svc := func(name string, typ ServiceType, f Framework) Service {
		return Service{Name: name, Type: typ, Framework: f}
	}
	for _, c := range []struct {
		in   []Service
		want string
	}{
		{nil, ""},
		{[]Service{svc("jobs", ServiceWorker, FrameworkPython)}, ""},
		{[]Service{svc("backend", ServiceWeb, FrameworkFastAPI), svc("portal", ServiceWeb, FrameworkNext)}, "portal"},
		{[]Service{svc("api", ServiceWeb, FrameworkDocker), svc("web", ServiceWeb, FrameworkDocker)}, "web"},
		{[]Service{svc("api", ServiceWeb, FrameworkFastify), svc("admin", ServiceWeb, FrameworkFlask)}, "api"},
	} {
		if got := MainService(c.in); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
