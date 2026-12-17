package rollout

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
)

// syncConfig applies the checkout's shiplet.json to the project's services
// before anything is built, so a push can change a port or a command.
//
// Only deploys that start from the repo do this: not rollbacks, and not the
// redeploy after a settings change in the dashboard, which would undo the
// change at once. Only prod does it, because both environments share one set
// of services and a dev branch must not rewrite prod's settings.
func (r *run) syncConfig(ctx context.Context) error {
	switch {
	case r.dep.RollbackOf != 0, r.dep.Trigger == core.TriggerConfig, r.dep.Trigger == core.TriggerRollback:
		return nil
	}
	return r.applyConfig(ctx, true)
}

// applyConfig reads shiplet.json from the checkout and updates r.services.
// With persist set the changes are also saved.
func (r *run) applyConfig(ctx context.Context, persist bool) error {
	if r.env.Name != core.EnvProd || r.project.ComposeFile != "" {
		return nil
	}
	root, err := os.OpenRoot(r.checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	synced, err := scan.Sync(root.FS(), r.services)
	if err != nil {
		return err
	}
	if !synced.Found {
		return nil
	}
	for _, n := range synced.Notes {
		r.say("%s", n)
	}
	for i, s := range synced.Services {
		old := r.services[i]
		changed := changedFields(old, s)
		if len(changed) == 0 {
			continue
		}
		if problems := core.CheckService(s); len(problems) > 0 {
			return fmt.Errorf("%s: %s: %s", core.ConfigFileName, s.Name, firstProblem(problems))
		}
		r.say("%s changes %s of %s", core.ConfigFileName, strings.Join(changed, ", "), s.Name)
		if persist {
			if s, err = r.Store.UpdateService(ctx, s); err != nil {
				return err
			}
		}
		r.services[i] = s
		r.byName[s.Name] = s
	}
	return nil
}

// firstProblem is the message of the alphabetically first bad field.
func firstProblem(problems map[string]string) string {
	keys := make([]string, 0, len(problems))
	for k := range problems {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0] + ": " + problems[keys[0]]
}

// changedFields names the settings that differ between two versions of a
// service, by their JSON names.
func changedFields(a, b core.Service) []string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	var out []string
	for i := 0; i < va.NumField(); i++ {
		f := va.Type().Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || name == "id" || name == "projectId" {
			continue
		}
		x, y := va.Field(i).Interface(), vb.Field(i).Interface()
		if xs, ok := x.([]string); ok {
			if slices.Equal(xs, y.([]string)) {
				continue
			}
		} else if reflect.DeepEqual(x, y) {
			continue
		}
		out = append(out, name)
	}
	return out
}
