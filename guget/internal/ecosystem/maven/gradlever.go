package maven

import (
	"regexp"
	"strconv"
	"strings"
)

// Gradle orders versions its own way, not Maven's (Gradle's user guide,
// "Declaring Versions and Ranges", version ordering): a version is split
// into parts at ".", "-", "_", "+" and between digits and letters; numeric
// parts compare as numbers and rank above words; words compare by their
// special meaning (dev, then any other word, then rc, snapshot, final, ga,
// release, sp; case-insensitive), else as strings, case-sensitive. An extra
// numeric part makes a version higher (1.0 < 1.0.0), an extra word lower
// (1.0-beta < 1.0). The lock writer compares and selects versions with
// these rules, never with compareVersions.

// gradleParts splits a version into its parts, as Gradle's VersionParser
// does.
func gradleParts(v string) []string {
	var parts []string
	start := 0
	digit := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '.' || c == '_' || c == '-' || c == '+':
			parts = append(parts, v[start:i])
			start = i + 1
			digit = false
		case c >= '0' && c <= '9':
			if !digit && i > start {
				parts = append(parts, v[start:i])
				start = i
			}
			digit = true
		default:
			if digit {
				parts = append(parts, v[start:i])
				start = i
			}
			digit = false
		}
	}
	if len(v) > start {
		parts = append(parts, v[start:])
	}
	return parts
}

var gradleSpecial = map[string]int{"dev": -1, "rc": 1, "snapshot": 2, "final": 3, "ga": 4, "release": 5, "sp": 6}

