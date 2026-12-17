package compose

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/sc0rp10n-py/shiplet/internal/core"

	"gopkg.in/yaml.v3"
)

// LoadPolicy reads policy.yml. The file looks like
//
//	projects:
//	  myapp:
//	    privileged: true
//
// A missing file means no exceptions. Unknown keys are an error, and so is a
// file that group or others can write, because it grants root-like rights.
// The returned function is safe to call from many goroutines.
func LoadPolicy(path string) (func(projectSlug string) core.Policy, error) {
	none := func(string) core.Policy { return core.Policy{} }
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open policy: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat policy: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("policy %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("policy %s is writable by group or others (mode %04o); run chmod go-w", path, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Uid != 0 && int(sys.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("policy %s is owned by uid %d; it must belong to root or the user running Shiplet", path, sys.Uid)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	var doc struct {
		Projects map[string]core.Policy `yaml:"projects"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse policy: %w", err)
	}
	projects := doc.Projects
	return func(slug string) core.Policy { return projects[slug] }, nil
}
