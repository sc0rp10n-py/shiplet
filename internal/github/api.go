// Package github talks to GitHub for Shiplet.
//
// The web process uses Setup (create the App, log the owner in) and Webhook.
// It only ever holds the public age key, so it cannot use the App's private
// key. The worker uses Client (installation tokens, repo sync, commit
// statuses, reconcile), which needs that key.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Endpoints are the two GitHub base URLs, without a trailing slash. Tests
// point them at a fake server.
type Endpoints struct{ Web, API string }

// DefaultEndpoints are the real GitHub.
var DefaultEndpoints = Endpoints{Web: "https://github.com", API: "https://api.github.com"}

func (e Endpoints) orDefault() Endpoints {
	if e.Web == "" {
		e.Web = DefaultEndpoints.Web
	}
	if e.API == "" {
		e.API = DefaultEndpoints.API
	}
	e.Web, e.API = strings.TrimRight(e.Web, "/"), strings.TrimRight(e.API, "/")
	return e
}

// ErrNotConfigured means the GitHub App has not been created yet.
var ErrNotConfigured = errors.New("github: the GitHub App is not set up yet")

// Error is a failed GitHub call. Msg is written for people. It never holds a
// token: tokens only travel in headers, which are not part of any error.
type Error struct {
	Op     string
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("github: %s: %s (HTTP %d)", e.Op, e.Msg, e.Status)
}

const maxResponse = 8 << 20

var defaultHTTP = &http.Client{
	Timeout: 30 * time.Second,
	// An API call that redirects (a renamed repo) is reported, not followed:
	// a followed 301 would turn a POST into a GET.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// call sends a JSON request and decodes a 2xx JSON answer into out. token may
// be empty. op names the call in errors; URLs are left out because some carry
// one-time codes.
func call(ctx context.Context, hc *http.Client, op, method, target, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("github: %s: %w", op, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return fmt.Errorf("github: %s: bad request", op)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return do(hc, op, req, out)
}

func do(hc *http.Client, op string, req *http.Request, out any) error {
	if hc == nil {
		hc = defaultHTTP
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "shiplet")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL
		}
		return fmt.Errorf("github: %s: %w", op, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("github: %s: reading answer: %w", op, err)
	}
	if resp.StatusCode/100 != 2 {
		return apiError(op, resp, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("github: %s: unexpected answer", op)
	}
	return nil
}

func apiError(op string, resp *http.Response, data []byte) *Error {
	var m struct {
		Message string `json:"message"`
	}
	json.Unmarshal(data, &m)
	msg := m.Message
	if len(msg) > 200 {
		msg = msg[:200]
	}
	h := resp.Header
	switch {
	case resp.StatusCode >= 500:
		msg = "GitHub is having problems, try again later"
	case resp.StatusCode == 429 || (resp.StatusCode == 403 && (h.Get("X-RateLimit-Remaining") == "0" || h.Get("Retry-After") != "")):
		msg = "GitHub rate limit reached" + retryHint(h)
	case resp.StatusCode == 401:
		msg = "GitHub did not accept the credentials: " + msg
	case msg == "":
		msg = http.StatusText(resp.StatusCode)
	}
	return &Error{Op: op, Status: resp.StatusCode, Msg: msg}
}

func retryHint(h http.Header) string {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		return fmt.Sprintf(", try again in %d seconds", s)
	}
	if s, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return ", resets at " + time.Unix(s, 0).UTC().Format("15:04 UTC")
	}
	return ""
}

// Names that end up in URLs and in `git` arguments are checked before use.
var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// splitName checks "owner/repo".
func splitName(full string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(full, "/")
	if !ok || !ownerRe.MatchString(owner) || !repoRe.MatchString(repo) || repo == "." || repo == ".." {
		return "", "", fmt.Errorf("github: %q is not a valid repository name", full)
	}
	return owner, repo, nil
}
