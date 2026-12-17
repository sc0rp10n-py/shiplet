package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

const (
	maxBody       = 1 << 20
	maxValueBytes = 64 << 10
	maxVarsPerReq = 500
	maxServices   = 30
	maxCommandLen = 4096
	maxPathLen    = 500
)

// fieldErrors maps a JSON path such as "services[1].port" to a message.
type fieldErrors map[string]string

func (f fieldErrors) add(key, format string, args ...any) {
	if _, ok := f[key]; !ok { // the first message for a field is the useful one
		f[key] = fmt.Sprintf(format, args...)
	}
}

// decode reads a JSON body strictly: 1 MB at most, no unknown fields, no
// trailing data. It answers the request itself and returns false on failure.
// With optional set, an empty body is the same as {}.
func decode(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, e := dec.Token(); e != io.EOF {
			err = errors.New("unexpected data after the JSON value")
		}
	}
	if err == nil || (optional && errors.Is(err, io.EOF)) {
		return true
	}
	var tooBig *http.MaxBytesError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "the request is larger than 1 MB")
	case errors.As(err, &typeErr):
		key := typeErr.Field
		if key == "" {
			key = "body"
		}
		writeFields(w, http.StatusUnprocessableEntity, "invalid input", fieldErrors{key: "expected " + jsonKind(typeErr.Type.String())})
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		name := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		writeFields(w, http.StatusUnprocessableEntity, "invalid input", fieldErrors{name: "unknown field"})
	case errors.Is(err, io.EOF):
		writeError(w, http.StatusUnprocessableEntity, "the request needs a JSON body")
	default:
		writeError(w, http.StatusUnprocessableEntity, "the request body is not valid JSON")
	}
	return false
}

func jsonKind(goType string) string {
	switch {
	case strings.HasPrefix(goType, "int"), strings.HasPrefix(goType, "uint"):
		return "an integer"
	case strings.HasPrefix(goType, "float"):
		return "a number"
	case goType == "string":
		return "a string"
	case goType == "bool":
		return "true or false"
	case strings.HasPrefix(goType, "[]"):
		return "a list"
	}
	return "another type"
}

// ---------------------------------------------------------------- services

// serviceInput is ServiceInput from the contract. The scan result uses the
// same shape.
type serviceInput struct {
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Framework      string   `json:"framework"`
	Root           string   `json:"root"`
	Context        string   `json:"context"`
	Dockerfile     string   `json:"dockerfile"`
	BuildCommand   string   `json:"buildCommand"`
	StartCommand   string   `json:"startCommand"`
	ReleaseCommand string   `json:"releaseCommand"`
	Port           int      `json:"port"`
	HealthPath     string   `json:"healthPath"`
	Schedule       string   `json:"schedule"`
	WatchPaths     []string `json:"watchPaths"`
	MemoryMB       int      `json:"memoryMb"`
	CPUs           float64  `json:"cpus"`
}

