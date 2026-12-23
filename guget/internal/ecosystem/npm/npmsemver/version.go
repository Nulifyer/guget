// Package npmsemver implements the version and range rules of node-semver
// (the npm "semver" package, version 7) with its default options: strict
// parsing and includePrerelease=false. npm, pnpm, yarn, and bun all resolve
// dependency ranges with these rules, so guget evaluates ranges in-process
// instead of asking a package manager.
package npmsemver

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// maxLength is node-semver's MAX_LENGTH for a version string.
const maxLength = 256

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER, the largest
// major, minor, or patch node-semver accepts.
const maxSafeInteger = 1<<53 - 1

// Regular expression sources, transliterated from node-semver's
// internal/re.js (non-loose forms). Go's regexp has the same leftmost-first
// alternation and greedy quantifier preferences as JavaScript, so the
// replacement pipeline in range.go produces the same text.
const (
	numericIdentifier      = `0|[1-9]\d*`
	numericIdentifierLoose = `\d+`
	nonNumericIdentifier   = `\d*[a-zA-Z-][a-zA-Z0-9-]*`
	mainVersion            = `(` + numericIdentifier + `)\.(` + numericIdentifier + `)\.(` + numericIdentifier + `)`
	mainVersionLoose       = `(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)`
	prereleaseIdentifier   = `(?:` + nonNumericIdentifier + `|` + numericIdentifier + `)`
	prereleaseIdentLoose   = `(?:` + nonNumericIdentifier + `|` + numericIdentifierLoose + `)`
	prerelease             = `(?:-(` + prereleaseIdentifier + `(?:\.` + prereleaseIdentifier + `)*))`
	prereleaseLoose        = `(?:-?(` + prereleaseIdentLoose + `(?:\.` + prereleaseIdentLoose + `)*))`
	buildIdentifier        = `[a-zA-Z0-9-]+`
	build                  = `(?:\+(` + buildIdentifier + `(?:\.` + buildIdentifier + `)*))`
	fullPlain              = `v?` + mainVersion + prerelease + `?` + build + `?`
	loosePlain             = `[v=\s]*` + mainVersionLoose + prereleaseLoose + `?` + build + `?`
	gtlt                   = `((?:<|>)?=?)`
	xrangeIdentifier       = numericIdentifier + `|x|X|\*`
	xrangePlain            = `[v=\s]*(` + xrangeIdentifier + `)(?:\.(` + xrangeIdentifier + `)(?:\.(` + xrangeIdentifier + `)(?:` + prerelease + `)?` + build + `?)?)?`
	xrangeIdentifierLoose  = numericIdentifierLoose + `|x|X|\*`
	xrangePlainLoose       = `[v=\s]*(` + xrangeIdentifierLoose + `)(?:\.(` + xrangeIdentifierLoose + `)(?:\.(` + xrangeIdentifierLoose + `)(?:` + prereleaseLoose + `)?` + build + `?)?)?`
	loneTilde              = `(?:~>?)`
	loneCaret              = `(?:\^)`
)

var (
	looseRe = regexp.MustCompile(`^` + loosePlain + `$`)
	digits  = regexp.MustCompile(`^[0-9]+$`)
)

// Version is a parsed SemVer 2.0 version. Build metadata is kept but, as in
// node-semver, ignored by Compare and String.
type Version struct {
	Major, Minor, Patch uint64
	Prerelease          []string
	Build               []string
}

// ErrInvalidVersion reports a string that is not a SemVer 2.0 version.
var ErrInvalidVersion = errors.New("invalid semver version")

// Parse parses a version the way node-semver's clean does: surrounding
// whitespace and any leading "=" or "v" characters are dropped, then the rest
// must be a strict SemVer 2.0 version.
func Parse(s string) (Version, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "=v")
	return parseStrict(s)
}

// parseStrict is node-semver's SemVer constructor (loose=false): an optional
// leading "v" and no other prefix.
//
// It reads the text itself: guget parses every published version of a
// package, thousands for some, where a regular expression takes most of
// the time. fullPlain is the same grammar.
func parseStrict(s string) (Version, error) {
	s = strings.TrimSpace(s)
	if len(s) > maxLength {
		return Version{}, fmt.Errorf("%w: longer than %d characters", ErrInvalidVersion, maxLength)
	}
	invalid := func() (Version, error) { return Version{}, fmt.Errorf("%w: %q", ErrInvalidVersion, s) }
	rest, build, hasBuild := strings.Cut(strings.TrimPrefix(s, "v"), "+")
	rest, pre, hasPre := strings.Cut(rest, "-")
	var v Version
	parts := [3]*uint64{&v.Major, &v.Minor, &v.Patch}
	var numbers [3]string
	for i := range parts {
		var more bool
		numbers[i], rest, more = strings.Cut(rest, ".")
		if !numeric(numbers[i]) || more != (i < 2) {
			return invalid()
		}
	}
	if hasPre {
		v.Prerelease = strings.Split(pre, ".")
		for _, id := range v.Prerelease {
			if !identifier(id) || allDigits(id) && !numeric(id) {
				return invalid()
			}
		}
	}
	if hasBuild {
		v.Build = strings.Split(build, ".")
		for _, id := range v.Build {
			if !identifier(id) {
				return invalid()
			}
		}
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(numbers[i], 10, 64)
		if err != nil || n > maxSafeInteger {
			return Version{}, fmt.Errorf("%w: %q exceeds the largest safe integer", ErrInvalidVersion, numbers[i])
		}
		*part = n
	}
	return v, nil
}

