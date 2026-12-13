// Package config loads Leyna's three configuration layers:
//
//   - leyna.yaml, committed to an application repository (untrusted data);
//   - the operator configuration in the OS user config directory (trusted);
//   - root-owned daemon and backup-job configuration (trusted).
//
// All YAML is parsed strictly: size limits, a single document, no anchors,
// aliases, merge keys or custom tags, no duplicate keys and no unknown fields.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/creafexlab/leyna/internal/errs"
)

// MaxRepoConfigBytes bounds leyna.yaml.
const MaxRepoConfigBytes = 64 * 1024

// MaxTrustedConfigBytes bounds operator, daemon and job configuration.
const MaxTrustedConfigBytes = 1024 * 1024

// decodeStrict parses one YAML document into out.
func decodeStrict(data []byte, maxBytes int, what string, out any) error {
	if len(data) > maxBytes {
		return errs.Newf(errs.Config, "%s is %d bytes, above the %d byte limit", what, len(data), maxBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return errs.Newf(errs.Config, "%s contains a NUL byte", what)
	}
	// Structural pass: reject anchors, aliases, tags, merge keys and
	// duplicate keys before decoding.
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return errs.Newf(errs.Config, "%s is empty", what)
		}
		return errs.Newf(errs.Config, "%s is not valid YAML: %s", what, yamlMsg(err))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errs.Newf(errs.Config, "%s must contain exactly one YAML document", what)
	}
	if err := checkNode(&root, what); err != nil {
		return err
	}
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	if err := strict.Decode(out); err != nil {
		return errs.Newf(errs.Config, "%s is invalid: %s", what, yamlMsg(err))
	}
	return nil
}

func yamlMsg(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "yaml: ")
	msg = strings.ReplaceAll(msg, "\n", "; ")
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}

var allowedTags = map[string]bool{
	"": true, "!!str": true, "!!int": true, "!!bool": true, "!!map": true,
	"!!seq": true, "!!null": true, "!!float": true,
}

func checkNode(n *yaml.Node, what string) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return errs.Newf(errs.Config, "%s line %d: YAML anchors and aliases are not allowed", what, n.Line)
	}
	if n.Tag != "" && !allowedTags[n.Tag] && n.Style&yaml.TaggedStyle != 0 {
		return errs.Newf(errs.Config, "%s line %d: custom YAML tags are not allowed", what, n.Line)
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				return errs.Newf(errs.Config, "%s line %d: mapping keys must be plain strings", what, k.Line)
			}
			if k.Value == "<<" && k.Tag == "!!merge" {
				return errs.Newf(errs.Config, "%s line %d: YAML merge keys are not allowed", what, k.Line)
			}
			if seen[k.Value] {
				return errs.Newf(errs.Config, "%s line %d: duplicate key %q", what, k.Line, k.Value)
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := checkNode(c, what); err != nil {
			return err
		}
	}
	return nil
}

// Duration is a YAML duration such as "60s".
type Duration struct{ time.Duration }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expected a duration like 60s", n.Line)
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: expected a duration like 60s", n.Line)
	}
	d.Duration = v
	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// Identifier syntax.
var (
	projectNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	envNameRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	gcpProjectRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	secretIDRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,254}$`)
	bindingIDRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	fakeProjectRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
)

// ValidProjectName checks a Leyna project name.
func ValidProjectName(s string) bool { return projectNameRE.MatchString(s) }

// ValidEnvName checks an environment name.
func ValidEnvName(s string) bool { return envNameRE.MatchString(s) }

// ValidBindingID checks a daemon binding ID.
func ValidBindingID(s string) bool { return bindingIDRE.MatchString(s) }

// ValidateResource checks provider-specific identifier syntax.
func ValidateResource(provider, projectID, secret string) error {
	switch provider {
	case "gcp":
		if !gcpProjectRE.MatchString(projectID) {
			return errs.New(errs.Config, "settings.projectId is not a valid Google Cloud project ID")
		}
	case "fake":
		if !fakeProjectRE.MatchString(projectID) {
			return errs.New(errs.Config, "settings.projectId is not a valid fake provider namespace")
		}
	default:
		return errs.Newf(errs.Config, "unsupported provider %q (supported: gcp)", provider)
	}
	if !secretIDRE.MatchString(secret) {
		return errs.New(errs.Config, "secret is not a valid secret ID: use letters, digits, '-' and '_' only")
	}
	return nil
}
