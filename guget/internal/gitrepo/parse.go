package gitrepo

import (
	"bytes"
	"errors"
	"strings"
)

var errBadConfig = errors.New("bad config syntax")

// configScanner reads characters as git's get_next_char does: CRLF reads as
// LF, and the end of the data reads as a final LF.
type configScanner struct {
	data []byte
	pos  int
	eof  bool
}

func (s *configScanner) next() byte {
	if s.pos >= len(s.data) {
		s.eof = true
		return '\n'
	}
	c := s.data[s.pos]
	s.pos++
	if c == '\r' && s.pos < len(s.data) && s.data[s.pos] == '\n' {
		s.pos++
		return '\n'
	}
	return c
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isAlnum(c byte) bool { return isAlpha(c) || c >= '0' && c <= '9' }
func isKeyChar(c byte) bool {
	return isAlnum(c) || c == '-'
}

func toLower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// parseConfig calls fn for each variable in a config file, in order, with
// the name git gives it: the section and key lower-cased and a quoted
// subsection kept as written. A variable with no "=" has a nil value. Any
// syntax git rejects returns errBadConfig.
func parseConfig(data []byte, fn func(key string, value *string) error) error {
	if bytes.IndexByte(data, 0) >= 0 {
		return errBadConfig
	}
	bom := []byte("\xef\xbb\xbf")
	if bytes.HasPrefix(data, bom) {
		data = data[len(bom):]
	} else if len(data) > 0 && data[0] == bom[0] {
		return errBadConfig
	}
	s := &configScanner{data: data}
	var name []byte
	base := 0
	comment := false
	for {
		c := s.next()
		if c == '\n' {
			if s.eof {
				return nil
			}
			comment = false
			continue
		}
		if comment || isSpace(c) {
			continue
		}
		if c == '#' || c == ';' {
			comment = true
			continue
		}
		if c == '[' {
			name = name[:0]
			var ok bool
			if name, ok = s.section(name); !ok || len(name) == 0 {
				return errBadConfig
			}
			name = append(name, '.')
			base = len(name)
			continue
		}
		if !isAlpha(c) {
			return errBadConfig
		}
		name = append(name[:base], toLower(c))
		var value *string
		var ok bool
		if name, value, ok = s.variable(name); !ok {
			return errBadConfig
		}
		if err := fn(string(name), value); err != nil {
			return err
		}
	}
}

// section reads a section header after its "[".
func (s *configScanner) section(name []byte) ([]byte, bool) {
	for {
		c := s.next()
		if s.eof {
			return name, false
		}
		if c == ']' {
			return name, true
		}
		if isSpace(c) {
			return s.subsection(name, c)
		}
		if !isKeyChar(c) && c != '.' {
			return name, false
		}
		name = append(name, toLower(c))
	}
}

// subsection reads the quoted part of [section "subsection"].
func (s *configScanner) subsection(name []byte, c byte) ([]byte, bool) {
	for {
		if c == '\n' {
			return name, false
		}
		c = s.next()
		if !isSpace(c) {
			break
		}
	}
	if c != '"' {
		return name, false
	}
	name = append(name, '.')
	for {
		c := s.next()
		if c == '\n' {
			return name, false
		}
		if c == '"' {
			break
		}
		if c == '\\' {
			if c = s.next(); c == '\n' {
				return name, false
			}
		}
		name = append(name, c)
	}
	return name, s.next() == ']'
}

// variable reads the rest of a key and its value.
func (s *configScanner) variable(name []byte) ([]byte, *string, bool) {
	var c byte
	for {
		c = s.next()
		if s.eof || !isKeyChar(c) {
			break
		}
		name = append(name, toLower(c))
	}
	for c == ' ' || c == '\t' {
		c = s.next()
	}
	if c == '\n' {
		return name, nil, true
	}
	if c != '=' {
		return name, nil, false
	}
	value, ok := s.value()
	if !ok {
		return name, nil, false
	}
	return name, &value, true
}

// value reads a value as git's parse_value does: quotes group, a backslash
// escapes \, ", t, n, b, or a line end, comments start at an unquoted # or
// ;, and whitespace before the value and at its end is dropped.
func (s *configScanner) value() (string, bool) {
	var b strings.Builder
	quote, comment := false, false
	trim := 0
	for {
		c := s.next()
		if c == '\n' {
			if quote {
				return "", false
			}
			v := b.String()
			if trim > 0 {
				v = v[:trim]
			}
			return v, true
		}
		if comment {
			continue
		}
		if isSpace(c) && !quote {
			if trim == 0 {
				trim = b.Len()
			}
			if b.Len() > 0 {
				b.WriteByte(c)
			}
			continue
		}
		if !quote && (c == ';' || c == '#') {
			comment = true
			continue
		}
		trim = 0
		if c == '\\' {
			switch c = s.next(); c {
			case '\n':
				continue
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'n':
				c = '\n'
			case '\\', '"':
			default:
				return "", false
			}
			b.WriteByte(c)
			continue
		}
		if c == '"' {
			quote = !quote
			continue
		}
		b.WriteByte(c)
	}
}
