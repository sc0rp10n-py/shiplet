package compose

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

type outDoc struct {
	Name     string
	Services map[string]map[string]any
	Networks map[string]any
	Volumes  map[string]any
	Secrets  map[string]any
	Configs  map[string]any
}

func parse(t *testing.T, out core.RenderOutput) outDoc {
	t.Helper()
	var d outDoc
	unmarshal(t, out.YAML, &d)
	return d
}

func envOf(t *testing.T, d outDoc, svc string) map[string]string {
	t.Helper()
	s, ok := d.Services[svc]
	if !ok {
		t.Fatalf("no service %q in %v", svc, keys(d.Services))
	}
	env := map[string]string{}
	if m, ok := s["environment"].(map[string]any); ok {
		for k, v := range m {
			env[k] = fmt.Sprint(v)
		}
	}
	return env
}

func keys[V any](m map[string]V) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	return k
}

func realistic(t *testing.T) core.RenderInput {
	t.Helper()
	co, err := filepath.Abs("testdata/realistic")
	must(t, err)
	svcs := []core.Service{
		{Name: "web", Type: core.ServiceWeb, Framework: core.FrameworkDocker, Port: 3000},
		{Name: "api", Type: core.ServiceWeb, Framework: core.FrameworkDocker, Port: 8000},
		{Name: "worker", Type: core.ServiceWorker, Framework: core.FrameworkDocker},
		{Name: "db", Type: core.ServiceData, Framework: core.FrameworkImage},
	}
	in := baseInput(t, co, svcs...)
	in.Shared = map[string]string{"DB_PASSWORD": "pw-123", "LOG_LEVEL": "debug"}
	return in
}

func TestRealisticFile(t *testing.T) {
	in := realistic(t)
	out := renderOK(t, in)
	d := parse(t, out)
	if d.Name != "shiplet-myapp-prod" || out.ProjectName != d.Name {
		t.Errorf("project name %q / %q", d.Name, out.ProjectName)
	}
	want := []string{"api-blue", "api-green", "db", "web-blue", "web-green", "worker"}
	got := keys(d.Services)
	if len(got) != len(want) {
		t.Fatalf("services %v", got)
	}
	// Strategies and compose names.
	byName := map[string]core.RenderedService{}
	for _, s := range out.Services {
		byName[s.Name] = s
	}
	if s := byName["web"]; s.Compose != "web-green" || s.Strategy != core.StrategySwap || s.HostPort != in.Slots["web"].GreenPort {
		t.Errorf("web: %+v", s)
	}
	if s := byName["worker"]; s.Compose != "worker" || s.Strategy != core.StrategyRecreate {
		t.Errorf("worker: %+v", s)
	}
	if s := byName["db"]; s.Compose != "db" || s.Strategy != core.StrategyRecreate || s.Type != core.ServiceData {
		t.Errorf("db: %+v", s)
	}
	// Built services get a ComposeBuild, the image service does not.
	if b := byName["web"].Build; b == nil || b.Target != "runner" || b.Args["API_URL"] != "http://api:8000" || !strings.HasSuffix(b.Dockerfile, "web/Dockerfile") {
		t.Errorf("web build: %+v", b)
	}
	if b := byName["api"].Build; b == nil || !strings.HasSuffix(b.Dockerfile, "api/Dockerfile") || !strings.HasSuffix(b.Context, "testdata/realistic") {
		t.Errorf("api build: %+v", b)
	}
	if byName["db"].Build != nil {
		t.Error("db has no build")
	}
	// Shared is not given to the database, but is to the others.
	if _, ok := envOf(t, d, "db")["LOG_LEVEL"]; ok {
		t.Error("shared value reached the data service")
	}
	if envOf(t, d, "worker")["LOG_LEVEL"] != "debug" {
		t.Error("shared value missing in worker")
	}
	// Strings that mention the secret are interpolated.
	if envOf(t, d, "api-green")["DATABASE_URL"] != "postgres://app:pw-123@db:5432/app" {
		t.Errorf("DATABASE_URL = %q", envOf(t, d, "api-green")["DATABASE_URL"])
	}
	if envOf(t, d, "db")["POSTGRES_PASSWORD"] != "pw-123" {
		t.Error("POSTGRES_PASSWORD not interpolated from Shared")
	}
	// The db port is not published.
	if _, ok := d.Services["db"]["ports"]; ok {
		t.Error("db publishes a port")
	}
	// The repo file is copied; uploads becomes a data folder.
	if len(out.Binds) != 1 || len(out.DataDirs) != 1 || filepath.Base(out.DataDirs[0]) != "uploads" {
		t.Errorf("binds %+v dirs %v", out.Binds, out.DataDirs)
	}
	for _, w := range []string{"container_name", "depends_on"} {
		if strings.Contains(string(out.YAML), w) {
			t.Errorf("%s survived", w)
		}
	}
}

