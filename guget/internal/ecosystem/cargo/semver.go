package cargo

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// version is a SemVer 2.0 version as Cargo uses it.
type version struct {
	major, minor, patch uint64
	pre                 []string // dot-separated prerelease identifiers
}

func (v version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
	if len(v.pre) > 0 {
		s += "-" + strings.Join(v.pre, ".")
	}
	return s
}

// parseVersion reads a full version: major.minor.patch with an optional
// prerelease and build metadata.
func parseVersion(s string) (version, error) {
	p, err := parsePartial(strings.TrimSpace(s))
	if err != nil {
		return version{}, err
	}
	if p.minor == nil || p.patch == nil || p.wildcard {
		return version{}, fmt.Errorf("%q is not a full version", s)
	}
	return p.version(), nil
}

// parseLenient reads a version that may leave out minor or patch, which
// count as zero: "1.2" is 1.2.0.
func parseLenient(s string) (version, error) {
	p, err := parsePartial(strings.TrimSpace(s))
	if err != nil {
		return version{}, err
	}
	if p.wildcard {
		return version{}, fmt.Errorf("%q is a wildcard", s)
	}
	return p.version(), nil
}

// partial is the version of a comparator, whose minor and patch may be
// missing or wildcards.
type partial struct {
	major        uint64
	minor, patch *uint64
	pre          []string
	wildcard     bool // the version ended in *, x, or X
	majorWild    bool // the version is only a wildcard
}

func (p partial) version() version {
	v := version{major: p.major, pre: p.pre}
	if p.minor != nil {
		v.minor = *p.minor
	}
	if p.patch != nil {
		v.patch = *p.patch
	}
	return v
}

func isWild(s string) bool { return s == "*" || s == "x" || s == "X" }

func parsePartial(s string) (partial, error) {
	var p partial
	if s == "" {
		return p, errors.New("empty version")
	}
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		if !validIdents(s[plus+1:], false) {
			return p, fmt.Errorf("invalid build metadata in %q", s)
		}
		s = s[:plus]
	}
	core, pre, hasPre := strings.Cut(s, "-")
	if hasPre {
		if !validIdents(pre, true) {
			return p, fmt.Errorf("invalid prerelease in %q", s)
		}
		p.pre = strings.Split(pre, ".")
	}
	parts := strings.Split(core, ".")
	if len(parts) > 3 {
		return p, fmt.Errorf("%q has too many components", s)
	}
	nums := make([]*uint64, 3)
	for i, part := range parts {
		if isWild(part) {
			if hasPre || i != len(parts)-1 {
				return p, fmt.Errorf("unexpected text after wildcard in %q", s)
			}
			p.wildcard = true
			p.majorWild = i == 0
			break
		}
		n, err := parseNumber(part)
		if err != nil {
			return p, fmt.Errorf("invalid version %q", s)
		}
		nums[i] = &n
	}
	if hasPre && len(parts) != 3 {
		return p, fmt.Errorf("a prerelease needs a full version in %q", s)
	}
	if nums[0] != nil {
		p.major = *nums[0]
	}
	p.minor, p.patch = nums[1], nums[2]
	return p, nil
}

func parseNumber(s string) (uint64, error) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, errors.New("invalid number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("invalid number")
		}
	}
	return strconv.ParseUint(s, 10, 64)
}

func validIdents(s string, pre bool) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		numeric := true
		for i := 0; i < len(id); i++ {
			c := id[i]
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				numeric = false
			default:
				return false
			}
		}
		if pre && numeric && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

