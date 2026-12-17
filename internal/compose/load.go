package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/consts"
	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const maxIncludeDepth = 8

// loadSpec says what to load and with which variables.
type loadSpec struct {
	root        string // real path of the checkout
	file        string // absolute path of the Compose file, inside root
	env         map[string]string
	projectName string
}

// loaded is a Compose project plus what the loader noticed on the way.
type loaded struct {
	project  *types.Project
	warnings []string
	// unset lists variables that were used without a default and had no value.
	unset []string
}

// loadProject reads the Compose file with compose-go, with every file access
// confined to spec.root and with spec.env as the only source of variables.
// It does not use compose-go's cli package, which reads the process
// environment and .env files.
func loadProject(ctx context.Context, spec loadSpec) (*loaded, error) {
	content, err := readConfined(spec.root, spec.file)
	if err != nil {
		return nil, fmt.Errorf("read compose file: %w", err)
	}
	res := &loaded{}
	seen := map[string]bool{}
	if err := scanIncludes(spec.root, spec.file, content, 0, seen, &res.warnings); err != nil {
		return nil, err
	}

	env := make(types.Mapping, len(spec.env)+1)
	for k, v := range spec.env {
		env[k] = v
	}
	details := types.ConfigDetails{
		WorkingDir:  filepath.Dir(spec.file),
		ConfigFiles: []types.ConfigFile{{Filename: spec.file, Content: content}},
		Environment: env,
	}
	rec := &recorder{missing: map[string]bool{}}
	cl := &confinedLoader{root: spec.root}
	project, err := loader.LoadWithContext(ctx, details, func(o *loader.Options) {
		o.SetProjectName(spec.projectName, true)
		o.Profiles = []string{"*"}
		o.SkipResolveEnvironment = true // env_file is read by us, confined
		o.SkipResolveLabels = true      // so is label_file
		o.ResourceLoaders = []loader.ResourceLoader{cl}
		o.Interpolate.Substitute = rec.substitute
	})
	if err != nil {
		return nil, fmt.Errorf("load compose file: %w", cleanErr(err, spec.root))
	}
	res.project = project
	res.warnings = append(res.warnings, cl.warnings...)
	for k := range rec.missing {
		res.unset = append(res.unset, k)
	}
	sort.Strings(res.unset)
	return res, nil
}

// cleanErr removes the checkout folder from error text.
func cleanErr(err error, root string) error {
	return &cleanedError{msg: strings.ReplaceAll(err.Error(), root+string(filepath.Separator), ""), err: err}
}

type cleanedError struct {
	msg string
	err error
}

func (e *cleanedError) Error() string { return e.msg }
func (e *cleanedError) Unwrap() error { return e.err }

// recorder wraps template substitution to learn which variables were used
// without a value and without a default. compose-go only logs those.
type recorder struct {
	missing map[string]bool
}

func (r *recorder) substitute(tmpl string, m template.Mapping) (string, error) {
	var missed []string
	wrapped := func(k string) (string, bool) {
		v, ok := m(k)
		if !ok {
			missed = append(missed, k)
		}
		return v, ok
	}
	out, err := template.SubstituteWithOptions(tmpl, wrapped, template.WithoutLogging)
	for _, k := range missed {
		if !hasOperator(tmpl, k) {
			r.missing[k] = true
		}
	}
	return out, err
}

// hasOperator reports whether tmpl uses ${name:-x}, ${name?x} and friends.
func hasOperator(tmpl, name string) bool {
	re := regexp.MustCompile(`\$\{` + regexp.QuoteMeta(name) + `:?[-+?]`)
	return re.MatchString(tmpl)
}

// confinedLoader serves include and extends files. compose-go would open any
// path; this one refuses everything that is not a file inside the checkout
// after symlink resolution, and every remote reference.
type confinedLoader struct {
	root     string
	last     string
	warnings []string
}

func (c *confinedLoader) Accept(string) bool { return true }

