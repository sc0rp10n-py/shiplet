package github

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

const hookSecret = "hook-secret"

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

type counter struct{ over, hits int }

func (c *counter) Over(*http.Request) bool { return c.hits >= 3 }
func (c *counter) Hit(*http.Request)       { c.hits++ }

type hookEnv struct {
	*env
	h     *Webhook
	woken int
	seq   int
}

func newHookEnv(t *testing.T) *hookEnv {
	e := newEnv(t)
	e.seedApp()
	he := &hookEnv{env: e}
	he.h = &Webhook{Store: e.st, Queue: e.q, Wake: func() { he.woken++ }, Log: quiet}
	return he
}

func pushBody(repoID int64, ref, after string, deleted bool) []byte {
	b, _ := json.Marshal(map[string]any{
		"ref": ref, "after": after, "deleted": deleted,
		"repository":  map[string]any{"id": repoID, "full_name": "me/x"},
		"head_commit": map[string]any{"message": "Fix the bug\n\nlong text", "author": map[string]string{"name": "Ada"}},
	})
	return b
}

// send posts a signed event and returns the status.
func (he *hookEnv) send(event, delivery string, body []byte) int {
	return he.sendWith(event, delivery, body, sign(hookSecret, body))
}

func (he *hookEnv) sendWith(event, delivery string, body []byte, sig string) int {
	r := httptest.NewRequest("POST", "/hooks/github", bytes.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	if delivery != "" {
		r.Header.Set("X-GitHub-Delivery", delivery)
	}
	if sig != "" {
		r.Header.Set("X-Hub-Signature-256", sig)
	}
	w := httptest.NewRecorder()
	he.h.ServeHTTP(w, r)
	return w.Code
}

func (he *hookEnv) push(repoID int64, ref, after string) int {
	he.seq++
	return he.send("push", fmt.Sprintf("d-%d", he.seq), pushBody(repoID, ref, after, false))
}

func (he *hookEnv) count(p core.Project, n core.EnvName) int {
	return len(he.deployments(he.envOf(p, n).ID))
}

func TestWebhookPushDeploys(t *testing.T) {
	he := newHookEnv(t)
	p := he.project("shop", 501, core.BuildServer)
	prod := he.envOf(p, core.EnvProd)
	if code := he.push(501, "refs/heads/main", sha(1)); code != 202 {
		t.Fatalf("status %d", code)
	}
	list := he.deployments(prod.ID)
	if len(list) != 1 {
		t.Fatalf("%d deployments", len(list))
	}
	d := list[0]
	if d.CommitSHA != sha(1) || d.CommitMessage != "Fix the bug" || d.CommitAuthor != "Ada" || d.Trigger != core.TriggerPush || d.Status != core.DeployQueued {
		t.Errorf("deployment = %+v", d)
	}
	tasks := he.tasks()
	if len(tasks) != 1 || tasks[0].Kind != core.TaskDeploy || tasks[0].Lock != "env:"+fmtInt(prod.ID) ||
		tasks[0].Payload != fmt.Sprintf(`{"deploymentId":%d}`, d.ID) {
		t.Errorf("tasks = %+v", tasks)
	}
	if he.woken != 1 {
		t.Errorf("woken %d times", he.woken)
	}
	// A newer push replaces the queued one.
	he.push(501, "refs/heads/main", sha(2))
	list = he.deployments(prod.ID)
	if len(list) != 2 || list[0].Status != core.DeployQueued || list[1].Status != core.DeploySuperseded {
		t.Errorf("after second push: %+v", list)
	}
}

func TestWebhookRouting(t *testing.T) {
	he := newHookEnv(t)
	a := he.project("a", 501, core.BuildServer)
	b := he.project("b", 501, core.BuildServer) // same repo
	devOn := he.project("dev-on", 501, core.BuildServer)
	he.enableDev(devOn)
	actions := he.project("actions", 501, core.BuildActions)
	other := he.project("other", 777, core.BuildServer)

	// Branch main: every server project of repo 501, prod only.
	he.push(501, "refs/heads/main", sha(1))
	for _, p := range []core.Project{a, b, devOn} {
		if he.count(p, core.EnvProd) != 1 || he.count(p, core.EnvDev) != 0 {
			t.Errorf("%s: prod %d dev %d", p.Slug, he.count(p, core.EnvProd), he.count(p, core.EnvDev))
		}
	}
	if he.count(actions, core.EnvProd) != 0 {
		t.Error("a push deployed an Actions project")
	}
	if he.count(other, core.EnvProd) != 0 {
		t.Error("a push to repo 501 deployed repo 777")
	}

	// Branch dev: only the project whose dev environment is enabled.
	he.push(501, "refs/heads/dev", sha(2))
	if he.count(devOn, core.EnvDev) != 1 || he.count(a, core.EnvDev) != 0 || he.count(devOn, core.EnvProd) != 1 {
		t.Errorf("dev routing wrong")
	}

	// Things that must never deploy.
	total := func() int {
		n := 0
		for _, p := range []core.Project{a, b, devOn, actions, other} {
			n += he.count(p, core.EnvProd) + he.count(p, core.EnvDev)
		}
		return n
	}
	before := total()
	for name, body := range map[string][]byte{
		"other branch":    pushBody(501, "refs/heads/feature", sha(3), false),
		"tag":             pushBody(501, "refs/tags/main", sha(3), false),
		"tag v1":          pushBody(501, "refs/tags/v1", sha(3), false),
		"branch deletion": pushBody(501, "refs/heads/main", strings.Repeat("0", 40), true),
		"deleted flag":    pushBody(501, "refs/heads/main", sha(3), true),
		"zero commit":     pushBody(501, "refs/heads/main", strings.Repeat("0", 40), false),
		"not a sha":       pushBody(501, "refs/heads/main", "main", false),
		"unknown repo":    pushBody(999, "refs/heads/main", sha(3), false),
		"fork of repo":    pushBody(5010, "refs/heads/main", sha(3), false),
		"no repo":         []byte(`{"ref":"refs/heads/main","after":"` + sha(3) + `"}`),
		"not json":        []byte(`nope`),
	} {
		he.seq++
		if code := he.send("push", fmt.Sprintf("x-%d", he.seq), body); code != 202 {
			t.Errorf("%s: status %d", name, code)
		}
	}
	if total() != before {
		t.Errorf("%d deployments created by pushes that must be ignored", total()-before)
	}
	if len(he.tasks()) != before {
		t.Errorf("%d tasks, want %d", len(he.tasks()), before)
	}

	// Branch changed in the dashboard: the push follows the environment.
	prod := he.envOf(a, core.EnvProd)
	prod.Branch = "release"
	if err := he.st.UpdateEnvironment(context.Background(), prod); err != nil {
		t.Fatal(err)
	}
	he.push(501, "refs/heads/main", sha(4))
	he.push(501, "refs/heads/release", sha(5))
	if got := he.deployments(prod.ID); len(got) != 2 || got[0].CommitSHA != sha(5) {
		t.Errorf("a-prod deployments = %+v", got)
	}
}

func TestWebhookSignature(t *testing.T) {
	he := newHookEnv(t)
	p := he.project("shop", 501, core.BuildServer)
	lim := &counter{}
	he.h.BadSignature = lim
	body := pushBody(501, "refs/heads/main", sha(1), false)
	good := sign(hookSecret, body)

	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-3] ^= 1
	flipped := []byte(good)
	flipped[len(flipped)-1] ^= 1 // a different last hex digit; may even stay hex
	if flipped[len(flipped)-1] > 'f' || flipped[len(flipped)-1] < '0' {
		flipped[len(flipped)-1] = 'a'
	}
	for name, c := range map[string]struct {
		body []byte
		sig  string
	}{
		"no signature":      {body, ""},
		"wrong secret":      {body, sign("other", body)},
		"tampered body":     {tampered, good},
		"flipped digit":     {body, string(flipped)},
		"sha1 header":       {body, "sha1=" + strings.TrimPrefix(good, "sha256=")},
		"no prefix":         {body, strings.TrimPrefix(good, "sha256=")},
		"short":             {body, "sha256=abcd"},
		"not hex":           {body, "sha256=" + strings.Repeat("zz", 32)},
		"empty body signed": {nil, sign(hookSecret, []byte("x"))},
	} {
		he.h.BadSignature = nil
		if code := he.sendWith("push", "bad-"+strings.ReplaceAll(name, " ", "-"), c.body, c.sig); code != 401 {
			t.Errorf("%s: status %d, want 401", name, code)
		}
	}
	if he.count(p, core.EnvProd) != 0 || len(he.tasks()) != 0 {
		t.Fatal("a forged event had an effect")
	}
	// A forged delivery ID was not recorded: the real event with the same ID works.
	if code := he.sendWith("push", "bad-wrong-secret", body, good); code != 202 {
		t.Errorf("real event after a forged one: %d", code)
	}
	if he.count(p, core.EnvProd) != 1 {
		t.Error("real event not handled")
	}

	// Bad signatures count against the sender, and a sender over the limit
	// is turned away before anything is read.
	he.h.BadSignature = lim
	for i := 0; i < 3; i++ {
		he.sendWith("push", "l", body, "sha256="+strings.Repeat("00", 32))
	}
	if lim.hits != 3 {
		t.Errorf("limiter hits = %d", lim.hits)
	}
	if code := he.sendWith("push", "l2", body, good); code != 429 {
		t.Errorf("over the limit: %d", code)
	}
}

