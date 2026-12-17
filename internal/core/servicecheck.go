package core

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
)

const (
	maxCommandLen = 4096
	maxPathLen    = 500
)

// ValidRepoPath accepts a relative, slash separated path inside the repo.
func ValidRepoPath(p string) error {
	switch {
	case p == "":
		return errors.New("must not be empty")
	case len(p) > maxPathLen:
		return errors.New("too long")
	case !utf8.ValidString(p):
		return errors.New("not valid text")
	case strings.HasPrefix(p, "/"):
		return errors.New("use a path relative to the repository")
	case strings.Contains(p, `\`):
		return errors.New("use slashes, not backslashes")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return errors.New(`must not contain ".."`)
		}
	}
	if path.Clean(p) == "" {
		return errors.New("not a valid path")
	}
	return nil
}

// ValidCommand accepts a single line of reasonable length.
func ValidCommand(c string) error {
	if len(c) > maxCommandLen {
		return errors.New("too long")
	}
	if strings.ContainsAny(c, "\x00\n\r") {
		return errors.New("must be a single line")
	}
	if !utf8.ValidString(c) {
		return errors.New("not valid text")
	}
	return nil
}

// ValidHealthPath accepts a URL path without spaces.
func ValidHealthPath(p string) error {
	if len(p) > 200 || !strings.HasPrefix(p, "/") {
		return errors.New(`start with "/" (at most 200 characters)`)
	}
	for _, r := range p {
		if r <= 0x20 || r == 0x7f {
			return errors.New("must not contain spaces or control characters")
		}
	}
	return nil
}

var (
	validTypes      = []ServiceType{ServiceWeb, ServiceWorker, ServiceJob, ServiceData}
	validFrameworks = []Framework{
		FrameworkNext, FrameworkReact, FrameworkFlask, FrameworkFastAPI, FrameworkFastify,
		FrameworkNode, FrameworkPython, FrameworkDocker, FrameworkImage,
	}
)

// CheckService returns a message for every field of s that is not acceptable,
// keyed by its JSON name ("port", "watchPaths[1]"). Empty means valid. It is
// the one set of rules for services typed in the dashboard and for services
// read from a repo's shiplet.json, which must never reach a build unchecked.
func CheckService(s Service) map[string]string {
	errs := map[string]string{}
	add := func(key, format string, args ...any) {
		if _, ok := errs[key]; !ok {
			errs[key] = fmt.Sprintf(format, args...)
		}
	}
	if err := ValidServiceName(s.Name); err != nil {
		add("name", "%s", err)
	}
	typeOK := false
	for _, t := range validTypes {
		typeOK = typeOK || t == s.Type
	}
	if !typeOK {
		add("type", "use web, worker, job or data")
	}
	fwOK := false
	for _, f := range validFrameworks {
		fwOK = fwOK || f == s.Framework
	}
	if !fwOK {
		add("framework", "unknown framework")
	}

	for name, p := range map[string]string{"root": s.Root, "context": s.Context} {
		if err := ValidRepoPath(p); err != nil {
			add(name, "%s", err)
		}
	}
	if s.Dockerfile != "" {
		if err := ValidRepoPath(s.Dockerfile); err != nil {
			add("dockerfile", "%s", err)
		} else if s.Framework != FrameworkDocker {
			add("dockerfile", "only used with the dockerfile framework")
		}
	}
	for name, c := range map[string]string{"buildCommand": s.BuildCommand, "startCommand": s.StartCommand, "releaseCommand": s.ReleaseCommand} {
		if err := ValidCommand(c); err != nil {
			add(name, "%s", err)
		}
	}

	switch {
	case s.Port < 0 || s.Port > 65535:
		add("port", "use a port from 1 to 65535")
	case s.Port == 0 && s.Type == ServiceWeb:
		add("port", "a web service needs a port")
	}
	if err := ValidHealthPath(s.HealthPath); err != nil {
		add("healthPath", "%s", err)
	}

	if s.Schedule != "" {
		if s.Type != ServiceJob {
			add("schedule", "only jobs can have a schedule")
		} else if _, err := cron.ParseStandard(s.Schedule); err != nil {
			add("schedule", `not a valid cron schedule, use 5 fields such as "0 3 * * *"`)
		}
	}

	if len(s.WatchPaths) > 50 {
		add("watchPaths", "at most 50 paths")
	}
	for i, p := range s.WatchPaths {
		if err := ValidRepoPath(p); err != nil {
			add(fmt.Sprintf("watchPaths[%d]", i), "%s", err)
		}
	}

	if s.MemoryMB != 0 && (s.MemoryMB < 32 || s.MemoryMB > 65536) {
		add("memoryMb", "use 0 for the default, or 32 to 65536")
	}
	if s.CPUs != 0 && !(s.CPUs >= 0.05 && s.CPUs <= 64) {
		add("cpus", "use 0 for the default, or 0.05 to 64")
	}
	return errs
}
