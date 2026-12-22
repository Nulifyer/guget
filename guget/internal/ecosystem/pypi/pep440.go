package pypi

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is a PEP 440 version.
type Version struct {
	raw     string
	epoch   int
	release []int
	preL    string // "", "a", "b", or "rc"
	preN    int
	hasPost bool
	post    int
	hasDev  bool
	dev     int
	local   []string
}

// versionPattern is PEP 440's permissive version syntax, as the packaging
// library writes it.
var versionPattern = regexp.MustCompile(`(?i)^\s*v?` +
	`(?:([0-9]+)!)?` + // 1 epoch
	`([0-9]+(?:\.[0-9]+)*)` + // 2 release
	`([-_.]?(alpha|a|beta|b|preview|pre|c|rc)[-_.]?([0-9]+)?)?` + // 3 pre, 4 label, 5 number
	`((?:-([0-9]+))|(?:[-_.]?(post|rev|r)[-_.]?([0-9]+)?))?` + // 6 post, 7 implicit number, 8 label, 9 number
	`([-_.]?(dev)[-_.]?([0-9]+)?)?` + // 10 dev, 11 label, 12 number
	`(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?` + // 13 local
	`\s*$`)

// ParseVersion parses a PEP 440 version, accepting the spellings PEP 440
// normalizes ("1.0RC1", "v1.0", "1.0-1").
func ParseVersion(s string) (Version, error) {
	if v, ok := plainVersion(s); ok {
		return v, nil
	}
	return parseVersion(s)
}

// plainVersion parses the form most versions have, numbers with dots
// between, without the slower versionPattern.
func plainVersion(s string) (Version, bool) {
	release := make([]int, 0, 4)
	n, digits := 0, 0
	for i := range len(s) {
		switch c := s[i]; {
		case c >= '0' && c <= '9' && digits < 9:
			n = n*10 + int(c-'0')
			digits++
		case c == '.' && digits > 0:
			release = append(release, n)
			n, digits = 0, 0
		default:
			return Version{}, false
		}
	}
	if digits == 0 {
		return Version{}, false
	}
	return Version{raw: s, release: append(release, n)}, true
}

func parseVersion(s string) (Version, error) {
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("%q is not a PEP 440 version", s)
	}
	v := Version{raw: strings.TrimSpace(s)}
	var err error
	num := func(text string) int {
		if text == "" || err != nil {
			return 0
		}
		n, e := strconv.Atoi(text)
		if e != nil {
			err = fmt.Errorf("%q has a number too large", s)
		}
		return n
	}
	v.epoch = num(m[1])
	for _, part := range strings.Split(m[2], ".") {
		v.release = append(v.release, num(part))
	}
	if m[3] != "" {
		switch strings.ToLower(m[4]) {
		case "a", "alpha":
			v.preL = "a"
		case "b", "beta":
			v.preL = "b"
		default:
			v.preL = "rc"
		}
		v.preN = num(m[5])
	}
	if m[6] != "" {
		v.hasPost = true
		v.post = num(m[7] + m[9])
	}
	if m[10] != "" {
		v.hasDev = true
		v.dev = num(m[12])
	}
	if m[13] != "" {
		v.local = strings.FieldsFunc(strings.ToLower(m[13]), func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	}
	if err != nil {
		return Version{}, err
	}
	return v, nil
}

// String is the normalized form: "1!2.0rc1.post2.dev3+ubuntu.1".
func (v Version) String() string {
	var b strings.Builder
	if v.epoch != 0 {
		b.WriteString(strconv.Itoa(v.epoch))
		b.WriteByte('!')
	}
	for i, n := range v.release {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.Itoa(n))
	}
	if v.preL != "" {
		b.WriteString(v.preL)
		b.WriteString(strconv.Itoa(v.preN))
	}
	if v.hasPost {
		b.WriteString(".post")
		b.WriteString(strconv.Itoa(v.post))
	}
	if v.hasDev {
		b.WriteString(".dev")
		b.WriteString(strconv.Itoa(v.dev))
	}
	if len(v.local) > 0 {
		b.WriteByte('+')
		b.WriteString(strings.Join(v.local, "."))
	}
	return b.String()
}

// IsPrerelease reports whether v is a pre-release or development release.
func (v Version) IsPrerelease() bool { return v.preL != "" || v.hasDev }

func (v Version) public() Version {
	v.local = nil
	return v
}

