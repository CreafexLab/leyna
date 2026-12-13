package bundle

import (
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/creafexlab/leyna/internal/errs"
)

// ParseJSON strictly parses a flat JSON object of string values.
//
// It rejects: input above maxBytes, invalid UTF-8, anything other than a
// single top-level object, non-string values, duplicate keys, lone UTF-16
// surrogates, trailing data and invalid names or values. Error messages give
// byte offsets and never echo input text.
func ParseJSON(data []byte, maxBytes int) (Bundle, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if len(data) > maxBytes {
		return Bundle{}, errs.Newf(errs.Limit, "bundle is %d bytes, above the %d byte limit", len(data), maxBytes)
	}
	if !utf8.Valid(data) {
		return Bundle{}, errs.New(errs.Validation, "bundle is not valid UTF-8")
	}
	p := &jparser{s: data}
	m, err := p.object()
	if err != nil {
		return Bundle{}, err
	}
	p.ws()
	if p.i != len(p.s) {
		return Bundle{}, p.fail("unexpected data after the JSON object")
	}
	return FromMap(m)
}

type jparser struct {
	s []byte
	i int
}

func (p *jparser) fail(msg string) error {
	return errs.Newf(errs.Validation, "malformed JSON bundle at byte %d: %s", p.i, msg)
}

func (p *jparser) ws() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jparser) object() (map[string]string, error) {
	p.ws()
	if p.i >= len(p.s) || p.s[p.i] != '{' {
		return nil, p.fail("expected a JSON object")
	}
	p.i++
	m := map[string]string{}
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return m, nil
	}
	for {
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			return nil, p.fail("expected a string key")
		}
		k, err := p.str()
		if err != nil {
			return nil, err
		}
		if err := ValidName(k); err != nil {
			return nil, p.fail("invalid variable name")
		}
		if _, dup := m[k]; dup {
			return nil, errs.Newf(errs.Validation, "duplicate key %s in JSON bundle", k).WithNames([]string{k})
		}
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return nil, p.fail("expected ':'")
		}
		p.i++
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			return nil, errs.Newf(errs.Validation, "value of %s is not a string", k).WithNames([]string{k})
		}
		v, err := p.str()
		if err != nil {
			return nil, err
		}
		m[k] = v
		p.ws()
		if p.i >= len(p.s) {
			return nil, p.fail("unterminated object")
		}
		switch p.s[p.i] {
		case ',':
			p.i++
		case '}':
			p.i++
			return m, nil
		default:
			return nil, p.fail("expected ',' or '}'")
		}
	}
}

func hexval(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (p *jparser) hex4() (rune, error) {
	if p.i+4 > len(p.s) {
		return 0, p.fail("truncated \\u escape")
	}
	var r rune
	for j := 0; j < 4; j++ {
		h := hexval(p.s[p.i+j])
		if h < 0 {
			return 0, p.fail("invalid \\u escape")
		}
		r = r<<4 | rune(h)
	}
	p.i += 4
	return r, nil
}

func (p *jparser) str() (string, error) {
	p.i++ // opening quote
	var out []byte
	for {
		if p.i >= len(p.s) {
			return "", p.fail("unterminated string")
		}
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return string(out), nil
		case c == '\\':
			p.i++
			if p.i >= len(p.s) {
				return "", p.fail("truncated escape")
			}
			e := p.s[p.i]
			p.i++
			switch e {
			case '"', '\\', '/':
				out = append(out, e)
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'u':
				r, err := p.hex4()
				if err != nil {
					return "", err
				}
				if utf16.IsSurrogate(r) {
					if r >= 0xDC00 || p.i+6 > len(p.s) || p.s[p.i] != '\\' || p.s[p.i+1] != 'u' {
						return "", p.fail("lone UTF-16 surrogate")
					}
					p.i += 2
					r2, err := p.hex4()
					if err != nil {
						return "", err
					}
					r = utf16.DecodeRune(r, r2)
					if r == utf8.RuneError {
						return "", p.fail("invalid UTF-16 surrogate pair")
					}
				}
				out = utf8.AppendRune(out, r)
			default:
				return "", p.fail("invalid escape " + strconv.Quote(string(e)))
			}
		case c < 0x20:
			return "", p.fail("unescaped control character in string")
		default:
			out = append(out, c)
			p.i++
		}
	}
}
