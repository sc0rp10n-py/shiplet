package rollout

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// values are the decrypted environment variables of one environment.
type values struct {
	shared map[string]string
	perSvc map[string]map[string]string
	// Subsets that are also available while building.
	sharedBuild map[string]string
	perSvcBuild map[string]map[string]string
}

func (e *Engine) loadValues(ctx context.Context, projectID int64, env core.EnvName, services []core.Service) (values, error) {
	v := values{
		shared: map[string]string{}, sharedBuild: map[string]string{},
		perSvc: map[string]map[string]string{}, perSvcBuild: map[string]map[string]string{},
	}
	names := map[int64]string{}
	for _, s := range services {
		names[s.ID] = s.Name
		v.perSvc[s.Name], v.perSvcBuild[s.Name] = map[string]string{}, map[string]string{}
	}
	vars, err := e.Store.ListEnvVars(ctx, projectID, env)
	if err != nil {
		return v, err
	}
	for _, ev := range vars {
		plain, err := e.Secrets.Open(ev.Ciphertext)
		if err != nil {
			return v, fmt.Errorf("cannot decrypt %s: was the server's key replaced?", ev.Key)
		}
		run, build := v.shared, v.sharedBuild
		if ev.ServiceID != 0 {
			name, ok := names[ev.ServiceID]
			if !ok {
				continue
			}
			run, build = v.perSvc[name], v.perSvcBuild[name]
		}
		run[ev.Key] = string(plain)
		if ev.BuildTime {
			build[ev.Key] = string(plain)
		}
	}
	return v, nil
}

func (v values) buildFor(service string) map[string]string {
	out := maps.Clone(v.sharedBuild)
	maps.Copy(out, v.perSvcBuild[service])
	// A build-time shared value must not leak past a runtime-only override.
	for k := range v.perSvc[service] {
		if _, ok := v.perSvcBuild[service][k]; !ok {
			delete(out, k)
		}
	}
	return out
}

// secrets lists values to hide in logs. Very common words are left out:
// masking every "true" or "production" makes a log unreadable and protects
// nothing.
func (v values) secrets() []string {
	var out []string
	add := func(m map[string]string) {
		for _, s := range m {
			if len(s) >= 4 && !plainWord[strings.ToLower(s)] {
				out = append(out, s)
			}
		}
	}
	add(v.shared)
	for _, m := range v.perSvc {
		add(m)
	}
	return out
}

var plainWord = map[string]bool{
	"true": true, "false": true, "none": true, "null": true, "info": true, "debug": true,
	"warn": true, "error": true, "production": true, "development": true, "staging": true,
	"prod": true, "test": true, "localhost": true, "127.0.0.1": true, "0.0.0.0": true,
	"3000": true, "5432": true, "6379": true, "8000": true, "8080": true, "http": true, "https": true,
}

func (e *Engine) removeFiles(ctx context.Context, slug string, env core.EnvName, deleteData bool) error {
	key := slug + "-" + string(env)
	errs := []error{os.RemoveAll(filepath.Join(e.WorkDir, "binds", key))}
	if deleteData {
		errs = append(errs, os.RemoveAll(filepath.Join(e.WorkDir, "data", key)))
	}
	list, err := e.Docker.Output(ctx, "image", "ls", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+imagePrefix(slug, env)+"*")
	errs = append(errs, err)
	for _, img := range strings.Fields(list) {
		errs = append(errs, e.Builder.RemoveImage(ctx, img))
	}
	return errors.Join(errs...)
}