func TestSwapDefinesBothColors(t *testing.T) {
	in := realistic(t)
	out := renderOK(t, in)
	d := parse(t, out)
	for _, color := range []string{"blue", "green"} {
		s := d.Services["web-"+color]
		if s == nil {
			t.Fatalf("web-%s missing", color)
		}
		labels := s["labels"].(map[string]any)
		if labels["shiplet.slot"] != color || labels["shiplet.service"] != "web" || labels["shiplet.project"] != "myapp" || labels["shiplet.env"] != "prod" {
			t.Errorf("labels %v", labels)
		}
		nets := s["networks"].(map[string]any)["default"].(map[string]any)
		if al := nets["aliases"].([]any); len(al) != 1 || al[0] != "web" {
			t.Errorf("aliases %v", al)
		}
		ports := s["ports"].([]any)
		if len(ports) != 1 {
			t.Fatalf("ports %v", ports)
		}
		p := ports[0].(map[string]any)
		wantPort := in.Slots["web"].BluePort
		if color == "green" {
			wantPort = in.Slots["web"].GreenPort
		}
		if p["host_ip"] != "127.0.0.1" || fmt.Sprint(p["published"]) != fmt.Sprint(wantPort) || fmt.Sprint(p["target"]) != "3000" {
			t.Errorf("%s port %v", color, p)
		}
	}
	// Switching target swaps which one is rendered as the new one.
	in.Target["web"] = core.Blue
	out2 := renderOK(t, in)
	for _, s := range out2.Services {
		if s.Name == "web" && (s.Compose != "web-blue" || s.HostPort != in.Slots["web"].BluePort) {
			t.Errorf("target blue: %+v", s)
		}
	}
	// The definition of a color does not depend on which one is the target.
	if !bytes.Equal(out.YAML, out2.YAML) {
		t.Error("YAML changes with the target color; it must only change RenderedService")
	}
}

func TestRecreateWebUsesBluePort(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  cms:\n    image: ghost\n    volumes: ['content:/var/lib/ghost']\nvolumes:\n  content:\n"})
	svc := core.Service{Name: "cms", Type: core.ServiceWeb, Framework: core.FrameworkImage, Port: 2368}
	in := baseInput(t, dir, svc)
	in.Target = map[string]core.Color{"cms": core.Green} // must be ignored
	out := renderOK(t, in)
	if out.Services[0].Strategy != core.StrategyRecreate || out.Services[0].Compose != "cms" || out.Services[0].HostPort != in.Slots["cms"].BluePort {
		t.Errorf("%+v", out.Services[0])
	}
	d := parse(t, out)
	if len(d.Services) != 1 {
		t.Errorf("services %v", keys(d.Services))
	}
	p := d.Services["cms"]["ports"].([]any)[0].(map[string]any)
	if fmt.Sprint(p["published"]) != fmt.Sprint(in.Slots["cms"].BluePort) || fmt.Sprint(p["target"]) != "2368" {
		t.Errorf("port %v", p)
	}
}

