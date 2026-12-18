package rollout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/build"
	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
)

// maxEnvValueBytes is the largest value the API accepts.
const maxEnvValueBytes = 64 << 10

// envChange is one value to store from a file.
type envChange struct {
	file, scope, key, value string
	isNew                   bool // the name was not in the files before
	wasEmpty                bool // Shiplet held the name empty and the file has a value
}

// syncEnvFiles applies what changed in the repository's .env files since the
// last deploy to the stored values, so a push that edits a file takes effect.
//
// Only lines the commits changed are applied. A value someone edited in the
// dashboard stays until the file changes that name again, and a name removed
// from a file is never deleted. A blank value never replaces anything: files
// are often templates, and a blank would turn a working value into "not set".
//
// One thing is applied whether or not the file changed: a name Shiplet holds
// empty that the file gives a value. An empty value is not one anyone chose
// to keep, and filling it cannot break something that works.
//
// It never fails the deploy. It skips what syncConfig skips: rollbacks and
// the redeploy after a settings change. Compose projects read their env_file
// entries from the checkout on every deploy.
func (r *run) syncEnvFiles(ctx context.Context) error {
	if r.skipEnvFiles() {
		return nil
	}
	if err := r.syncEnvFilesSince(ctx); err != nil {
		r.say("Could not apply changes of the environment files: %v", err)
	}
	return nil
}

func (r *run) skipEnvFiles() bool {
	switch {
	case r.project.ComposeFile != "", r.dep.RollbackOf != 0, r.dep.Trigger == core.TriggerConfig, r.dep.Trigger == core.TriggerRollback:
		return true
	}
	return false
}

func (r *run) syncEnvFilesSince(ctx context.Context) error {
	cur := r.dep.CommitSHA
	if cur == "" {
		return nil
	}
	after, err := readEnvSources(r.checkout)
	if err != nil {
		return err
	}
	now := finalEnvValues(after, r.env.Name, r.services)

	diff, diffErr := r.envDiffChanges(ctx, cur, now)
	changes := mergeEnvChanges(diff, fillEmptyChanges(now, r.values))
	if len(changes) > 0 {
		if err := r.applyEnvChanges(ctx, changes); err != nil {
			return err
		}
	}
	if diffErr != nil {
		return diffErr // the commit is not recorded, so the next deploy tries again
	}
	return r.Store.SetEnvSyncSHA(ctx, r.env.ID, cur)
}

// envDiffChanges lists what the files changed between the last synced commit
// and this one. Without a commit to compare with, or when no env file
// changed, there is nothing to list.
func (r *run) envDiffChanges(ctx context.Context, cur string, now map[[2]string]envEntry) ([]envChange, error) {
	base := r.env.EnvSyncSHA
	if base == "" {
		base = r.firstEnvBase(ctx, cur)
	}
	if base == "" || base == cur {
		return nil, nil
	}
	changed, ok := r.Git.Changed(ctx, r.remote, base, cur)
	if !ok {
		r.say("The previous commit is no longer in the repository, so changes of the environment files cannot be compared.")
		return nil, nil
	}
	if !touchesEnvFile(changed) {
		return nil, nil
	}
	prevDir := r.checkout + ".base"
	_ = os.RemoveAll(prevDir)
	defer os.RemoveAll(prevDir)
	if err := r.Git.Checkout(ctx, r.remote, base, prevDir); err != nil {
		return nil, err
	}
	before, err := readEnvSources(prevDir)
	if err != nil {
		return nil, err
	}
	return envChanges(finalEnvValues(before, r.env.Name, r.services), now, r.values), nil
}

// firstEnvBase is where to start for an environment that has never synced:
// the commit of its latest earlier deployment that ran, so a project that
// existed before this feature still picks up the change in its next push.
func (r *run) firstEnvBase(ctx context.Context, cur string) string {
	list, err := r.Store.ListDeployments(ctx, r.env.ID, r.dep.ID, 30)
	if err != nil {
		return ""
	}
	for _, d := range list {
		if d.RollbackOf != 0 || d.Trigger == core.TriggerRollback || d.CommitSHA == "" || d.CommitSHA == cur {
			continue
		}
		switch d.Status {
		case core.DeployLive, core.DeployReplaced, core.DeployFailed:
			return d.CommitSHA
		}
	}
	return ""
}

func touchesEnvFile(files []string) bool {
	for _, f := range files {
		if _, _, ok := scan.ClassifyEnvFile(path.Base(f)); ok {
			return true
		}
	}
	return false
}

func readEnvSources(dir string) ([]scan.EnvSource, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return scan.FindEnvFiles(root.FS())
}

