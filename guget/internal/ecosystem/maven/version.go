package maven

import (
	"fmt"
	"strconv"
	"strings"
)

// Version ordering follows Maven's ComparableVersion: a version is split into
// numeric and qualifier items at '.', '-', and digit/letter transitions; a
// '-' (or a transition) opens a sub-list. Trailing "null" items (0, "", ga,
// final, release) are dropped, so 1.0.0 = 1 = 1.0.0.Final. Qualifiers order
// alpha < beta < milestone < rc = cr < snapshot < release < sp, and unknown
// qualifiers sort after sp, alphabetically (so 31.1-jre > 31.1-android).

type itemKind int

const (
	intItem itemKind = iota
	stringItem
	listItem
)

type item struct {
	kind itemKind
	num  string // intItem: digits without leading zeros ("" is zero)
	str  string // stringItem: the qualifier after aliasing
	list []*item
}

func (it *item) isNull() bool {
	switch it.kind {
	case intItem:
		return it.num == ""
	case stringItem:
		return qualifierRank(it.str) == releaseRank
	}
	return len(it.list) == 0
}

var qualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

var releaseRank = "5"

var qualifierAliases = map[string]string{"ga": "", "final": "", "release": "", "cr": "rc"}

// qualifierRank is ComparableVersion's comparable form of a qualifier.
func qualifierRank(q string) string {
	for i, known := range qualifiers {
		if q == known {
			return fmt.Sprint(i)
		}
	}
	return fmt.Sprintf("%d-%s", len(qualifiers), q)
}

func newString(s string, followedByDigit bool) *item {
	if followedByDigit && len(s) == 1 {
		switch s[0] {
		case 'a':
			s = "alpha"
		case 'b':
			s = "beta"
		case 'm':
			s = "milestone"
		}
	}
	if alias, ok := qualifierAliases[s]; ok {
		s = alias
	}
	return &item{kind: stringItem, str: s}
}

// parseItem is a run of digits (digit) or of other characters.
func parseItem(digit bool, buf string) *item {
	if digit {
		return &item{kind: intItem, num: strings.TrimLeft(buf, "0")}
	}
	return newString(buf, false)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// parseVersion parses v the way Maven 3.9's ComparableVersion does. A
// qualifier that does not follow a '-' still opens a sub-list when the list
// already holds items: 1.0.sp1 is 1-sp-1 and 1.0.x is 1-x, as Maven treats
// ".X" like "-X".
func parseVersion(v string) *item {
	v = strings.ToLower(v)
	root := &item{kind: listItem}
	list := root
	stack := []*item{root}
	isDigitRun := false
	start := 0
	push := func() {
		sub := &item{kind: listItem}
		list.list = append(list.list, sub)
		list = sub
		stack = append(stack, sub)
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '.':
			if i == start {
				list.list = append(list.list, &item{kind: intItem})
			} else {
				list.list = append(list.list, parseItem(isDigitRun, v[start:i]))
			}
			start = i + 1
		case c == '-':
			if i == start {
				list.list = append(list.list, &item{kind: intItem})
			} else {
				list.list = append(list.list, parseItem(isDigitRun, v[start:i]))
			}
			start = i + 1
			push()
		case isDigit(c):
			if !isDigitRun && i > start {
				if len(list.list) > 0 {
					push()
				}
				list.list = append(list.list, newString(v[start:i], true))
				start = i
				push()
			}
			isDigitRun = true
		default:
			if isDigitRun && i > start {
				list.list = append(list.list, parseItem(true, v[start:i]))
				start = i
				push()
			}
			isDigitRun = false
		}
	}
	if len(v) > start {
		if !isDigitRun && len(list.list) > 0 {
			push()
		}
		list.list = append(list.list, parseItem(isDigitRun, v[start:]))
	}
	for i := len(stack) - 1; i >= 0; i-- {
		normalize(stack[i])
	}
	return root
}

// normalize drops trailing null items, looking past nested lists as Maven
// does, so "1.0.0-alpha" becomes [1, [alpha]].
func normalize(l *item) {
	for i := len(l.list) - 1; i >= 0; i-- {
		last := l.list[i]
		if last.isNull() {
			l.list = append(l.list[:i], l.list[i+1:]...)
		} else if last.kind != listItem {
			break
		}
	}
}

