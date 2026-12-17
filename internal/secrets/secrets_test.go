package secrets

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

func newKeys(t *testing.T) (priv, pub string) {
	t.Helper()
	dir := t.TempDir()
	priv, pub = filepath.Join(dir, "age.key"), filepath.Join(dir, "age.pub")
	if err := GenerateKeys(priv, pub); err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

func load(t *testing.T) (core.Sealer, core.Opener) {
	t.Helper()
	priv, pub := newKeys(t)
	s, err := LoadSealer(pub)
	if err != nil {
		t.Fatal(err)
	}
	o, err := LoadOpener(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, o
}

func TestGenerateKeysModesAndContent(t *testing.T) {
	priv, pub := newKeys(t)
	for path, want := range map[string]os.FileMode{priv: 0o600, pub: 0o644} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	data, _ := os.ReadFile(priv)
	if !strings.HasPrefix(string(data), "AGE-SECRET-KEY-1") {
		t.Errorf("private key file does not look like an age key")
	}
	data, _ = os.ReadFile(pub)
	if !strings.HasPrefix(string(data), "age1") {
		t.Errorf("public key file does not look like an age key")
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(filepath.Dir(priv))
	if len(entries) != 2 {
		t.Errorf("directory has %d entries, want 2", len(entries))
	}
}

func TestGenerateKeysModesIgnoreUmask(t *testing.T) {
	old := setUmask(0o000)
	defer setUmask(old)
	priv, pub := newKeys(t)
	if st, _ := os.Stat(priv); st.Mode().Perm() != 0o600 {
		t.Errorf("private mode = %o", st.Mode().Perm())
	}
	if st, _ := os.Stat(pub); st.Mode().Perm() != 0o644 {
		t.Errorf("public mode = %o", st.Mode().Perm())
	}
}

func TestGenerateKeysNeverOverwrites(t *testing.T) {
	for _, existing := range []string{"priv", "pub"} {
		dir := t.TempDir()
		priv, pub := filepath.Join(dir, "k"), filepath.Join(dir, "k.pub")
		target := map[string]string{"priv": priv, "pub": pub}[existing]
		if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := GenerateKeys(priv, pub); err == nil {
			t.Fatalf("%s exists: expected an error", existing)
		}
		if b, _ := os.ReadFile(target); string(b) != "keep me" {
			t.Errorf("%s was overwritten", existing)
		}
		// The other file must not have been created either.
		other := map[string]string{"priv": pub, "pub": priv}[existing]
		if _, err := os.Stat(other); err == nil {
			t.Errorf("%s was created next to an existing file", other)
		}
	}
	// A dangling symlink counts as existing and is not followed.
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	link := filepath.Join(dir, "k")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := GenerateKeys(link, filepath.Join(dir, "k.pub")); err == nil {
		t.Error("symlink accepted")
	}
	if _, err := os.Stat(victim); err == nil {
		t.Error("wrote through a symlink")
	}
}

func TestGenerateKeysCreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "etc", "shiplet")
	if err := GenerateKeys(filepath.Join(dir, "k"), filepath.Join(dir, "k.pub")); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateKeysRace(t *testing.T) {
	dir := t.TempDir()
	priv, pub := filepath.Join(dir, "k"), filepath.Join(dir, "k.pub")
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- GenerateKeys(priv, pub) }()
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		}
	}
	// Only the writer that wins the private file goes on to the public one,
	// so exactly one succeeds and the pair matches.
	if ok != 1 {
		t.Fatalf("%d writers succeeded, want 1", ok)
	}
	s, err := LoadSealer(pub)
	if err != nil {
		t.Fatal(err)
	}
	o, err := LoadOpener(priv)
	if err != nil {
		t.Fatal(err)
	}
	ct, _ := s.Seal([]byte("x"))
	if got, err := o.Open(ct); err != nil || string(got) != "x" {
		t.Fatalf("key pair does not match: %v", err)
	}
}

