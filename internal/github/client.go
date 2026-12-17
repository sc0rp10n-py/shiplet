package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/queue"
	"github.com/sc0rp10n-py/shiplet/internal/source"
	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Client is the worker side. It needs the App's private key, so only the
// worker can build one.
type Client struct {
	Store     *store.Store
	Queue     *queue.Queue
	Opener    core.Opener
	Dashboard string // dashboard origin, for commit status links
	Endpoints Endpoints
	HTTP      *http.Client
	Log       *slog.Logger
	// Heads lists branch heads of a repo, normally Git.Heads. Used by Reconcile.
	Heads func(ctx context.Context, r source.Remote) (map[string]string, error)
	// Wake tells the worker loop that tasks were queued. Optional.
	Wake func()
	// Now is for tests. Optional.
	Now func() time.Time

	mu        sync.Mutex
	key       *rsa.PrivateKey
	keySealed []byte
	tokens    map[tokenKey]token

	statusOnce sync.Once
	statusCh   chan statusJob
}

// scope is the one permission a token is limited to.
type scope struct{ name, level string }

var (
	readContents  = scope{"contents", "read"}
	writeStatuses = scope{"statuses", "write"}
	readMetadata  = scope{"metadata", "read"}
)

type tokenKey struct {
	installation, repo int64 // repo 0 = every repository of the installation
	scope              scope
}

type token struct {
	value   string
	expires time.Time
}

// tokenMargin is how long before expiry a cached token stops being used.
const tokenMargin = 5 * time.Minute

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Client) wake() {
	if c.Wake != nil {
		c.Wake()
	}
}

func (c *Client) api(ctx context.Context, op, method, path, tok string, in, out any) error {
	return call(ctx, c.HTTP, op, method, c.Endpoints.orDefault().API+path, tok, in, out)
}

// privateKey decrypts and parses the App key. The parsed key is cached until
// the stored ciphertext changes.
func (c *Client) privateKey(ctx context.Context) (*rsa.PrivateKey, error) {
	sealed, err := c.Store.GetSetting(ctx, KeyPrivateKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotConfigured
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != nil && bytes.Equal(sealed, c.keySealed) {
		return c.key, nil
	}
	plain, err := c.Opener.Open(sealed)
	if err != nil {
		return nil, fmt.Errorf("github: open App key: %w", err)
	}
	block, _ := pem.Decode(plain)
	if block == nil {
		return nil, errors.New("github: the stored App key is not PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		k8, err8 := x509.ParsePKCS8PrivateKey(block.Bytes)
		rk, ok := k8.(*rsa.PrivateKey)
		if err8 != nil || !ok {
			return nil, errors.New("github: the stored App key is not an RSA key")
		}
		key = rk
	}
	c.key, c.keySealed = key, sealed
	return key, nil
}

// appJWT signs a 9 minute token that proves we are the App.
func (c *Client) appJWT(ctx context.Context, app App) (string, error) {
	key, err := c.privateKey(ctx)
	if err != nil {
		return "", err
	}
	now := c.now()
	enc := base64.RawURLEncoding.EncodeToString
	// iat is a minute back to allow for a slow clock.
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":%d}`, now.Add(-time.Minute).Unix(), now.Add(9*time.Minute).Unix(), app.ID)
	signing := enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc([]byte(claims))
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("github: sign App token: %w", err)
	}
	return signing + "." + enc(sig), nil
}

// installationToken returns a token limited to one permission, and to one
// repository unless repoID is 0. Tokens are reused until 5 minutes before
// they expire.
func (c *Client) installationToken(ctx context.Context, installation, repoID int64, sc scope) (string, error) {
	k := tokenKey{installation, repoID, sc}
	c.mu.Lock()
	t, ok := c.tokens[k]
	c.mu.Unlock()
	if ok && c.now().Before(t.expires.Add(-tokenMargin)) {
		return t.value, nil
	}
	app, err := LoadApp(ctx, c.Store)
	if err != nil {
		return "", err
	}
	jwt, err := c.appJWT(ctx, app)
	if err != nil {
		return "", err
	}
	req := map[string]any{"permissions": map[string]string{sc.name: sc.level}}
	if repoID != 0 {
		req["repository_ids"] = []int64{repoID}
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	err = c.api(ctx, "get installation token", http.MethodPost,
		"/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens", jwt, req, &out)
	var ae *Error
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return "", errors.New("github: the App is no longer installed there; install it again and sync repositories")
	}
	if err != nil {
		return "", err
	}
	if out.Token == "" || out.ExpiresAt.IsZero() {
		return "", errors.New("github: get installation token: GitHub's answer is missing fields")
	}
	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = map[tokenKey]token{}
	}
	for key, old := range c.tokens { // forget expired ones
		if c.now().After(old.expires) {
			delete(c.tokens, key)
		}
	}
	c.tokens[k] = token{out.Token, out.ExpiresAt}
	c.mu.Unlock()
	return out.Token, nil
}

