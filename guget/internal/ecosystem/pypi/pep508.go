package pypi

import (
	"fmt"
	"strings"
)

// requirement is a PEP 508 dependency specification. Offsets are byte
// offsets into the string it was parsed from.
type requirement struct {
	name   string
	extras []string
	// spec is the version specifier as written, without parentheses;
	// specStart and specEnd locate it.
	spec               string
	specStart, specEnd int
	url                string
	marker             string
}

// parseRequirement parses "name[extras] specifier ; marker" or
// "name[extras] @ url ; marker".
func parseRequirement(s string) (requirement, error) {
	var r requirement
	i := skipSpace(s, 0)
	start := i
	for i < len(s) && isNameChar(s[i]) {
		i++
	}
	r.name = s[start:i]
	if r.name == "" || !isAlnum(r.name[0]) {
		return r, fmt.Errorf("%q does not start with a project name", s)
	}
	i = skipSpace(s, i)
	if i < len(s) && s[i] == '[' {
		end := strings.IndexByte(s[i:], ']')
		if end < 0 {
			return r, fmt.Errorf("%q has an unclosed [", s)
		}
		for _, extra := range strings.Split(s[i+1:i+end], ",") {
			if extra = strings.TrimSpace(extra); extra != "" {
				r.extras = append(r.extras, extra)
			}
		}
		i = skipSpace(s, i+end+1)
	}
	r.specStart, r.specEnd = i, i
	switch {
	case i >= len(s):
		return r, nil
	case s[i] == '@':
		i = skipSpace(s, i+1)
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		r.url = s[start:i]
		if r.url == "" {
			return r, fmt.Errorf("%q has @ without a URL", s)
		}
		i = skipSpace(s, i)
	case s[i] == '(':
		end := strings.IndexByte(s[i:], ')')
		if end < 0 {
			return r, fmt.Errorf("%q has an unclosed (", s)
		}
		r.specStart, r.specEnd = trimRange(s, i+1, i+end)
		i = skipSpace(s, i+end+1)
	case s[i] != ';':
		end := strings.IndexByte(s[i:], ';')
		if end < 0 {
			end = len(s) - i
		}
		r.specStart, r.specEnd = trimRange(s, i, i+end)
		i += end
	}
	r.spec = s[r.specStart:r.specEnd]
	if i < len(s) {
		if s[i] != ';' {
			return r, fmt.Errorf("unexpected %q in %q", s[i:], s)
		}
		r.marker = strings.TrimSpace(s[i+1:])
	}
	if r.spec != "" {
		if _, err := parseConstraint(r.spec); err != nil {
			return r, err
		}
	}
	return r, nil
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func trimRange(s string, start, end int) (int, int) {
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return start, end
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isNameChar(c byte) bool { return isAlnum(c) || c == '-' || c == '_' || c == '.' }

// normalize is PEP 503's project name normalization: lower case, with runs
// of -, _ and . as a single -.
func normalize(name string) string {
	var b strings.Builder
	sep := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' || c == '_' || c == '.' {
			sep = true
			continue
		}
		if sep && b.Len() > 0 {
			b.WriteByte('-')
		}
		sep = false
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}