// CompareVersions orders a and b by PEP 440.
func CompareVersions(a, b Version) int {
	if c := cmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	n := max(len(a.release), len(b.release))
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(a.release) {
			x = a.release[i]
		}
		if i < len(b.release) {
			y = b.release[i]
		}
		if c := cmpInt(x, y); c != 0 {
			return c
		}
	}
	if c := cmpInt(a.preRank(), b.preRank()); c != 0 {
		return c
	}
	if a.preL != "" && b.preL != "" {
		if c := cmpInt(a.preN, b.preN); c != 0 {
			return c
		}
	}
	// No post release sorts before any post release.
	if c := cmpOptional(a.hasPost, a.post, b.hasPost, b.post, -1); c != 0 {
		return c
	}
	// No dev release sorts after any dev release.
	if c := cmpOptional(a.hasDev, a.dev, b.hasDev, b.dev, 1); c != 0 {
		return c
	}
	return compareLocal(a.local, b.local)
}

// preRank places the pre-release phase: a dev release of a final version
// sorts before its alphas, a final version after its release candidates.
func (v Version) preRank() int {
	switch {
	case v.preL == "" && !v.hasPost && v.hasDev:
		return -1
	case v.preL == "a":
		return 0
	case v.preL == "b":
		return 1
	case v.preL == "rc":
		return 2
	}
	return 3
}

func cmpOptional(hasA bool, a int, hasB bool, b int, missing int) int {
	switch {
	case hasA && hasB:
		return cmpInt(a, b)
	case hasA:
		return -missing
	case hasB:
		return missing
	}
	return 0
}

// compareLocal orders local labels: none sorts first, numeric segments sort
// after alphanumeric ones, and a longer label after its prefix.
func compareLocal(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return cmpInt(len(a), len(b))
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		x, errX := strconv.Atoi(a[i])
		y, errY := strconv.Atoi(b[i])
		var c int
		switch {
		case errX == nil && errY == nil:
			c = cmpInt(x, y)
		case errX == nil:
			c = 1
		case errY == nil:
			c = -1
		default:
			c = strings.Compare(a[i], b[i])
		}
		if c != 0 {
			return c
		}
	}
	return cmpInt(len(a), len(b))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// sameRelease reports whether a and b share epoch and release numbers.
func sameRelease(a, b Version) bool {
	x, y := a, b
	x.preL, x.hasPost, x.hasDev, x.local = "", false, false, nil
	y.preL, y.hasPost, y.hasDev, y.local = "", false, false, nil
	return CompareVersions(x, y) == 0
}

// clause is one comparison of a version specifier: PEP 440's operators plus
// Poetry's ^, ~, and bare versions.
type clause struct {
	op       string // ===, ~=, ==, !=, <=, >=, <, >, ^, ~, = or "" (exact)
	text     string // the version as written, without a trailing .*
	wildcard bool
	any      bool // "*"
	v        Version
	// start and end are the version's byte offsets in the spec, .* included.
	start, end int
}

// constraint is a parsed specifier: alternatives (Poetry's ||) of clauses
// that must all hold. An empty spec has one empty alternative.
type constraint struct {
	alts [][]clause
}

var operators = []string{"===", "~=", "==", "!=", "<=", ">=", "<", ">", "^", "~", "="}

// parseConstraint parses a PEP 440 specifier set (">=2.31,<3") or a Poetry
// constraint ("^1.2", "~1.2", "1.2.3", ">=1.2 <2", "^1 || ^2", "*").
func parseConstraint(spec string) (constraint, error) {
	c := constraint{alts: [][]clause{{}}}
	i := 0
	for {
		for i < len(spec) && (spec[i] == ' ' || spec[i] == '\t' || spec[i] == ',') {
			i++
		}
		if i >= len(spec) {
			break
		}
		if spec[i] == '|' {
			i++
			if i < len(spec) && spec[i] == '|' {
				i++
			}
			if len(c.alts[len(c.alts)-1]) == 0 {
				return constraint{}, fmt.Errorf("%q has an empty alternative", spec)
			}
			c.alts = append(c.alts, nil)
			continue
		}
		var cl clause
		for _, op := range operators {
			if strings.HasPrefix(spec[i:], op) {
				cl.op = op
				i += len(op)
				break
			}
		}
		for i < len(spec) && (spec[i] == ' ' || spec[i] == '\t') {
			i++
		}
		cl.start = i
		for i < len(spec) && !strings.ContainsRune(" \t,|", rune(spec[i])) {
			i++
		}
		cl.end = i
		token := spec[cl.start:cl.end]
		if cl.op == "=" {
			cl.op = "=="
		}
		switch {
		case token == "":
			return constraint{}, fmt.Errorf("%q has an operator without a version", spec)
		case token == "*" && cl.op == "":
			cl.any = true
		case cl.op == "===":
			cl.text = token
		default:
			cl.text = token
			if strings.HasSuffix(token, ".*") {
				if cl.op != "==" && cl.op != "!=" && cl.op != "" {
					return constraint{}, fmt.Errorf("%q uses a wildcard with %s", spec, cl.op)
				}
				cl.wildcard = true
				cl.text = strings.TrimSuffix(token, ".*")
			}
			v, err := ParseVersion(cl.text)
			if err != nil {
				return constraint{}, err
			}
			if cl.op == "~=" && len(v.release) < 2 {
				return constraint{}, fmt.Errorf("~= needs at least two release numbers in %q", spec)
			}
			cl.v = v
		}
		c.alts[len(c.alts)-1] = append(c.alts[len(c.alts)-1], cl)
	}
	if len(c.alts) > 1 && len(c.alts[len(c.alts)-1]) == 0 {
		return constraint{}, errors.New("trailing ||")
	}
	return c, nil
}