// Remote tells the engine where to fetch a repo and how to log in. The name
// is looked up by ID, because repos get renamed; fullName is only used in
// messages. The token can read this one repository and nothing else.
func (c *Client) Remote(ctx context.Context, repoID int64, fullName string) (source.Remote, error) {
	repo, err := c.Store.GetRepo(ctx, repoID)
	if errors.Is(err, store.ErrNotFound) {
		return source.Remote{}, fmt.Errorf("github: %s is not available to the App any more (removed or access revoked); check the installation", fullName)
	}
	if err != nil {
		return source.Remote{}, err
	}
	owner, name, err := splitName(repo.FullName)
	if err != nil {
		return source.Remote{}, err
	}
	tok, err := c.installationToken(ctx, repo.InstallationID, repo.ID, readContents)
	if err != nil {
		return source.Remote{}, err
	}
	return source.Remote{
		Key:   strconv.FormatInt(repo.ID, 10),
		URL:   c.Endpoints.orDefault().Web + "/" + owner + "/" + name + ".git",
		Token: tok,
	}, nil
}

// ---------------------------------------------------------------- sync

type installation struct {
	ID          int64      `json:"id"`
	SuspendedAt *time.Time `json:"suspended_at"`
}

type apiRepo struct {
	ID            int64      `json:"id"`
	FullName      string     `json:"full_name"`
	Private       bool       `json:"private"`
	Archived      bool       `json:"archived"`
	DefaultBranch string     `json:"default_branch"`
	PushedAt      *time.Time `json:"pushed_at"`
}

const perPage = 100

// maxPages stops a runaway loop; it allows 10,000 items.
const maxPages = 100

// SyncTask runs SyncRepos as a queue handler. With no App yet there is
// nothing to do, which is not a failure.
func (c *Client) SyncTask(ctx context.Context, _ *queue.Task) error {
	err := c.SyncRepos(ctx)
	if errors.Is(err, ErrNotConfigured) {
		return nil
	}
	return err
}

// SyncRepos makes the repos table match GitHub: every installation, every
// repository, and drops installations that are gone. A suspended installation
// cannot be listed, so its repos stay as they were. Projects follow renames.
func (c *Client) SyncRepos(ctx context.Context) error {
	app, err := LoadApp(ctx, c.Store)
	if err != nil {
		return err
	}
	jwt, err := c.appJWT(ctx, app)
	if err != nil {
		return err
	}
	var installs []installation
	for page := 1; page <= maxPages; page++ {
		var got []installation
		if err := c.api(ctx, "list installations", http.MethodGet,
			fmt.Sprintf("/app/installations?per_page=%d&page=%d", perPage, page), jwt, nil, &got); err != nil {
			return err
		}
		installs = append(installs, got...)
		if len(got) < perPage {
			break
		}
	}

	var errs []error
	live := map[int64]bool{}
	for _, in := range installs {
		live[in.ID] = true
		if in.SuspendedAt != nil {
			c.log().Info("github installation is suspended, keeping its repositories", "installation", in.ID)
			continue
		}
		repos, err := c.listRepos(ctx, in.ID)
		if err != nil {
			errs = append(errs, err) // keep what we have for this installation
			continue
		}
		if err := c.Store.ReplaceInstallationRepos(ctx, in.ID, repos); err != nil {
			errs = append(errs, err)
		}
	}

	known, err := c.Store.ListRepos(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	gone := map[int64]bool{}
	for _, r := range known {
		if !live[r.InstallationID] {
			gone[r.InstallationID] = true
		}
	}
	for id := range gone {
		if err := c.Store.DeleteInstallation(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}
	if err := c.followRenames(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *Client) listRepos(ctx context.Context, installationID int64) ([]core.Repo, error) {
	tok, err := c.installationToken(ctx, installationID, 0, readMetadata)
	if err != nil {
		return nil, err
	}
	var all []core.Repo
	for page := 1; page <= maxPages; page++ {
		var out struct {
			Repositories []apiRepo `json:"repositories"`
		}
		if err := c.api(ctx, "list repositories", http.MethodGet,
			fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", perPage, page), tok, nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if _, _, err := splitName(r.FullName); err != nil || r.ID == 0 {
				continue // never store a name we would not fetch
			}
			repo := core.Repo{ID: r.ID, InstallationID: installationID, FullName: r.FullName,
				Private: r.Private, Archived: r.Archived, DefaultBranch: r.DefaultBranch}
			if r.PushedAt != nil {
				repo.PushedAt = r.PushedAt.UTC()
			}
			all = append(all, repo)
		}
		if len(out.Repositories) < perPage {
			break
		}
	}
	return all, nil
}

// followRenames copies the current repo name into projects. A small window
// exists where an API edit of the same project could be overwritten.
func (c *Client) followRenames(ctx context.Context) error {
	repos, err := c.Store.ListRepos(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]string{}
	for _, r := range repos {
		byID[r.ID] = r.FullName
	}
	projects, err := c.Store.ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if name, ok := byID[p.RepoID]; ok && name != p.RepoFullName {
			p.RepoFullName = name
			if err := c.Store.UpdateProject(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}
