// Package config reads settings from the environment (see .env.example).
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// Config holds settings for both processes. Each reads what it needs.
type Config struct {
	BaseDomain    string
	DashboardHost string
	// Scheme is "https", or "http" for local testing without certificates.
	Scheme  string
	DataDir string
	// ConfigDir holds keys and policy.yml.
	ConfigDir string
	CaddyDir  string
	WebPort   int
	// ServerIPs are the server's public addresses, for the DNS check. Empty
	// means the worker looks at the network interfaces.
	ServerIPs []string

	BuildMemoryMB int
	BuildCPUs     float64
	AppMemoryMB   int
	AppCPUs       float64
}

// Load reads and checks the environment.
func Load() (Config, error) {
	c := Config{
		BaseDomain:    strings.ToLower(os.Getenv("BASE_DOMAIN")),
		DashboardHost: strings.ToLower(os.Getenv("DASHBOARD_HOST")),
		Scheme:        str("SCHEME", "https"),
		DataDir:       str("DATA_DIR", "/var/lib/shiplet"),
		ConfigDir:     str("CONFIG_DIR", "/etc/shiplet"),
		CaddyDir:      str("CADDY_DIR", "/opt/caddy"),
	}
	var errs []error
	if err := core.ValidHost(c.BaseDomain); err != nil {
		errs = append(errs, fmt.Errorf("BASE_DOMAIN %q: %w", c.BaseDomain, err))
	}
	if c.DashboardHost == "" {
		c.DashboardHost = "shiplet." + c.BaseDomain
	}
	if err := core.ValidHost(c.DashboardHost); err != nil {
		errs = append(errs, fmt.Errorf("DASHBOARD_HOST %q: %w", c.DashboardHost, err))
	}
	if c.Scheme != "https" && c.Scheme != "http" {
		errs = append(errs, errors.New("SCHEME must be https or http"))
	}
	for name, dir := range map[string]string{"DATA_DIR": c.DataDir, "CONFIG_DIR": c.ConfigDir, "CADDY_DIR": c.CaddyDir} {
		if !filepath.IsAbs(dir) {
			errs = append(errs, fmt.Errorf("%s must be an absolute path", name))
		}
	}
	for _, s := range strings.FieldsFunc(os.Getenv("SERVER_IPS"), func(r rune) bool { return r == ',' || r == ' ' }) {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("SERVER_IPS: %q is not an IP address", s))
			continue
		}
		c.ServerIPs = append(c.ServerIPs, ip.String())
	}
	num := func(name string, def, min float64) float64 {
		s := os.Getenv(name)
		if s == "" {
			return def
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || !(v >= min) || v > 1<<30 {
			errs = append(errs, fmt.Errorf("%s: %q is not a number of at least %v", name, s, min))
		}
		return v
	}
	c.WebPort = int(num("WEB_PORT", 7474, 1))
	c.BuildMemoryMB = int(num("BUILD_MEMORY_MB", 2048, 256))
	c.BuildCPUs = num("BUILD_CPUS", 2, 0.1)
	c.AppMemoryMB = int(num("APP_MEMORY_MB", 512, 16))
	c.AppCPUs = num("APP_CPUS", 1, 0.01)
	return c, errors.Join(errs...)
}

func str(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// DashboardURL is the dashboard's origin, without a trailing slash.
func (c Config) DashboardURL() string { return c.Scheme + "://" + c.DashboardHost }

// CaddyScheme is what caddy.Options expects.
func (c Config) CaddyScheme() string {
	if c.Scheme == "http" {
		return "http"
	}
	return ""
}

// Shared is visible to both processes. The web process can write only to its
// db folder.
func (c Config) Shared() string   { return filepath.Join(c.DataDir, "shared") }
func (c Config) Database() string { return filepath.Join(c.Shared(), "db", "shiplet.db") }
func (c Config) LogDir() string   { return filepath.Join(c.Shared(), "logs") }

// WorkDir belongs to the worker alone.
func (c Config) WorkDir() string    { return filepath.Join(c.DataDir, "worker") }
func (c Config) PublicKey() string  { return filepath.Join(c.ConfigDir, "public.key") }
func (c Config) PrivateKey() string { return filepath.Join(c.ConfigDir, "private.key") }
func (c Config) PolicyFile() string { return filepath.Join(c.ConfigDir, "policy.yml") }
