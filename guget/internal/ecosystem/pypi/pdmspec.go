package pypi

import (
	"slices"
	"strconv"
	"strings"
)

// pdmSpec is what PDM knows of a variable in a marker, or of the Pythons
// something is for: ranges of versions, or for a variable that is no
// version, a comparison with op and value. No range is no version, and one
// without bounds is every version. A spec is not changed once made.
type pdmSpec struct {
	op, value string
	ranges    []pdmRange
	all       bool // everything, for a variable that is no version
	// text is the specifier it was read from, when it was read from one.
	text string
}

type pdmRange struct {
	min, max     *Version
	minIn, maxIn bool
	text         string
}

var anyPDMSpec = &pdmSpec{ranges: []pdmRange{{}}}

func (s *pdmSpec) isAny() bool {
	return s.all || s.op == "" && len(s.ranges) == 1 && s.ranges[0].min == nil && s.ranges[0].max == nil
}

func (s *pdmSpec) isEmpty() bool { return s.op == "" && !s.all && len(s.ranges) == 0 }

func sameBound(a, b *Version) bool {
	return a == nil && b == nil || a != nil && b != nil && CompareVersions(*a, *b) == 0
}

func (r pdmRange) equal(o pdmRange) bool {
	return sameBound(r.min, o.min) && sameBound(r.max, o.max) && r.minIn == o.minIn && r.maxIn == o.maxIn
}

func (s *pdmSpec) equal(o *pdmSpec) bool {
	if s.all || o.all {
		return s.isAny() && o.isAny()
	}
	return s.op == o.op && s.value == o.value && slices.EqualFunc(s.ranges, o.ranges, pdmRange.equal)
}

// has reports whether a comparison holds for value.
func (s *pdmSpec) has(value string) bool {
	switch s.op {
	case "==":
		return value == s.value
	case "!=":
		return value != s.value
	case "in":
		return strings.Contains(s.value, value)
	case "not in":
		return !strings.Contains(s.value, value)
	case ">":
		return value > s.value
	case ">=":
		return value >= s.value
	case "<":
		return value < s.value
	case "<=":
		return value <= s.value
	}
	panic(lockUnread("a marker compares a platform's version with a list"))
}

func pdmOf(ranges ...pdmRange) *pdmSpec {
	s := &pdmSpec{ranges: ranges}
	if len(ranges) == 1 {
		s.text = ranges[0].text
	}
	return s
}

// combine is s and o, or s or o. ok is unset when PDM has no one
// comparison for it.
func (s *pdmSpec) combine(kind pdmKind, o *pdmSpec) (out *pdmSpec, ok bool) {
	if s.op != "" || o.op != "" {
		return s.combineValues(kind, o)
	}
	if kind == pdmAnd {
		switch {
		case s.isEmpty():
			return s, true
		case o.isEmpty():
			return o, true
		case s.isAny() && len(o.ranges) > 1:
			return o, true
		case o.isAny() && len(s.ranges) > 1:
			return s, true
		}
		if len(s.ranges) == 1 {
			s, o = o, s // the one with several goes first
		}
		if len(s.ranges) == 1 {
			s, o = o, s
		}
		var ranges []pdmRange
		for _, a := range s.ranges {
			for _, b := range o.ranges {
				if both, ok := a.and(b); ok {
					ranges = append(ranges, both)
				}
			}
		}
		return pdmOf(ranges...), true
	}
	switch {
	case s.isEmpty():
		return o, true
	case o.isEmpty():
		return s, true
	case len(s.ranges) == 1 && len(o.ranges) == 1:
		return pdmOf(s.ranges[0].or(o.ranges[0])...), true
	case len(s.ranges) == 1:
		return o.withRange(s.ranges[0]), true
	}
	for _, r := range o.ranges {
		if len(s.ranges) == 1 {
			s = pdmOf(s.ranges[0].or(r)...)
		} else {
			s = s.withRange(r)
		}
	}
	return s, true
}