func TestReadOnlyRepoBindDoesNotBlockSwap(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  w:\n    image: nginx\n    volumes: ['./conf:/etc/nginx/conf.d:ro']\n", "conf/a.conf": "x\n"})
	out := renderOK(t, baseInput(t, dir, webSvc("w")))
	if out.Services[0].Strategy != core.StrategySwap {
		t.Errorf("strategy %v", out.Services[0].Strategy)
	}
	// A writable named volume does.
	dir = repo(t, map[string]string{"compose.yml": "services:\n  w:\n    image: nginx\n    volumes: ['data:/d']\nvolumes:\n  data:\n"})
	out = renderOK(t, baseInput(t, dir, webSvc("w")))
	if out.Services[0].Strategy != core.StrategyRecreate {
		t.Errorf("strategy %v", out.Services[0].Strategy)
	}
	// So does a writable folder that the repo lacks.
	dir = repo(t, map[string]string{"compose.yml": "services:\n  w:\n    image: nginx\n    volumes: ['./newdata:/d']\n"})
	out = renderOK(t, baseInput(t, dir, webSvc("w")))
	if out.Services[0].Strategy != core.StrategyRecreate {
		t.Errorf("strategy %v", out.Services[0].Strategy)
	}
	// A writable bind of an existing repo folder becomes read-only: still swap, with a warning.
	dir = repo(t, map[string]string{"compose.yml": "services:\n  w:\n    image: nginx\n    volumes: ['./conf:/c']\n", "conf/a": "x"})
	out = renderOK(t, baseInput(t, dir, webSvc("w")))
	if out.Services[0].Strategy != core.StrategySwap || !hasWarning(out, "read-only") {
		t.Errorf("strategy %v warnings %v", out.Services[0].Strategy, out.Warnings)
	}
}

func TestJobService(t *testing.T) {
	dir := repo(t, singleCompose("    restart: always\n    ports: ['9000:9000']\n"))
	job := core.Service{Name: "svc", Type: core.ServiceJob, Framework: core.FrameworkImage}
	out := renderOK(t, baseInput(t, dir, job))
	if out.Services[0].Strategy != core.StrategyJob {
		t.Errorf("strategy %v", out.Services[0].Strategy)
	}
	s := parse(t, out).Services["svc"]
	if s["restart"] != "no" {
		t.Errorf("restart %v", s["restart"])
	}
	if p := s["profiles"].([]any); len(p) != 1 || p[0] != "shiplet-job" {
		t.Errorf("profiles %v", p)
	}
	if _, ok := s["ports"]; ok {
		t.Error("job publishes ports")
	}
}

func TestEveryServiceGetsSafeDefaults(t *testing.T) {
	out := renderOK(t, realistic(t))
	for name, s := range parse(t, out).Services {
		so := s["security_opt"].([]any)
		if len(so) != 1 || so[0] != "no-new-privileges:true" {
			t.Errorf("%s security_opt %v", name, so)
		}
		for _, k := range []string{"mem_limit", "cpus", "pids_limit", "logging", "restart", "init", "labels"} {
			if s[k] == nil {
				t.Errorf("%s lacks %s", name, k)
			}
		}
		lg := s["logging"].(map[string]any)
		opts := lg["options"].(map[string]any)
		if lg["driver"] != "json-file" || opts["max-size"] != "10m" || fmt.Sprint(opts["max-file"]) != "3" {
			t.Errorf("%s logging %v", name, lg)
		}
		if s["init"] != true {
			t.Errorf("%s init %v", name, s["init"])
		}
		if s["restart"] != "unless-stopped" {
			t.Errorf("%s restart %v", name, s["restart"])
		}
	}
}

