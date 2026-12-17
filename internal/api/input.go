package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/dotenv"
)

const (
	maxBody       = 1 << 20
	maxValueBytes = dotenv.MaxValueBytes
	maxVarsPerReq = 500
	maxServices   = 30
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
	s := core.Service{
		Name: in.Name, Root: in.Root, Context: in.Context, Dockerfile: in.Dockerfile,
		BuildCommand: in.BuildCommand, StartCommand: in.StartCommand, ReleaseCommand: in.ReleaseCommand,
		Port: in.Port, HealthPath: in.HealthPath, Schedule: in.Schedule,
		MemoryMB: in.MemoryMB, CPUs: in.CPUs, WatchPaths: []string{},
	}
	typ, ok := serviceTypes[in.Type]
	if !ok {
		errs.add(prefix+"type", "use web, worker, job or data")
	}
	s.Type = typ
	fw, ok := frameworks[in.Framework]
	if !ok {
		errs.add(prefix+"framework", "unknown framework")
	}
	s.Framework = fw

	if s.Root == "" {
		s.Root = "."
	}
	if s.Context == "" {
		s.Context = "."
	}
	if s.HealthPath == "" {
		s.HealthPath = "/"
	}
	s.WatchPaths = append(s.WatchPaths, in.WatchPaths...)
	for key, msg := range core.CheckService(s) {
		errs.add(prefix+key, "%s", msg)
	}
	return s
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