func (c constraint) allows(v Version) bool {
	for _, alt := range c.alts {
		ok := true
		for _, cl := range alt {
			if !cl.matches(v) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// explicitPrerelease reports whether the spec names a pre-release, which
// PEP 440 takes as consent to select pre-releases.
func (c constraint) explicitPrerelease() bool {
	for _, alt := range c.alts {
		for _, cl := range alt {
			if cl.op != "!=" && !cl.any && cl.op != "===" && cl.v.IsPrerelease() {
				return true
			}
		}
	}
	return false
}

// exactPin reports whether the spec pins one version (==V, ===V, or a
// Poetry bare version), which PEP 592 lets select a yanked release.
func (c constraint) exactPin() bool {
	return len(c.alts) == 1 && len(c.alts[0]) == 1 && !c.alts[0][0].wildcard &&
		(c.alts[0][0].op == "==" || c.alts[0][0].op == "===" || (c.alts[0][0].op == "" && !c.alts[0][0].any))
}

// deliberatePin reports whether the spec is ===V alone, PEP 440's
// arbitrary equality: a pin someone wrote on purpose, which no tool writes
// by default. guget treats it as Dependency.Pinned, so u, U, a, and A ask
// before they move it, and Ctrl+U and update --all leave it. ==V, which
// pip freeze, uv export, and poetry export write for every package, moves
// with u like any other requirement.
func (c constraint) deliberatePin() bool {
	return len(c.alts) == 1 && len(c.alts[0]) == 1 && c.alts[0][0].op == "==="
}

// held reports whether the spec is a range someone narrowed on purpose
// (ecosystem.Dependency.Held): every alternative has ~=V, ==V.*, Poetry's
// ~V or V.*, or an upper bound (<V, <=V). ==V (which pip freeze writes),
// >=V, Poetry's ^V, and ===V (a pin) are not.
func (c constraint) held() bool {
	if c.deliberatePin() {
		return false
	}
	for _, alt := range c.alts {
		bounded := false
		for _, cl := range alt {
			switch {
			case cl.op == "~=", cl.op == "~", cl.op == "<", cl.op == "<=":
				bounded = true
			case cl.wildcard && (cl.op == "==" || cl.op == ""):
				bounded = true
			}
		}
		if !bounded {
			return false
		}
	}
	return len(c.alts) > 0 && len(c.alts[0]) > 0
}

func (cl clause) matches(v Version) bool {
	if cl.any {
		return true
	}
	switch cl.op {
	case "===":
		return strings.EqualFold(strings.TrimSpace(v.raw), cl.text) || strings.EqualFold(v.String(), cl.text)
	case "==", "":
		return cl.equal(v)
	case "!=":
		return !cl.equal(v)
	case "<=":
		return CompareVersions(v.public(), cl.v) <= 0
	case ">=":
		return CompareVersions(v.public(), cl.v) >= 0
	case "<":
		return lessThan(v, cl.v)
	case ">":
		return greaterThan(v, cl.v)
	case "~=":
		return CompareVersions(v.public(), cl.v) >= 0 && prefixMatch(v, cl.v.epoch, cl.v.release[:len(cl.v.release)-1])
	case "^":
		return CompareVersions(v.public(), cl.v) >= 0 && lessThan(v, bump(cl.v, caretIndex(cl.v.release)))
	case "~":
		i := 0
		if len(cl.v.release) >= 2 {
			i = 1
		}
		return CompareVersions(v.public(), cl.v) >= 0 && lessThan(v, bump(cl.v, i))
	}
	return false
}

func (cl clause) equal(v Version) bool {
	if cl.wildcard {
		return prefixMatch(v, cl.v.epoch, cl.v.release)
	}
	if len(cl.v.local) == 0 {
		v = v.public()
	}
	return CompareVersions(v, cl.v) == 0
}

// lessThan is PEP 440's exclusive <, as packaging (and so pip) reads it:
// below a bound that is not a pre-release, the bound's own pre-releases do
// not count, so <V is <V.dev0. <1.0.post1 is <1.0.post1.dev0, which admits
// 1.0rc1.
func lessThan(v, bound Version) bool {
	if !bound.IsPrerelease() {
		bound.hasDev, bound.dev, bound.local = true, 0, nil
	}
	return CompareVersions(v, bound) < 0
}

// greaterThan is PEP 440's exclusive >, as packaging reads it. >V.devN is
// >=V.dev(N+1) and >V.postN is >=V.post(N+1).dev0. Above a final or
// pre-release V, V's own post-releases and local versions do not count:
// >1.0 admits neither 1.0.post1 nor 1.0+local.
func greaterThan(v, bound Version) bool {
	switch {
	case bound.hasDev:
		bound.dev++
		return CompareVersions(v, bound) >= 0
	case bound.hasPost:
		bound.post++
		bound.hasDev, bound.dev = true, 0
		return CompareVersions(v, bound) >= 0
	}
	if CompareVersions(v, bound) <= 0 {
		return false
	}
	return !(sameRelease(v, bound) && v.epoch == bound.epoch && v.preL == bound.preL && (v.preL == "" || v.preN == bound.preN))
}

func prefixMatch(v Version, epoch int, prefix []int) bool {
	if v.epoch != epoch {
		return false
	}
	for i, n := range prefix {
		got := 0
		if i < len(v.release) {
			got = v.release[i]
		}
		if got != n {
			return false
		}
	}
	return true
}

// caretIndex is the release position Poetry's ^ may not change: the first
// non-zero of major, minor, patch, or the last one written.
func caretIndex(release []int) int {
	limit := min(len(release), 3)
	for i := 0; i < limit; i++ {
		if release[i] != 0 {
			return i
		}
	}
	return limit - 1
}

// bump is the release after v's with position i incremented and later
// positions dropped: the exclusive upper bound of ^ and ~.
func bump(v Version, i int) Version {
	release := append([]int(nil), v.release[:i]...)
	release = append(release, v.release[i]+1)
	return Version{epoch: v.epoch, release: release}
}

// best is the highest version the constraint allows. Pre-releases count
// only when the spec names one or no final release matches, as pip selects.
func best(versions []Version, c constraint) (Version, bool) {
	pre := c.explicitPrerelease()
	var top, topPre Version
	var found, foundPre bool
	for _, v := range versions {
		if !c.allows(v) {
			continue
		}
		if v.IsPrerelease() && !pre {
			if !foundPre || CompareVersions(v, topPre) > 0 {
				topPre, foundPre = v, true
			}
			continue
		}
		if !found || CompareVersions(v, top) > 0 {
			top, found = v, true
		}
	}
	if found {
		return top, true
	}
	return topPre, foundPre
}

// floorClause finds the clause whose version a spec is written at: the one
// clause with ==, >=, ~=, ^, ~ or a bare version, beside only upper bounds
// and exclusions. ok is false for anything else.
func floorClause(c constraint) (clause, bool) {
	if len(c.alts) != 1 {
		return clause{}, false
	}
	var floor clause
	found := false
	for _, cl := range c.alts[0] {
		switch {
		case cl.wildcard && (cl.op == "==" || cl.op == "") && len(c.alts[0]) == 1:
			// A held series, "==1.4.*", moves to another series written
			// the same way.
			floor, found = cl, true
		case cl.any || cl.wildcard && cl.op != "!=":
			return clause{}, false
		case cl.op == "==" || cl.op == ">=" || cl.op == "~=" || cl.op == "^" || cl.op == "~" || cl.op == "":
			if found {
				return clause{}, false
			}
			floor, found = cl, true
		case cl.op == "===" && len(c.alts[0]) == 1:
			// A deliberate pin moves to another version written the same
			// way, when it names a version at all.
			if _, err := ParseVersion(cl.text); err != nil {
				return clause{}, false
			}
			floor, found = cl, true
		case cl.op == "<" || cl.op == "<=" || cl.op == "!=":
		default:
			return clause{}, false
		}
	}
	return floor, found
}