func TestLimitsAndInitOverrides(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": `services:
  a:
    image: x
    mem_limit: 100m
    cpus: 2
    pids_limit: 50
    init: false
  b:
    image: x
    pids_limit: -1
    mem_swappiness: 10
    memswap_limit: -1
  c:
    image: x
    deploy:
      resources:
        limits:
          memory: 64M
          cpus: '0.25'
          pids: 30
  d:
    image: x
`})
	d1 := workerSvc("d")
	d1.MemoryMB, d1.CPUs = 512, 1.5
	in := baseInput(t, dir, workerSvc("a"), workerSvc("b"), workerSvc("c"), d1)
	out := renderOK(t, in)
	doc := parse(t, out)
	get := func(svc, k string) string { return fmt.Sprint(doc.Services[svc][k]) }
	if get("a", "mem_limit") != "104857600" || get("a", "cpus") != "2" || get("a", "pids_limit") != "50" || doc.Services["a"]["init"] != false {
		t.Errorf("a: %v", doc.Services["a"])
	}
	if get("b", "pids_limit") != "200" || get("b", "mem_limit") != "268435456" || get("b", "cpus") != "0.5" {
		t.Errorf("b: %v", doc.Services["b"])
	}
	if doc.Services["b"]["memswap_limit"] != nil || !hasWarning(out, "memswap_limit") {
		t.Errorf("memswap_limit not dropped: %v", doc.Services["b"])
	}
	if get("c", "mem_limit") != "67108864" || get("c", "cpus") != "0.25" || get("c", "pids_limit") != "30" {
		t.Errorf("c: %v", doc.Services["c"])
	}
	if doc.Services["c"]["deploy"] != nil {
		t.Error("deploy survived")
	}
	if get("d", "mem_limit") != "536870912" || get("d", "cpus") != "1.5" {
		t.Errorf("d: %v", doc.Services["d"])
	}
	bad := in
	bad.Limits = core.Limits{}
	if _, err := Render(context.Background(), bad); err == nil {
		t.Error("missing limits must be an error: nothing may run unlimited")
	}
}

func TestTemplateServicesDropAllCapabilities(t *testing.T) {
	dir := repo(t, singleCompose("    cap_add: [CHOWN]\n"))
	tpl := core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkNode}
	in := baseInput(t, dir, tpl)
	s := parse(t, renderOK(t, in)).Services["svc"]
	cd := s["cap_drop"].([]any)
	if len(cd) != 1 || cd[0] != "ALL" {
		t.Errorf("cap_drop %v", cd)
	}
	img := parse(t, renderOK(t, baseInput(t, dir, workerSvc("svc")))).Services["svc"]
	if img["cap_drop"] != nil {
		t.Errorf("image service got cap_drop %v", img["cap_drop"])
	}
}

func TestEnvOrder(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  web:\n    image: x\n    env_file: [a.env]\n    environment:\n      FROM_COMPOSE: compose\n      OVER_SHARED: compose\n      OVER_PERSVC: compose\n      PORT: 1\n      SHIPLET_ENV: nope\n",
		"a.env":       "FROM_FILE=file\nFROM_COMPOSE=file\nLOOKUP=${FROM_COMPOSE}\n",
	})
	in := baseInput(t, dir, webSvc("web"))
	in.Shared = map[string]string{"OVER_SHARED": "shared", "OVER_PERSVC": "shared", "ONLY_SHARED": "s"}
	in.PerSvc = map[string]map[string]string{"web": {"OVER_PERSVC": "persvc", "ONLY_PERSVC": "p"}}
	env := envOf(t, parse(t, renderOK(t, in)), "web-green")
	want := map[string]string{
		"FROM_FILE": "file", "FROM_COMPOSE": "compose", "OVER_SHARED": "shared", "OVER_PERSVC": "persvc",
		"ONLY_SHARED": "s", "ONLY_PERSVC": "p", "PORT": "8080", "SHIPLET_ENV": "prod",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	// Non-web services get no PORT.
	dir = repo(t, singleCompose(""))
	if _, ok := envOf(t, parse(t, renderOK(t, baseInput(t, dir, workerSvc("svc")))), "svc")["PORT"]; ok {
		t.Error("worker got PORT")
	}
}

func TestTrickyValues(t *testing.T) {
	values := map[string]string{
		"DOLLAR":    "pa$$word $HOME ${X} $(cmd)",
		"QUOTES":    `she said "hi" and 'bye'`,
		"NEWLINES":  "line1\nline2\r\nline3\n",
		"UNICODE":   "päss wörd 密码 🔑",
		"YAMLISH":   "- a\n  b: c # d\n---\n*alias &anchor !tag | > {x: y} [z]",
		"EMPTY":     "",
		"NUMERIC":   "0123",
		"BOOLISH":   "true",
		"NULLISH":   "null",
		"COLON":     "a: b",
		"BACKSLASH": `C:\path\n and \"quoted\"`,
		"TRAILING":  "ends with space ",
		"URL":       "postgres://u:p%40ss@host:5432/db?sslmode=disable&x=$y",
	}
	dir := repo(t, singleCompose("    environment:\n      FROM_FILE: 'a $$b'\n"))
	in := baseInput(t, dir, workerSvc("svc"))
	in.Shared = values
	out := renderOK(t, in)
	env := envOf(t, parse(t, out), "svc")
	// The file holds escaped dollars; docker compose turns $$ back into $.
	for k, v := range values {
		got := strings.ReplaceAll(env[k], "$$", "$")
		if got != v {
			t.Errorf("%s: got %q want %q", k, got, v)
		}
		if strings.Contains(v, "$") && !strings.Contains(env[k], "$$") {
			t.Errorf("%s: dollar not escaped in %q", k, env[k])
		}
	}
	if env["FROM_FILE"] != "a $$b" {
		t.Errorf("compose value: %q", env["FROM_FILE"])
	}
	// A lone $ must never reach the file.
	for _, line := range strings.Split(string(out.YAML), "\n") {
		stripped := strings.ReplaceAll(line, "$$", "")
		if strings.Contains(stripped, "$") {
			t.Errorf("unescaped dollar in %q", line)
		}
	}
}

