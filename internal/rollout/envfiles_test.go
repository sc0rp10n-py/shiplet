package rollout

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/dotenv"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
	"github.com/sc0rp10n-py/shiplet/internal/secrets"
	"github.com/sc0rp10n-py/shiplet/internal/source"
)

func envSrc(path, dir, kind string, pairs ...string) scan.EnvSource {
	s := scan.EnvSource{EnvFile: core.EnvFile{Path: path, Dir: dir, Kind: kind}}
	for i := 0; i+1 < len(pairs); i += 2 {
		s.Pairs = append(s.Pairs, dotenv.Pair{Key: pairs[i], Value: pairs[i+1]})
	}
	return s
}

func TestEnvFileDrift(t *testing.T) {
	services := []core.Service{{Name: "web", Root: "apps/web"}, {Name: "api", Root: "apps/api"}, {Name: "site", Root: "."}}
	vals := values{
		shared: map[string]string{"DATABASE_URL": "", "LOG_LEVEL": "info", "MOVED": "x"},
		perSvc: map[string]map[string]string{"web": {"NEXT_PUBLIC_URL": "https://x"}, "api": {"MOVED": "y"}},
	}
	srcs := []scan.EnvSource{
		envSrc(".env", ".", core.EnvFileProd, "DATABASE_URL", "postgres://secret-pw@db/app", "LOG_LEVEL", "debug", "NEW_ONE", "", "MOVED", "z"),
		envSrc(".env.local", ".", core.EnvFileProd, "NEW_TWO", "v"),
		envSrc("apps/web/.env.production", "apps/web", core.EnvFileProd, "NEXT_PUBLIC_URL", "https://other", "WEB_ONLY", "1"),
		envSrc(".env.development", ".", core.EnvFileDev, "DEV_ONLY", "1"),
		envSrc(".env.example", ".", core.EnvFileExample, "EXAMPLE_ONLY", ""),
		envSrc("tools/.env", "tools", core.EnvFileProd, "NO_SERVICE", "1"),
	}
	got := strings.Join(envFileDrift(srcs, core.EnvProd, services, vals), "\n")
	for _, want := range []string{
		"differ from the values in Shiplet. Nothing was changed.",
		".env: 1 name with no value in Shiplet: NEW_ONE",
		".env: 1 name empty in Shiplet but filled in the file: DATABASE_URL",
		".env.local: 1 name with no value in Shiplet: NEW_TWO",
		"apps/web/.env.production: 1 name with no value in Shiplet: WEB_ONLY",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{
		"LOG_LEVEL",                              // set, and a different value is normal
		"NEXT_PUBLIC_URL",                        // set for that service
		"MOVED",                                  // kept for a service
		"DEV_ONLY", "EXAMPLE_ONLY", "NO_SERVICE", // not prod files, or no service there
		"secret-pw", // a value never reaches the log
	} {
		if strings.Contains(got, not) {
			t.Errorf("%q should not be reported:\n%s", not, got)
		}
	}

	dev := strings.Join(envFileDrift(srcs, core.EnvDev, services, vals), "\n")
	if !strings.Contains(dev, ".env.development: 1 name with no value in Shiplet: DEV_ONLY") || strings.Contains(dev, "NEW_ONE") {
		t.Errorf("dev report:\n%s", dev)
	}
}

func TestEnvFileDriftIsSilentWhenNothingDiffers(t *testing.T) {
	vals := values{shared: map[string]string{"A": "1"}}
	srcs := []scan.EnvSource{envSrc(".env", ".", core.EnvFileProd, "A", "2")}
	if got := envFileDrift(srcs, core.EnvProd, nil, vals); len(got) != 0 {
		t.Errorf("report: %v", got)
	}
}

func TestEnvFileDriftCapsTheList(t *testing.T) {
	var pairs []string
	for _, k := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L"} {
		pairs = append(pairs, k, "v")
	}
	got := strings.Join(envFileDrift([]scan.EnvSource{envSrc(".env", ".", core.EnvFileProd, pairs...)}, core.EnvProd, nil, values{}), "\n")
	if !strings.Contains(got, "12 names with no value in Shiplet: A, B, C, D, E, F, G, H, I, J and 2 more") {
		t.Errorf("report:\n%s", got)
	}
}

