// Package bundle implements Leyna's payload format: a flat JSON object whose
// values are UTF-8 strings. It owns validation, canonical serialization,
// name-level diffs and environment merging. Every code path that reads or
// writes a bundle (CLI, UI, daemon, exec-file, MCP, backup) goes through it.
package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/creafexlab/leyna/internal/errs"
)

// DefaultMaxBytes is the encoded size limit used when a provider reports none.
// It equals Google Secret Manager's 64 KiB per-version limit.
const DefaultMaxBytes = 64 * 1024

// MaxNameLength bounds variable names.
const MaxNameLength = 256

var nameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Bundle is a validated map of variable names to values. Treat it as
// immutable: the methods return copies.
type Bundle struct {
	m map[string]string
}

// Empty returns an empty bundle.
func Empty() Bundle { return Bundle{m: map[string]string{}} }

// FromMap builds a bundle after structural validation of every entry
// (names and value encoding). Policy checks are separate: see Policy.Check.
func FromMap(in map[string]string) (Bundle, error) {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if err := ValidName(k); err != nil {
			return Bundle{}, err
		}
		if err := validValue(k, v); err != nil {
			return Bundle{}, err
		}
		out[k] = v
	}
	return Bundle{m: out}, nil
}

// MustFromMap is FromMap for tests and constants.
func MustFromMap(in map[string]string) Bundle {
	b, err := FromMap(in)
	if err != nil {
		panic(err)
	}
	return b
}

// Len returns the number of entries.
func (b Bundle) Len() int { return len(b.m) }

// Get returns a value.
func (b Bundle) Get(name string) (string, bool) { v, ok := b.m[name]; return v, ok }

// Names returns the sorted variable names.
func (b Bundle) Names() []string {
	n := make([]string, 0, len(b.m))
	for k := range b.m {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// Map returns a copy of the underlying map.
func (b Bundle) Map() map[string]string {
	out := make(map[string]string, len(b.m))
	for k, v := range b.m {
		out[k] = v
	}
	return out
}

// Equal reports whether two bundles hold identical names and values.
func (b Bundle) Equal(o Bundle) bool {
	if len(b.m) != len(o.m) {
		return false
	}
	for k, v := range b.m {
		if ov, ok := o.m[k]; !ok || ov != v {
			return false
		}
	}
	return true
}

// Marshal serializes with stable key ordering, no insignificant whitespace
// and no HTML escaping, so equal bundles always produce equal bytes.
func (b Bundle) Marshal() []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range b.Names() {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeJSONString(&buf, k)
		buf.WriteByte(':')
		writeJSONString(&buf, b.m[k])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// Digest returns a hex SHA-256 of the canonical encoding. It is used to
// compare contents without keeping or logging values.
func (b Bundle) Digest() string {
	s := sha256.Sum256(b.Marshal())
	return hex.EncodeToString(s[:])
}

func writeJSONString(buf *bytes.Buffer, s string) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // strings always encode
	buf.Write(bytes.TrimSuffix(tmp.Bytes(), []byte("\n")))
}

// ValidName checks the name syntax. The error never echoes the name, because
// a malformed "name" may be a pasted value.
func ValidName(name string) error {
	if len(name) == 0 || len(name) > MaxNameLength || !nameRE.MatchString(name) {
		return errs.New(errs.Validation, "a variable name is invalid: names must match [A-Za-z_][A-Za-z0-9_]* and be at most 256 characters")
	}
	return nil
}

func validValue(name, v string) error {
	if !utf8.ValidString(v) {
		return errs.Newf(errs.Validation, "value of %s is not valid UTF-8", name).WithNames([]string{name})
	}
	if strings.IndexByte(v, 0) >= 0 {
		return errs.Newf(errs.Validation, "value of %s contains a NUL byte", name).WithNames([]string{name})
	}
	return nil
}

// Apply returns a new bundle with set entries added or replaced and unset
// names removed. Entries are validated structurally.
func (b Bundle) Apply(set map[string]string, unset []string) (Bundle, error) {
	m := b.Map()
	for _, k := range unset {
		if err := ValidName(k); err != nil {
			return Bundle{}, err
		}
		delete(m, k)
	}
	for k, v := range set {
		m[k] = v
	}
	return FromMap(m)
}

// Merge overlays o onto b (o wins). Used for import in merge mode.
func (b Bundle) Merge(o Bundle) Bundle {
	m := b.Map()
	for k, v := range o.m {
		m[k] = v
	}
	return Bundle{m: m}
}