func TestMaskedYAML(t *testing.T) {
	in := realistic(t)
	in.Shared = map[string]string{"DB_PASSWORD": "hunter2-Pa$$", "TOKEN": "multi\nline \"tok\"", "UNI": "密码-secret"}
	in.PerSvc = map[string]map[string]string{"api": {"API_KEY": "key/with+chars=="}}
	out := renderOK(t, in)
	masked := string(out.MaskedYAML)
	for _, secret := range []string{"hunter2-Pa", "multi", "tok\"", "密码-secret", "key/with+chars=="} {
		if strings.Contains(masked, secret) {
			t.Errorf("masked YAML contains %q", secret)
		}
		if strings.Contains(string(out.YAML), secret) == false && secret != "tok\"" && secret != "multi" {
			t.Errorf("real YAML lacks %q", secret)
		}
	}
	// Still readable YAML, and the database URL is masked inside the string.
	var d outDoc
	unmarshal(t, out.MaskedYAML, &d)
	if got := envOf(t, d, "api-green")["DATABASE_URL"]; got != "postgres://app:"+maskText+"@db:5432/app" {
		t.Errorf("DATABASE_URL = %q", got)
	}
	if len(d.Services) != len(parse(t, out).Services) {
		t.Error("masked file lost services")
	}
	// Everything that is not a secret is unchanged.
	if envOf(t, d, "web-green")["NODE_ENV"] != "production" {
		t.Error("non-secret value changed")
	}
}

func TestMaskedYAMLInEveryPlace(t *testing.T) {
	// The value appears in a label, a command and a build arg too.
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  svc:\n    image: x\n    command: ['run', '--token=${TOK}']\n    labels:\n      note: 'uses ${TOK} here'\n",
	})
	in := baseInput(t, dir, workerSvc("svc"))
	in.Shared = map[string]string{"TOK": "s3cretvalue"}
	out := renderOK(t, in)
	if strings.Contains(string(out.MaskedYAML), "s3cretvalue") {
		t.Errorf("masked YAML leaks:\n%s", out.MaskedYAML)
	}
	if strings.Count(string(out.YAML), "s3cretvalue") < 3 {
		t.Errorf("real YAML should hold the value in env, command and label:\n%s", out.YAML)
	}
}

func TestDeterministic(t *testing.T) {
	in := realistic(t)
	a := renderOK(t, in)
	for i := 0; i < 5; i++ {
		b := renderOK(t, in)
		if !bytes.Equal(a.YAML, b.YAML) || !bytes.Equal(a.MaskedYAML, b.MaskedYAML) {
			t.Fatal("output differs between runs")
		}
		if !reflect.DeepEqual(a, b) {
			t.Fatal("metadata differs between runs")
		}
	}
	// Different deployments must not change the file: no commit or deploy id.
	in.Project.ID, in.Environment.ID = 99, 7
	c := renderOK(t, in)
	if !bytes.Equal(a.YAML, c.YAML) {
		t.Error("ids leak into the YAML")
	}
}