func compareNum(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// compareItem orders a against b, where b may be nil (a missing item).
func compareItem(a, b *item) int {
	switch a.kind {
	case intItem:
		if b == nil {
			if a.num == "" {
				return 0
			}
			return 1
		}
		if b.kind == intItem {
			return compareNum(a.num, b.num)
		}
		return 1
	case stringItem:
		if b == nil {
			return strings.Compare(qualifierRank(a.str), releaseRank)
		}
		switch b.kind {
		case intItem, listItem:
			return -1
		}
		return strings.Compare(qualifierRank(a.str), qualifierRank(b.str))
	}
	if b == nil {
		// The whole list against nothing, not only its first item
		// (MNG-6964).
		for _, it := range a.list {
			if c := compareItem(it, nil); c != 0 {
				return c
			}
		}
		return 0
	}
	switch b.kind {
	case intItem:
		return -1
	case stringItem:
		return 1
	}
	for i := 0; i < len(a.list) || i < len(b.list); i++ {
		var l, r *item
		if i < len(a.list) {
			l = a.list[i]
		}
		if i < len(b.list) {
			r = b.list[i]
		}
		var c int
		switch {
		case l == nil && r == nil:
			c = 0
		case l == nil:
			c = -compareItem(r, nil)
		default:
			c = compareItem(l, r)
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// compareVersions orders two Maven versions.
func compareVersions(a, b string) int {
	c := compareItem(parseVersion(a), parseVersion(b))
	switch {
	case c < 0:
		return -1
	case c > 0:
		return 1
	}
	return 0
}

// prereleaseQualifiers mark a version that is not a final release.
var prereleaseQualifiers = map[string]bool{
	"alpha": true, "beta": true, "milestone": true, "rc": true, "snapshot": true,
	"preview": true, "pre": true, "ea": true, "eap": true, "dev": true, "incubating": true, "nightly": true,
}

// isPrerelease reports whether v carries a prerelease qualifier: alpha,
// beta, M3, RC1, CR2, SNAPSHOT, preview, ea, dev.
func isPrerelease(v string) bool {
	var walk func(*item) bool
	walk = func(it *item) bool {
		switch it.kind {
		case stringItem:
			return prereleaseQualifiers[it.str]
		case listItem:
			for _, sub := range it.list {
				if walk(sub) {
					return true
				}
			}
		}
		return false
	}
	return walk(parseVersion(v))
}

// isPlainVersion reports whether v is one version guget can compare and
// rewrite, as opposed to a range, a dynamic selector, or an expression.
func isPlainVersion(v string) bool {
	if v == "" || !isAlnum(v[0]) {
		return false
	}
	switch strings.ToLower(v) {
	case "latest", "release", "latest.release", "latest.integration":
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !isAlnum(c) && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// pinnedSpec reports whether spec names one exact version the build tool
// holds to whatever else asks for: Maven's single-version range "[1.2.3]",
// or Gradle's strict "1.2.3!!".
func pinnedSpec(spec string) bool {
	_, ok := pinnedVersion(spec)
	return ok
}

// pinnedVersion is the version a pinned spec names: "1.2.3" for "[1.2.3]"
// and "1.2.3!!".
func pinnedVersion(spec string) (string, bool) {
	spec = strings.TrimSpace(spec)
	if v, ok := strings.CutSuffix(spec, "!!"); ok {
		return v, isPlainVersion(v)
	}
	if inner, ok := strings.CutPrefix(spec, "["); ok {
		if inner, ok := strings.CutSuffix(inner, "]"); ok {
			inner = strings.TrimSpace(inner)
			return inner, isPlainVersion(inner)
		}
	}
	return "", false
}

// prefixSpec reports whether spec is Gradle's prefix version with numbers
// before it, "1.2.+" or "1.+": a hold (heldSpec). A bare "+" is not.
func prefixSpec(spec string) bool {
	spec = strings.TrimSpace(spec)
	head, ok := strings.CutSuffix(spec, ".+")
	if !ok || head == "" {
		return false
	}
	for _, part := range strings.Split(head, ".") {
		if part == "" || strings.TrimLeft(part, "0123456789") != "" {
			return false
		}
	}
	return true
}

// rewritePrefix writes version in a prefix version's form, keeping how many
// numbers it names: "1.2.+" to 2.1.0 is "2.1.+".
func rewritePrefix(spec, version string) (string, bool) {
	major, minor, patch, ok := Versioning{}.Release(version)
	if !ok {
		return "", false
	}
	n := strings.Count(strings.TrimSpace(spec), ".")
	if n > 3 {
		return "", false
	}
	nums := []int{major, minor, patch}
	parts := make([]string, n)
	for i := range parts {
		parts[i] = strconv.Itoa(nums[i])
	}
	return strings.Join(parts, ".") + ".+", true
}

// heldSpec reports whether spec is a version someone narrowed on purpose
// (ecosystem.Dependency.Held): Gradle's prefix "1.2.+", or a range whose
// every restriction has an upper bound, "[1.0,2.0)" or "(,2.0)". A plain
// version, "+", an open range "[1.0,)", and a pin "[1.2.3]" are not.
func heldSpec(spec string) bool {
	if strict, _, ok := strings.Cut(strings.TrimSpace(spec), "!!"); ok {
		spec = strict
	}
	if prefixSpec(spec) {
		return true
	}
	if pinnedSpec(spec) {
		return false
	}
	ranges, ok := parseVersionRanges(spec)
	if !ok || len(ranges) == 0 {
		return false
	}
	for _, r := range ranges {
		if r.upper == "" {
			return false
		}
	}
	return true
}

// versionReason explains why spec cannot be edited, or is empty when it is
// a plain version or a pin.
func versionReason(spec string) string {
	lower := strings.ToLower(spec)
	switch {
	case isPlainVersion(spec), pinnedSpec(spec), prefixSpec(spec):
		return ""
	case spec == "":
		return "no version declared"
	case strings.Contains(spec, "$"):
		return "version comes from a build script expression"
	case strings.ContainsAny(spec, "[]()") || strings.Contains(spec, ","):
		return "version range " + spec
	case strings.HasSuffix(spec, "+") || strings.HasPrefix(lower, "latest") || lower == "release":
		return "dynamic version " + spec
	case strings.HasSuffix(spec, "!!"):
		return "strict version " + spec
	}
	return fmt.Sprintf("%q is not a version guget can rewrite", spec)
}

// Versioning is Maven's version rules. Specs are exact versions, so the
// floor of a plain version is itself and a rewrite is the new version. A
// pin ("[1.2.3]", "1.2.3!!") is its version too, and a rewrite keeps its
// form. The floor of Gradle's prefix "1.2.+" is "1.2", the lowest version
// it takes.
type Versioning struct{}

func (Versioning) Compare(a, b string) (int, bool) {
	if !isPlainVersion(a) || !isPlainVersion(b) {
		return 0, false
	}
	return compareVersions(a, b), true
}

func (Versioning) Floor(spec string) string {
	if isPlainVersion(spec) {
		return spec
	}
	if v, ok := pinnedVersion(spec); ok {
		return v
	}
	if prefixSpec(spec) {
		return strings.TrimSuffix(strings.TrimSpace(spec), ".+")
	}
	return ""
}

func (Versioning) Rewrite(spec, version string) (string, bool) {
	if !isPlainVersion(version) {
		return "", false
	}
	switch {
	case prefixSpec(spec):
		return rewritePrefix(spec, version)
	case isPlainVersion(spec):
		return version, true
	case !pinnedSpec(spec):
		return "", false
	case strings.HasSuffix(strings.TrimSpace(spec), "!!"):
		return version + "!!", true
	}
	return "[" + version + "]", true
}

// Matches tests version against spec the way the resolvers read it. A Maven
// version range ("[1.0,2.0)", "(,1.0],[1.2,)", "[1.5]") contains the
// versions within its bounds under ComparableVersion ordering, qualifiers
// such as -alpha included, as Maven Resolver selects. A plain version
// matches only itself, as Maven Resolver's constraint for it does; Gradle
// treats it as a minimum when versions conflict, which the check does not
// model. Gradle's prefix ("1.+", "+") matches versions that start with the
// prefix, and a strict "1.0!!" or "[1.0,2.0)!!1.5" matches what the part
// before "!!" does. ok is false for a dynamic selector (latest.release,
// RELEASE), a build-script expression, or a version that is not plain.
func (Versioning) Matches(spec, version string) (bool, bool) {
	if !isPlainVersion(version) {
		return false, false
	}
	spec = strings.TrimSpace(spec)
	if strict, _, ok := strings.Cut(spec, "!!"); ok {
		spec = strict
	}
	switch {
	case spec == "+":
		return true, true
	case strings.HasSuffix(spec, ".+") && isPlainVersion(strings.TrimSuffix(spec, ".+")):
		return strings.HasPrefix(version, strings.TrimSuffix(spec, "+")), true
	case isPlainVersion(spec):
		return compareVersions(spec, version) == 0, true
	}
	ranges, ok := parseVersionRanges(spec)
	if !ok {
		return false, false
	}
	for _, r := range ranges {
		if r.contains(version) {
			return true, true
		}
	}
	return false, true
}

func (Versioning) Prerelease(version string) bool {
	return isPlainVersion(version) && isPrerelease(version)
}

// Release is the leading dot-separated numbers of version, zero where it
// has fewer than three: "31.1-jre" is 31.1.0, "2.0-M3" is 2.0.0.
func (Versioning) Release(version string) (int, int, int, bool) {
	if !isPlainVersion(version) {
		return 0, 0, 0, false
	}
	var n [3]int
	rest := version
	for i := range n {
		end := 0
		for end < len(rest) && isDigit(rest[end]) {
			end++
		}
		if end == 0 {
			if i == 0 {
				return 0, 0, 0, false
			}
			break
		}
		v, err := strconv.Atoi(rest[:end])
		if err != nil {
			return 0, 0, 0, false
		}
		n[i] = v
		if end == len(rest) || rest[end] != '.' {
			break
		}
		rest = rest[end+1:]
	}
	return n[0], n[1], n[2], true
}

// versionRange is one bracketed restriction of a Maven version range. An
// empty bound is unbounded.
type versionRange struct {
	lower, upper                   string
	lowerInclusive, upperInclusive bool
}

func (r versionRange) contains(v string) bool {
	if r.lower != "" {
		c := compareVersions(v, r.lower)
		if c < 0 || c == 0 && !r.lowerInclusive {
			return false
		}
	}
	if r.upper != "" {
		c := compareVersions(v, r.upper)
		if c > 0 || c == 0 && !r.upperInclusive {
			return false
		}
	}
	return true
}

// parseVersionRanges reads a version range spec as Maven's VersionRange
// does: one or more restrictions, each "[a,b]", "(a,b)", a mix, or "[a]",
// separated by commas. ok is false for anything else.
func parseVersionRanges(spec string) ([]versionRange, bool) {
	var out []versionRange
	rest := strings.TrimSpace(spec)
	for rest != "" {
		if rest[0] != '[' && rest[0] != '(' {
			return nil, false
		}
		end := strings.IndexAny(rest, "])")
		if end < 0 {
			return nil, false
		}
		body := strings.TrimSpace(rest[1:end])
		r := versionRange{lowerInclusive: rest[0] == '[', upperInclusive: rest[end] == ']'}
		lower, upper, comma := strings.Cut(body, ",")
		lower, upper = strings.TrimSpace(lower), strings.TrimSpace(upper)
		switch {
		case !comma:
			// "[1.0]" is exactly 1.0; "(1.0)" means nothing to Maven.
			if !r.lowerInclusive || !r.upperInclusive || !isPlainVersion(lower) {
				return nil, false
			}
			r.lower, r.upper = lower, lower
		case strings.Contains(upper, ","),
			lower != "" && !isPlainVersion(lower),
			upper != "" && !isPlainVersion(upper),
			lower != "" && upper != "" && compareVersions(lower, upper) > 0:
			return nil, false
		default:
			r.lower, r.upper = lower, upper
		}
		out = append(out, r)
		rest = strings.TrimSpace(rest[end+1:])
		if rest == "" {
			break
		}
		if rest[0] != ',' {
			return nil, false
		}
		rest = strings.TrimSpace(rest[1:])
		if rest == "" {
			return nil, false
		}
	}
	return out, len(out) > 0
}
