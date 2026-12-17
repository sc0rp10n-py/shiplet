package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sc0rp10n-py/shiplet/internal/store"
)

// Settings keys of this package.
const (
	keyOwnerID      = "auth.owner_id"
	keyOwnerLogin   = "auth.owner_login"
	keySetupCode    = "auth.setup_code"    // stamp of the one-time code
	keySetupSession = "auth.setup_session" // stamp of the setup cookie
)

const codeTTL = 24 * time.Hour

// ErrAlreadySetUp means an owner exists, so there is nothing to set up.
var ErrAlreadySetUp = errors.New("auth: Shiplet is already set up")

// stamp is a secret that expires. Only its hash is stored.
type stamp struct {
	Hash    []byte `json:"h"`
	Expires int64  `json:"e"` // unix milliseconds
}

func putStamp(ctx context.Context, st *store.Store, key, secret string, expires time.Time) error {
	sum := sha256.Sum256([]byte(secret))
	b, _ := json.Marshal(stamp{Hash: sum[:], Expires: expires.UnixMilli()})
	return st.SetSetting(ctx, key, b)
}

func matchStamp(ctx context.Context, st *store.Store, key, secret string, now time.Time) bool {
	raw, err := st.GetSetting(ctx, key)
	if err != nil {
		return false
	}
	var s stamp
	if json.Unmarshal(raw, &s) != nil || now.UnixMilli() >= s.Expires {
		return false
	}
	sum := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(sum[:], s.Hash) == 1
}

// ownerID returns the owner's GitHub ID, or 0 while there is none.
func ownerID(ctx context.Context, st *store.Store) (int64, error) {
	raw, err := st.GetSetting(ctx, keyOwnerID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil || id <= 0 {
		return 0, errors.New("auth: stored owner is damaged")
	}
	return id, nil
}

// NewSetupCode makes the code that unlocks setup in the browser. It has 128
// random bits, looks like XXXX-XXXX-..., lasts 24 hours, and replaces any
// earlier code. Only its hash is stored. Once an owner exists it returns
// ErrAlreadySetUp.
func NewSetupCode(ctx context.Context, st *store.Store) (string, error) {
	if id, err := ownerID(ctx, st); err != nil {
		return "", err
	} else if id != 0 {
		return "", ErrAlreadySetUp
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	h := strings.ToUpper(hex.EncodeToString(raw))
	var groups []string
	for i := 0; i < len(h); i += 4 {
		groups = append(groups, h[i:i+4])
	}
	code := strings.Join(groups, "-")
	if err := putStamp(ctx, st, keySetupCode, normalizeCode(code), time.Now().Add(codeTTL)); err != nil {
		return "", err
	}
	return code, nil
}

// normalizeCode forgives lower case, spaces and missing dashes.
func normalizeCode(s string) string {
	s = strings.ToUpper(s)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' || r == '\n' {
			return -1
		}
		return r
	}, s)
}
