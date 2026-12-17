// Package secrets encrypts env values with age (X25519). The web process
// holds only the public key and can encrypt; the worker holds the private key.
//
// Errors never contain plaintext or key material. Where an age error could
// quote its input, it is replaced by a fixed message.
package secrets

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"filippo.io/age"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// hmacLabel separates the build-hash key from every other use of the private
// key. Never change it: all cached builds would be invalidated.
const hmacLabel = "shiplet build hash v1"

// GenerateKeys creates a new key pair. It never overwrites: if either file
// exists, nothing is written. The private file is 0600 and the public file
// 0644. Each file appears fully written or not at all.
func GenerateKeys(privPath, pubPath string) error {
	for _, p := range []string{privPath, pubPath} {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("secrets: %s already exists, not overwriting", p)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("secrets: %w", err)
		}
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return fmt.Errorf("secrets: generate key: %w", err)
	}
	if err := createFile(privPath, id.String()+"\n", 0o600); err != nil {
		return err
	}
	if err := createFile(pubPath, id.Recipient().String()+"\n", 0o644); err != nil {
		os.Remove(privPath) // do not leave a private key without its public half
		return err
	}
	return nil
}

// createFile writes to a temp file and hard-links it into place. Link fails if
// the target exists, so a file created by someone else in the meantime is
// never replaced, and readers never see a half-written file.
func createFile(path, content string, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("secrets: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".shiplet-key-*")
	if err != nil {
		return fmt.Errorf("secrets: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("secrets: %w", err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return fmt.Errorf("secrets: write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("secrets: write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("secrets: write %s: %w", path, err)
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return fmt.Errorf("secrets: create %s: %w", path, err)
	}
	return nil
}

type sealer struct{ recipient *age.X25519Recipient }

// opener also holds the private key; it can do everything a sealer can.
type opener struct {
	sealer
	identity *age.X25519Identity
}

// LoadSealer reads a public key file. The result can only encrypt.
func LoadSealer(pubPath string) (core.Sealer, error) {
	data, err := os.ReadFile(pubPath)
	if err != nil {
		return nil, fmt.Errorf("secrets: read public key: %w", err)
	}
	recipients, err := age.ParseRecipients(bytes.NewReader(data))
	if err != nil || len(recipients) != 1 {
		return nil, fmt.Errorf("secrets: %s must hold exactly one age public key", pubPath)
	}
	r, ok := recipients[0].(*age.X25519Recipient)
	if !ok {
		return nil, fmt.Errorf("secrets: %s is not an X25519 public key", pubPath)
	}
	return sealer{r}, nil
}

// LoadOpener reads a private key file. It refuses a file that group or others
// can access, because every process on the host could then decrypt.
func LoadOpener(privPath string) (core.Opener, error) {
	f, err := os.Open(privPath)
	if err != nil {
		return nil, fmt.Errorf("secrets: read private key: %w", err)
	}
	defer f.Close()
	// Check the open file, not the path, so it cannot be swapped in between.
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("secrets: read private key: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("secrets: %s is not a regular file", privPath)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("secrets: %s has mode %04o; others can read it. Run: chmod 600 %s",
			privPath, st.Mode().Perm(), privPath)
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("secrets: read private key: %w", err)
	}
	ids, err := age.ParseIdentities(bytes.NewReader(data))
	if err != nil || len(ids) != 1 {
		// age's own error can quote the offending line, which is the key.
		return nil, fmt.Errorf("secrets: %s must hold exactly one age private key", privPath)
	}
	id, ok := ids[0].(*age.X25519Identity)
	if !ok {
		return nil, fmt.Errorf("secrets: %s is not an X25519 private key", privPath)
	}
	return opener{sealer{id.Recipient()}, id}, nil
}

// Seal encrypts plaintext in the binary age format. Empty input is fine.
func (s sealer) Seal(plaintext []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, s.recipient)
	if err != nil {
		return nil, errors.New("secrets: encrypt failed")
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, errors.New("secrets: encrypt failed")
	}
	if err := w.Close(); err != nil {
		return nil, errors.New("secrets: encrypt failed")
	}
	return buf.Bytes(), nil
}

// Open decrypts ciphertext. Any change to it is detected and returns an error;
// partial plaintext is never returned.
func (o opener) Open(ciphertext []byte) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(ciphertext), o.identity)
	if err != nil {
		return nil, errors.New("secrets: cannot decrypt: wrong key or damaged data")
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, errors.New("secrets: cannot decrypt: wrong key or damaged data")
	}
	return plain, nil
}

// DeriveHMACKey returns the 32-byte key used for BuildHash. It is derived from
// the private key with HKDF-SHA256 and a fixed label, so it is stable across
// restarts, differs for every installation, and cannot be computed by the web
// process.
func (o opener) DeriveHMACKey() []byte {
	key, err := hkdf.Key(sha256.New, []byte(o.identity.String()), nil, hmacLabel, sha256.Size)
	if err != nil {
		panic("secrets: hkdf: " + err.Error()) // only for an absurd output length
	}
	return key
}

// DeriveHMACKey returns the build-hash key of an opener made by LoadOpener.
// It is a function because core.Opener does not have the method.
func DeriveHMACKey(o core.Opener) ([]byte, error) {
	k, ok := o.(interface{ DeriveHMACKey() []byte })
	if !ok {
		return nil, errors.New("secrets: this opener cannot derive a key")
	}
	return k.DeriveHMACKey(), nil
}

// BuildHash is a hex HMAC-SHA256 over the values, used as a cache-busting
// build arg. It changes when any key or value changes, and reveals nothing
// about them. Pairs are sorted and length-prefixed, so {"A":"B=C"} and
// {"A=B":"C"} differ.
func BuildHash(values map[string]string, key []byte) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	mac := hmac.New(sha256.New, key)
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		mac.Write(n[:])
		mac.Write([]byte(s))
	}
	for _, k := range keys {
		write(k)
		write(values[k])
	}
	return hex.EncodeToString(mac.Sum(nil))
}
