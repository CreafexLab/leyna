package config

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// DaemonProviders configures provider access for daemons and jobs.
type DaemonProviders struct {
	GCP Profile `yaml:"gcp,omitempty"`
	// FakeStoreDir enables the file-backed test provider (tests and demos).
	FakeStoreDir string `yaml:"fakeStoreDir,omitempty"`
}

// Restart configures how a binding's application picks up a new bundle.
type Restart struct {
	// Type is "coolify-application" or "file-only".
	Type            string   `yaml:"type"`
	BaseURL         string   `yaml:"baseUrl,omitempty"`
	ApplicationUUID string   `yaml:"applicationUuid,omitempty"`
	TokenFile       string   `yaml:"tokenFile,omitempty"`
	HealthURL       string   `yaml:"healthUrl,omitempty"`
	DeployTimeout   Duration `yaml:"deployTimeout,omitempty"`
	HealthTimeout   Duration `yaml:"healthTimeout,omitempty"`
	// AllowInsecureHTTP permits http:// URLs (tests and demos only).
	AllowInsecureHTTP bool `yaml:"allowInsecureHttp,omitempty"`
}

// Binding connects one published bundle to one runtime directory and one
// application.
type Binding struct {
	ID                   string           `yaml:"id"`
	Provider             string           `yaml:"provider"`
	Settings             ProviderSettings `yaml:"settings"`
	Secret               string           `yaml:"secret"`
	Required             []string         `yaml:"required,omitempty"`
	AllowCredentialNames []string         `yaml:"allowCredentialNames,omitempty"`
	Directory            string           `yaml:"directory"`
	ReaderGID            int              `yaml:"readerGid"`
	Restart              Restart          `yaml:"restart"`
}

// Daemon is /etc/leyna/daemon.yaml.
type Daemon struct {
	Schema       int             `yaml:"schema"`
	PollInterval Duration        `yaml:"pollInterval,omitempty"`
	StateDir     string          `yaml:"stateDir,omitempty"`
	Socket       string          `yaml:"socket,omitempty"`
	SocketGID    int             `yaml:"socketGid,omitempty"`
	RuntimeRoot  string          `yaml:"runtimeRoot,omitempty"`
	Providers    DaemonProviders `yaml:"providers,omitempty"`
	Bindings     []Binding       `yaml:"bindings"`

	// AllowNonRoot relaxes ownership checks (tests and demos only; set by
	// a command-line flag, never by the file).
	AllowNonRoot bool `yaml:"-"`
	// AllowDiskRuntime permits a non-memory-backed runtime directory (tests
	// and demos only; set by a command-line flag).
	AllowDiskRuntime bool `yaml:"-"`
}

const (
	DefaultPollInterval  = 60 * time.Second
	DefaultStateDir      = "/var/lib/leyna"
	DefaultSocket        = "/run/leyna/daemon.sock"
	DefaultRuntimeRoot   = "/run/leyna"
	DefaultDeployTimeout = 10 * time.Minute
	DefaultHealthTimeout = 2 * time.Minute
)

var uuidLikeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// LoadDaemon reads and validates a daemon configuration.
func LoadDaemon(path string, allowNonRoot bool) (*Daemon, error) {
	if !filepath.IsAbs(path) {
		return nil, errs.New(errs.Config, "daemon configuration path must be absolute")
	}
	if err := CheckRootOwned(path, allowNonRoot); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot read %s", path)
	}
	var d Daemon
	if err := decodeStrict(data, MaxTrustedConfigBytes, "daemon configuration", &d); err != nil {
		return nil, err
	}
	d.AllowNonRoot = allowNonRoot
	if err := d.normalize(); err != nil {
		return nil, err
	}
	return &d, nil
}

func cleanAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

func (d *Daemon) normalize() error {
	if d.Schema != 1 {
		return errs.Newf(errs.Config, "daemon configuration: unsupported schema %d", d.Schema)
	}
	if d.PollInterval.Duration == 0 {
		d.PollInterval.Duration = DefaultPollInterval
	}
	if d.PollInterval.Duration < 5*time.Second || d.PollInterval.Duration > time.Hour {
		return errs.New(errs.Config, "daemon configuration: pollInterval must be between 5s and 1h")
	}
	if d.StateDir == "" {
		d.StateDir = DefaultStateDir
	}
	if d.Socket == "" {
		d.Socket = DefaultSocket
	}
	if d.RuntimeRoot == "" {
		d.RuntimeRoot = DefaultRuntimeRoot
	}
	for _, p := range []string{d.StateDir, d.Socket, d.RuntimeRoot} {
		if !cleanAbs(p) {
			return errs.Newf(errs.Config, "daemon configuration: %s must be a clean absolute path", p)
		}
	}
	if d.Providers.FakeStoreDir != "" && !cleanAbs(d.Providers.FakeStoreDir) {
		return errs.New(errs.Config, "daemon configuration: providers.fakeStoreDir must be a clean absolute path")
	}
	if len(d.Bindings) == 0 {
		return errs.New(errs.Config, "daemon configuration: no bindings")
	}
	ids := map[string]bool{}
	gids := map[int]string{}
	for i := range d.Bindings {
		b := &d.Bindings[i]
		if !ValidBindingID(b.ID) {
			return errs.Newf(errs.Config, "daemon configuration: binding %d has an invalid id", i)
		}
		if ids[b.ID] {
			return errs.Newf(errs.Config, "daemon configuration: duplicate binding id %s", b.ID)
		}
		ids[b.ID] = true
		if err := ValidateResource(b.Provider, b.Settings.ProjectID, b.Secret); err != nil {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: %s", b.ID, errs.Sanitize(err).Message)
		}
		for _, n := range b.Required {
			if bundle.ValidName(n) != nil {
				return errs.Newf(errs.Config, "daemon configuration: binding %s: invalid required name", b.ID)
			}
		}
		if err := bundle.ValidateAllowList(b.AllowCredentialNames); err != nil {
			return err
		}
		if !cleanAbs(b.Directory) {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: directory must be a clean absolute path", b.ID)
		}
		if !strings.HasPrefix(b.Directory, d.RuntimeRoot+"/") || strings.Contains(strings.TrimPrefix(b.Directory, d.RuntimeRoot+"/"), "/") {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: directory must be a direct child of %s", b.ID, d.RuntimeRoot)
		}
		if b.ReaderGID <= 0 || b.ReaderGID > 2147483647 {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: readerGid must be a positive group ID", b.ID)
		}
		if other, dup := gids[b.ReaderGID]; dup {
			return errs.Newf(errs.Config, "daemon configuration: bindings %s and %s share readerGid %d; use a distinct group per app", other, b.ID, b.ReaderGID)
		}
		gids[b.ReaderGID] = b.ID
		if err := b.Restart.validate(b.ID); err != nil {
			return err
		}
	}
	// Reject overlapping output paths.
	for i := range d.Bindings {
		for j := range d.Bindings {
			if i == j {
				continue
			}
			a, c := d.Bindings[i].Directory, d.Bindings[j].Directory
			if a == c || strings.HasPrefix(c, a+"/") {
				return errs.Newf(errs.Config, "daemon configuration: bindings %s and %s have overlapping directories", d.Bindings[i].ID, d.Bindings[j].ID)
			}
		}
	}
	return nil
}

