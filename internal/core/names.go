package core

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	slugRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	serviceRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$`)
	envKeyRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hostRe    = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	pathRe    = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+/\*$`)
)

// ValidSlug checks a project slug. "-dev" and "-prod" endings are reserved so
// that two projects can never share a host or Compose project name.
func ValidSlug(s string) error {
	if !slugRe.MatchString(s) || strings.Contains(s, "--") {
		return errors.New("use 1-40 lowercase letters, digits or single dashes")
	}
	if strings.HasSuffix(s, "-dev") || strings.HasSuffix(s, "-prod") {
		return errors.New(`names ending in "-dev" or "-prod" are reserved`)
	}
	return nil
}

// ValidServiceName checks a service name. "-blue" and "-green" endings are
// reserved for deploy slots.
func ValidServiceName(s string) error {
	if !serviceRe.MatchString(s) || strings.Contains(s, "--") {
		return errors.New("use 1-30 lowercase letters, digits or single dashes")
	}
	if strings.HasSuffix(s, "-blue") || strings.HasSuffix(s, "-green") {
		return errors.New(`names ending in "-blue" or "-green" are reserved`)
	}
	return nil
}

// ValidEnvKey checks an environment variable name.
func ValidEnvKey(s string) error {
	if len(s) > 256 || !envKeyRe.MatchString(s) {
		return errors.New("use letters, digits and underscores, not starting with a digit")
	}
	return nil
}

// ValidHost checks a lowercase DNS name. It is also the guard against Caddyfile
// injection, so keep it strict.
func ValidHost(s string) error {
	if len(s) > 253 || !hostRe.MatchString(s) {
		return errors.New("not a valid domain name")
	}
	return nil
}

// ValidRoutePath checks a path matcher: "" or "/api/*".
func ValidRoutePath(s string) error {
	if s != "" && (len(s) > 200 || !pathRe.MatchString(s)) {
		return errors.New(`use a path such as "/api/*"`)
	}
	return nil
}

// Host ports for web services. They sit below Linux's ephemeral range.
const (
	MinHostPort = 20000
	MaxHostPort = 21999
)

// ComposeProject is the Compose project name of an environment.
func ComposeProject(slug string, env EnvName) string {
	return fmt.Sprintf("shiplet-%s-%s", slug, env)
}

// ImageTag is the local tag for a built service. Slashes keep names with
// dashes from colliding.
func ImageTag(slug string, env EnvName, service, sha, buildHash string) string {
	return fmt.Sprintf("shiplet/%s/%s/%s:%.12s-%.8s", slug, env, service, sha, buildHash)
}

// DefaultHost is the automatic host for a service. The main service gets the
// bare project name. Everything stays one level below the base domain, because
// Cloudflare's free certificate covers only one level.
func DefaultHost(slug string, env EnvName, service string, main bool, base string) string {
	name := slug
	if !main {
		name += "-" + service
	}
	if env == EnvDev {
		name += "-dev"
	}
	return name + "." + base
}

// MainService picks the web service that gets the bare project host: a
// frontend when there is one, else the first. It returns "" without any.
func MainService(services []Service) string {
	first := ""
	for _, s := range services {
		if s.Type != ServiceWeb {
			continue
		}
		if s.Framework == FrameworkNext || s.Framework == FrameworkReact {
			return s.Name
		}
		switch s.Name {
		case "web", "frontend", "front", "client", "ui", "site", "www":
			return s.Name
		}
		if first == "" {
			first = s.Name
		}
	}
	return first
}