// numeric is a numericIdentifier: digits without a leading zero.
func numeric(s string) bool { return allDigits(s) && (len(s) == 1 || s[0] != '0') }

func allDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// identifier is a buildIdentifier: letters, digits, and hyphens.
func identifier(s string) bool {
	for i := range len(s) {
		if c := s[i]; c != '-' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return s != ""
}

// parseLoose is node-semver's SemVer constructor with loose=true: any run of
// "v", "=", and spaces may lead, numbers may have leading zeros, and the
// hyphen before a prerelease may be left out ("1.2.3beta").
func parseLoose(s string) (Version, error) {
	v, err := parseWith(looseRe, s)
	if err != nil {
		return v, err
	}
	// Numeric prerelease identifiers become numbers, losing leading zeros.
	for i, id := range v.Prerelease {
		if digits.MatchString(id) {
			if n, err := strconv.ParseUint(id, 10, 64); err == nil && n < maxSafeInteger {
				v.Prerelease[i] = strconv.FormatUint(n, 10)
			}
		}
	}
	return v, nil
}

func parseWith(re *regexp.Regexp, s string) (Version, error) {
	s = strings.TrimSpace(s)
	if len(s) > maxLength {
		return Version{}, fmt.Errorf("%w: longer than %d characters", ErrInvalidVersion, maxLength)
	}
	m := re.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("%w: %q", ErrInvalidVersion, s)
	}
	var v Version
	parts := [3]*uint64{&v.Major, &v.Minor, &v.Patch}
	for i, part := range parts {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil || n > maxSafeInteger {
			return Version{}, fmt.Errorf("%w: %q exceeds the largest safe integer", ErrInvalidVersion, m[i+1])
		}
		*part = n
	}
	if m[4] != "" {
		v.Prerelease = strings.Split(m[4], ".")
	}
	if m[5] != "" {
		v.Build = strings.Split(m[5], ".")
	}
	return v, nil
}

// MustParse is Parse for literals known to be valid; it panics otherwise.
func MustParse(s string) Version {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// String formats the version as node-semver's version property:
// major.minor.patch with any prerelease, without build metadata.
func (v Version) String() string {
	s := strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
	if len(v.Prerelease) > 0 {
		s += "-" + strings.Join(v.Prerelease, ".")
	}
	return s
}

// IsPrerelease reports whether the version has prerelease identifiers.
func (v Version) IsPrerelease() bool { return len(v.Prerelease) > 0 }

// Compare orders a and b by SemVer precedence, returning -1, 0, or 1. A
// version with a prerelease sorts before the same version without one. Build
// metadata is ignored.
func Compare(a, b Version) int {
	if c := compareUint(a.Major, b.Major); c != 0 {
		return c
	}
	if c := compareUint(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := compareUint(a.Patch, b.Patch); c != 0 {
		return c
	}
	switch {
	case len(a.Prerelease) > 0 && len(b.Prerelease) == 0:
		return -1
	case len(a.Prerelease) == 0 && len(b.Prerelease) > 0:
		return 1
	}
	for i := 0; ; i++ {
		switch {
		case i >= len(a.Prerelease) && i >= len(b.Prerelease):
			return 0
		case i >= len(b.Prerelease):
			return 1
		case i >= len(a.Prerelease):
			return -1
		}
		if c := compareIdentifiers(a.Prerelease[i], b.Prerelease[i]); c != 0 {
			return c
		}
	}
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compareIdentifiers is node-semver's rule for one prerelease identifier:
// numeric identifiers compare numerically and sort before alphanumeric ones,
// which compare in ASCII order.
func compareIdentifiers(a, b string) int {
	anum, bnum := digits.MatchString(a), digits.MatchString(b)
	switch {
	case anum && bnum:
		// SemVer forbids leading zeros in numeric identifiers, so a longer
		// string is a larger number.
		if len(a) != len(b) {
			return compareUint(uint64(len(a)), uint64(len(b)))
		}
		return strings.Compare(a, b)
	case anum:
		return -1
	case bnum:
		return 1
	}
	return strings.Compare(a, b)
}