func TestWebhookMissingSecretAndMethod(t *testing.T) {
	he := newHookEnv(t)
	body := []byte(`{}`)
	r := httptest.NewRequest("GET", "/hooks/github", nil)
	w := httptest.NewRecorder()
	he.h.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	if err := he.st.DeleteSetting(context.Background(), KeyWebhookSecret); err != nil {
		t.Fatal(err)
	}
	if code := he.send("ping", "p", body); code != 503 {
		t.Errorf("no secret configured: %d", code)
	}
	// An empty secret must not make forged events pass.
	he.st.SetSetting(context.Background(), KeyWebhookSecret, []byte{})
	if code := he.send("ping", "p2", body); code != 503 {
		t.Errorf("empty secret: %d", code)
	}
}

func TestWebhookDuplicateAndPing(t *testing.T) {
	he := newHookEnv(t)
	p := he.project("shop", 501, core.BuildServer)
	body := pushBody(501, "refs/heads/main", sha(1), false)
	if code := he.send("push", "same", body); code != 202 {
		t.Fatal(code)
	}
	if code := he.send("push", "same", body); code != 200 {
		t.Errorf("duplicate: %d", code)
	}
	if he.count(p, core.EnvProd) != 1 || len(he.tasks()) != 1 {
		t.Error("duplicate delivery was handled twice")
	}
	if code := he.send("push", "", body); code != 400 {
		t.Errorf("no delivery ID: %d", code)
	}
	if code := he.send("push", "bad id!", body); code != 400 {
		t.Errorf("bad delivery ID: %d", code)
	}
	if code := he.send("ping", "ping1", []byte(`{"zen":"x"}`)); code != 202 {
		t.Errorf("ping: %d", code)
	}
	if code := he.send("star", "star1", []byte(`{}`)); code != 202 || len(he.tasks()) != 1 {
		t.Errorf("unknown event: %d, %d tasks", code, len(he.tasks()))
	}
}

