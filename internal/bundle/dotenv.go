package bundle

import (
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/creafexlab/leyna/internal/errs"
)

// ParseDotenv parses dotenv text without executing or interpolating anything.
//
// Supported syntax:
//
//	# comment
//	KEY=value            # unquoted; surrounding whitespace trimmed; " #" starts a comment
//	export KEY=value     # optional export prefix
//	KEY='literal $value' # single quotes: verbatim, may span lines
//	KEY="a\nb \"q\""     # double quotes: \n \r \t \" \\ \$ escapes, may span lines
//	KEY=                 # empty value
//
// "$" is never expanded. Duplicate keys, malformed lines, unterminated quotes
// and invalid names are errors that report the line number only.
func ParseDotenv(data []byte, maxBytes int) (Bundle, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if len(data) > maxBytes*2 {
		return Bundle{}, errs.Newf(errs.Limit, "input is %d bytes, too large to import", len(data))
	}
	if !utf8.Valid(data) {
		return Bundle{}, errs.New(errs.Validation, "dotenv input is not valid UTF-8")
	}
	s := string(data)
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	m := map[string]string{}
	line := 1
	i := 0
	fail := func(l int, msg string) error {
		return errs.Newf(errs.Validation, "dotenv line %d: %s", l, msg)
	}
	for i < len(s) {
		start := line
		// skip leading horizontal whitespace
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '\n' {
			i++
			line++
			continue
		}
		if s[i] == '#' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if strings.HasPrefix(s[i:], "export ") || strings.HasPrefix(s[i:], "export\t") {
			i += len("export")
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
		}
		ks := i
		for i < len(s) && s[i] != '=' && s[i] != '\n' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		key := s[ks:i]
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) || s[i] != '=' {
			return Bundle{}, fail(start, "expected KEY=VALUE")
		}
		if ValidName(key) != nil {
			return Bundle{}, fail(start, "invalid variable name")
		}
		i++ // '='
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		var val string
		switch {
		case i < len(s) && s[i] == '\'':
			i++
			j := strings.IndexByte(s[i:], '\'')
			if j < 0 {
				return Bundle{}, fail(start, "unterminated single quote")
			}
			val = s[i : i+j]
			line += strings.Count(val, "\n")
			i += j + 1
		case i < len(s) && s[i] == '"':
			i++
			var b strings.Builder
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '"' {
					i++
					closed = true
					break
				}
				if c == '\\' && i+1 < len(s) {
					switch s[i+1] {
					case 'n':
						b.WriteByte('\n')
					case 'r':
						b.WriteByte('\r')
					case 't':
						b.WriteByte('\t')
					case '"':
						b.WriteByte('"')
					case '\\':
						b.WriteByte('\\')
					case '$':
						b.WriteByte('$')
					default:
						// Unknown escapes are kept verbatim.
						b.WriteByte('\\')
						b.WriteByte(s[i+1])
					}
					if s[i+1] == '\n' {
						line++
					}
					i += 2
					continue
				}
				if c == '\n' {
					line++
				}
				b.WriteByte(c)
				i++
			}
			if !closed {
				return Bundle{}, fail(start, "unterminated double quote")
			}
			val = b.String()
		default:
			vs := i
			for i < len(s) && s[i] != '\n' {
				if (s[i] == '#') && i > vs && (s[i-1] == ' ' || s[i-1] == '\t') {
					break
				}
				i++
			}
			val = strings.TrimRight(s[vs:i], " \t")
		}
		// rest of line: only whitespace or a comment
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) && s[i] == '#' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
		}
		if i < len(s) && s[i] != '\n' {
			return Bundle{}, fail(start, "unexpected text after value")
		}
		if _, dup := m[key]; dup {
			return Bundle{}, errs.Newf(errs.Validation, "dotenv line %d: duplicate key %s", start, key).WithNames([]string{key})
		}
		if strings.IndexByte(val, 0) >= 0 {
			return Bundle{}, fail(start, "value contains a NUL byte")
		}
		m[key] = val
	}
	return FromMap(m)
}

// MergeEnv builds a child environment: inherited variables first, minus
// stripped names, then bundle values, which take precedence over matching
// inherited variables. Values are passed through verbatim.
func MergeEnv(inherited []string, b Bundle, strip func(string) bool) []string {
	var upper map[string]struct{}
	if runtime.GOOS == "windows" {
		upper = make(map[string]struct{}, len(b.m))
		for k := range b.m {
			upper[strings.ToUpper(k)] = struct{}{}
		}
	}
	out := make([]string, 0, len(inherited)+b.Len())
	for _, kv := range inherited {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if _, override := b.m[k]; override {
			continue
		}
		if upper != nil {
			uk := strings.ToUpper(k)
			if _, override := upper[uk]; override {
				continue
			}
			if strip != nil && (strip(k) || strip(uk)) {
				continue
			}
		} else if strip != nil && strip(k) {
			continue
		}
		out = append(out, kv)
	}
	for _, k := range b.Names() {
		out = append(out, k+"="+b.m[k])
	}
	return out
}