func TestRoundTrip(t *testing.T) {
	s, o := load(t)
	big := make([]byte, 5<<20+123)
	rand.Read(big)
	for name, v := range map[string][]byte{
		"empty":          {},
		"nil":            nil,
		"short":          []byte("hunter2"),
		"unicode":        []byte("pässwörd 密码 🔑"),
		"newlines":       []byte("line1\nline2\r\n\x00end"),
		"one chunk edge": bytes.Repeat([]byte("a"), 64<<10),
		"chunk edge+1":   bytes.Repeat([]byte("a"), 64<<10+1),
		"large":          big,
	} {
		ct, err := s.Seal(v)
		if err != nil {
			t.Fatalf("%s: seal: %v", name, err)
		}
		got, err := o.Open(ct)
		if err != nil {
			t.Fatalf("%s: open: %v", name, err)
		}
		if !bytes.Equal(got, v) {
			t.Errorf("%s: round trip differs", name)
		}
	}
}

func TestSealIsRandomisedAndBinary(t *testing.T) {
	s, _ := load(t)
	a, _ := s.Seal([]byte("same"))
	b, _ := s.Seal([]byte("same"))
	if bytes.Equal(a, b) {
		t.Error("two seals of the same value are identical")
	}
	if !bytes.HasPrefix(a, []byte("age-encryption.org/v1\n")) {
		t.Errorf("not binary age format: %q", a[:30])
	}
	if bytes.Contains(a, []byte("same")) {
		t.Error("plaintext visible in ciphertext")
	}
}

