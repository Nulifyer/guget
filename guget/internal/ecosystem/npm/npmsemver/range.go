package npmsemver

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The range regular expressions of node-semver's internal/re.js. Only
// comparatorTrimRe, tildeTrimRe, and caretTrimRe are global there; the rest
// replace their first (and, being anchored, only) match.
var (
	comparatorRe     = regexp.MustCompile(`^` + gtlt + `\s*(` + fullPlain + `)$|^$`)
	comparatorTrimRe = regexp.MustCompile(`(\s*)` + gtlt + `\s*(` + loosePlain + `|` + xrangePlain + `)`)
	tildeTrimRe      = regexp.MustCompile(`(\s*)` + loneTilde + `\s+`)
	caretTrimRe      = regexp.MustCompile(`(\s*)` + loneCaret + `\s+`)
	tildeRe          = regexp.MustCompile(`^` + loneTilde + xrangePlain + `$`)
	caretRe          = regexp.MustCompile(`^` + loneCaret + xrangePlain + `$`)
	xrangeRe         = regexp.MustCompile(`^` + gtlt + `\s*` + xrangePlain + `$`)
	hyphenRangeRe    = regexp.MustCompile(`^\s*(` + xrangePlain + `)\s+-\s+(` + xrangePlain + `)\s*$`)
	starRe           = regexp.MustCompile(`(<|>)?=?\s*\*`)
	gte0Re           = regexp.MustCompile(`^\s*>=\s*0\.0\.0\s*$`)
	buildRe          = regexp.MustCompile(build)
	whitespaceRe     = regexp.MustCompile(`\s+`)
)

// grammar is one of node-semver's two parsing modes: strict (the default)
// or loose ({loose: true}), which npm uses when it matches dependency ranges
// against a package's versions.
type grammar struct {
	loose                                    bool
	comparator, tilde, caret, xrange, hyphen *regexp.Regexp
	version                                  func(string) (Version, error)
}

var (
	strictGrammar = &grammar{comparator: comparatorRe, tilde: tildeRe, caret: caretRe, xrange: xrangeRe, hyphen: hyphenRangeRe, version: parseStrict}
	looseGrammar  = &grammar{
		loose:      true,
		comparator: regexp.MustCompile(`^` + gtlt + `\s*(` + loosePlain + `)$|^$`),
		tilde:      regexp.MustCompile(`^` + loneTilde + xrangePlainLoose + `$`),
		caret:      regexp.MustCompile(`^` + loneCaret + xrangePlainLoose + `$`),
		xrange:     regexp.MustCompile(`^` + gtlt + `\s*` + xrangePlainLoose + `$`),
		hyphen:     regexp.MustCompile(`^\s*(` + xrangePlainLoose + `)\s+-\s+(` + xrangePlainLoose + `)\s*$`),
		version:    parseLoose,
	}
)

// nullSet is the comparator value node-semver uses for a range nothing
// satisfies.
const nullSet = "<0.0.0-0"

// ErrInvalidRange reports a dependency specifier that is not a semver range,
// such as a dist-tag, workspace:, npm: alias, file:, or URL.
var ErrInvalidRange = errors.New("invalid semver range")

type comparator struct {
	operator string // "", "<", ">", "<=", or ">="
	any      bool   // matches every version (node-semver's Comparator.ANY)
	version  Version
	value    string // operator + version, or "" for any
}

func (c comparator) test(v Version) bool {
	if c.any {
		return true
	}
	cmp := Compare(v, c.version)
	switch c.operator {
	case "":
		return cmp == 0
	case ">":
		return cmp > 0
	case ">=":
		return cmp >= 0
	case "<":
		return cmp < 0
	case "<=":
		return cmp <= 0
	}
	return false
}

// Range is a parsed node-semver range: a union (||) of comparator sets, each
// an intersection of comparators.
type Range struct {
	set [][]comparator
}

// ParseRange parses a dependency range with node-semver's Range rules.
// Non-semver specifiers return an error wrapping ErrInvalidRange.
func ParseRange(s string) (Range, error) { return parseRange(s, strictGrammar) }

