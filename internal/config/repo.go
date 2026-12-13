package config

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// RepoFileName is the repository configuration file name.
const RepoFileName = "leyna.yaml"

// ProviderSettings holds nonsecret provider identifiers.
type ProviderSettings struct {
	ProjectID string `yaml:"projectId,omitempty"`
}

// RepoEnv maps an environment name to a secret ID and, optionally, to a
// cloud project other than settings.projectId (for example a separate
// production project).
type RepoEnv struct {
	Secret    string `yaml:"secret"`
	ProjectID string `yaml:"projectId,omitempty"`
}

// Repo is a parsed leyna.yaml. It is untrusted data: it can only declare
// identifiers and required names.
type Repo struct {
	Schema       int                `yaml:"schema"`
	Project      string             `yaml:"project"`
	Provider     string             `yaml:"provider"`
	Settings     ProviderSettings   `yaml:"settings,omitempty"`
	Environments map[string]RepoEnv `yaml:"environments"`
	Required     []string           `yaml:"required"`

	// Path is where the file was found (not part of the file).
	Path string `yaml:"-"`
}

// EnvProjectID returns the effective cloud project of an environment.
func (r *Repo) EnvProjectID(env string) string {
	if e, ok := r.Environments[env]; ok && e.ProjectID != "" {
		return e.ProjectID
	}
	return r.Settings.ProjectID
}

// EnvNames returns the declared environment names, sorted.
func (r *Repo) EnvNames() []string {
	out := make([]string, 0, len(r.Environments))
	for k := range r.Environments {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ParseRepo parses and validates leyna.yaml bytes.
func ParseRepo(data []byte) (*Repo, error) {
	var r Repo
	if err := decodeStrict(data, MaxRepoConfigBytes, RepoFileName, &r); err != nil {
		return nil, err
	}
	if r.Schema != 1 {
		return nil, errs.Newf(errs.Config, "%s: unsupported schema %d (this version supports schema 1)", RepoFileName, r.Schema)
	}
	if !ValidProjectName(r.Project) {
		return nil, errs.Newf(errs.Config, "%s: project must be lowercase letters, digits and '-', at most 63 characters", RepoFileName)
	}
	if len(r.Environments) == 0 {
		return nil, errs.Newf(errs.Config, "%s: at least one environment is required", RepoFileName)
	}
	if len(r.Environments) > 16 {
		return nil, errs.Newf(errs.Config, "%s: at most 16 environments are supported", RepoFileName)
	}
	seen := map[string]string{}
	for _, name := range r.EnvNames() {
		e := r.Environments[name]
		if !ValidEnvName(name) {
			return nil, errs.Newf(errs.Config, "%s: environment name %q is invalid", RepoFileName, name)
		}
		if err := ValidateResource(r.Provider, r.EnvProjectID(name), e.Secret); err != nil {
			return nil, errs.Newf(errs.Config, "%s: environment %s: %s", RepoFileName, name, errs.Sanitize(err).Message)
		}
		key := r.EnvProjectID(name) + "/" + e.Secret
		if other, dup := seen[key]; dup {
			return nil, errs.Newf(errs.Config, "%s: environments %s and %s map to the same secret", RepoFileName, other, name)
		}
		seen[key] = name
	}
	if len(r.Required) > 1000 {
		return nil, errs.Newf(errs.Config, "%s: too many required names", RepoFileName)
	}
	dup := map[string]bool{}
	for _, n := range r.Required {
		if err := bundle.ValidName(n); err != nil {
			return nil, errs.Newf(errs.Config, "%s: required contains an invalid variable name", RepoFileName)
		}
		if bundle.IsProcessControl(n) || bundle.IsCredentialRouting(n) {
			return nil, errs.Newf(errs.Config, "%s: required name %s is reserved", RepoFileName, n)
		}
		if dup[n] {
			return nil, errs.Newf(errs.Config, "%s: required name %s is listed twice", RepoFileName, n)
		}
		dup[n] = true
	}
	return &r, nil
}

// LoadRepo reads a specific leyna.yaml path.
func LoadRepo(path string) (*Repo, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, errs.Wrap(errs.Config, err, "cannot resolve configuration path")
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot read %s", abs).WithHint("run leyna init in the application root or pass --config PATH")
	}
	if !fi.Mode().IsRegular() {
		return nil, errs.Newf(errs.Config, "%s is not a regular file", abs)
	}
	if fi.Size() > MaxRepoConfigBytes {
		return nil, errs.Newf(errs.Config, "%s is too large", abs)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot read %s", abs)
	}
	r, err := ParseRepo(data)
	if err != nil {
		return nil, err
	}
	r.Path = abs
	return r, nil
}

// FindRepo walks upward from dir to the Git root, inclusive, looking for
// leyna.yaml. Outside a Git repository only dir itself is checked.
func FindRepo(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", errs.Wrap(errs.Config, err, "cannot resolve working directory")
	}
	root := gitRoot(abs)
	cur := abs
	for {
		cand := filepath.Join(cur, RepoFileName)
		if fi, err := os.Lstat(cand); err == nil && fi.Mode().IsRegular() {
			return cand, nil
		}
		if root == "" || cur == root {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return "", errs.Newf(errs.Config, "no %s found between %s and the Git root", RepoFileName, abs).
		WithHint("run leyna init to create one, or pass --config PATH")
}

func gitRoot(dir string) string {
	cur := dir
	for {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}