func (c *confinedLoader) Load(ctx context.Context, ref string) (string, error) {
	if strings.Contains(ref, "://") || strings.HasPrefix(ref, "git@") {
		return "", fmt.Errorf("remote resource %q is not allowed", ref)
	}
	cur, _ := ctx.Value(consts.ComposeFileKey{}).(string)
	abs := ref
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(filepath.Dir(cur), ref)
	}
	abs = filepath.Clean(abs)
	real, err := confine(c.root, abs)
	if err != nil {
		return "", fmt.Errorf("include or extends %q: %w", ref, err)
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("include or extends %q: not found", ref)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("include or extends %q: not a regular file", ref)
	}
	c.last = abs
	return abs, nil
}

// Dir is called right after Load for the same reference.
func (c *confinedLoader) Dir(string) string { return filepath.Dir(c.last) }

// scanIncludes walks the include: entries of a Compose file before compose-go
// does. compose-go reads include env_file entries and a default .env next to
// each included file with plain os calls, which we cannot intercept, so the
// entries that could point outside the repo are checked here.
func scanIncludes(root, file string, content []byte, depth int, seen map[string]bool, warnings *[]string) error {
	if depth > maxIncludeDepth {
		return errors.New("include is nested too deeply")
	}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var doc struct {
			Include any `yaml:"include"`
		}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return nil // compose-go reports syntax errors
		}
		if doc.Include == nil {
			continue
		}
		list, ok := doc.Include.([]any)
		if !ok {
			return errors.New("include must be a list")
		}
		for _, item := range list {
			if err := scanInclude(root, file, item, depth, seen, warnings); err != nil {
				return err
			}
		}
	}
}

func scanInclude(root, file string, item any, depth int, seen map[string]bool, warnings *[]string) error {
	var paths []string
	switch v := item.(type) {
	case string:
		paths = []string{v}
	case map[string]any:
		for k := range v {
			if k != "path" {
				return fmt.Errorf("include option %q is not supported; set values in Shiplet instead", k)
			}
		}
		switch p := v["path"].(type) {
		case string:
			paths = []string{p}
		case []any:
			for _, e := range p {
				s, ok := e.(string)
				if !ok {
					return errors.New("include path must be text")
				}
				paths = append(paths, s)
			}
		default:
			return errors.New("include path must be text or a list")
		}
	default:
		return errors.New("include entry must be text or a mapping")
	}
	for i, p := range paths {
		if strings.Contains(p, "$") {
			return errors.New("variables in include paths are not supported")
		}
		if strings.Contains(p, "://") || strings.HasPrefix(p, "git@") {
			return fmt.Errorf("remote include %q is not allowed", p)
		}
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(filepath.Dir(file), p)
		}
		abs = filepath.Clean(abs)
		content, err := readConfined(root, abs)
		if err != nil {
			return fmt.Errorf("include %q: %w", p, err)
		}
		if i == 0 {
			if err := checkDotEnv(root, filepath.Dir(abs), warnings); err != nil {
				return err
			}
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		if err := scanIncludes(root, abs, content, depth+1, seen, warnings); err != nil {
			return err
		}
	}
	return nil
}

// checkDotEnv covers the .env file compose-go loads next to an included file.
func checkDotEnv(root, dir string, warnings *[]string) error {
	p := filepath.Join(dir, ".env")
	if _, err := os.Lstat(p); err != nil {
		return nil
	}
	if _, err := confine(root, p); err != nil {
		return fmt.Errorf("included project .env: %w", err)
	}
	*warnings = append(*warnings, fmt.Sprintf("%s is loaded by Compose for an included file; its values are not managed by Shiplet", repoRel(root, p)))
	return nil
}

// readEnvFile parses one env_file entry. Missing files give ok=false.
func readEnvFile(root string, ef types.EnvFile, lookup func(string) (string, bool)) (vars map[string]string, ok bool, err error) {
	if _, err := confine(root, ef.Path); err != nil {
		return nil, false, fmt.Errorf("env_file: %w", err)
	}
	if _, err := os.Lstat(ef.Path); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	b, err := readConfined(root, ef.Path)
	if err != nil {
		return nil, false, fmt.Errorf("env_file: %w", err)
	}
	vars = map[string]string{}
	if err := dotenv.ParseWithFormat(bytes.NewReader(b), repoRel(root, ef.Path), vars, lookup, ef.Format); err != nil {
		return nil, false, fmt.Errorf("env_file %s: %w", repoRel(root, ef.Path), err)
	}
	return vars, true, nil
}