func TestWebhookSyncEvents(t *testing.T) {
	he := newHookEnv(t)
	for i, ev := range []string{"repository", "installation", "installation_repositories"} {
		if code := he.send(ev, fmt.Sprintf("s%d", i), []byte(`{"action":"x"}`)); code != 202 {
			t.Errorf("%s: %d", ev, code)
		}
	}
	tasks := he.tasks()
	// Three events, one queued sync: the queue merges identical tasks.
	if len(tasks) != 1 || tasks[0].Kind != core.TaskSyncRepos || tasks[0].Lock != core.TaskSyncRepos {
		t.Errorf("tasks = %+v", tasks)
	}
	if he.woken != 3 {
		t.Errorf("woken %d", he.woken)
	}
}

func TestWebhookFailedHandlingCanBeRedelivered(t *testing.T) {
	he := newHookEnv(t)
	p := he.project("shop", 501, core.BuildServer)
	body := pushBody(501, "refs/heads/main", sha(1), false)

	dead, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "dead.db"))
	if err != nil {
		t.Fatal(err)
	}
	good := he.h.Queue
	he.h.Queue = queue.New(dead.DB())
	dead.Close()
	if code := he.send("push", "retry-me", body); code != 500 {
		t.Fatalf("with a broken queue: %d", code)
	}
	// GitHub's "redeliver" button sends the same delivery ID.
	he.h.Queue = good
	if code := he.send("push", "retry-me", body); code != 202 {
		t.Fatalf("redelivery: %d", code)
	}
	list := he.deployments(he.envOf(p, core.EnvProd).ID)
	if len(list) != 2 || list[0].Status != core.DeployQueued || list[1].Status != core.DeployFailed {
		t.Errorf("deployments = %+v", list)
	}
	if tasks := he.tasks(); len(tasks) != 1 {
		t.Errorf("tasks = %+v", tasks)
	}
	// A third delivery of the same event is a duplicate again.
	if code := he.send("push", "retry-me", body); code != 200 {
		t.Errorf("third delivery: %d", code)
	}
	// And a redelivery under a new ID of a commit that is queued does nothing.
	if code := he.send("push", "other-id", body); code != 202 || len(he.deployments(he.envOf(p, core.EnvProd).ID)) != 2 {
		t.Errorf("same commit again queued another deployment")
	}
}

func TestWebhookBodyLimit(t *testing.T) {
	he := newHookEnv(t)
	r := httptest.NewRequest("POST", "/hooks/github", strings.NewReader("{}"))
	r.ContentLength = maxHook + 1
	r.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("00", 32))
	w := httptest.NewRecorder()
	he.h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Errorf("declared too large: %d", w.Code)
	}
	// A body that lies about its size is cut off while reading.
	r = httptest.NewRequest("POST", "/hooks/github", io.MultiReader(strings.NewReader("{"), &zeros{maxHook + 10}))
	r.ContentLength = -1
	r.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("00", 32))
	w = httptest.NewRecorder()
	he.h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Errorf("streamed too large: %d", w.Code)
	}
}

type zeros struct{ n int }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n <= 0 {
		return 0, io.EOF
	}
	n := min(len(p), z.n)
	clear(p[:n])
	z.n -= n
	return n, nil
}