// The deploy writes the report to its log, for a push only.
func TestReportEnvFilesWritesToTheLog(t *testing.T) {
	run := func(t *testing.T, mod func(f configFixture)) string {
		f := newConfigRun(t, "")
		if err := os.WriteFile(filepath.Join(f.r.checkout, ".env"), []byte("DATABASE_URL=postgres://pw@db/app\nNEW_ONE=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		f.r.log = &log
		f.r.dep = core.Deployment{Trigger: core.TriggerPush}
		f.r.values = values{shared: map[string]string{"DATABASE_URL": ""}, perSvc: map[string]map[string]string{}}
		if mod != nil {
			mod(f)
		}
		if err := f.r.reportEnvFiles(context.Background()); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}

	got := run(t, nil)
	for _, want := range []string{"NEW_ONE", "DATABASE_URL", "Nothing was changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "postgres://") {
		t.Error("a value reached the log")
	}
	for name, mod := range map[string]func(f configFixture){
		"redeploy after a settings change": func(f configFixture) { f.r.dep.Trigger = core.TriggerConfig },
		"rollback":                         func(f configFixture) { f.r.dep.RollbackOf = 7 },
		"compose project":                  func(f configFixture) { f.r.project.ComposeFile = "compose.yaml" },
	} {
		if out := run(t, mod); out != "" {
			t.Errorf("%s: wrote %q", name, out)
		}
	}
}

// ---------------------------------------------------------------- sync

func entry(file, scope, value string) envEntry {
	return envEntry{file: file, scope: scope, value: value}
}

func TestEnvChanges(t *testing.T) {
	before := map[[2]string]envEntry{
		{"", "SAME"}:    entry(".env", "", "1"),
		{"", "EDITED"}:  entry(".env", "", "old"),
		{"", "BLANKED"}: entry(".env", "", "was-set"),
		{"", "HELD"}:    entry(".env", "", "a"),
	}
	after := map[[2]string]envEntry{
		{"", "SAME"}:           entry(".env", "", "1"),
		{"", "EDITED"}:         entry(".env", "", "new"),
		{"", "ADDED"}:          entry(".env", "", "fresh"),
		{"", "BLANKED"}:        entry(".env", "", "  "),
		{"", "HELD"}:           entry(".env", "", "b"),
		{"web", "WEB_ADDED"}:   entry("apps/web/.env", "web", "w"),
		{"", "bad key"}:        entry(".env", "", "x"),
		{"", "WITH_NUL"}:       entry(".env", "", "a\x00b"),
		{"", "ALREADY_STORED"}: entry(".env", "", "same-as-stored"),
	}
	stored := values{
		shared: map[string]string{"HELD": "b", "ALREADY_STORED": "same-as-stored"},
		perSvc: map[string]map[string]string{},
	}
	got := map[string]string{}
	for _, c := range envChanges(before, after, stored) {
		tag := "changed"
		if c.isNew {
			tag = "new"
		}
		got[c.key] = tag
	}
	want := map[string]string{"EDITED": "changed", "ADDED": "new", "WEB_ADDED": "new"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}
}

func TestEnvChangeLinesNamesOnly(t *testing.T) {
	lines := strings.Join(envChangeLines([]envChange{
		{file: ".env", key: "DATABASE_URL", value: "postgres://secret@db/app"},
		{file: ".env", key: "NEW_ONE", value: "v", isNew: true},
	}), "\n")
	if lines != "  .env: DATABASE_URL (changed), NEW_ONE (new)" {
		t.Errorf("lines = %q", lines)
	}
}

// syncRig is a run over a real git repository and store, to follow a push.
type syncRig struct {
	r    *run
	repo string
	log  *bytes.Buffer
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Ada", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeIn(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newSyncRig(t *testing.T) *syncRig {
	t.Helper()
	f := newConfigRun(t, "")
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "private.key"), filepath.Join(dir, "public.key")
	if err := secrets.GenerateKeys(priv, pub); err != nil {
		t.Fatal(err)
	}
	opener, err := secrets.LoadOpener(priv)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	log := &bytes.Buffer{}
	f.r.Engine.Secrets = opener
	f.r.Engine.Git = &source.Git{Dir: t.TempDir()}
	f.r.remote = source.Remote{Key: "1", URL: repo, Local: true}
	f.r.log = log
	return &syncRig{r: f.r, repo: repo, log: log}
}

// push commits the files and runs the deploy step that follows a push.
func (g *syncRig) push(t *testing.T, files map[string]string) {
	t.Helper()
	for name, body := range files {
		writeIn(t, g.repo, name, body)
	}
	gitIn(t, g.repo, "add", "-A")
	gitIn(t, g.repo, "commit", "-qm", "c")
	ctx := context.Background()
	c, err := g.r.Git.Fetch(ctx, g.r.remote, "main")
	if err != nil {
		t.Fatal(err)
	}
	g.r.checkout = filepath.Join(t.TempDir(), "checkout")
	if err := g.r.Git.Checkout(ctx, g.r.remote, c.SHA, g.r.checkout); err != nil {
		t.Fatal(err)
	}
	g.r.dep = core.Deployment{ID: g.r.dep.ID + 1, Trigger: core.TriggerPush, CommitSHA: c.SHA}
	env, err := g.r.Store.GetEnvironment(ctx, g.r.env.ID)
	if err != nil {
		t.Fatal(err)
	}
	g.r.env = env
	if g.r.values, err = g.r.loadValues(ctx, g.r.project.ID, g.r.env.Name, g.r.services); err != nil {
		t.Fatal(err)
	}
	g.log.Reset()
	if err := g.r.syncEnvFiles(ctx); err != nil {
		t.Fatal(err)
	}
}

// set stores a value the way the dashboard does.
func (g *syncRig) set(t *testing.T, key, value string, buildTime bool) {
	t.Helper()
	sealed, err := g.r.Secrets.Seal([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.Store.UpsertEnvVars(context.Background(), []core.EnvVar{{ProjectID: g.r.project.ID, Env: g.r.env.Name, Key: key, Ciphertext: sealed, BuildTime: buildTime}}); err != nil {
		t.Fatal(err)
	}
}

func (g *syncRig) stored(t *testing.T) map[string]string {
	t.Helper()
	vals, err := g.r.loadValues(context.Background(), g.r.project.ID, g.r.env.Name, g.r.services)
	if err != nil {
		t.Fatal(err)
	}
	return vals.shared
}

func TestPushPicksUpChangedEnvFiles(t *testing.T) {
	g := newSyncRig(t)
	ctx := context.Background()

	// First deploy: nothing to compare with, so the files change nothing.
	g.push(t, map[string]string{".env": "DATABASE_URL=postgres://old@host.docker.internal/app\nKEEP=1\nNEXT_PUBLIC_API=https://a\n"})
	if len(g.stored(t)) != 0 || g.log.Len() != 0 {
		t.Fatalf("first deploy changed %v, logged %q", g.stored(t), g.log)
	}
	if env, _ := g.r.Store.GetEnvironment(ctx, g.r.env.ID); env.EnvSyncSHA != g.r.dep.CommitSHA {
		t.Errorf("sync commit = %q, want %q", env.EnvSyncSHA, g.r.dep.CommitSHA)
	}

	// Someone sets values in the dashboard, then a push edits one file line,
	// adds a name, blanks one and removes one.
	g.set(t, "DATABASE_URL", "postgres://typed-in-dashboard@db/app", false)
	g.set(t, "KEEP", "dashboard-keep", false)
	g.set(t, "GONE", "dashboard-gone", false)
	g.push(t, map[string]string{".env": "DATABASE_URL=postgres://new-secret@host.docker.internal/app\nKEEP=\nADDED=fresh\nNEXT_PUBLIC_NEW=https://n\n"})

	got := g.stored(t)
	want := map[string]string{
		"DATABASE_URL":    "postgres://new-secret@host.docker.internal/app", // the file changed it
		"KEEP":            "dashboard-keep",                                 // a blank never replaces
		"GONE":            "dashboard-gone",                                 // removal from the file deletes nothing
		"ADDED":           "fresh",
		"NEXT_PUBLIC_NEW": "https://n",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored = %v\nwant     %v", got, want)
	}
	for _, line := range []string{"DATABASE_URL (changed)", "ADDED (new)"} {
		if !strings.Contains(g.log.String(), line) {
			t.Errorf("log lacks %q:\n%s", line, g.log)
		}
	}
	if strings.Contains(g.log.String(), "new-secret") || strings.Contains(g.log.String(), "fresh") {
		t.Errorf("a value reached the log:\n%s", g.log)
	}
	// The run itself sees the new values.
	if g.r.values.shared["ADDED"] != "fresh" {
		t.Error("the run kept the old values")
	}
	// New public names build at build time, an existing setting is kept.
	vars, _ := g.r.Store.ListEnvVars(ctx, g.r.project.ID, g.r.env.Name)
	for _, v := range vars {
		if v.Key == "NEXT_PUBLIC_NEW" && !v.BuildTime {
			t.Error("NEXT_PUBLIC_NEW should be available at build")
		}
		if v.Key == "DATABASE_URL" && v.BuildTime {
			t.Error("DATABASE_URL gained a build-time flag")
		}
	}

	// A push that changes no env file leaves a dashboard edit alone.
	g.set(t, "DATABASE_URL", "postgres://edited-again@db/app", false)
	g.push(t, map[string]string{"README.md": "hi"})
	if g.stored(t)["DATABASE_URL"] != "postgres://edited-again@db/app" || g.log.Len() != 0 {
		t.Errorf("a push without env changes touched values: %v %q", g.stored(t), g.log)
	}
}

func TestPushSkipsEnvSyncForRollbacksAndSettingsRedeploys(t *testing.T) {
	for name, mod := range map[string]func(r *run){
		"rollback":                         func(r *run) { r.dep.RollbackOf = 3 },
		"redeploy after a settings change": func(r *run) { r.dep.Trigger = core.TriggerConfig },
		"compose project":                  func(r *run) { r.project.ComposeFile = "compose.yml" },
	} {
		t.Run(name, func(t *testing.T) {
			g := newSyncRig(t)
			g.push(t, map[string]string{".env": "A=1\n"})
			writeIn(t, g.repo, ".env", "A=2\n")
			gitIn(t, g.repo, "commit", "-qam", "c2")
			c, _ := g.r.Git.Fetch(context.Background(), g.r.remote, "main")
			g.r.checkout = filepath.Join(t.TempDir(), "co")
			if err := g.r.Git.Checkout(context.Background(), g.r.remote, c.SHA, g.r.checkout); err != nil {
				t.Fatal(err)
			}
			g.r.dep = core.Deployment{ID: 99, Trigger: core.TriggerPush, CommitSHA: c.SHA}
			mod(g.r)
			if err := g.r.syncEnvFiles(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(g.stored(t)) != 0 {
				t.Errorf("values were changed: %v", g.stored(t))
			}
		})
	}
}

func TestFillEmptyChanges(t *testing.T) {
	now := map[[2]string]envEntry{
		{"", "EMPTY_FILLED"}:   entry(".env.production", "", "real"),
		{"", "EMPTY_BLANK"}:    entry(".env.production", "", ""),
		{"", "SET"}:            entry(".env.production", "", "from-file"),
		{"", "NOT_STORED"}:     entry(".env.production", "", "v"),
		{"", "WHITESPACE"}:     entry(".env.production", "", "x"),
		{"web", "SERVICE_KEY"}: entry("apps/web/.env", "web", "w"),
	}
	stored := values{
		shared: map[string]string{"EMPTY_FILLED": "", "EMPTY_BLANK": "", "SET": "dashboard", "WHITESPACE": "  "},
		perSvc: map[string]map[string]string{"web": {"SERVICE_KEY": ""}},
	}
	var got []string
	for _, c := range fillEmptyChanges(now, stored) {
		if !c.wasEmpty {
			t.Errorf("%s is not marked as filled", c.key)
		}
		got = append(got, c.key)
	}
	sort.Strings(got)
	if want := []string{"EMPTY_FILLED", "SERVICE_KEY", "WHITESPACE"}; !reflect.DeepEqual(got, want) {
		t.Errorf("filled %v, want %v", got, want)
	}
}

func TestMergeEnvChangesPrefersTheDiff(t *testing.T) {
	diff := []envChange{{file: ".env", key: "A", value: "from-diff"}}
	fill := []envChange{{file: ".env", key: "A", value: "from-fill", wasEmpty: true}, {file: ".env", key: "B", value: "b", wasEmpty: true}}
	got := mergeEnvChanges(diff, fill)
	if len(got) != 2 || got[0].value != "from-diff" || got[1].key != "B" {
		t.Errorf("merged %+v", got)
	}
}

// A blank Shiplet holds gets the file's value even when the push did not touch
// any env file, which is how a project imported from a template catches up.
func TestPushFillsEmptyValuesFromUnchangedFiles(t *testing.T) {
	g := newSyncRig(t)
	g.set(t, "ENCRYPTION_KEY", "", false)
	g.set(t, "SMTP_PASS", "", false)
	g.set(t, "DATABASE_URL", "postgres://dashboard@db/app", false)
	g.push(t, map[string]string{".env": "ENCRYPTION_KEY=key-from-file\nSMTP_PASS=\nDATABASE_URL=postgres://template@db/app\nNEVER_STORED=x\n"})

	got := g.stored(t)
	want := map[string]string{
		"ENCRYPTION_KEY": "key-from-file",               // empty in Shiplet, filled in the file
		"SMTP_PASS":      "",                            // blank in both
		"DATABASE_URL":   "postgres://dashboard@db/app", // a working value is never replaced
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored = %v\nwant     %v", got, want)
	}
	if !strings.Contains(g.log.String(), "ENCRYPTION_KEY (was empty)") {
		t.Errorf("log:\n%s", g.log)
	}
	if strings.Contains(g.log.String(), "key-from-file") {
		t.Error("a value reached the log")
	}

	// Pushing again changes nothing and says nothing.
	g.push(t, map[string]string{"README.md": "hi"})
	if g.log.Len() != 0 {
		t.Errorf("second push logged %q", g.log)
	}
}

// ---------------------------------------------------------------- health

func TestAnswerSummary(t *testing.T) {
	cases := map[string]string{
		"{\"status\":\"degraded\",\"db\":false}\n": `{"status":"degraded","db":false}`,
		"a\x00b\x1b[31m  c\n\n d":                  "ab[31m c d",
		"":                                         "",
	}
	for in, want := range cases {
		if got := answerSummary([]byte(in)); got != want {
			t.Errorf("answerSummary(%q) = %q, want %q", in, got, want)
		}
	}
	long := answerSummary([]byte(strings.Repeat("é", 400)))
	if !strings.HasSuffix(long, "...") || len(long) > 310 || !utf8.ValidString(long) {
		t.Errorf("long answer: %d bytes, valid=%v", len(long), utf8.ValidString(long))
	}
}

// When the health check never passes, the log says what the app answered.
func TestWaitHTTPLogsTheLastAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"degraded","db":false}`))
	}))
	defer srv.Close()
	f := newConfigRun(t, "")
	r := f.r
	r.stack = &stack{docker: Docker{}, name: "t", dir: t.TempDir()}
	var log bytes.Buffer
	r.log = &log
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	err := r.waitHTTP(ctx, core.RenderedService{Name: "web", Compose: "web-blue", HostPort: srv.Listener.Addr().(*net.TCPAddr).Port})
	if err == nil || !strings.Contains(err.Error(), "status 503") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(log.String(), `The last answer of web/ was: {"status":"degraded","db":false}`) {
		t.Errorf("log:\n%s", log.String())
	}
}