// ParseRangeLoose parses a range as node-semver does with {loose: true}, as
// npm does when it picks a version for a dependency: versions may carry
// leading zeros, a leading "v" or "=", and a prerelease without its hyphen
// ("1.2.3beta"), and comparators that still do not parse are dropped
// instead of failing the range. The answers for the texts asked last are
// kept: checking a package's peers asks for the same few ranges for every
// version it has.
func ParseRangeLoose(s string) (Range, error) {
	looseRanges.RLock()
	kept, ok := looseRanges.of[s]
	looseRanges.RUnlock()
	if ok {
		return kept.r, kept.err
	}
	r, err := parseRange(s, looseGrammar)
	looseRanges.Lock()
	defer looseRanges.Unlock()
	if looseRanges.of == nil || len(looseRanges.of) >= maxLooseRanges {
		looseRanges.of = make(map[string]looseRange)
	}
	looseRanges.of[strings.Clone(s)] = looseRange{r, err}
	return r, err
}

// maxLooseRanges bounds the kept ranges; past it they start over.
const maxLooseRanges = 8192

type looseRange struct {
	r   Range
	err error
}

// looseRanges are the ranges ParseRangeLoose read. A Range never changes
// once parsed, so callers share them.
var looseRanges struct {
	sync.RWMutex
	of map[string]looseRange
}

func parseRange(s string, g *grammar) (Range, error) {
	raw := whitespaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	var sets [][]comparator
	for _, part := range strings.Split(raw, "||") {
		set, err := parseComparatorSet(strings.TrimSpace(part), g)
		if err != nil {
			return Range{}, fmt.Errorf("%w %q: %v", ErrInvalidRange, s, err)
		}
		if len(set) > 0 {
			sets = append(sets, set)
		}
	}
	if len(sets) == 0 {
		return Range{}, fmt.Errorf("%w %q", ErrInvalidRange, s)
	}
	if len(sets) > 1 {
		// Drop sets nothing satisfies, unless every set is one.
		first := sets[0]
		kept := sets[:0:0]
		for _, set := range sets {
			if set[0].value != nullSet {
				kept = append(kept, set)
			}
		}
		sets = kept
		if len(sets) == 0 {
			sets = [][]comparator{first}
		} else if len(sets) > 1 {
			// A lone * set makes the whole range *, which also drops sets that
			// would have admitted a prerelease.
			for _, set := range sets {
				if len(set) == 1 && set[0].any {
					sets = [][]comparator{set}
					break
				}
			}
		}
	}
	return Range{set: sets}, nil
}

// MustParseRange is ParseRange for literals known to be valid; it panics
// otherwise.
func MustParseRange(s string) Range {
	r, err := ParseRange(s)
	if err != nil {
		panic(err)
	}
	return r
}

// parseComparatorSet is node-semver's Range.parseRange for one side of ||.
func parseComparatorSet(s string, g *grammar) ([]comparator, error) {
	s = replaceFirst(g.hyphen, s, hyphenReplace)
	s = comparatorTrimRe.ReplaceAllString(s, "${1}${2}${3}")
	s = tildeTrimRe.ReplaceAllString(s, "${1}~")
	s = caretTrimRe.ReplaceAllString(s, "${1}^")

	parsed := make([]string, 0, 4)
	for _, comp := range strings.Split(s, " ") {
		parsed = append(parsed, parseComparator(comp, g))
	}
	list := whitespaceRe.Split(strings.Join(parsed, " "), -1)
	for i, text := range list {
		// >=0.0.0 is equivalent to *.
		list[i] = strings.TrimSpace(text)
		if gte0Re.MatchString(list[i]) {
			list[i] = ""
		}
	}
	if g.loose {
		// Loose mode throws out anything that is not a comparator.
		kept := list[:0]
		for _, text := range list {
			if g.comparator.MatchString(text) {
				kept = append(kept, text)
			}
		}
		list = kept
	}

	// Every comparator must parse before a null set short-circuits the list.
	all := make([]comparator, len(list))
	for i, text := range list {
		c, err := newComparator(strings.TrimSpace(text), g)
		if err != nil {
			return nil, err
		}
		all[i] = c
	}
	var comparators []comparator
	seen := map[string]int{}
	for _, c := range all {
		if c.value == nullSet {
			return []comparator{c}, nil
		}
		// A later duplicate replaces the earlier one in place, as a Map
		// keyed by value does.
		if i, ok := seen[c.value]; ok {
			comparators[i] = c
			continue
		}
		seen[c.value] = len(comparators)
		comparators = append(comparators, c)
	}
	if len(comparators) > 1 {
		if i, ok := seen[""]; ok {
			comparators = append(comparators[:i], comparators[i+1:]...)
		}
	}
	return comparators, nil
}