// envChanges lists the values the files changed from before to after that the
// stored values do not already hold. A blank, oversized or invalid value is
// left out. The result is sorted by file and name.
func envChanges(before, after map[[2]string]envEntry, stored values) []envChange {
	var out []envChange
	for k, e := range after {
		if strings.TrimSpace(e.value) == "" || len(e.value) > maxEnvValueBytes || strings.ContainsRune(e.value, 0) {
			continue
		}
		if core.ValidEnvKey(k[1]) != nil {
			continue
		}
		old, existed := before[k]
		if existed && old.value == e.value {
			continue
		}
		if have, ok := stored.exact(e.scope, k[1]); ok && have == e.value {
			continue
		}
		out = append(out, envChange{file: e.file, scope: e.scope, key: k[1], value: e.value, isNew: !existed})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].key < out[j].key
	})
	return out
}

// fillEmptyChanges lists names Shiplet holds empty that the files give a
// value. A name Shiplet does not have at all is left alone: someone may have
// removed it on purpose.
func fillEmptyChanges(now map[[2]string]envEntry, stored values) []envChange {
	var out []envChange
	for k, e := range now {
		if strings.TrimSpace(e.value) == "" || len(e.value) > maxEnvValueBytes || strings.ContainsRune(e.value, 0) || core.ValidEnvKey(k[1]) != nil {
			continue
		}
		if have, ok := stored.exact(e.scope, k[1]); ok && strings.TrimSpace(have) == "" {
			out = append(out, envChange{file: e.file, scope: e.scope, key: k[1], value: e.value, wasEmpty: true})
		}
	}
	return out
}

// mergeEnvChanges joins the lists, a change from the diff winning, sorted by
// file and name.
func mergeEnvChanges(lists ...[]envChange) []envChange {
	seen := map[[2]string]bool{}
	var out []envChange
	for _, l := range lists {
		for _, c := range l {
			k := [2]string{c.scope, c.key}
			if !seen[k] {
				seen[k] = true
				out = append(out, c)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].key < out[j].key
	})
	return out
}

// exact finds a value stored for exactly this scope.
func (v values) exact(scope, key string) (string, bool) {
	m := v.shared
	if scope != "" {
		m = v.perSvc[scope]
	}
	val, ok := m[key]
	return val, ok
}

// applyEnvChanges stores the values, hides them in the rest of the log, and
// reloads the run's values so this deploy uses them.
func (r *run) applyEnvChanges(ctx context.Context, changes []envChange) error {
	ids := map[string]int64{"": 0}
	for _, s := range r.services {
		ids[s.Name] = s.ID
	}
	existing, err := r.Store.ListEnvVars(ctx, r.project.ID, r.env.Name)
	if err != nil {
		return err
	}
	type slot struct {
		service int64
		key     string
	}
	buildTime := map[slot]bool{}
	for _, v := range existing {
		buildTime[slot{v.ServiceID, v.Key}] = v.BuildTime
	}
	save := make([]core.EnvVar, 0, len(changes))
	var secrets []string
	for _, c := range changes {
		id, ok := ids[c.scope]
		if !ok {
			continue
		}
		sealed, err := r.Secrets.Seal([]byte(c.value))
		if err != nil {
			return errors.New("seal value")
		}
		bt, known := buildTime[slot{id, c.key}]
		if !known {
			bt = isPublicEnvKey(c.key)
		}
		save = append(save, core.EnvVar{ProjectID: r.project.ID, Env: r.env.Name, ServiceID: id, Key: c.key, Ciphertext: sealed, BuildTime: bt})
		secrets = append(secrets, c.value)
	}
	if len(save) == 0 {
		return nil
	}
	r.maskMore(secrets)
	if err := r.Store.UpsertEnvVars(ctx, save); err != nil {
		return err
	}
	if r.values, err = r.loadValues(ctx, r.project.ID, r.env.Name, r.services); err != nil {
		return err
	}
	r.say("Environment files changed since the last deploy. Updated in Shiplet (names only):")
	for _, line := range envChangeLines(changes) {
		r.say("%s", line)
	}
	return nil
}

// maskMore hides more values in the log, on top of the ones load already hides.
func (r *run) maskMore(values []string) {
	m := build.NewMasker(r.log, values)
	prev := r.closeLog
	r.log = m
	r.closeLog = func() error {
		err := m.Close()
		if prev != nil {
			err = errors.Join(err, prev())
		}
		return err
	}
}

// envChangeLines groups the changes by file, names only.
func envChangeLines(changes []envChange) []string {
	byFile := map[string][]string{}
	var files []string
	for _, c := range changes {
		if _, ok := byFile[c.file]; !ok {
			files = append(files, c.file)
		}
		tag := "changed"
		switch {
		case c.wasEmpty:
			tag = "was empty"
		case c.isNew:
			tag = "new"
		}
		byFile[c.file] = append(byFile[c.file], fmt.Sprintf("%s (%s)", c.key, tag))
	}
	sort.Strings(files)
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, "  "+f+": "+listNames(byFile[f]))
	}
	return out
}

func isPublicEnvKey(key string) bool {
	return strings.HasPrefix(key, "NEXT_PUBLIC_") || strings.HasPrefix(key, "VITE_")
}
