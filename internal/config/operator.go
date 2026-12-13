package config

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// TrustedEnv is an operator-confirmed environment mapping.
type TrustedEnv struct {
	Secret     string `yaml:"secret"`
	ProjectID  string `yaml:"projectId,omitempty"` // overrides the project's projectId
	Production bool   `yaml:"production"`
}

// TrustedProject is an operator-confirmed project-to-resource mapping. Trust
// is bound to the full provider, cloud project and secret IDs.
type TrustedProject struct {
	Provider             string                `yaml:"provider"`
	ProjectID            string                `yaml:"projectId,omitempty"`
	Environments         map[string]TrustedEnv `yaml:"environments"`
	Required             []string              `yaml:"required,omitempty"`
	AllowCredentialNames []string              `yaml:"allowCredentialNames,omitempty"`
	Profile              string                `yaml:"profile,omitempty"`
	TrustedAt            string                `yaml:"trustedAt,omitempty"`
	Source               string                `yaml:"source,omitempty"`
}

// EnvProjectID returns the effective cloud project of a trusted environment.
func (p TrustedProject) EnvProjectID(env string) string {
	if e, ok := p.Environments[env]; ok && e.ProjectID != "" {
		return e.ProjectID
	}
	return p.ProjectID
}

// Profile selects how Leyna obtains provider credentials. It never contains
// credentials.
type Profile struct {
	// Credentials is "adc" (Google Application Default Credentials, the
	// default) or "gcloud" (invoke the trusted gcloud CLI directly).
	Credentials string `yaml:"credentials,omitempty"`
	// GcloudPath is the absolute path of the trusted gcloud executable.
	GcloudPath string `yaml:"gcloudPath,omitempty"`
	// QuotaProject optionally sets the x-goog-user-project header.
	QuotaProject string `yaml:"quotaProject,omitempty"`
}

// MCPAllow is one operator-owned MCP allowlist entry.
type MCPAllow struct {
	Project         string   `yaml:"project"`
	Environments    []string `yaml:"environments"`
	AllowProduction bool     `yaml:"allowProduction,omitempty"`
}

// Operator is the trusted per-user configuration.
type Operator struct {
	Schema   int                       `yaml:"schema"`
	Projects map[string]TrustedProject `yaml:"projects,omitempty"`
	Profiles map[string]Profile        `yaml:"profiles,omitempty"`
	Backup   struct {
		Recipients []string `yaml:"recipients,omitempty"`
	} `yaml:"backup,omitempty"`
	UI struct {
		RevealSeconds int    `yaml:"revealSeconds,omitempty"`
		IdleMinutes   int    `yaml:"idleMinutes,omitempty"`
		Browser       string `yaml:"browser,omitempty"`
	} `yaml:"ui,omitempty"`
	MCP struct {
		Allow []MCPAllow `yaml:"allow,omitempty"`
	} `yaml:"mcp,omitempty"`
	// Fake enables the file-backed test provider for demos and tests.
	Fake struct {
		StoreDir string `yaml:"storeDir,omitempty"`
	} `yaml:"fake,omitempty"`

	path string
}

// Path returns the file path the configuration was loaded from.
func (o *Operator) Path() string { return o.path }

// OperatorDir returns the trusted operator configuration directory:
// $LEYNA_CONFIG_HOME, else <os.UserConfigDir>/leyna.
func OperatorDir() (string, error) {
	if d := os.Getenv("LEYNA_CONFIG_HOME"); d != "" {
		if !filepath.IsAbs(d) {
			return "", errs.New(errs.Config, "LEYNA_CONFIG_HOME must be an absolute path")
		}
		return filepath.Clean(d), nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", errs.Wrap(errs.Config, err, "cannot locate the user configuration directory")
	}
	return filepath.Join(d, "leyna"), nil
}

// LoadOperator loads the operator configuration, returning an empty one if
// the file does not exist.
func LoadOperator() (*Operator, error) {
	dir, err := OperatorDir()
	if err != nil {
		return nil, err
	}
	return LoadOperatorFile(filepath.Join(dir, "config.yaml"))
}

// LoadOperatorFile loads a specific operator configuration file.
func LoadOperatorFile(path string) (*Operator, error) {
	o := &Operator{Schema: 1, path: path}
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return o, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errs.Newf(errs.Config, "operator configuration %s is not a regular file", path)
	}
	if err := checkPrivate(path, fi); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot read %s", path)
	}
	if err := decodeStrict(data, MaxTrustedConfigBytes, "operator configuration", o); err != nil {
		return nil, err
	}
	o.path = path
	if err := o.validate(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *Operator) validate() error {
	if o.Schema != 1 {
		return errs.Newf(errs.Config, "operator configuration: unsupported schema %d", o.Schema)
	}
	for name, p := range o.Projects {
		if !ValidProjectName(name) {
			return errs.Newf(errs.Config, "operator configuration: invalid project name %q", name)
		}
		for env, e := range p.Environments {
			if !ValidEnvName(env) {
				return errs.Newf(errs.Config, "operator configuration: project %s: invalid environment %q", name, env)
			}
			if err := ValidateResource(p.Provider, p.EnvProjectID(env), e.Secret); err != nil {
				return errs.Newf(errs.Config, "operator configuration: project %s environment %s: %s", name, env, errs.Sanitize(err).Message)
			}
		}
		if err := bundle.ValidateAllowList(p.AllowCredentialNames); err != nil {
			return err
		}
		if p.Profile != "" {
			if _, ok := o.Profiles[p.Profile]; !ok {
				return errs.Newf(errs.Config, "operator configuration: project %s uses unknown profile %q", name, p.Profile)
			}
		}
	}
	for name, p := range o.Profiles {
		switch p.Credentials {
		case "", "adc", "gcloud":
		default:
			return errs.Newf(errs.Config, "operator configuration: profile %s: credentials must be adc or gcloud", name)
		}
		if p.GcloudPath != "" && !filepath.IsAbs(p.GcloudPath) {
			return errs.Newf(errs.Config, "operator configuration: profile %s: gcloudPath must be absolute", name)
		}
	}
	for _, a := range o.MCP.Allow {
		if _, ok := o.Projects[a.Project]; !ok {
			return errs.Newf(errs.Config, "operator configuration: mcp allow entry names untrusted project %q", a.Project)
		}
	}
	if o.Fake.StoreDir != "" && !filepath.IsAbs(o.Fake.StoreDir) {
		return errs.New(errs.Config, "operator configuration: fake.storeDir must be absolute")
	}
	return nil
}