func newComparator(text string, g *grammar) (comparator, error) {
	text = strings.Join(whitespaceRe.Split(strings.TrimSpace(text), -1), " ")
	m := g.comparator.FindStringSubmatch(text)
	if m == nil {
		return comparator{}, fmt.Errorf("invalid comparator %q", text)
	}
	operator := m[1]
	if operator == "=" {
		operator = ""
	}
	if m[2] == "" {
		return comparator{any: true}, nil
	}
	v, err := g.version(m[2])
	if err != nil {
		return comparator{}, err
	}
	return comparator{operator: operator, version: v, value: operator + v.String()}, nil
}

// parseComparator expands one space-separated token into primitive
// comparators: carets, tildes, x-ranges, and stars, in node-semver's order.
func parseComparator(comp string, g *grammar) string {
	comp = replaceFirst(buildRe, comp, func([]string) string { return "" })
	comp = mapFields(strings.TrimSpace(comp), func(c string) string { return replaceCaret(c, g) })
	comp = mapFields(strings.TrimSpace(comp), func(c string) string { return replaceTilde(c, g) })
	comp = mapFields(comp, func(c string) string { return replaceXRange(c, g) })
	return replaceFirst(starRe, strings.TrimSpace(comp), func([]string) string { return "" })
}

// mapFields splits on whitespace as JavaScript's split(/\s+/) does, maps each
// field, and joins with single spaces.
func mapFields(s string, f func(string) string) string {
	fields := whitespaceRe.Split(s, -1)
	for i, field := range fields {
		fields[i] = f(field)
	}
	return strings.Join(fields, " ")
}

// replaceFirst replaces the first match of re in s with f(submatches), like
// JavaScript's String.prototype.replace with a non-global regular expression.
// Unmatched groups are empty strings, which every caller treats as
// JavaScript's undefined.
func replaceFirst(re *regexp.Regexp, s string, f func([]string) string) string {
	loc := re.FindStringSubmatchIndex(s)
	if loc == nil {
		return s
	}
	groups := make([]string, len(loc)/2)
	for i := range groups {
		if loc[2*i] >= 0 {
			groups[i] = s[loc[2*i]:loc[2*i+1]]
		}
	}
	return s[:loc[0]] + f(groups) + s[loc[1]:]
}

func isX(id string) bool {
	return id == "" || strings.EqualFold(id, "x") || id == "*"
}

// inc adds one to a decimal string, as JavaScript's +n + 1 does for the
// identifiers the range regular expressions admit.
func inc(n string) string {
	v, ok := new(big.Int).SetString(n, 10)
	if !ok {
		return n
	}
	return v.Add(v, big.NewInt(1)).String()
}

// replaceTilde: ~1.2.3 := >=1.2.3 <1.3.0-0, ~1.2 := >=1.2.0 <1.3.0-0,
// ~1 := >=1.0.0 <2.0.0-0.
func replaceTilde(comp string, g *grammar) string {
	return replaceFirst(g.tilde, comp, func(g []string) string {
		M, m, p, pr := g[1], g[2], g[3], g[4]
		switch {
		case isX(M):
			return ""
		case isX(m):
			return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
		case isX(p):
			return ">=" + M + "." + m + ".0 <" + M + "." + inc(m) + ".0-0"
		case pr != "":
			return ">=" + M + "." + m + "." + p + "-" + pr + " <" + M + "." + inc(m) + ".0-0"
		}
		return ">=" + M + "." + m + "." + p + " <" + M + "." + inc(m) + ".0-0"
	})
}

// replaceCaret: ^1.2.3 := >=1.2.3 <2.0.0-0, ^0.2.3 := >=0.2.3 <0.3.0-0,
// ^0.0.3 := >=0.0.3 <0.0.4-0, with x-range variants.
func replaceCaret(comp string, g *grammar) string {
	return replaceFirst(g.caret, comp, func(g []string) string {
		M, m, p, pr := g[1], g[2], g[3], g[4]
		switch {
		case isX(M):
			return ""
		case isX(m):
			return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
		case isX(p):
			if M == "0" {
				return ">=" + M + "." + m + ".0 <" + M + "." + inc(m) + ".0-0"
			}
			return ">=" + M + "." + m + ".0 <" + inc(M) + ".0.0-0"
		}
		lower := ">=" + M + "." + m + "." + p
		if pr != "" {
			lower += "-" + pr
		}
		switch {
		case M == "0" && m == "0":
			return lower + " <" + M + "." + m + "." + inc(p) + "-0"
		case M == "0":
			return lower + " <" + M + "." + inc(m) + ".0-0"
		}
		return lower + " <" + inc(M) + ".0.0-0"
	})
}