// withRange is s, which has several ranges, or r.
func (s *pdmSpec) withRange(r pdmRange) *pdmSpec {
	if r.min == nil && r.max == nil {
		return pdmOf(r)
	}
	var out []pdmRange
	for i, have := range s.ranges {
		if have.touches(r) {
			r = r.or(have)[0]
		} else if r.lower(have) {
			return pdmOf(append(append(out, r), s.ranges[i:]...)...)
		} else {
			out = append(out, have)
		}
	}
	return pdmOf(append(out, r)...)
}

func (s *pdmSpec) combineValues(kind pdmKind, o *pdmSpec) (*pdmSpec, bool) {
	if s.op == o.op && s.value == o.value {
		return s, true
	}
	order := map[string]int{"==": 0, "!=": 1, "in": 2, "not in": 3}
	rank := func(op string) int {
		if n, ok := order[op]; ok {
			return n
		}
		return len(order)
	}
	a, b := s, o
	if rank(b.op) < rank(a.op) {
		a, b = b, a
	}
	empty, all := &pdmSpec{}, &pdmSpec{all: true}
	if kind == pdmAnd {
		switch {
		case a.op == "==" && b.op == "==":
			return empty, true
		case a.op == "==" && b.op == "!=":
			if a.value == b.value {
				return empty, true
			}
			return a, true
		case a.op == "in" && b.op == "not in" && a.value == b.value:
			return empty, true
		case a.op == "==" && b.op == "in":
			if strings.Contains(b.value, a.value) {
				return a, true
			}
			return empty, true
		case a.op == "!=" && b.op == "not in" && strings.Contains(b.value, a.value):
			return b, true
		}
		return nil, false
	}
	switch {
	case a.op == "==" && b.op == "!=":
		if a.value == b.value {
			return all, true
		}
		return b, true
	case a.op == "!=" && b.op == "!=", a.op == "in" && b.op == "not in" && a.value == b.value, a.op == "!=" && b.op == "in" && strings.Contains(b.value, a.value):
		return all, true
	case a.op == "!=" && b.op == "not in":
		if strings.Contains(b.value, a.value) {
			return a, true
		}
		return all, true
	case a.op == "==" && b.op == "in" && strings.Contains(b.value, a.value):
		return b, true
	}
	return nil, false
}

// lower reports whether r allows versions below all of o's.
func (r pdmRange) lower(o pdmRange) bool {
	if o.min == nil {
		return false
	}
	if r.min == nil {
		return true
	}
	c := CompareVersions(*r.min, *o.min)
	return c < 0 || c == 0 && r.minIn && !o.minIn
}

func (r pdmRange) higher(o pdmRange) bool {
	if o.max == nil {
		return false
	}
	if r.max == nil {
		return true
	}
	c := CompareVersions(*r.max, *o.max)
	return c > 0 || c == 0 && r.maxIn && !o.maxIn
}

// below reports whether every version of r is lower than every one of o.
func (r pdmRange) below(o pdmRange) bool {
	if r.max == nil || o.min == nil {
		return false
	}
	c := CompareVersions(*r.max, *o.min)
	return c < 0 || c == 0 && !(r.maxIn && o.minIn)
}

func (r pdmRange) meets(o pdmRange) bool {
	return r.max != nil && o.min != nil && CompareVersions(*r.max, *o.min) == 0 && r.maxIn != o.minIn
}

func (r pdmRange) covers(o pdmRange) bool { return !o.lower(r) && !o.higher(r) }

// touches reports whether r and o are one range together.
func (r pdmRange) touches(o pdmRange) bool {
	if r.lower(o) {
		return !r.below(o) || r.meets(o)
	}
	return !o.below(r) || o.meets(r)
}

func (r pdmRange) and(o pdmRange) (pdmRange, bool) {
	if r.covers(o) {
		return o, true
	}
	if o.covers(r) {
		return r, true
	}
	lo, hi := r, r
	if r.lower(o) {
		if r.below(o) {
			return pdmRange{}, false
		}
		lo = o
	} else if o.below(r) {
		return pdmRange{}, false
	}
	if r.higher(o) {
		hi = o
	}
	return pdmRange{min: lo.min, minIn: lo.minIn, max: hi.max, maxIn: hi.maxIn}, true
}

