package compose

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const maskText = "HIDDEN"

// topLevel adds the networks, volumes, secrets and configs the services use.
func (r *renderer) topLevel(project *types.Project) error {
	c := &checker{policy: r.in.Policy, root: r.root}
	for _, name := range sortedKeys(r.nets) {
		n := types.NetworkConfig{}
		if r.base != nil {
			base, ok := r.base.Networks[name]
			if !ok && name != "default" {
				continue
			}
			n = base
		}
		project.Networks[name] = types.NetworkConfig{
			Name:       keepName(n.Name, r.proj, name, bool(n.External)),
			Driver:     n.Driver,
			DriverOpts: n.DriverOpts,
			Ipam:       n.Ipam,
			External:   n.External,
			Internal:   n.Internal,
			Labels:     n.Labels,
			EnableIPv4: n.EnableIPv4,
			EnableIPv6: n.EnableIPv6,
		}
	}
	for _, name := range sortedKeys(r.vols) {
		var v types.VolumeConfig
		if r.base != nil {
			v = r.base.Volumes[name]
		}
		project.Volumes[name] = types.VolumeConfig{
			Name:       keepName(v.Name, r.proj, name, bool(v.External)),
			Driver:     v.Driver,
			DriverOpts: v.DriverOpts,
			External:   v.External,
			Labels:     v.Labels,
		}
	}
	for _, name := range sortedKeys(r.secrets) {
		f, err := r.fileObject(c, "secrets", name, types.FileObjectConfig(r.base.Secrets[name]))
		if err != nil {
			return err
		}
		project.Secrets[name] = types.SecretConfig(f)
	}
	for _, name := range sortedKeys(r.configs) {
		f, err := r.fileObject(c, "configs", name, types.FileObjectConfig(r.base.Configs[name]))
		if err != nil {
			return err
		}
		project.Configs[name] = types.ConfigObjConfig(f)
	}
	r.vios = append(r.vios, c.vios...)
	return nil
}

// keepName drops the name compose-go filled in; an explicit one only gets
// here when the policy allowed it.
func keepName(name, proj, key string, external bool) string {
	if explicitName(name, proj, key, external) {
		return name
	}
	return ""
}

// fileObject rewrites a top-level secret or config: files are copied, values
// come from the project's own variables only.
func (r *renderer) fileObject(c *checker, kind, name string, f types.FileObjectConfig) (types.FileObjectConfig, error) {
	out := types.FileObjectConfig{Labels: f.Labels, External: f.External}
	if bool(f.External) {
		out.Name = f.Name
		return out, nil
	}
	switch {
	case f.File != "":
		if r.root == "" {
			return out, fmt.Errorf("%s %q: file needs a Compose file", kind, name)
		}
		real, err := confine(r.root, f.File)
		if err != nil {
			c.block(kind+"."+name+".file", err.Error())
			return out, nil
		}
		if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() {
			return out, fmt.Errorf("%s %q: file %s does not exist", kind, name, repoRel(r.root, f.File))
		}
		dst, err := r.copyBind(real)
		if err != nil {
			return out, fmt.Errorf("%s %q: %w", kind, name, err)
		}
		out.File = dst
	case f.Environment != "" && kind == "secrets":
		// docker compose has no inline secrets and would read the variable
		// from its own process environment, so only files are possible.
		c.block(kind+"."+name+".environment", "secrets from variables are not supported; use a file or a service env value")
		return out, nil
	case f.Environment != "":
		if f.Content == "" {
			return out, fmt.Errorf("%s %q: variable %s is not set", kind, name, f.Environment)
		}
		out.Content = f.Content
	default:
		out.Content = f.Content
	}
	return out, nil
}

// encode produces the real and the masked YAML. Both escape "$", because
// docker compose interpolates the file again. The masked copy replaces every
// value from Shared and PerSvc in every string, however it is embedded.
func (r *renderer) encode(project *types.Project) (real, masked []byte, err error) {
	raw, err := project.MarshalYAML(types.WithSecretContent)
	if err != nil {
		return nil, nil, fmt.Errorf("encode compose file: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("re-read compose file: %w", err)
	}
	vals := r.secretValues()
	// Longest first, so a value that contains another is masked whole.
	sortByLenDesc(vals)

	maskedDoc := cloneNode(&doc)
	walkValues(maskedDoc, func(n *yaml.Node) {
		if n.Tag != "!!str" && n.Tag != "" {
			return
		}
		s := n.Value
		for _, v := range vals {
			s = strings.ReplaceAll(s, v, maskText)
		}
		if s != n.Value {
			n.Value = s
			if n.Style == 0 {
				n.Style = yaml.DoubleQuotedStyle
			}
		}
	})
	esc := func(n *yaml.Node) {
		if strings.Contains(n.Value, "$") {
			n.Value = strings.ReplaceAll(n.Value, "$", "$$")
		}
	}
	walkValues(&doc, esc)
	walkValues(maskedDoc, esc)
	if real, err = emit(&doc); err != nil {
		return nil, nil, err
	}
	if masked, err = emit(maskedDoc); err != nil {
		return nil, nil, err
	}
	return real, masked, nil
}

func emit(n *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, fmt.Errorf("encode compose file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cloneNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, ch := range n.Content {
		c.Content[i] = cloneNode(ch)
	}
	return &c
}

// walkValues visits every scalar that is a value, not a mapping key.
func walkValues(n *yaml.Node, fn func(*yaml.Node)) {
	switch n.Kind {
	case yaml.ScalarNode:
		fn(n)
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			walkValues(n.Content[i], fn)
		}
	default:
		for _, ch := range n.Content {
			walkValues(ch, fn)
		}
	}
}

func sortByLenDesc(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && (len(s[j]) > len(s[j-1]) || (len(s[j]) == len(s[j-1]) && s[j] < s[j-1])); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