// gradleNumber is a part's value when it is a number that fits an int64,
// as Gradle's Longs.tryParse reads it.
func gradleNumber(p string) (int64, bool) {
	if p == "" {
		return 0, false
	}
	for i := 0; i < len(p); i++ {
		if (p[i] < '0' || p[i] > '9') && !(i == 0 && p[i] == '-' && len(p) > 1) {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(p, 10, 64)
	return n, err == nil
}

// gradleCompare orders a and b as Gradle's StaticVersionComparator does.
func gradleCompare(a, b string) int {
	if a == b {
		return 0
	}
	pa, pb := gradleParts(a), gradleParts(b)
	i := 0
	for ; i < len(pa) && i < len(pb); i++ {
		x, y := pa[i], pb[i]
		nx, okx := gradleNumber(x)
		ny, oky := gradleNumber(y)
		if x == y {
			continue
		}
		switch {
		case okx && !oky:
			return 1
		case oky && !okx:
			return -1
		case okx && oky:
			if nx == ny {
				continue
			}
			if nx < ny {
				return -1
			}
			return 1
		}
		sx, hasX := gradleSpecial[strings.ToLower(x)]
		sy, hasY := gradleSpecial[strings.ToLower(y)]
		if hasX {
			return sign(sx - sy)
		}
		if hasY {
			return sign(-sy)
		}
		return sign(compareUTF16(x, y))
	}
	if i < len(pa) {
		if _, ok := gradleNumber(pa[i]); ok {
			return 1
		}
		return -1
	}
	if i < len(pb) {
		if _, ok := gradleNumber(pb[i]); ok {
			return -1
		}
		return 1
	}
	return 0
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// compareUTF16 orders strings as Java's String.compareTo does, by UTF-16
// code units; for the ASCII of version strings that is byte order.
func compareUTF16(a, b string) int {
	ua, ub := []rune(a), []rune(b)
	unit := func(r rune) []int {
		if r >= 0x10000 {
			r -= 0x10000
			return []int{0xD800 + int(r>>10), 0xDC00 + int(r&0x3FF)}
		}
		return []int{int(r)}
	}
	var ca, cb []int
	for _, r := range ua {
		ca = append(ca, unit(r)...)
	}
	for _, r := range ub {
		cb = append(cb, unit(r)...)
	}
	for i := 0; i < len(ca) && i < len(cb); i++ {
		if ca[i] != cb[i] {
			return ca[i] - cb[i]
		}
	}
	return len(ca) - len(cb)
}

// gradleSelector is a version as a Gradle dependency asks for it.
type gradleSelector struct {
	text string
	kind selectorKind
	// prefix is what a prefix selector's versions start with ("1." for
	// "1.+", "" for "+").
	prefix string
	// a range's bounds; lower or upper is "" when open.
	lower, upper       string
	lowerIncl, upperIn bool
	// latest is the status latest.<status> asks for.
	latest string
}

type selectorKind int

const (
	selExact selectorKind = iota
	selPrefix
	selRange
	selLatest
)

var (
	rangeNonSpecial = `[^\s,\[\]\(\)]`
	rangeFinite     = regexp.MustCompile(`^[\[\]\(]\s*(` + rangeNonSpecial + `+)\s*,\s*(` + rangeNonSpecial + `+)\s*[\]\[\)]$`)
	rangeLowerInf   = regexp.MustCompile(`^\(\s*,\s*(` + rangeNonSpecial + `+)\s*[\]\[\)]$`)
	rangeUpperInf   = regexp.MustCompile(`^[\[\]\(]\s*(` + rangeNonSpecial + `+)\s*,\s*\)$`)
	rangeSingle     = regexp.MustCompile(`^\[\s*(` + rangeNonSpecial + `+)\]$`)
)

// parseGradleSelector reads a version the way Gradle's default version
// selector scheme does. ok is false for what the lock writer does not
// resolve: strict versions ("1.0!!"), Maven's unions of ranges, and
// latest.<status> other than release and integration.
func parseGradleSelector(text string) (gradleSelector, bool) {
	s := gradleSelector{text: text}
	switch {
	case text == "" || strings.Contains(text, "!!"):
		return s, false
	case strings.HasPrefix(text, "latest."):
		s.kind, s.latest = selLatest, strings.TrimPrefix(text, "latest.")
		return s, s.latest == "release" || s.latest == "integration"
	case rangeFinite.MatchString(text):
		m := rangeFinite.FindStringSubmatch(text)
		s.kind, s.lower, s.upper = selRange, m[1], m[2]
		s.lowerIncl, s.upperIn = strings.HasPrefix(text, "["), strings.HasSuffix(text, "]")
		return s, true
	case rangeLowerInf.MatchString(text):
		m := rangeLowerInf.FindStringSubmatch(text)
		s.kind, s.upper, s.lowerIncl, s.upperIn = selRange, m[1], true, strings.HasSuffix(text, "]")
		return s, true
	case rangeUpperInf.MatchString(text):
		m := rangeUpperInf.FindStringSubmatch(text)
		s.kind, s.lower, s.lowerIncl, s.upperIn = selRange, m[1], strings.HasPrefix(text, "["), true
		return s, true
	case rangeSingle.MatchString(text):
		m := rangeSingle.FindStringSubmatch(text)
		s.kind, s.lower, s.upper, s.lowerIncl, s.upperIn = selRange, m[1], m[1], true, true
		return s, true
	case strings.HasSuffix(text, "+"):
		s.kind, s.prefix = selPrefix, strings.TrimSuffix(text, "+")
		return s, !strings.ContainsAny(s.prefix, "[](),+")
	case strings.ContainsAny(text, "[](),"):
		return s, false
	}
	return s, isPlainVersion(text)
}

// mavenSelector reads a version a POM gives, which Gradle converts from
// Maven's syntax first: RELEASE and LATEST are latest.release and
// latest.integration.
func mavenSelector(text string) (gradleSelector, bool) {
	switch text {
	case "RELEASE":
		text = "latest.release"
	case "LATEST":
		text = "latest.integration"
	}
	return parseGradleSelector(text)
}

func (s gradleSelector) dynamic() bool { return s.kind != selExact }

// accepts reports whether the selector takes version v. A latest
// selector takes any version here; its status is checked by the caller.
func (s gradleSelector) accepts(v string) bool {
	switch s.kind {
	case selExact:
		return v == s.text
	case selPrefix:
		return strings.HasPrefix(v, s.prefix)
	case selLatest:
		return true
	}
	if s.lower != "" {
		c := gradleCompare(v, s.lower)
		if c < 0 || (c == 0 && !s.lowerIncl) {
			return false
		}
	}
	if s.upper == "" {
		return true
	}
	c := gradleCompare(v, s.upper)
	if s.upperIn {
		return c <= 0
	}
	// An exclusive upper bound also leaves out the bound's own
	// pre-releases: [1.0,2.0) does not take 2.0-beta.
	return c < 0 && !strings.HasPrefix(v, s.upper)
}