func inputFromService(s core.Service) serviceInput {
	return serviceInput{
		Name: s.Name, Type: string(s.Type), Framework: string(s.Framework), Root: s.Root, Context: s.Context,
		Dockerfile: s.Dockerfile, BuildCommand: s.BuildCommand, StartCommand: s.StartCommand,
		ReleaseCommand: s.ReleaseCommand, Port: s.Port, HealthPath: s.HealthPath, Schedule: s.Schedule,
		WatchPaths: nonNil(s.WatchPaths), MemoryMB: s.MemoryMB, CPUs: s.CPUs,
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

var (
	serviceTypes = map[string]core.ServiceType{
		"web": core.ServiceWeb, "worker": core.ServiceWorker, "job": core.ServiceJob, "data": core.ServiceData,
	}
	frameworks = map[string]core.Framework{
		"nextjs": core.FrameworkNext, "react": core.FrameworkReact, "flask": core.FrameworkFlask,
		"fastapi": core.FrameworkFastAPI, "fastify": core.FrameworkFastify, "node": core.FrameworkNode,
		"python": core.FrameworkPython, "dockerfile": core.FrameworkDocker, "image": core.FrameworkImage,
	}
)

// validate checks the input and returns the service. Problems are added to
// errs under prefix, e.g. "services[1]." (or "" for a single service).
func (in serviceInput) validate(prefix string, errs fieldErrors) core.Service {
	k := func(name string) string { return prefix + name }
	s := core.Service{
		Name: in.Name, Root: in.Root, Context: in.Context, Dockerfile: in.Dockerfile,
		BuildCommand: in.BuildCommand, StartCommand: in.StartCommand, ReleaseCommand: in.ReleaseCommand,
		Port: in.Port, HealthPath: in.HealthPath, Schedule: in.Schedule,
		MemoryMB: in.MemoryMB, CPUs: in.CPUs, WatchPaths: []string{},
	}
	if err := core.ValidServiceName(in.Name); err != nil {
		errs.add(k("name"), "%s", err)
	}
	typ, ok := serviceTypes[in.Type]
	if !ok {
		errs.add(k("type"), "use web, worker, job or data")
	}
	s.Type = typ
	fw, ok := frameworks[in.Framework]
	if !ok {
		errs.add(k("framework"), "unknown framework")
	}
	s.Framework = fw

	if s.Root == "" {
		s.Root = "."
	}
	if s.Context == "" {
		s.Context = "."
	}
	for name, p := range map[string]string{"root": s.Root, "context": s.Context} {
		if err := validRepoPath(p); err != nil {
			errs.add(k(name), "%s", err)
		}
	}
	if s.Dockerfile != "" {
		if err := validRepoPath(s.Dockerfile); err != nil {
			errs.add(k("dockerfile"), "%s", err)
		} else if fw != core.FrameworkDocker {
			errs.add(k("dockerfile"), "only used with the dockerfile framework")
		}
	}
	for name, c := range map[string]string{"buildCommand": s.BuildCommand, "startCommand": s.StartCommand, "releaseCommand": s.ReleaseCommand} {
		if err := validCommand(c); err != nil {
			errs.add(k(name), "%s", err)
		}
	}

	switch {
	case s.Port < 0 || s.Port > 65535:
		errs.add(k("port"), "use a port from 1 to 65535")
	case s.Port == 0 && typ == core.ServiceWeb:
		errs.add(k("port"), "a web service needs a port")
	}
	if s.HealthPath == "" {
		s.HealthPath = "/"
	}
	if err := validHealthPath(s.HealthPath); err != nil {
		errs.add(k("healthPath"), "%s", err)
	}

	if s.Schedule != "" {
		if typ != core.ServiceJob {
			errs.add(k("schedule"), "only jobs can have a schedule")
		} else if _, err := cron.ParseStandard(s.Schedule); err != nil {
			errs.add(k("schedule"), `not a valid cron schedule, use 5 fields such as "0 3 * * *"`)
		}
	}

	if len(in.WatchPaths) > 50 {
		errs.add(k("watchPaths"), "at most 50 paths")
	}
	for i, p := range in.WatchPaths {
		if err := validRepoPath(p); err != nil {
			errs.add(fmt.Sprintf("%swatchPaths[%d]", prefix, i), "%s", err)
			continue
		}
		s.WatchPaths = append(s.WatchPaths, p)
	}

	if s.MemoryMB != 0 && (s.MemoryMB < 32 || s.MemoryMB > 65536) {
		errs.add(k("memoryMb"), "use 0 for the default, or 32 to 65536")
	}
	if s.CPUs != 0 && !(s.CPUs >= 0.05 && s.CPUs <= 64) {
		errs.add(k("cpus"), "use 0 for the default, or 0.05 to 64")
	}
	return s
}

// validRepoPath accepts a relative, slash separated path inside the repo.
func validRepoPath(p string) error {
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

func validCommand(c string) error {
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

func validHealthPath(p string) error {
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

// validBranch follows git check-ref-format for a branch name.
func validBranch(b string) error {
	bad := errors.New("not a valid git branch name")
	switch {
	case b == "" || b == "@" || len(b) > 255 || !utf8.ValidString(b):
		return bad
	case strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, "."):
		return bad
	case strings.Contains(b, "..") || strings.Contains(b, "@{") || strings.Contains(b, "//"):
		return bad
	}
	for _, r := range b {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return bad
		}
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return bad
		}
	}
	return nil
}

// isPublicKey reports whether a variable ends up in the visitor's browser.
func isPublicKey(key string) bool {
	return strings.HasPrefix(key, "NEXT_PUBLIC_") || strings.HasPrefix(key, "VITE_")
}

func validValue(v string) error {
	if len(v) > maxValueBytes {
		return errors.New("value is larger than 64 KB")
	}
	if strings.ContainsRune(v, 0) {
		return errors.New("value must not contain a NUL byte")
	}
	return nil
}