// replaceXRange expands partial versions with an optional operator, such as
// 1.x, >1.2, or <=2.
func replaceXRange(comp string, g *grammar) string {
	comp = strings.TrimSpace(comp)
	return replaceFirst(g.xrange, comp, func(g []string) string {
		ret, op, M, m, p := g[0], g[1], g[2], g[3], g[4]
		// node-semver 7.8 leaves a wildcard followed by a number, such as
		// *.2.3 or 1.x.3, unexpanded, so the comparator is invalid.
		if (isX(M) && !isX(m)) || (isX(m) && p != "" && !isX(p)) {
			return comp
		}
		xM := isX(M)
		xm := xM || isX(m)
		xp := xm || isX(p)
		if op == "=" && xp {
			op = ""
		}
		pr := ""
		switch {
		case xM:
			if op == ">" || op == "<" {
				return nullSet
			}
			return "*"
		case op != "" && xp:
			if xm {
				m = "0"
			}
			p = "0"
			switch op {
			case ">":
				op = ">="
				if xm {
					M, m = inc(M), "0"
				} else {
					m = inc(m)
				}
			case "<=":
				op = "<"
				if xm {
					M = inc(M)
				} else {
					m = inc(m)
				}
			}
			if op == "<" {
				pr = "-0"
			}
			return op + M + "." + m + "." + p + pr
		case xm:
			return ">=" + M + ".0.0" + pr + " <" + inc(M) + ".0.0-0"
		case xp:
			return ">=" + M + "." + m + ".0" + pr + " <" + M + "." + inc(m) + ".0-0"
		}
		return ret
	})
}

// hyphenReplace: 1.2.3 - 2.3.4 := >=1.2.3 <=2.3.4, with partial bounds
// widened: 1.2 - 2.3 := >=1.2.0 <2.4.0-0.
func hyphenReplace(g []string) string {
	from, fM, fm, fp := g[1], g[2], g[3], g[4]
	to, tM, tm, tp, tpr := g[7], g[8], g[9], g[10], g[11]
	switch {
	case isX(fM):
		from = ""
	case isX(fm):
		from = ">=" + fM + ".0.0"
	case isX(fp):
		from = ">=" + fM + "." + fm + ".0"
	default: // a full version, with or without a prerelease
		from = ">=" + from
	}
	switch {
	case isX(tM):
		to = ""
	case isX(tm):
		to = "<" + inc(tM) + ".0.0-0"
	case isX(tp):
		to = "<" + tM + "." + inc(tm) + ".0-0"
	case tpr != "":
		to = "<=" + tM + "." + tm + "." + tp + "-" + tpr
	default:
		to = "<=" + to
	}
	return strings.TrimSpace(from + " " + to)
}

// Satisfies reports whether v is in the range. A prerelease version satisfies
// a comparator set only when some comparator in that set names the same
// major.minor.patch with a prerelease, as node-semver requires by default.
func (r Range) Satisfies(v Version) bool {
	for _, set := range r.set {
		if testSet(set, v) {
			return true
		}
	}
	return false
}

func testSet(set []comparator, v Version) bool {
	for _, c := range set {
		if !c.test(v) {
			return false
		}
	}
	if !v.IsPrerelease() {
		return true
	}
	for _, c := range set {
		if c.any || !c.version.IsPrerelease() {
			continue
		}
		if c.version.Major == v.Major && c.version.Minor == v.Minor && c.version.Patch == v.Patch {
			return true
		}
	}
	return false
}

// String formats the range as node-semver's Range.range: comparator sets
// joined by "||", each a space-separated list of primitive comparators. The
// range * formats as "".
func (r Range) String() string {
	sets := make([]string, len(r.set))
	for i, set := range r.set {
		values := make([]string, len(set))
		for j, c := range set {
			values[j] = c.value
		}
		sets[i] = strings.TrimSpace(strings.Join(values, " "))
	}
	return strings.Join(sets, "||")
}