func TestTamperedCiphertextIsRejected(t *testing.T) {
	s, o := load(t)
	plain := bytes.Repeat([]byte("secret-value-"), 10)
	ct, _ := s.Seal(plain)
	for i := range ct {
		bad := append([]byte(nil), ct...)
		bad[i] ^= 0x01
		if got, err := o.Open(bad); err == nil {
			t.Fatalf("flip at byte %d of %d accepted, got %q", i, len(ct), got)
		}
	}
	for _, n := range []int{0, 1, len(ct) / 2, len(ct) - 1} {
		if _, err := o.Open(ct[:n]); err == nil {
			t.Errorf("truncation to %d bytes accepted", n)
		}
	}
	if _, err := o.Open(append(append([]byte(nil), ct...), 0)); err == nil {
		t.Error("appended byte accepted")
	}
	if _, err := o.Open(nil); err == nil {
		t.Error("nil input accepted")
	}
	if _, err := o.Open([]byte("not age data")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestTamperedLargeCiphertextIsRejected(t *testing.T) {
	s, o := load(t)
	plain := make([]byte, 300<<10)
	ct, _ := s.Seal(plain)
	// Flip a byte in the last chunk and cut at a chunk boundary.
	bad := append([]byte(nil), ct...)
	bad[len(bad)-5] ^= 0xff
	if got, err := o.Open(bad); err == nil || got != nil {
		t.Errorf("tampered last chunk: %v", err)
	}
	cut := ct[:len(ct)-(64<<10+16)]
	if _, err := o.Open(cut); err == nil {
		t.Error("whole-chunk truncation accepted")
	}
}

func TestOtherKeyCannotDecrypt(t *testing.T) {
	s, _ := load(t)
	_, other := load(t)
	ct, _ := s.Seal([]byte("secret"))
	if got, err := other.Open(ct); err == nil {
		t.Fatalf("a different private key decrypted: %q", got)
	}
}

// The web process has only the public key. It must not be able to open
// anything, in the type system or in practice.
func TestWebSideCannotDecrypt(t *testing.T) {
	priv, pub := newKeys(t)
	web, err := LoadSealer(pub)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := web.(core.Opener); ok {
		t.Fatal("the sealer also implements Opener")
	}
	if _, ok := web.(interface{ DeriveHMACKey() []byte }); ok {
		t.Fatal("the sealer can derive the HMAC key")
	}
	worker, _ := LoadOpener(priv)
	ct, _ := web.Seal([]byte("from the web"))
	if got, err := worker.Open(ct); err != nil || string(got) != "from the web" {
		t.Fatalf("worker cannot read it: %v", err)
	}
	// Using the public key file as a private key must fail cleanly.
	if err := os.Chmod(pub, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOpener(pub); err == nil {
		t.Error("public key accepted as private key")
	}
	if _, err := LoadSealer(priv); err == nil {
		t.Error("private key accepted as public key")
	}
}

func TestOpenerCanSealToo(t *testing.T) {
	_, o := load(t)
	ct, err := o.Seal([]byte("worker wrote this"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := o.Open(ct); err != nil || string(got) != "worker wrote this" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestLoadOpenerChecksPermissions(t *testing.T) {
	priv, _ := newKeys(t)
	for mode, ok := range map[os.FileMode]bool{
		0o600: true, 0o400: true, 0o700: true,
		0o640: false, 0o604: false, 0o660: false, 0o606: false, 0o644: false, 0o666: false, 0o610: false, 0o601: false,
	} {
		if err := os.Chmod(priv, mode); err != nil {
			t.Fatal(err)
		}
		_, err := LoadOpener(priv)
		if (err == nil) != ok {
			t.Errorf("mode %04o: err = %v, want ok = %v", mode, err, ok)
		}
		if err != nil && !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %04o: error does not say how to fix it: %v", mode, err)
		}
	}
}

func TestLoadOpenerRejectsOddFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOpener(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing file accepted")
	}
	if _, err := LoadOpener(dir); err == nil {
		t.Error("directory accepted")
	}
	// A symlink to a 0600 file is fine (it is the target's mode that counts),
	// but a symlink to a group-readable one is not.
	priv, _ := newKeys(t)
	link := filepath.Join(dir, "link")
	os.Symlink(priv, link)
	if _, err := LoadOpener(link); err != nil {
		t.Errorf("symlink to a good key: %v", err)
	}
	os.Chmod(priv, 0o640)
	if _, err := LoadOpener(link); err == nil {
		t.Error("symlink to a group-readable key accepted")
	}
}

func TestLoadRejectsBadContent(t *testing.T) {
	dir := t.TempDir()
	id1, _ := age.GenerateX25519Identity()
	id2, _ := age.GenerateX25519Identity()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secretLike := "AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"
	for name, body := range map[string]string{
		"empty": "", "garbage": "hello", "two keys": id1.String() + "\n" + id2.String() + "\n",
		"truncated": id1.String()[:40], "bad checksum": secretLike, "public key": id1.Recipient().String(),
	} {
		_, err := LoadOpener(write(name, body))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "AGE-SECRET-KEY") {
			t.Errorf("%s: error quotes the key: %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"empty": "", "garbage": "hello", "two keys": id1.Recipient().String() + "\n" + id2.Recipient().String() + "\n",
		"private": id1.String(),
	} {
		if _, err := LoadSealer(write("pub-"+name, body)); err == nil {
			t.Errorf("sealer %s: accepted", name)
		}
	}
	if _, err := LoadSealer(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing public key accepted")
	}
	// Files written by age-keygen have comment lines and must work.
	keygen := "# created: 2026-01-01T00:00:00Z\n# public key: " + id1.Recipient().String() + "\n" + id1.String() + "\n"
	if _, err := LoadOpener(write("keygen", keygen)); err != nil {
		t.Errorf("age-keygen format: %v", err)
	}
}

func TestErrorsNeverContainPlaintextOrKeys(t *testing.T) {
	priv, pub := newKeys(t)
	privData, _ := os.ReadFile(priv)
	s, _ := LoadSealer(pub)
	o, _ := LoadOpener(priv)
	plain := "PLAINTEXT-MARKER-4711"
	ct, _ := s.Seal([]byte(plain))
	bad := append([]byte(nil), ct...)
	bad[len(bad)-1] ^= 1
	_, err1 := o.Open(bad)
	_, other := load(t)
	_, err2 := other.Open(ct)
	// Key files with the plaintext as content.
	dir := t.TempDir()
	p := filepath.Join(dir, "k")
	os.WriteFile(p, []byte(plain), 0o600)
	_, err3 := LoadOpener(p)
	_, err4 := LoadSealer(p)
	_, err5 := o.Open([]byte(plain))
	for i, err := range []error{err1, err2, err3, err4, err5} {
		if err == nil {
			t.Errorf("case %d: expected an error", i)
			continue
		}
		msg := err.Error()
		if strings.Contains(msg, plain) || strings.Contains(msg, strings.TrimSpace(string(privData))) {
			t.Errorf("case %d: error leaks: %q", i, msg)
		}
	}
}

func TestBuildHash(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	h := BuildHash(map[string]string{"A": "1", "B": "2"}, key)
	if len(h) != 64 {
		t.Errorf("length %d", len(h))
	}
	same := BuildHash(map[string]string{"B": "2", "A": "1"}, key)
	if h != same {
		t.Error("map order changes the hash")
	}
	differs := map[string]map[string]string{
		"value":    {"A": "1", "B": "3"},
		"key":      {"A": "1", "C": "2"},
		"extra":    {"A": "1", "B": "2", "C": ""},
		"missing":  {"A": "1"},
		"swapped":  {"A": "2", "B": "1"},
		"empty":    {},
		"moved":    {"A": "12", "B": ""},
		"moved2":   {"A1": "", "B": "2"},
		"emptyval": {"A": "1", "B": ""},
	}
	seen := map[string]string{h: "base"}
	for name, m := range differs {
		got := BuildHash(m, key)
		if other, dup := seen[got]; dup {
			t.Errorf("%s collides with %s", name, other)
		}
		seen[got] = name
	}
	if BuildHash(nil, key) != BuildHash(map[string]string{}, key) {
		t.Error("nil and empty map differ")
	}
	if BuildHash(map[string]string{"A": "1"}, key) == BuildHash(map[string]string{"A": "1"}, bytes.Repeat([]byte{2}, 32)) {
		t.Error("key does not matter")
	}
}

func TestBuildHashSeparatesKeysFromValues(t *testing.T) {
	key := []byte("k")
	pairs := [][2]map[string]string{
		{{"A": "B=C"}, {"A=B": "C"}},
		{{"A": "B\nC="}, {"A": "B", "C": ""}},
		{{"AB": "C"}, {"A": "BC"}},
		{{"A": "", "B": "C"}, {"A": "B", "C": ""}},
		{{"": "AB"}, {"A": "B"}},
	}
	for i, p := range pairs {
		if BuildHash(p[0], key) == BuildHash(p[1], key) {
			t.Errorf("pair %d collides", i)
		}
	}
}

func TestBuildHashDoesNotLeakValues(t *testing.T) {
	h := BuildHash(map[string]string{"API_KEY": "sk-live-123456"}, []byte("key"))
	if strings.Contains(h, "sk-live") || strings.Contains(h, "123456") {
		t.Error("hash contains the value")
	}
}

func TestDeriveHMACKey(t *testing.T) {
	priv, _ := newKeys(t)
	o1, _ := LoadOpener(priv)
	o2, _ := LoadOpener(priv)
	k1, err := DeriveHMACKey(o1)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := DeriveHMACKey(o2)
	if len(k1) != 32 || !bytes.Equal(k1, k2) {
		t.Error("key is not stable across loads")
	}
	_, other := load(t)
	k3, _ := DeriveHMACKey(other)
	if bytes.Equal(k1, k3) {
		t.Error("two installations share a key")
	}
	if bytes.Contains(k1, []byte("AGE-SECRET")) {
		t.Error("key contains the private key text")
	}
	// The derived key must not be the private key itself.
	raw := o1.(opener).identity.String()
	if bytes.Equal(k1, []byte(raw)[:32]) {
		t.Error("key is a slice of the private key")
	}
	if _, err := DeriveHMACKey(fakeOpener{}); err == nil {
		t.Error("foreign opener accepted")
	}
}

type fakeOpener struct{ core.Opener }
