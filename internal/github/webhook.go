package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// maxHook is GitHub's own limit for webhook payloads.
const maxHook = 25 << 20

var deliveryRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// RateLimit counts failures per client. auth.Limiter implements it.
type RateLimit interface {
	Over(r *http.Request) bool
	Hit(r *http.Request)
}

// Webhook handles POST /hooks/github. It runs in the web process: it only
// reads and writes the database and queues tasks.
type Webhook struct {
	Store *store.Store
	Queue *queue.Queue
	// BadSignature limits clients that send wrong signatures. Optional.
	BadSignature RateLimit
	// Wake tells the worker that tasks were queued. Optional.
	Wake func()
	Log  *slog.Logger

	slotsOnce sync.Once
	slots     chan struct{} // bodies being read at once
}

func (w *Webhook) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Webhook) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		rw.Header().Set("Allow", "POST")
		http.Error(rw, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if w.BadSignature != nil && w.BadSignature.Over(r) {
		http.Error(rw, "too many bad requests", http.StatusTooManyRequests)
		return
	}
	// The signature is checked before anything in the body is looked at.
	sig, ok := parseSignature(r.Header.Get("X-Hub-Signature-256"))
	if !ok {
		w.reject(rw, r, "missing or malformed signature", http.StatusUnauthorized)
		return
	}
	secret, err := w.Store.GetSetting(r.Context(), KeyWebhookSecret)
	if err != nil || len(secret) == 0 { // an empty key would make every signature forgeable
		http.Error(rw, "webhooks are not set up", http.StatusServiceUnavailable)
		return
	}
	if r.ContentLength > maxHook {
		http.Error(rw, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := w.readBody(rw, r)
	if err != nil {
		return
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(mac.Sum(nil), sig) {
		w.reject(rw, r, "bad signature", http.StatusUnauthorized)
		return
	}

	id := r.Header.Get("X-GitHub-Delivery")
	if !deliveryRe.MatchString(id) {
		http.Error(rw, "bad delivery ID", http.StatusBadRequest)
		return
	}
	isNew, err := w.Store.RecordDelivery(r.Context(), id)
	if err != nil {
		w.fail(rw, "record delivery", err)
		return
	}
	if !isNew {
		rw.WriteHeader(http.StatusOK)
		io.WriteString(rw, "duplicate delivery\n")
		return
	}
	if err := w.handle(r.Context(), r.Header.Get("X-GitHub-Event"), body); err != nil {
		// Forget the ID so that GitHub's "redeliver" is handled, not ignored.
		w.Store.ForgetDelivery(context.WithoutCancel(r.Context()), id)
		w.fail(rw, "handle "+r.Header.Get("X-GitHub-Event"), err)
		return
	}
	rw.WriteHeader(http.StatusAccepted)
}

func (w *Webhook) readBody(rw http.ResponseWriter, r *http.Request) ([]byte, error) {
	w.slotsOnce.Do(func() { w.slots = make(chan struct{}, 8) })
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	default:
		http.Error(rw, "busy", http.StatusServiceUnavailable)
		return nil, errors.New("busy")
	}
	body, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, maxHook))
	if err != nil {
		http.Error(rw, "payload too large or unreadable", http.StatusRequestEntityTooLarge)
		return nil, err
	}
	return body, nil
}

func (w *Webhook) reject(rw http.ResponseWriter, r *http.Request, why string, status int) {
	if w.BadSignature != nil {
		w.BadSignature.Hit(r)
	}
	http.Error(rw, why, status)
}

func (w *Webhook) fail(rw http.ResponseWriter, what string, err error) {
	w.log().Error("webhook", "what", what, "err", err)
	http.Error(rw, "could not handle the event", http.StatusInternalServerError)
}

func parseSignature(h string) ([]byte, bool) {
	hexSum, ok := strings.CutPrefix(h, "sha256=")
	if !ok {
		return nil, false
	}
	sum, err := hex.DecodeString(hexSum)
	return sum, err == nil && len(sum) == sha256.Size
}

func (w *Webhook) handle(ctx context.Context, event string, body []byte) error {
	switch event {
	case "push":
		return w.push(ctx, body)
	case "repository", "installation", "installation_repositories":
		if _, err := w.Queue.Enqueue(ctx, core.TaskSyncRepos, core.TaskSyncRepos, nil); err != nil {
			return err
		}
		w.wake()
	}
	return nil // ping and everything else
}

func (w *Webhook) wake() {
	if w.Wake != nil {
		w.Wake()
	}
}

type pushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		ID int64 `json:"id"`
	} `json:"repository"`
	HeadCommit *struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"head_commit"`
}

// push queues a deployment for every enabled environment, in a project built
// on the server, that follows the pushed branch. Projects are found by the
// numeric repo ID, so a fork or any other repo never matches.
func (w *Webhook) push(ctx context.Context, body []byte) error {
	var ev pushEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil // not our business; retrying cannot help
	}
	branch, ok := strings.CutPrefix(ev.Ref, "refs/heads/")
	if !ok || ev.Deleted || !shaRe.MatchString(ev.After) || ev.After == strings.Repeat("0", 40) || ev.Repository.ID == 0 {
		return nil // tags, deleted branches, odd payloads
	}
	projects, err := w.Store.ListProjectsByRepo(ctx, ev.Repository.ID)
	if err != nil {
		return err
	}
	var msg, author string
	if ev.HeadCommit != nil {
		msg, _, _ = strings.Cut(ev.HeadCommit.Message, "\n")
		msg, author = clip(msg, 200), clip(ev.HeadCommit.Author.Name, 100)
	}
	for _, p := range projects {
		if p.BuildMode != core.BuildServer {
			continue
		}
		envs, err := w.Store.ListEnvironments(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, e := range envs {
			if !e.Enabled || e.Branch != branch {
				continue
			}
			// A redelivery after a half-handled event must not queue twice.
			if last, err := w.Store.ListDeployments(ctx, e.ID, 0, 1); err != nil {
				return err
			} else if len(last) == 1 && last[0].CommitSHA == ev.After && last[0].Status != core.DeployFailed {
				continue
			}
			if _, err := Deploy(ctx, w.Store, w.Queue, core.Deployment{
				EnvironmentID: e.ID, CommitSHA: ev.After, CommitMessage: msg, CommitAuthor: author, Trigger: core.TriggerPush,
			}); err != nil {
				return err
			}
			w.wake()
		}
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}