// MaxSatisfying returns the highest version in versions that satisfies r.
// Among versions of equal precedence the first wins. ok is false when none
// satisfies.
func MaxSatisfying(versions []Version, r Range) (max Version, ok bool) {
	for _, v := range versions {
		if !r.Satisfies(v) {
			continue
		}
		if !ok || Compare(max, v) < 0 {
			max, ok = v, true
		}
	}
	return max, ok
}

var rangeStyleRe = regexp.MustCompile(`^(\^|~>|~|>=|=)?(` + mainVersion + prerelease + `?` + build + `?)$`)

// RangeStyle reports the operator prefix of a range that names one exact
// version with "", "=", "^", "~", "~>", or ">=", such as "^" for "^1.2.3", so
// a caller can write prefix + newVersion and keep the author's style. ok is
// false for anything else: partial or x-ranges (1.x), compound ranges
// (>=1 <2, a || b), upper bounds (<2.0.0), and non-semver specifiers such as
// dist-tags, workspace:, catalog:, npm: aliases, file:, git, or URLs.
func RangeStyle(s string) (prefix string, ok bool) {
	m := rangeStyleRe.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	if _, err := parseStrict(m[2]); err != nil {
		return "", false
	}
	return m[1], true
}

// MinVersion is the lowest version the range allows, as node-semver's
// minVersion computes it: 0.0.0 or 0.0.0-0 when the range allows them,
// else the highest lower bound of each comparator set, the lowest of
// those over the sets. ok is false when no version satisfies the range.
func (r Range) MinVersion() (Version, bool) {
	for _, v := range []Version{{}, {Prerelease: []string{"0"}}} {
		if r.Satisfies(v) {
			return v, true
		}
	}
	var min Version
	found := false
	for _, set := range r.set {
		var setMin Version
		setFound := false
		for _, c := range set {
			if c.any {
				continue
			}
			v := c.version
			v.Prerelease = append([]string(nil), v.Prerelease...)
			v.Build = nil
			switch c.operator {
			case ">":
				if len(v.Prerelease) == 0 {
					v.Patch++
				} else {
					v.Prerelease = append(v.Prerelease, "0")
				}
			case "", ">=":
			default:
				continue
			}
			if !setFound || Compare(v, setMin) > 0 {
				setMin, setFound = v, true
			}
		}
		if setFound && (!found || Compare(min, setMin) > 0) {
			min, found = setMin, true
		}
	}
	if found && r.Satisfies(min) {
		return min, true
	}
	return Version{}, false
}

// Intersects reports whether some version could satisfy both r and o, as
// node-semver's Range.intersects decides it.
func (r Range) Intersects(o Range) bool {
	for _, a := range r.set {
		if !satisfiable(a) {
			continue
		}
		for _, b := range o.set {
			if satisfiable(b) && setsIntersect(a, b) {
				return true
			}
		}
	}
	return false
}

func setsIntersect(a, b []comparator) bool {
	for _, x := range a {
		for _, y := range b {
			if !x.intersects(y) {
				return false
			}
		}
	}
	return true
}

func satisfiable(set []comparator) bool {
	rest := slices.Clone(set)
	for len(rest) > 1 {
		test := rest[len(rest)-1]
		rest = rest[:len(rest)-1]
		for _, o := range rest {
			if !test.intersects(o) {
				return false
			}
		}
	}
	return true
}

// intersects is node-semver's Comparator.intersects, without
// includePrerelease.
func (c comparator) intersects(o comparator) bool {
	if c.operator == "" {
		if c.value == "" {
			return true
		}
		return Range{set: [][]comparator{{o}}}.Satisfies(c.version)
	}
	if o.operator == "" {
		if o.value == "" {
			return true
		}
		return Range{set: [][]comparator{{c}}}.Satisfies(o.version)
	}
	if strings.HasPrefix(c.value, "<0.0.0") || strings.HasPrefix(o.value, "<0.0.0") {
		return false
	}
	cGreater, oGreater := strings.HasPrefix(c.operator, ">"), strings.HasPrefix(o.operator, ">")
	cLess, oLess := strings.HasPrefix(c.operator, "<"), strings.HasPrefix(o.operator, "<")
	cmp := Compare(c.version, o.version)
	switch {
	case cGreater && oGreater, cLess && oLess:
		return true
	case cmp == 0 && strings.Contains(c.operator, "=") && strings.Contains(o.operator, "="):
		return true
	case cmp < 0 && cGreater && oLess:
		return true
	case cmp > 0 && cLess && oGreater:
		return true
	}
	return false
}