func TestGeneratedMode(t *testing.T) {
	svcs := []core.Service{
		{Name: "site", Type: core.ServiceWeb, Framework: core.FrameworkNext, Port: 3000},
		{Name: "api", Type: core.ServiceWeb, Framework: core.FrameworkFastAPI, Port: 8000},
		{Name: "crawler", Type: core.ServiceWorker, Framework: core.FrameworkPython},
		{Name: "report", Type: core.ServiceJob, Framework: core.FrameworkDocker},
	}
	in := baseInput(t, "", svcs...)
	in.Project.ComposeFile = ""
	in.CheckoutDir = ""
	in.Shared = map[string]string{"A": "1"}
	in.PerSvc = map[string]map[string]string{"api": {"B": "2"}}
	out := renderOK(t, in)
	d := parse(t, out)
	for _, n := range []string{"site-green", "site-blue", "api-green", "api-blue", "crawler", "report"} {
		if d.Services[n] == nil {
			t.Fatalf("missing %s in %v", n, keys(d.Services))
		}
	}
	if envOf(t, d, "api-green")["B"] != "2" || envOf(t, d, "api-green")["A"] != "1" || envOf(t, d, "site-blue")["B"] != "" {
		t.Error("env wrong")
	}
	if cd := d.Services["site-green"]["cap_drop"].([]any); cd[0] != "ALL" {
		t.Error("template service keeps capabilities")
	}
	if d.Services["report"]["cap_drop"] != nil {
		t.Error("dockerfile service should not drop capabilities")
	}
	if d.Services["site-green"]["image"] != "shiplet/myapp/prod/site:abc" {
		t.Errorf("image %v", d.Services["site-green"]["image"])
	}
	for _, s := range out.Services {
		if s.Build != nil {
			t.Errorf("%s has Build in generated mode", s.Name)
		}
	}
	// A missing image is an error.
	in.Images = map[string]string{}
	if _, err := Render(context.Background(), in); err == nil {
		t.Error("missing image must fail")
	}
}

func TestMissingImageForBuiltService(t *testing.T) {
	in := realistic(t)
	delete(in.Images, "worker")
	err := renderErr(t, in)
	if !strings.Contains(err.Error(), "worker") {
		t.Errorf("got %v", err)
	}
}

func TestPublishedPortsAreRemoved(t *testing.T) {
	dir := repo(t, singleCompose("    ports: ['0.0.0.0:80:80', '5432:5432', '127.0.0.1:9000:9000/udp']\n    expose: ['80']\n"))
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	s := parse(t, out).Services["svc"]
	if s["ports"] != nil {
		t.Errorf("ports %v", s["ports"])
	}
	// A web service has exactly one published port, on loopback.
	out = renderOK(t, baseInput(t, dir, webSvc("svc")))
	ports := parse(t, out).Services["svc-green"]["ports"].([]any)
	if len(ports) != 1 || ports[0].(map[string]any)["host_ip"] != "127.0.0.1" {
		t.Errorf("ports %v", ports)
	}
}

func TestReservedLabelsAreReplaced(t *testing.T) {
	dir := repo(t, singleCompose("    labels:\n      shiplet.project: other\n      com.docker.compose.project: hijack\n      keep: me\n"))
	s := parse(t, renderOK(t, baseInput(t, dir, workerSvc("svc")))).Services["svc"]
	l := s["labels"].(map[string]any)
	if l["shiplet.project"] != "myapp" || l["keep"] != "me" || l["com.docker.compose.project"] != nil {
		t.Errorf("labels %v", l)
	}
}