// compareVersions orders by SemVer precedence.
func compareVersions(a, b version) int {
	switch {
	case a.major != b.major:
		return cmpUint(a.major, b.major)
	case a.minor != b.minor:
		return cmpUint(a.minor, b.minor)
	case a.patch != b.patch:
		return cmpUint(a.patch, b.patch)
	}
	return comparePre(a.pre, b.pre)
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// comparePre orders prerelease identifier lists; no prerelease is greater
// than any prerelease.
func comparePre(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return 1
	case len(b) == 0:
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := compareIdent(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmpUint(uint64(len(a)), uint64(len(b)))
}

func compareIdent(a, b string) int {
	na, errA := strconv.ParseUint(a, 10, 64)
	nb, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return cmpUint(na, nb)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// op is a comparator operator.
type op int

const (
	opCaret op = iota // ^ or no operator
	opExact
	opGreater
	opGreaterEq
	opLess
	opLessEq
	opTilde
	opWildcard
)

// comparator is one comma-separated part of a version requirement.
type comparator struct {
	op op
	// prefix is the operator as written, with any space after it; empty
	// for a bare version.
	prefix string
	// text is the version as written.
	text string
	v    partial
}

// req is a Cargo version requirement: comparators that must all match. An
// empty list is "*".
type req struct {
	comparators []comparator
	star        bool
}

var operators = []struct {
	text string
	op   op
}{
	{">=", opGreaterEq}, {"<=", opLessEq}, {">", opGreater}, {"<", opLess},
	{"=", opExact}, {"~", opTilde}, {"^", opCaret},
}

// parseReq reads a version requirement as Cargo does.
func parseReq(s string) (req, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return req{}, errors.New("empty version requirement")
	}
	var r req
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return req{}, fmt.Errorf("empty comparator in %q", s)
		}
		c := comparator{op: opCaret}
		rest := part
		for _, o := range operators {
			if strings.HasPrefix(rest, o.text) {
				c.op = o.op
				rest = rest[len(o.text):]
				trimmed := strings.TrimLeft(rest, " \t")
				c.prefix = part[:len(part)-len(trimmed)]
				rest = trimmed
				break
			}
		}
		if strings.ContainsAny(rest, " \t") {
			return req{}, fmt.Errorf("missing comma in %q", s)
		}
		v, err := parsePartial(rest)
		if err != nil {
			return req{}, err
		}
		c.text, c.v = rest, v
		if v.wildcard {
			if v.majorWild {
				if c.prefix != "" {
					return req{}, fmt.Errorf("unexpected operator before * in %q", s)
				}
				r.star = true
				continue
			}
			// After an operator a wildcard reads as a partial version.
			if c.prefix == "" {
				c.op = opWildcard
			}
		}
		r.comparators = append(r.comparators, c)
	}
	if r.star && len(r.comparators) > 0 {
		return req{}, fmt.Errorf("* must stand alone in %q", s)
	}
	return r, nil
}

// matches reports whether v satisfies the requirement. A prerelease
// matches only when a comparator names a prerelease of the same
// major.minor.patch.
func (r req) matches(v version) bool {
	for _, c := range r.comparators {
		if !c.matches(v) {
			return false
		}
	}
	if len(v.pre) == 0 {
		return true
	}
	for _, c := range r.comparators {
		if c.v.major == v.major && c.v.minor != nil && *c.v.minor == v.minor &&
			c.v.patch != nil && *c.v.patch == v.patch && len(c.v.pre) > 0 {
			return true
		}
	}
	return false
}

// matches follows the semver crate's comparator rules.
func (c comparator) matches(v version) bool {
	switch c.op {
	case opExact, opWildcard:
		return c.exact(v)
	case opGreater:
		return c.greater(v)
	case opGreaterEq:
		return c.exact(v) || c.greater(v)
	case opLess:
		return c.less(v)
	case opLessEq:
		return c.exact(v) || c.less(v)
	case opTilde:
		return c.tilde(v)
	default:
		return c.caret(v)
	}
}

func (c comparator) exact(v version) bool {
	if v.major != c.v.major {
		return false
	}
	if c.v.minor != nil && v.minor != *c.v.minor {
		return false
	}
	if c.v.patch != nil && v.patch != *c.v.patch {
		return false
	}
	return comparePre(v.pre, c.v.pre) == 0
}

func (c comparator) greater(v version) bool {
	if v.major != c.v.major {
		return v.major > c.v.major
	}
	if c.v.minor == nil {
		return false
	}
	if v.minor != *c.v.minor {
		return v.minor > *c.v.minor
	}
	if c.v.patch == nil {
		return false
	}
	if v.patch != *c.v.patch {
		return v.patch > *c.v.patch
	}
	return comparePre(v.pre, c.v.pre) > 0
}

func (c comparator) less(v version) bool {
	if v.major != c.v.major {
		return v.major < c.v.major
	}
	if c.v.minor == nil {
		return false
	}
	if v.minor != *c.v.minor {
		return v.minor < *c.v.minor
	}
	if c.v.patch == nil {
		return false
	}
	if v.patch != *c.v.patch {
		return v.patch < *c.v.patch
	}
	return comparePre(v.pre, c.v.pre) < 0
}

func (c comparator) tilde(v version) bool {
	if v.major != c.v.major {
		return false
	}
	if c.v.minor != nil && v.minor != *c.v.minor {
		return false
	}
	if c.v.patch != nil && v.patch != *c.v.patch {
		return v.patch > *c.v.patch
	}
	return comparePre(v.pre, c.v.pre) >= 0
}

func (c comparator) caret(v version) bool {
	if v.major != c.v.major {
		return false
	}
	if c.v.minor == nil {
		return true
	}
	minor := *c.v.minor
	if c.v.patch == nil {
		if c.v.major > 0 {
			return v.minor >= minor
		}
		return v.minor == minor
	}
	patch := *c.v.patch
	switch {
	case c.v.major > 0:
		if v.minor != minor {
			return v.minor > minor
		}
		if v.patch != patch {
			return v.patch > patch
		}
	case minor > 0:
		if v.minor != minor {
			return false
		}
		if v.patch != patch {
			return v.patch > patch
		}
	default:
		if v.minor != minor || v.patch != patch {
			return false
		}
	}
	return comparePre(v.pre, c.v.pre) >= 0
}