// Save writes the configuration atomically with mode 0600.
func (o *Operator) Save() error {
	if o.path == "" {
		dir, err := OperatorDir()
		if err != nil {
			return err
		}
		o.path = filepath.Join(dir, "config.yaml")
	}
	if err := os.MkdirAll(filepath.Dir(o.path), 0o700); err != nil {
		return errs.Newf(errs.Config, "cannot create %s", filepath.Dir(o.path))
	}
	var buf bytes.Buffer
	buf.WriteString("# Leyna operator configuration. Trusted, local, never committed.\n# Contains identifiers only: no credentials or secret values.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(o); err != nil {
		return errs.Wrap(errs.Internal, err, "cannot encode operator configuration")
	}
	return WriteFileAtomic(o.path, buf.Bytes(), 0o600)
}

// ProfileFor returns the credentials profile for a trusted project.
func (o *Operator) ProfileFor(p TrustedProject) Profile {
	name := p.Profile
	if name == "" {
		name = "default"
	}
	return o.Profiles[name]
}

// ProjectNames returns trusted project names, sorted.
func (o *Operator) ProjectNames() []string {
	out := make([]string, 0, len(o.Projects))
	for k := range o.Projects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResourceKey is the full identity a trust decision is bound to.
func ResourceKey(provider, projectID, secret string) string {
	return provider + ":projects/" + projectID + "/secrets/" + secret
}

// IsProductionResource reports whether any trusted mapping classifies the
// resource as production. Classification follows the resource, so renaming
// an environment in leyna.yaml can never drop production handling.
func (o *Operator) IsProductionResource(key string) bool {
	for _, p := range o.Projects {
		for env, e := range p.Environments {
			if e.Production && ResourceKey(p.Provider, p.EnvProjectID(env), e.Secret) == key {
				return true
			}
		}
	}
	return false
}

// TrustStatus describes how a repository mapping relates to trust.
type TrustStatus string

const (
	Trusted   TrustStatus = "trusted"
	Untrusted TrustStatus = "new"
	Changed   TrustStatus = "changed"
)

// CheckTrust compares a repository mapping with the trusted mapping.
func (o *Operator) CheckTrust(r *Repo) (TrustStatus, []string) {
	t, ok := o.Projects[r.Project]
	if !ok {
		return Untrusted, nil
	}
	var diffs []string
	if t.Provider != r.Provider {
		diffs = append(diffs, "provider")
	}
	// Trust is bound to each environment's effective resource.
	for name, e := range r.Environments {
		te, ok := t.Environments[name]
		if !ok {
			diffs = append(diffs, "environments."+name+" (new)")
			continue
		}
		if te.Secret != e.Secret {
			diffs = append(diffs, "environments."+name+".secret")
		}
		if t.EnvProjectID(name) != r.EnvProjectID(name) {
			diffs = append(diffs, "environments."+name+".projectId")
		}
	}
	for name := range t.Environments {
		if _, ok := r.Environments[name]; !ok {
			diffs = append(diffs, "environments."+name+" (removed)")
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		return Changed, diffs
	}
	return Trusted, nil
}

// DefaultProduction is the classification proposed for a new mapping: only
// an environment named dev defaults to non-production.
func DefaultProduction(env string) bool { return env != "dev" }

// Trust records a repository mapping as trusted. production gives the
// classification per environment; names "prod" and "production" are always
// production.
func (o *Operator) Trust(r *Repo, production map[string]bool) {
	if o.Projects == nil {
		o.Projects = map[string]TrustedProject{}
	}
	prev := o.Projects[r.Project]
	t := TrustedProject{
		Provider:             r.Provider,
		ProjectID:            r.Settings.ProjectID,
		Environments:         map[string]TrustedEnv{},
		Required:             append([]string{}, r.Required...),
		AllowCredentialNames: prev.AllowCredentialNames,
		Profile:              prev.Profile,
		TrustedAt:            time.Now().UTC().Format(time.RFC3339),
		Source:               r.Path,
	}
	for name, e := range r.Environments {
		pid := r.EnvProjectID(name)
		key := ResourceKey(r.Provider, pid, e.Secret)
		prod := production[name] || name == "prod" || name == "production" || o.IsProductionResource(key)
		te := TrustedEnv{Secret: e.Secret, Production: prod}
		if pid != r.Settings.ProjectID {
			te.ProjectID = pid
		}
		t.Environments[name] = te
	}
	o.Projects[r.Project] = t
}

// WriteFileAtomic writes data to path via a temporary file in the same
// directory, fsyncs and renames it into place.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return errs.Newf(errs.Config, "cannot write in %s", dir)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return errs.Newf(errs.Config, "cannot set permissions on %s", tmp)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return errs.Newf(errs.Config, "cannot write %s", tmp)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return errs.Newf(errs.Config, "cannot sync %s", tmp)
	}
	if err := f.Close(); err != nil {
		return errs.Newf(errs.Config, "cannot close %s", tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		return errs.Newf(errs.Config, "cannot replace %s", path)
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