func (r pdmRange) or(o pdmRange) []pdmRange {
	if r.covers(o) {
		return []pdmRange{r}
	}
	if o.covers(r) {
		return []pdmRange{o}
	}
	lo, hi := o, o
	if r.lower(o) {
		if r.below(o) && !r.meets(o) {
			return []pdmRange{r, o}
		}
		lo = r
	} else if o.below(r) && !o.meets(r) {
		return []pdmRange{o, r}
	}
	if r.higher(o) {
		hi = r
	}
	return []pdmRange{{min: lo.min, minIn: lo.minIn, max: hi.max, maxIn: hi.maxIn}}
}

// simple is s as one specifier. ok is unset when PDM has none for it.
func (s *pdmSpec) simple() (text string, ok bool) {
	if s.text != "" {
		return s.text, true
	}
	switch len(s.ranges) {
	case 1:
		return s.ranges[0].simple()
	case 2:
		left, right := s.ranges[0], s.ranges[1]
		gap := gapSpec(left, right)
		if gap == "" {
			return "", false
		}
		parts := []string{gap}
		if left.min != nil {
			parts = append([]string{boundOp(">", left.minIn) + left.min.String()}, parts...)
		}
		if right.max != nil {
			parts = append(parts, boundOp("<", right.maxIn)+right.max.String())
		}
		return strings.Join(parts, ","), true
	}
	return "", false
}

func boundOp(op string, in bool) string {
	if in {
		return op + "="
	}
	return op
}

func (r pdmRange) simple() (string, bool) {
	switch {
	case r.text != "":
		return r.text, true
	case r.min == nil && r.max == nil:
		return "", true
	case r.min == nil:
		return boundOp("<", r.maxIn) + r.max.String(), true
	case r.max == nil:
		return boundOp(">", r.minIn) + r.min.String(), true
	case CompareVersions(*r.min, *r.max) == 0:
		return "==" + r.min.String(), true
	case !r.minIn || r.maxIn:
		return "", false
	}
	lo, hi, at := epochReleases(*r.min, *r.max)
	if at >= len(lo)-1 || at == 0 || hi[at]-lo[at] != 1 {
		return "", false
	}
	if allZero(hi[at+1:]) && !r.max.IsPrerelease() && !r.max.hasPost && len(r.min.release) == at+1 {
		return "~=" + r.min.String(), true
	}
	return "", false
}

// epochReleases are the numbers of a and b, as long as each other, and where
// they first differ.
func epochReleases(a, b Version) (x, y []int, at int) {
	x, y = append([]int{a.epoch}, a.release...), append([]int{b.epoch}, b.release...)
	for len(x) < len(y) {
		x = append(x, 0)
	}
	for len(y) < len(x) {
		y = append(y, 0)
	}
	for at < len(x) && x[at] == y[at] {
		at++
	}
	return x, y, at
}

func allZero(list []int) bool {
	return !slices.ContainsFunc(list, func(n int) bool { return n != 0 })
}

// gapSpec is the != that leaves out what is between left and right, or "".
func gapSpec(left, right pdmRange) string {
	if left.max == nil || right.min == nil || left.maxIn {
		return ""
	}
	if !right.minIn {
		if CompareVersions(*left.max, *right.min) == 0 {
			return "!=" + left.max.String()
		}
		return ""
	}
	if left.max.IsPrerelease() || right.min.IsPrerelease() {
		return ""
	}
	lo, hi, at := epochReleases(*left.max, *right.min)
	if at == 0 || at >= len(lo)-1 || hi[at]-lo[at] != 1 || !allZero(lo[at+1:]) || !allZero(hi[at+1:]) {
		return ""
	}
	epoch := ""
	if left.max.epoch != 0 {
		epoch = strconv.Itoa(left.max.epoch) + "!"
	}
	return "!=" + epoch + releaseString(left.max.release[:min(at, len(left.max.release))]) + ".*"
}