func (r *Restart) validate(id string) error {
	if r.Type == "" {
		r.Type = "file-only"
	}
	if r.DeployTimeout.Duration == 0 {
		r.DeployTimeout.Duration = DefaultDeployTimeout
	}
	if r.HealthTimeout.Duration == 0 {
		r.HealthTimeout.Duration = DefaultHealthTimeout
	}
	checkURL := func(field, raw string) error {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: %s is not a valid URL", id, field)
		}
		if u.Scheme != "https" && !(r.AllowInsecureHTTP && u.Scheme == "http") {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: %s must use https", id, field)
		}
		return nil
	}
	switch r.Type {
	case "coolify-application":
		if err := checkURL("restart.baseUrl", r.BaseURL); err != nil {
			return err
		}
		if !uuidLikeRE.MatchString(r.ApplicationUUID) {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: restart.applicationUuid is invalid", id)
		}
		if !cleanAbs(r.TokenFile) {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: restart.tokenFile must be a clean absolute path", id)
		}
		if r.HealthURL == "" {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: restart.healthUrl is required", id)
		}
	case "file-only":
		if r.BaseURL != "" || r.ApplicationUUID != "" || r.TokenFile != "" {
			return errs.Newf(errs.Config, "daemon configuration: binding %s: file-only restart takes no Coolify settings", id)
		}
	default:
		return errs.Newf(errs.Config, "daemon configuration: binding %s: restart.type must be coolify-application or file-only", id)
	}
	if r.HealthURL != "" {
		if err := checkURL("restart.healthUrl", r.HealthURL); err != nil {
			return err
		}
	}
	return nil
}

// BackupBinding selects one bundle for a scheduled backup job.
type BackupBinding struct {
	ID       string           `yaml:"id"`
	Project  string           `yaml:"project"`
	Env      string           `yaml:"environment"`
	Provider string           `yaml:"provider"`
	Settings ProviderSettings `yaml:"settings"`
	Secret   string           `yaml:"secret"`
}

// BackupJob is a scheduled backup job configuration.
type BackupJob struct {
	Schema     int             `yaml:"schema"`
	Recipients []string        `yaml:"recipients"`
	OutDir     string          `yaml:"outDir"`
	Providers  DaemonProviders `yaml:"providers,omitempty"`
	Bindings   []BackupBinding `yaml:"bindings"`
}

// LoadBackupJob reads and validates a backup job configuration.
func LoadBackupJob(path string, allowNonRoot bool) (*BackupJob, error) {
	if !filepath.IsAbs(path) {
		return nil, errs.New(errs.Config, "backup job configuration path must be absolute")
	}
	if err := CheckRootOwned(path, allowNonRoot); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot read %s", path)
	}
	var j BackupJob
	if err := decodeStrict(data, MaxTrustedConfigBytes, "backup job configuration", &j); err != nil {
		return nil, err
	}
	if j.Schema != 1 {
		return nil, errs.Newf(errs.Config, "backup job configuration: unsupported schema %d", j.Schema)
	}
	if len(j.Recipients) == 0 {
		return nil, errs.New(errs.Config, "backup job configuration: at least one age recipient is required")
	}
	if !cleanAbs(j.OutDir) {
		return nil, errs.New(errs.Config, "backup job configuration: outDir must be a clean absolute path")
	}
	if len(j.Bindings) == 0 {
		return nil, errs.New(errs.Config, "backup job configuration: no bindings")
	}
	ids := map[string]bool{}
	for _, b := range j.Bindings {
		if !ValidBindingID(b.ID) || ids[b.ID] {
			return nil, errs.Newf(errs.Config, "backup job configuration: invalid or duplicate binding id %q", b.ID)
		}
		ids[b.ID] = true
		if !ValidProjectName(b.Project) || !ValidEnvName(b.Env) {
			return nil, errs.Newf(errs.Config, "backup job configuration: binding %s: invalid project or environment", b.ID)
		}
		if err := ValidateResource(b.Provider, b.Settings.ProjectID, b.Secret); err != nil {
			return nil, errs.Newf(errs.Config, "backup job configuration: binding %s: %s", b.ID, errs.Sanitize(err).Message)
		}
	}
	return &j, nil
}
