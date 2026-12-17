// Package caddy publishes sites through the existing Caddy repo
// (scripts/site.sh and its "app" snippet).
package caddy

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// RenderOptions changes how a site file is written.
type RenderOptions struct {
	// Scheme is "" for automatic HTTPS, or "http" to write http://host
	// addresses, which is what local tests need.
	Scheme string
}

var (
	siteNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,58}[a-z0-9])?$`)
	authUserRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// Only $2a$ works: Go's bcrypt rewrites other prefixes when it compares,
	// so a $2y$ hash would never match. Cost above 14 would let one request
	// burn seconds of CPU.
	bcryptRe = regexp.MustCompile(`^\$2a\$(0[4-9]|1[0-4])\$[./A-Za-z0-9]{53}$`)
)

// ValidSiteName checks a site name (without the "shiplet-" prefix).
func ValidSiteName(name string) error {
	if !siteNameRe.MatchString(name) {
		return fmt.Errorf("invalid site name %q: use 1-60 lowercase letters, digits or single dashes", name)
	}
	return nil
}

// Render writes the Caddyfile for a site. It is pure and deterministic: hosts
// are sorted, and routes are written longest path first with the catch-all
// last. Caddy sorts routes by path length too, but it does not hurt to make
// the file say what it does.
//
// Every field ends up in a file that configures the whole proxy, so each one
// is checked against a strict pattern first.
func Render(site core.Site, opts RenderOptions) ([]byte, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	prefix := ""
	switch opts.Scheme {
	case "":
	case "http":
		prefix = "http://"
	default:
		return nil, fmt.Errorf("unsupported scheme %q: use \"\" or \"http\"", opts.Scheme)
	}

	hosts := append([]core.SiteHost(nil), site.Hosts...)
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Host < hosts[j].Host })

	var b bytes.Buffer
	fmt.Fprintf(&b, "# Managed by Shiplet (site %s). Changes are overwritten.\n", site.Name)
	for _, h := range hosts {
		b.WriteString("\n")
		writeHost(&b, prefix, h)
	}
	return b.Bytes(), nil
}

func writeHost(b *bytes.Buffer, prefix string, h core.SiteHost) {
	routes := append([]core.SiteRoute(nil), h.Routes...)
	sort.Slice(routes, func(i, j int) bool {
		if len(routes[i].Path) != len(routes[j].Path) {
			return len(routes[i].Path) > len(routes[j].Path)
		}
		return routes[i].Path < routes[j].Path
	})

	fmt.Fprintf(b, "%s%s {\n", prefix, h.Host)
	b.WriteString("\tencode zstd gzip\n")
	if h.AuthUser != "" {
		fmt.Fprintf(b, "\tbasic_auth {\n\t\t%s %s\n\t}\n", h.AuthUser, h.AuthHash)
	}
	for _, r := range routes {
		if r.Path == "" {
			fmt.Fprintf(b, "\timport app 127.0.0.1:%d\n", r.Port)
		} else {
			// "/api/*" alone does not match "/api".
			fmt.Fprintf(b, "\timport app %s 127.0.0.1:%d\n", r.Path, r.Port)
			fmt.Fprintf(b, "\timport app %s 127.0.0.1:%d\n", strings.TrimSuffix(r.Path, "/*"), r.Port)
		}
	}
	b.WriteString("}\n")
}

func validateSite(site core.Site) error {
	if err := ValidSiteName(site.Name); err != nil {
		return err
	}
	if len(site.Hosts) == 0 {
		return fmt.Errorf("site %s has no hosts", site.Name)
	}
	seenHost := map[string]bool{}
	for _, h := range site.Hosts {
		if err := core.ValidHost(h.Host); err != nil {
			return fmt.Errorf("host %q: %w", h.Host, err)
		}
		if seenHost[h.Host] {
			return fmt.Errorf("host %q is listed twice", h.Host)
		}
		seenHost[h.Host] = true
		if err := validateHost(h); err != nil {
			return fmt.Errorf("host %q: %w", h.Host, err)
		}
	}
	return nil
}

func validateHost(h core.SiteHost) error {
	if len(h.Routes) == 0 {
		return fmt.Errorf("no routes")
	}
	seenPath := map[string]bool{}
	for _, r := range h.Routes {
		if err := core.ValidRoutePath(r.Path); err != nil {
			return fmt.Errorf("path %q: %w", r.Path, err)
		}
		// Not injection, but such a matcher can never match a cleaned URL.
		if strings.Contains(r.Path+"/", "/./") || strings.Contains(r.Path+"/", "/../") {
			return fmt.Errorf("path %q: dot segments are not allowed", r.Path)
		}
		if r.Port < 1 || r.Port > 65535 {
			return fmt.Errorf("path %q: port %d is out of range 1-65535", r.Path, r.Port)
		}
		if seenPath[r.Path] {
			return fmt.Errorf("path %q is listed twice", r.Path)
		}
		seenPath[r.Path] = true
	}
	if (h.AuthUser == "") != (h.AuthHash == "") {
		return fmt.Errorf("basic auth needs both a user and a hash")
	}
	if h.AuthUser != "" {
		if !authUserRe.MatchString(h.AuthUser) {
			return fmt.Errorf("auth user: use 1-64 letters, digits, dots, dashes or underscores")
		}
		// The hash is never echoed back in errors.
		if !bcryptRe.MatchString(h.AuthHash) {
			return fmt.Errorf("auth hash is not a bcrypt hash")
		}
	}
	return nil
}
