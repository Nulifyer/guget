package maven

import (
	"fmt"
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

// versionReason explains why spec cannot be edited, or is empty when it is
// a plain version.
func versionReason(spec string) string {
	lower := strings.ToLower(spec)
	switch {
	case isPlainVersion(spec):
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
// floor of a plain version is itself and a rewrite is the new version.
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
	return ""
}

func (Versioning) Rewrite(spec, version string) (string, bool) {
	if !isPlainVersion(spec) || !isPlainVersion(version) {
		return "", false
	}
	return version, true
}