func TestSecretsAndConfigs(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  svc:\n    image: x\n    secrets: [tok]\n    configs: [cfg, fromvar]\nsecrets:\n  tok:\n    file: ./tok.txt\nconfigs:\n  cfg:\n    content: hello $$world\n  fromvar:\n    environment: MYSECRET\n",
		"tok.txt":     "token-file\n",
	})
	in := baseInput(t, dir, workerSvc("svc"))
	in.Shared = map[string]string{"MYSECRET": "from-shared"}
	out := renderOK(t, in)
	d := parse(t, out)
	tok := d.Secrets["tok"].(map[string]any)
	if f := fmt.Sprint(tok["file"]); !strings.HasPrefix(f, in.BindsDir) || !strings.HasSuffix(f, "/tok.txt") {
		t.Errorf("secret file %q", f)
	}
	if d.Configs["fromvar"].(map[string]any)["content"] != "from-shared" {
		t.Errorf("config %v", d.Configs["fromvar"])
	}
	if strings.Contains(string(out.MaskedYAML), "from-shared") {
		t.Error("config content not masked")
	}
	if d.Configs["cfg"].(map[string]any)["content"] != "hello $$world" {
		t.Errorf("config %v", d.Configs["cfg"])
	}
	// A secret from a variable cannot be expressed; a config from an unset one is an error, never the host's.
	t.Setenv("MYSECRET", "host-value")
	in.Shared = nil
	err := renderErr(t, in)
	if strings.Contains(err.Error(), "host-value") {
		t.Error("host value leaked")
	}
}

func TestExtensionsAndUnknownTopLevelAreDropped(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "x-anchor: &a\n  image: nginx\nservices:\n  svc:\n    <<: *a\n    x-custom: {a: b}\n"})
	out := renderOK(t, baseInput(t, dir, workerSvc("svc")))
	if strings.Contains(string(out.YAML), "x-custom") || strings.Contains(string(out.YAML), "x-anchor") {
		t.Errorf("extensions kept:\n%s", out.YAML)
	}
}

func TestBuildOptions(t *testing.T) {
	built := core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkDocker}
	files := func(build string) map[string]string {
		return map[string]string{"compose.yml": "services:\n  svc:\n    build:\n" + build, "Dockerfile": "FROM x\n", "app/Dockerfile.prod": "FROM y\n"}
	}
	t.Run("blocked", func(t *testing.T) {
		for name, tc := range map[string]struct{ body, opt string }{
			"network host": {"      context: .\n      network: host\n", "build.network"},
			"privileged":   {"      context: .\n      privileged: true\n", "build.privileged"},
			"entitlements": {"      context: .\n      entitlements: [security.insecure]\n", "build.entitlements"},
			"ssh":          {"      context: .\n      ssh: [default]\n", "build.ssh"},
			"secrets":      {"      context: .\n      secrets: [tok]\n", "build.secrets"},
			"tags":         {"      context: .\n      tags: ['evil/image:latest']\n", "build.tags"},
			"inline":       {"      dockerfile_inline: |\n        FROM x\n", "build.dockerfile_inline"},
			"remote":       {"      context: https://github.com/a/b.git\n", "build.context"},
			"additional":   {"      context: .\n      additional_contexts:\n        x: docker-image://alpine\n", "build.additional_contexts"},
		} {
			f := files(tc.body)
			if name == "secrets" {
				f["compose.yml"] += "    secrets: []\nsecrets:\n  tok:\n    file: ./Dockerfile\n"
			}
			dir := repo(t, f)
			vs := blocked(t, baseInput(t, dir, built))
			if !hasViolation(vs, tc.opt) {
				t.Errorf("%s: want %s, got %+v", name, tc.opt, vs)
			}
		}
	})
	t.Run("passed on", func(t *testing.T) {
		dir := repo(t, files("      context: ./app\n      dockerfile: Dockerfile.prod\n      target: prod\n      args:\n        A: '1'\n        B: ${FROMSHARED}\n        C:\n      cache_from: [x]\n      platforms: [linux/arm64]\n      labels: [a=b]\n"))
		in := baseInput(t, dir, built)
		in.Shared = map[string]string{"FROMSHARED": "yes"}
		out := renderOK(t, in)
		b := out.Services[0].Build
		if b == nil || b.Target != "prod" || b.Args["A"] != "1" || b.Args["B"] != "yes" {
			t.Fatalf("build %+v", b)
		}
		if _, ok := b.Args["C"]; ok {
			t.Error("arg without value kept")
		}
		if !strings.HasSuffix(b.Context, "/app") || !strings.HasSuffix(b.Dockerfile, "/app/Dockerfile.prod") {
			t.Errorf("paths %+v", b)
		}
		for _, w := range []string{"cache_from", "platforms", "labels"} {
			if !hasWarning(out, "build."+w) {
				t.Errorf("no warning for %s: %v", w, out.Warnings)
			}
		}
		if strings.Contains(string(out.YAML), "build:") {
			t.Error("build section survived")
		}
		if parse(t, out).Services["svc"]["pull_policy"] != "never" {
			t.Error("built service must have pull_policy never")
		}
	})
	t.Run("service fields win without a build section", func(t *testing.T) {
		dir := repo(t, singleCompose(""))
		in := baseInput(t, dir, core.Service{Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkDocker, Context: ".", Dockerfile: "Dockerfile"})
		out := renderOK(t, in)
		if out.Services[0].Build != nil {
			t.Error("Build should be nil when the Compose service has none")
		}
		if parse(t, out).Services["svc"]["image"] != in.Images["svc"] {
			t.Error("image should come from Images")
		}
	})
}

