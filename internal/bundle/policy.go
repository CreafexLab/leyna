package bundle

import (
	"sort"
	"strings"

	"github.com/creafexlab/leyna/internal/errs"
)

// Name classes. Process-control names can never be injected. Credential- and
// routing-related names are rejected by default and can be allowed only by a
// trusted operator or daemon policy, never by repository configuration.

var processControlExact = set(
	"PATH", "NODE_OPTIONS", "NODE_PATH", "BASH_ENV", "ENV", "IFS", "SHELL",
	"SHELLOPTS", "BASHOPTS", "PS4", "PROMPT_COMMAND", "HOME", "TMPDIR",
	"PYTHONPATH", "PYTHONSTARTUP", "PYTHONHOME", "PYTHONINSPECT", "PYTHONUSERBASE",
	"PERL5LIB", "PERL5OPT", "PERLLIB", "RUBYOPT", "RUBYLIB",
	"JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS", "CLASSPATH",
	"GCONV_PATH", "LOCPATH", "NLSPATH", "GLIBC_TUNABLES", "HOSTALIASES",
	"RESOLV_HOST_CONF", "MALLOC_CHECK_", "GODEBUG", "GOFLAGS", "GOTOOLCHAIN",
	"GIT_SSH", "GIT_SSH_COMMAND", "GIT_EXEC_PATH", "GIT_ASKPASS", "SSH_ASKPASS",
	"BUN_OPTIONS", "DENO_DIR", "EDITOR", "VISUAL", "PAGER", "BROWSER",
	"PNPM_HOME", "COREPACK_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
)

var processControlPrefixes = []string{
	"LD_", "DYLD_", "LEYNA_", "GIT_CONFIG", "npm_config_", "NPM_CONFIG_",
	"MALLOC_", "BASH_FUNC_",
}

var credentialExact = set(
	"GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT",
	"GOOGLE_CLOUD_QUOTA_PROJECT", "GOOGLE_API_USE_CLIENT_CERTIFICATE",
	"GOOGLE_API_USE_MTLS_ENDPOINT", "GOOGLE_CLOUD_UNIVERSE_DOMAIN",
	"IDENTITY_ENDPOINT", "IDENTITY_HEADER", "MSI_ENDPOINT", "MSI_SECRET",
	"KUBECONFIG", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CERT_PATH",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE",
	"NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
)

var credentialPrefixes = []string{
	"CLOUDSDK_", "GCE_METADATA_", "GOOGLE_EXTERNAL_ACCOUNT", "AWS_", "AZURE_",
	"ARM_", "ACTIONS_ID_TOKEN_REQUEST_", "COOLIFY_",
}

// inheritedCredentialPrefixes are stripped from the environment that `leyna
// run` inherits, so a child cannot reuse the operator's provider identity.
var inheritedCredentialExact = set("GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES", "IDENTITY_ENDPOINT", "IDENTITY_HEADER", "MSI_ENDPOINT", "MSI_SECRET")
var inheritedCredentialPrefixes = []string{"CLOUDSDK_", "GCE_METADATA_", "AWS_", "AZURE_", "ARM_", "ACTIONS_ID_TOKEN_REQUEST_", "LEYNA_"}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func hasPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// IsProcessControl reports whether name can alter how a process is loaded or
// executed. Such names are never injected.
func IsProcessControl(name string) bool {
	return processControlExact[name] || hasPrefix(name, processControlPrefixes)
}

// IsCredentialRouting reports whether name routes or carries cloud
// credentials, trust anchors or proxies.
func IsCredentialRouting(name string) bool {
	return credentialExact[name] || hasPrefix(name, credentialPrefixes)
}

// IsInheritedProviderCredential reports whether an inherited variable should
// be stripped before launching a child.
func IsInheritedProviderCredential(name string) bool {
	return inheritedCredentialExact[name] || hasPrefix(name, inheritedCredentialPrefixes)
}

// Policy holds trusted validation settings.
type Policy struct {
	// Required names must be present and nonempty.
	Required []string
	// AllowCredentialNames lists credential-routing names a trusted operator
	// or daemon policy explicitly permits. Process-control names cannot be
	// allowed.
	AllowCredentialNames []string
	// MaxBytes is the encoded size limit; 0 means DefaultMaxBytes.
	MaxBytes int
}

// Report is a name-only validation result.
type Report struct {
	Missing  []string `json:"missing,omitempty"`  // required but absent
	Empty    []string `json:"empty,omitempty"`    // required but empty
	Reserved []string `json:"reserved,omitempty"` // rejected by name policy
	Bytes    int      `json:"bytes"`
	MaxBytes int      `json:"maxBytes"`
}

// OK reports whether the bundle passes.
func (r Report) OK() bool {
	return len(r.Missing) == 0 && len(r.Empty) == 0 && len(r.Reserved) == 0 && r.Bytes <= r.MaxBytes
}

// Inspect evaluates b against the policy without failing.
func (p Policy) Inspect(b Bundle) Report {
	max := p.MaxBytes
	if max <= 0 {
		max = DefaultMaxBytes
	}
	allowed := set(p.AllowCredentialNames...)
	r := Report{Bytes: len(b.Marshal()), MaxBytes: max}
	for _, n := range b.Names() {
		if IsProcessControl(n) || (IsCredentialRouting(n) && !allowed[n]) {
			r.Reserved = append(r.Reserved, n)
		}
	}
	for _, n := range p.Required {
		v, ok := b.Get(n)
		switch {
		case !ok:
			r.Missing = append(r.Missing, n)
		case v == "":
			r.Empty = append(r.Empty, n)
		}
	}
	sort.Strings(r.Missing)
	sort.Strings(r.Empty)
	return r
}

// Check validates b completely and returns a sanitized error naming the
// offending variables (never values).
func (p Policy) Check(b Bundle) error {
	r := p.Inspect(b)
	if r.Bytes > r.MaxBytes {
		return errs.Newf(errs.Limit, "encoded bundle is %d bytes, above the %d byte limit", r.Bytes, r.MaxBytes)
	}
	if len(r.Reserved) > 0 {
		return errs.New(errs.Validation, "bundle contains reserved process-control or credential-routing names").
			WithNames(r.Reserved).
			WithHint("rename these variables; credential names can be allowed only in trusted operator or daemon policy")
	}
	if len(r.Missing) > 0 || len(r.Empty) > 0 {
		names := append(append([]string{}, r.Missing...), r.Empty...)
		return errs.New(errs.Validation, "required variables are missing or empty").WithNames(names)
	}
	return nil
}

// ValidateAllowList checks that a trusted allow list contains only
// credential-routing names and no process-control names.
func ValidateAllowList(names []string) error {
	for _, n := range names {
		if err := ValidName(n); err != nil {
			return err
		}
		if IsProcessControl(n) {
			return errs.Newf(errs.Config, "%s is a process-control name and cannot be allowed", n)
		}
		if !IsCredentialRouting(n) {
			return errs.Newf(errs.Config, "%s is not a reserved name; it does not need an allow entry", n)
		}
	}
	return nil
}
