package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// analyzeBuild decides whether the service is built by Shiplet and, when the
// Compose file has a build section, checks it and turns it into a ComposeBuild.
func (r *renderer) analyzeBuild(c *checker, p *plan) error {
	fw := p.svc.Framework
	b := p.cs.Build
	p.built = fw != core.FrameworkImage || b != nil
	name := p.svc.Name
	if p.built && r.in.Images[name] == "" {
		return fmt.Errorf("service %q is built but has no image", name)
	}
	if p.shares != "" && r.in.Images[p.shares] == "" {
		return fmt.Errorf("service %q uses the image built by %q, which has no image", name, p.shares)
	}
	if !p.built && p.shares == "" && r.in.Images[name] == "" && p.cs.Image == "" {
		return fmt.Errorf("service %q has no image", name)
	}
	if b == nil || !p.fromFile {
		return nil
	}

	notSupported := func(option string) {
		c.block("build."+option, "not supported by Shiplet builds")
	}
	if b.DockerfileInline != "" {
		notSupported("dockerfile_inline")
	}
	if len(b.Entitlements) > 0 {
		c.block("build.entitlements", "build entitlements reach the host and are not allowed")
	}
	if b.Privileged {
		c.block("build.privileged", "privileged builds are not allowed")
	}
	if len(b.SSH) > 0 {
		c.block("build.ssh", "SSH forwarding into builds is not allowed")
	}
	if len(b.Secrets) > 0 {
		c.block("build.secrets", "build secrets are not supported; use build-time values in Shiplet")
	}
	if len(b.Tags) > 0 {
		c.block("build.tags", "extra image tags are not allowed")
	}
	switch b.Network {
	case "", "default", "none":
	case "host":
		c.block("build.network", "host network during build is not allowed")
	default:
		c.block("build.network", fmt.Sprintf("build network %q is not supported", b.Network))
	}
	for k, v := range b.AdditionalContexts {
		if !strings.Contains(v, "://") && filepath.IsAbs(v) {
			if _, err := confine(r.root, v); err != nil {
				c.block("build.additional_contexts."+k, "reaches outside the repository")
				continue
			}
		}
		notSupported("additional_contexts." + k)
	}

	cb := &core.ComposeBuild{Target: b.Target}
	ctxDir := b.Context
	if ctxDir == "" || !filepath.IsAbs(ctxDir) {
		c.block("build.context", "remote or relative build contexts are not supported")
		return nil
	}
	realCtx, err := confine(r.root, ctxDir)
	if err != nil {
		c.block("build.context", err.Error())
		return nil
	}
	if st, err := os.Stat(realCtx); err != nil || !st.IsDir() {
		c.block("build.context", "build context is not a folder")
		return nil
	}
	df := b.Dockerfile
	if df == "" {
		df = "Dockerfile"
	}
	dfPath := df
	if !filepath.IsAbs(dfPath) {
		dfPath = filepath.Join(ctxDir, df)
	}
	realDf, err := confine(r.root, dfPath)
	if err != nil {
		c.block("build.dockerfile", err.Error())
		return nil
	}
	if st, err := os.Stat(realDf); err != nil || !st.Mode().IsRegular() {
		c.block("build.dockerfile", "Dockerfile does not exist")
		return nil
	}
	cb.Context, cb.Dockerfile = realCtx, realDf

	if len(b.Args) > 0 {
		cb.Args = map[string]string{}
		for k, v := range b.Args {
			switch {
			case v != nil:
				cb.Args[k] = *v
			default:
				if pv, ok := p.env[k]; ok {
					cb.Args[k] = pv
				} else {
					r.warn("%s: build arg %s has no value and was removed", name, k)
				}
			}
		}
	}
	for _, d := range []struct {
		set  bool
		name string
	}{
		{len(b.CacheFrom) > 0, "cache_from"}, {len(b.CacheTo) > 0, "cache_to"},
		{len(b.Labels) > 0, "labels"}, {len(b.Platforms) > 0, "platforms"},
		{b.Provenance != "", "provenance"}, {b.SBOM != "", "sbom"},
		{b.NoCache || len(b.NoCacheFilter) > 0, "no_cache"}, {b.Pull, "pull"},
		{len(b.ExtraHosts) > 0, "extra_hosts"}, {b.Isolation != "", "isolation"},
		{b.ShmSize != 0, "shm_size"}, {len(b.Ulimits) > 0, "ulimits"},
		{b.Network != "", "network"},
	} {
		if d.set {
			r.warn("%s: build.%s is ignored", name, d.name)
		}
	}
	p.build = cb
	return nil
}