func TestBindCopiesAndDataDirs(t *testing.T) {
	dir := repo(t, map[string]string{
		"compose.yml": "services:\n  svc:\n    image: x\n    volumes:\n      - ./conf:/etc/conf\n      - ./conf:/etc/conf2:ro\n      - ./file.txt:/f.txt:ro\n      - ./state/db:/var/db\n",
		"conf/a.txt":  "a",
		"file.txt":    "f",
	})
	in := baseInput(t, dir, workerSvc("svc"))
	out := renderOK(t, in)
	if len(out.Binds) != 2 {
		t.Fatalf("binds %+v", out.Binds)
	}
	for _, b := range out.Binds {
		if !strings.HasPrefix(b.Dst, in.BindsDir+"/") || !strings.HasPrefix(b.Src, dir) {
			t.Errorf("bind %+v", b)
		}
	}
	if len(out.DataDirs) != 1 || out.DataDirs[0] != filepath.Join(in.DataDir, "state", "db") {
		t.Errorf("data dirs %v", out.DataDirs)
	}
	// Content change gives a new path; same content the same path.
	again := renderOK(t, in)
	if fmt.Sprint(again.Binds) != fmt.Sprint(out.Binds) {
		t.Error("same content, different path")
	}
	must(t, os.WriteFile(filepath.Join(dir, "conf", "a.txt"), []byte("changed"), 0o644))
	changed := renderOK(t, in)
	if fmt.Sprint(changed.Binds) == fmt.Sprint(out.Binds) {
		t.Error("changed content kept the path")
	}
	// Nothing was written by Render.
	if _, err := os.Stat(in.BindsDir); err == nil {
		t.Error("Render created BindsDir")
	}
	if _, err := os.Stat(in.DataDir); err == nil {
		t.Error("Render created DataDir")
	}
}

func TestStartCommandOverridesTheImage(t *testing.T) {
	root := repo(t, singleCompose("    command: [\"old\"]\n    annotations: {org.systemd.property.X: y}\n"))
	svc := core.Service{ID: 1, Name: "svc", Type: core.ServiceWorker, Framework: core.FrameworkImage, StartCommand: `echo "$HOME" && run`}
	out := renderOK(t, baseInput(t, root, svc))
	yml := string(out.YAML)
	for _, want := range []string{"entrypoint:", "- sh", "- -c", `echo "$$HOME" && run`} {
		if !strings.Contains(yml, want) {
			t.Errorf("missing %q in\n%s", want, yml)
		}
	}
	for _, bad := range []string{"old", "annotations"} {
		if strings.Contains(yml, bad) {
			t.Errorf("%q survived in\n%s", bad, yml)
		}
	}
}