// pdmClauses are the operator and version of each clause of text.
func pdmClauses(text string) (out [][2]string) {
	for c := range strings.SplitSeq(text, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		i := strings.IndexFunc(c, func(r rune) bool { return !strings.ContainsRune("=!<>~", r) })
		if i < 1 {
			panic(lockUnread("guget does not read the specifier " + text))
		}
		out = append(out, [2]string{c[:i], strings.TrimSpace(c[i:])})
	}
	return out
}

// parsePDMSpec reads a specifier.
func parsePDMSpec(text string) *pdmSpec {
	out := anyPDMSpec
	for _, c := range pdmClauses(text) {
		out, _ = out.combine(pdmAnd, readPDMClause(c[0], c[1]))
	}
	return out
}

func readPDMClause(op, version string) *pdmSpec {
	text := op + version
	fail := func() *pdmSpec { panic(lockUnread("guget does not read the specifier " + text)) }
	base, wild := strings.CutSuffix(version, ".*")
	v, err := ParseVersion(base)
	if err != nil || wild && op != "==" && op != "!=" || wild && (v.IsPrerelease() || v.hasPost) || len(v.local) > 0 && op != "==" && op != "!=" {
		return fail()
	}
	// upTo is the version the first n numbers of v end before.
	next := func(n int) *Version {
		up := Version{epoch: v.epoch, release: append(slices.Clone(v.release[:n]), 0)}
		up.release[n-1]++
		return &up
	}
	one := func(r pdmRange) *pdmSpec {
		r.text = text
		return pdmOf(r)
	}
	switch op {
	case ">", ">=":
		return one(pdmRange{min: &v, minIn: op == ">="})
	case "<", "<=":
		return one(pdmRange{max: &v, maxIn: op == "<="})
	case "~=":
		if len(v.release) < 2 {
			return fail()
		}
		return one(pdmRange{min: &v, minIn: true, max: next(len(v.release) - 1)})
	case "==", "!=":
		lo, hi := &v, &v
		if wild {
			lo = &Version{epoch: v.epoch, release: append(slices.Clone(v.release), 0)}
			hi = next(len(v.release))
		}
		if op == "==" {
			return one(pdmRange{min: lo, minIn: true, max: hi, maxIn: !wild})
		}
		s := pdmOf(pdmRange{max: lo}, pdmRange{min: hi, minIn: wild})
		s.text = text
		return s
	}
	return fail()
}

// openEnded is s with an upper bound of 4.0 read as none.
func (s *pdmSpec) openEnded() *pdmSpec {
	four := Version{release: []int{4, 0}}
	if n := len(s.ranges); n > 0 && s.ranges[n-1].max != nil && CompareVersions(*s.ranges[n-1].max, four) == 0 {
		ranges := slices.Clone(s.ranges)
		ranges[n-1].max, ranges[n-1].maxIn = nil, false
		return &pdmSpec{ranges: ranges}
	}
	return s
}

// within reports whether every Python of s is one of o's, as PDM judges it.
func (s *pdmSpec) within(o *pdmSpec) bool {
	if s.isEmpty() {
		return false
	}
	o = o.openEnded()
	if o.isAny() {
		return true
	}
	both, _ := s.combine(pdmAnd, o)
	return both.equal(s)
}

// contains reports whether s has every Python of o, as PDM judges it.
func (s *pdmSpec) contains(o *pdmSpec) bool {
	if s.isEmpty() {
		return false
	}
	s = s.openEnded()
	if s.isAny() {
		return true
	}
	both, _ := s.combine(pdmAnd, o)
	return both.equal(o)
}

// String is s as PDM writes it.
func (s *pdmSpec) String() string {
	if s.isEmpty() {
		return "<empty>"
	}
	if text, ok := s.simple(); ok {
		return text
	}
	parts := make([]string, len(s.ranges))
	for i, r := range s.ranges {
		parts[i], _ = r.simple()
		if parts[i] == "" && r.min != nil {
			parts[i] = boundOp(">", r.minIn) + r.min.String() + "," + boundOp("<", r.maxIn) + r.max.String()
		}
	}
	return strings.Join(parts, "||")
}
