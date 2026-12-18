package rollout

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
)

// reportEnvFiles compares the .env files of the checkout with the values
// stored in Shiplet and says what differs in the deploy log. It changes
// nothing: values come from the dashboard, and a push must not overwrite one
// someone fixed there with a blank from a template file. It never fails the
// deploy.
//
// Like syncConfig it skips rollbacks and the redeploy after a settings change.
// Compose projects read their env_file entries from the checkout on every
// deploy, so there is nothing to compare.
func (r *run) reportEnvFiles(_ context.Context) error {
	switch {
	case r.project.ComposeFile != "", r.dep.RollbackOf != 0, r.dep.Trigger == core.TriggerConfig, r.dep.Trigger == core.TriggerRollback:
		return nil
	}
	root, err := os.OpenRoot(r.checkout)
	if err != nil {
		return nil
	}
	defer root.Close()
	srcs, err := scan.FindEnvFiles(root.FS())
	if err != nil {
		return nil
	}
	for _, line := range envFileDrift(srcs, r.env.Name, r.services, r.values) {
		r.say("%s", line)
	}
	return nil
}

// maxDriftKeys bounds how many names one log line lists.
const maxDriftKeys = 10

// envFileDrift lists, for the files that stand for env, the names Shiplet has
// no value for and the names it holds empty while the file has a value. It
// never includes a value. Files come in load order, so a later file wins, the
// same as when the import reads them.
func envFileDrift(srcs []scan.EnvSource, env core.EnvName, services []core.Service, vals values) []string {
	final := finalEnvValues(srcs, env, services)
	missing, filled := map[string][]string{}, map[string][]string{}
	for k, e := range final {
		have, ok := vals.lookup(e.scope, k[1])
		switch {
		case !ok:
			missing[e.file] = append(missing[e.file], k[1])
		case strings.TrimSpace(have) == "" && strings.TrimSpace(e.value) != "":
			filled[e.file] = append(filled[e.file], k[1])
		}
	}
	if len(missing) == 0 && len(filled) == 0 {
		return nil
	}

	out := []string{"Environment files in the repository differ from the values in Shiplet. Nothing was changed."}
	for _, file := range sortedKeys(missing, filled) {
		if keys := missing[file]; len(keys) > 0 {
			out = append(out, fmt.Sprintf("  %s: %s with no value in Shiplet: %s", file, plural(len(keys), "name"), listNames(keys)))
		}
		if keys := filled[file]; len(keys) > 0 {
			out = append(out, fmt.Sprintf("  %s: %s empty in Shiplet but filled in the file: %s", file, plural(len(keys), "name"), listNames(keys)))
		}
	}
	return append(out, "Add or fix them on the Environment tab, then redeploy, if the app needs them.")
}

// envEntry is the value a repository gives one name for one scope.
type envEntry struct {
	file, scope, value string
}

// finalEnvValues is what the files that stand for env give each name, by
// scope ("" is shared) and name. Files come in load order, so a later file
// wins. A file in a folder no service lives in is left out.
func finalEnvValues(srcs []scan.EnvSource, env core.EnvName, services []core.Service) map[[2]string]envEntry {
	kind := core.EnvFileProd
	if env == core.EnvDev {
		kind = core.EnvFileDev
	}
	final := map[[2]string]envEntry{}
	for _, s := range srcs {
		if s.Kind != kind {
			continue
		}
		scope, ok := envFileScope(s.Dir, services)
		if !ok {
			continue
		}
		for _, p := range s.Pairs {
			final[[2]string{scope, p.Key}] = envEntry{file: s.Path, scope: scope, value: p.Value}
		}
	}
	return final
}

// lookup finds a stored value the way a service would see it: its own, then
// the shared ones. For a shared scope, a value kept for any service counts, so
// a name that was moved to one service is not reported as missing.
func (v values) lookup(scope, key string) (string, bool) {
	if scope != "" {
		if val, ok := v.perSvc[scope][key]; ok {
			return val, true
		}
	}
	if val, ok := v.shared[key]; ok {
		return val, true
	}
	if scope == "" {
		for _, m := range v.perSvc {
			if val, ok := m[key]; ok {
				return val, true
			}
		}
	}
	return "", false
}

// envFileScope says which service a file belongs to: "" is shared by all
// services, for a file at the repo root. ok is false for a folder no service
// lives in. The deepest service folder wins.
func envFileScope(dir string, services []core.Service) (scope string, ok bool) {
	if dir == "." {
		return "", true
	}
	best := -1
	for _, s := range services {
		root := s.Root
		if root == "" || root == "." {
			continue
		}
		if (dir == root || strings.HasPrefix(dir, root+"/")) && len(root) > best {
			scope, ok, best = s.Name, true, len(root)
		}
	}
	return scope, ok
}

func sortedKeys(maps ...map[string][]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range maps {
		for k, keys := range m {
			sort.Strings(keys)
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

func listNames(keys []string) string {
	if len(keys) <= maxDriftKeys {
		return strings.Join(keys, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(keys[:maxDriftKeys], ", "), len(keys)-maxDriftKeys)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
