package pypi

import (
	"slices"
	"strconv"
	"strings"
)

// poetryRange is a run of versions, one version when both bounds are it.
type poetryRange struct {
	min, max     *Version
	inMin, inMax bool
}

// poetrySpec is a version constraint as Poetry computes with it: its ranges,
// the lowest first. None is no version at all. Poetry's text for a spec
// depends on the bounds it ends up with, so these are the same steps.
type poetrySpec []poetryRange

var anyPoetrySpec = poetrySpec{{}}

func onePoetry(v Version) poetryRange { return poetryRange{&v, &v, true, true} }

func (r poetryRange) point() bool { return r.min != nil && r.max != nil && sameBound(r.min, r.max) }

func (r poetryRange) isAny() bool { return r.min == nil && r.max == nil }

func (r poetryRange) equal(o poetryRange) bool {
	return sameBound(r.min, o.min) && sameBound(r.max, o.max) && r.inMin == o.inMin && r.inMax == o.inMax
}

// filled is r, or nothing for a range without a version.
func (r poetryRange) filled() poetrySpec {
	if r.min != nil && r.max != nil {
		if c := CompareVersions(*r.min, *r.max); c > 0 || c == 0 && !(r.inMin && r.inMax) {
			return nil
		}
	}
	return poetrySpec{r}
}

func (r poetryRange) allows(v Version) bool {
	if r.point() {
		return CompareVersions(*r.min, v) == 0
	}
	if r.min != nil {
		o := v
		if !r.inMin && !r.min.hasPost && o.hasPost {
			o.hasPost, o.post, o.hasDev, o.dev = false, 0, false, 0
		}
		if c := CompareVersions(o, *r.min); c < 0 || c == 0 && !r.inMin {
			return false
		}
	}
	if r.max != nil {
		if c := CompareVersions(v, *r.max); c > 0 || c == 0 && !r.inMax {
			return false
		}
	}
	return true
}

// lower reports whether r starts before o, and higher whether it ends after.
func (r poetryRange) lower(o poetryRange) bool {
	if r.min == nil || o.min == nil {
		return r.min == nil && o.min != nil
	}
	c := CompareVersions(*r.min, *o.min)
	return c < 0 || c == 0 && r.inMin && !o.inMin
}

func (r poetryRange) higher(o poetryRange) bool {
	if r.max == nil || o.max == nil {
		return r.max == nil && o.max != nil
	}
	c := CompareVersions(*r.max, *o.max)
	return c > 0 || c == 0 && r.inMax && !o.inMax
}

// below reports whether r ends before o starts.
func (r poetryRange) below(o poetryRange) bool {
	if r.max == nil || o.min == nil {
		return false
	}
	c := CompareVersions(*r.max, *o.min)
	return c < 0 || c == 0 && !(r.inMax && o.inMin)
}

func (r poetryRange) beside(o poetryRange) bool {
	return sameBound(r.max, o.min) && r.inMax != o.inMin
}

func (r poetryRange) covers(o poetryRange) bool {
	switch {
	case o.point():
		return r.allows(*o.min)
	case r.point():
		return false
	}
	return !o.lower(r) && !o.higher(r)
}

func (r poetryRange) meets(o poetryRange) bool {
	switch {
	case o.point():
		return r.allows(*o.min)
	case r.point():
		return o.allows(*r.min)
	}
	return !o.below(r) && !r.below(o)
}

func (r poetryRange) and(o poetryRange) poetrySpec {
	switch {
	case o.point():
		if r.allows(*o.min) {
			return poetrySpec{o}
		}
		return nil
	case r.point():
		return o.and(r)
	}
	var out poetryRange
	if r.lower(o) {
		if r.below(o) {
			return nil
		}
		out.min, out.inMin = o.min, o.inMin
	} else {
		if o.below(r) {
			return nil
		}
		out.min, out.inMin = r.min, r.inMin
	}
	if r.higher(o) {
		out.max, out.inMax = o.max, o.inMax
	} else {
		out.max, out.inMax = r.max, r.inMax
	}
	return out.filled()
}

func (r poetryRange) or(o poetryRange) poetrySpec {
	switch {
	case o.point() && r.point():
		if r.equal(o) {
			return poetrySpec{o}
		}
		return poetryUnion(r, o)
	case r.point():
		return o.or(r)
	case o.point():
		switch {
		case r.allows(*o.min):
		case sameBound(o.min, r.min):
			r.inMin = true
		case sameBound(o.min, r.max):
			r.inMax = true
		default:
			return poetryUnion(r, o)
		}
		return poetrySpec{r}
	}
	touch := sameBound(r.max, o.min) && (r.inMax || o.inMin) || sameBound(r.min, o.max) && (r.inMin || o.inMax)
	if !touch && !r.meets(o) {
		return poetryUnion(r, o)
	}
	out := o
	if r.lower(o) {
		out.min, out.inMin = r.min, r.inMin
	}
	if r.higher(o) {
		out.max, out.inMax = r.max, r.inMax
	}
	return poetrySpec{out}
}

// not is r without o.
func (r poetryRange) not(o poetryRange) poetrySpec {
	switch {
	case r.point():
		if o.allows(*r.min) {
			return nil
		}
		return poetrySpec{r}
	case o.point():
		switch v := o.min; {
		case !r.allows(*v):
			return poetrySpec{r}
		case sameBound(v, r.min):
			r.inMin = false
			return r.filled()
		case sameBound(v, r.max):
			r.inMax = false
			return r.filled()
		default:
			return poetryUnion(slices.Concat(poetryRange{r.min, v, r.inMin, false}.filled(), poetryRange{v, r.max, false, r.inMax}.filled())...)
		}
	case !r.meets(o):
		return poetrySpec{r}
	}
	var out poetrySpec
	if r.lower(o) {
		if sameBound(r.min, o.min) {
			out = append(out, onePoetry(*r.min))
		} else {
			out = append(out, poetryRange{r.min, o.min, r.inMin, !o.inMin}.filled()...)
		}
	}
	if r.higher(o) {
		if sameBound(r.max, o.max) {
			out = append(out, onePoetry(*r.max))
		} else {
			out = append(out, poetryRange{o.max, r.max, !o.inMax, r.inMax}.filled()...)
		}
	}
	return poetryUnion(out...)
}

func (r poetryRange) compare(o poetryRange) int {
	switch {
	case r.min == nil && o.min != nil:
		return -1
	case r.min != nil && o.min == nil:
		return 1
	case r.min != nil:
		if c := CompareVersions(*r.min, *o.min); c != 0 {
			return c
		} else if r.inMin != o.inMin {
			return map[bool]int{true: -1, false: 1}[r.inMin]
		}
	}
	switch {
	case r.higher(o):
		return 1
	case o.higher(r):
		return -1
	}
	return 0
}

// poetryUnion is every version of ranges.
func poetryUnion(ranges ...poetryRange) poetrySpec {
	if slices.ContainsFunc(ranges, poetryRange.isAny) {
		return anyPoetrySpec
	}
	list := slices.Clone(ranges)
	slices.SortStableFunc(list, poetryRange.compare)
	var out poetrySpec
	for _, r := range list {
		if n := len(out) - 1; n >= 0 && (out[n].meets(r) || out[n].beside(r)) {
			out = append(out[:n], out[n].or(r)...)
		} else {
			out = append(out, r)
		}
	}
	return out
}

func (s poetrySpec) isEmpty() bool { return len(s) == 0 }
func (s poetrySpec) isAny() bool   { return len(s) == 1 && s[0].isAny() }
func (s poetrySpec) isRange() bool { return len(s) == 1 && !s[0].point() }

func (s poetrySpec) equal(o poetrySpec) bool {
	return slices.EqualFunc(s, o, poetryRange.equal)
}

// excluded is the one version s leaves out.
func (s poetrySpec) excluded() (Version, bool) {
	if len(s) < 2 {
		return Version{}, false
	}
	if out := anyPoetrySpec.not(s); len(out) == 1 && out[0].point() {
		return *out[0].min, true
	}
	return Version{}, false
}

// simple reports whether one comparison says s.
func (s poetrySpec) simple() bool {
	switch len(s) {
	case 0:
		return true
	case 1:
		return s[0].point() || s[0].min == nil || s[0].max == nil
	}
	_, one := s.excluded()
	return one
}

func (s poetrySpec) capped() bool {
	return !slices.ContainsFunc(s, func(r poetryRange) bool { return r.max == nil })
}

func (s poetrySpec) allows(v Version) bool {
	if out, one := s.excluded(); one {
		return CompareVersions(out, v) != 0
	}
	return slices.ContainsFunc(s, func(r poetryRange) bool { return r.allows(v) })
}

func (s poetrySpec) allowsAll(o poetrySpec) bool {
	i, j := 0, 0
	for i < len(s) && j < len(o) {
		if s[i].covers(o[j]) {
			j++
		} else {
			i++
		}
	}
	return j == len(o)
}

func (s poetrySpec) allowsAny(o poetrySpec) bool {
	for i, j := 0, 0; i < len(s) && j < len(o); {
		if s[i].meets(o[j]) {
			return true
		}
		if o[j].higher(s[i]) {
			i++
		} else {
			j++
		}
	}
	return false
}

func (s poetrySpec) and(o poetrySpec) poetrySpec {
	switch {
	case len(s) == 0 || len(o) == 0:
		return nil
	case len(s) == 1 && len(o) == 1:
		return s[0].and(o[0])
	case len(s) == 1:
		return o.and(s)
	}
	var out poetrySpec
	for i, j := 0, 0; i < len(s) && j < len(o); {
		out = append(out, s[i].and(o[j])...)
		if o[j].higher(s[i]) {
			i++
		} else {
			j++
		}
	}
	return poetryUnion(out...)
}

func (s poetrySpec) or(o poetrySpec) poetrySpec {
	if len(s) == 1 && len(o) == 1 {
		return s[0].or(o[0])
	}
	return poetryUnion(slices.Concat(s, o)...)
}

// not is s without o.
func (s poetrySpec) not(o poetrySpec) poetrySpec {
	switch {
	case len(s) == 0 || len(o) == 0:
		if len(s) > 1 {
			return nil // so Poetry says
		}
		return s
	case len(s) == 1 && len(o) == 1:
		return s[0].not(o[0])
	case len(s) == 1:
		var out poetrySpec
		at := s[0]
		for _, r := range o {
			if r.below(at) {
				continue
			} else if at.below(r) {
				break
			}
			left := at.not(r)
			switch len(left) {
			case 0:
				// Poetry stops here even with ranges kept before.
				return nil
			case 1:
				at = left[0]
			default:
				out = append(out, left[0])
				at = left[len(left)-1]
			}
		}
		return poetryUnion(append(out, at)...)
	}
	var out poetrySpec
	i, j := 0, 0
	at := s[0]
	next := func(keep bool) bool {
		if keep {
			out = append(out, at)
		}
		if i++; i == len(s) {
			return false
		}
		at = s[i]
		return true
	}
	theirs := func() bool {
		if j++; j < len(o) {
			return true
		}
		out = append(append(out, at), s[i+1:]...)
		return false
	}
	for {
		var more bool
		if r := o[j]; r.below(at) {
			more = theirs()
		} else if at.below(r) {
			more = next(true)
		} else {
			switch left := at.not(r); len(left) {
			case 0:
				more = next(false)
			case 1:
				if at = left[0]; at.higher(r) {
					more = theirs()
				} else {
					more = next(true)
				}
			default:
				out = append(out, left[0])
				at = left[len(left)-1]
				more = theirs()
			}
		}
		if !more {
			return poetryUnion(out...)
		}
	}
}

// firstDev is v's own first development release, where <v ends.
func firstDev(v Version) Version {
	v.hasDev, v.dev = true, 0
	return v
}

func maxText(v Version, in bool) string {
	if !in && v.hasDev && v.dev == 0 && v.preL == "" {
		v.hasDev = false
	}
	return v.String()
}

func (r poetryRange) String() string {
	if r.point() {
		return r.min.String()
	}
	if r.min != nil && r.max != nil && r.inMin && !r.inMax {
		if text, ok := wildcardText(*r.min, *r.max, false); ok {
			return "==" + text
		}
	}
	return rangeText(r, r, nil)
}

// rangeText is the text from one range's start to another's end, without the
// versions in between.
func rangeText(first, last poetryRange, out []poetryRange) string {
	var parts []string
	if first.min != nil {
		parts = append(parts, boundOp(">", first.inMin)+first.min.String())
	}
	for _, r := range out {
		parts = append(parts, "!="+r.max.String())
	}
	if last.max != nil {
		parts = append(parts, boundOp("<", last.inMax)+maxText(*last.max, last.inMax))
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, ",")
}

// wildcardText is "1.2.*" when it is the versions from first to second or, for
// a gap, the ones between.
func wildcardText(first, second Version, gap bool) (string, bool) {
	low, high := first, second
	if gap {
		low, high = second, first
	}
	if low.preL != "" || high.preL != "" || low.hasPost != high.hasPost || !low.hasDev || low.dev != 0 || high.hasDev && high.dev != 0 {
		return "", false
	}
	a, b := slices.Clone(first.release), slices.Clone(second.release)
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	if len(b) == 0 {
		return "", false
	}
	for len(a) < len(b) {
		a = append(a, 0)
	}
	if !allZero(a[len(b):]) {
		return "", false
	}
	a = a[:len(b)]
	if first.hasPost {
		first.hasDev = false
		return first.String() + ".*", slices.Equal(a, b) && first.post+1 == second.post
	}
	n := len(b) - 1
	if !slices.Equal(a[:n], b[:n]) || a[n]+1 != b[n] {
		return "", false
	}
	texts := make([]string, len(a))
	for i, x := range a {
		texts[i] = strconv.Itoa(x)
	}
	return strings.Join(texts, ".") + ".*", true
}

func (s poetrySpec) String() string {
	switch len(s) {
	case 0:
		return "<empty>"
	case 1:
		return s[0].String()
	case 2:
		one, two := s[0], s[1]
		if one.min == nil && one.max != nil && !one.inMax && two.min != nil && two.inMin && two.max == nil {
			if text, ok := wildcardText(*one.max, *two.min, true); ok {
				return "!=" + text
			}
		}
	}
	var texts []string
	for i := 0; i < len(s); {
		j := i + 1
		for j < len(s) && s[j-1].max != nil && sameBound(s[j-1].max, s[j].min) && !s[j-1].inMax && !s[j].inMin {
			j++
		}
		if j == i+1 {
			texts = append(texts, s[i].String())
		} else {
			texts = append(texts, rangeText(s[i], s[j-1], s[i:j-1]))
		}
		i = j
	}
	return strings.Join(texts, " || ")
}

// parsePoetrySpec reads a constraint as Poetry does. A marker's keeps its
// bounds as they are. It panics with lockUnread for one Poetry rejects or
// guget does not read.
func parsePoetrySpec(text string, marker bool) poetrySpec {
	if strings.TrimSpace(text) == "*" {
		return anyPoetrySpec
	}
	bad := lockUnread("guget does not read the version range " + text)
	alts := strings.FieldsFunc(strings.ReplaceAll(text, "||", "|"), func(r rune) bool { return r == '|' })
	var out poetrySpec
	for i, alt := range alts {
		var spec poetrySpec
		n := 0
		for rest := strings.Trim(alt, " \t\n,"); rest != ""; n++ {
			op := rest[:len(rest)-len(strings.TrimLeft(rest, "<>=!~^"))]
			rest = strings.TrimLeft(rest[len(op):], " \t")
			end := strings.IndexAny(rest, ", \t<>=!~^")
			if end < 0 {
				end = len(rest)
			}
			one := poetryClause(op, rest[:end], marker, bad)
			if n == 0 {
				spec = one
			} else {
				spec = spec.and(one)
			}
			if rest[end:] != "" && !strings.ContainsAny(rest[end:end+1], ", \t") {
				panic(bad)
			}
			rest = strings.TrimLeft(rest[end:], ", \t")
		}
		if n == 0 {
			panic(bad)
		}
		if i == 0 {
			out = spec
		} else {
			out = poetryUnion(slices.Concat(out, spec)...)
		}
	}
	if len(alts) == 0 {
		panic(bad)
	}
	return out
}

func poetryClause(op, text string, marker bool, bad lockUnread) poetrySpec {
	if strings.Trim(text, "xX*.") == "" && text != "" && op == "" {
		return anyPoetrySpec
	}
	base, wild := strings.CutSuffix(text, ".*")
	v, err := ParseVersion(base)
	if err != nil || len(v.local) > 0 {
		panic(bad)
	}
	end := func(v Version) *Version {
		if !marker && !v.IsPrerelease() {
			v = firstDev(v)
		}
		return &v
	}
	stable := v
	if v.IsPrerelease() {
		if stable.hasPost = v.hasPost && v.preL == ""; !stable.hasPost {
			stable.post = 0
		}
		stable.preL, stable.preN, stable.hasDev, stable.dev = "", 0, false, 0
	}
	from := poetryRange{min: &v, inMin: true}
	switch op {
	case "~", "~=", "^":
		if wild {
			panic(bad)
		}
		var high Version
		switch n := len(stable.release); {
		case op == "~" && n == 1, op == "~=" && n < 2:
			high = stepRelease(stable, 0)
		case op == "~":
			high = stepRelease(stable, 1)
		case op == "~=":
			high = stepRelease(stable, n-2)
		default:
			high = nextBreaking(v, stable)
		}
		from.max = end(high)
		return poetrySpec{from}
	case "<":
		return poetrySpec{{max: end(v)}}
	case "<=":
		return poetrySpec{{max: &v, inMax: true}}
	case ">":
		return poetrySpec{{min: &v}}
	case ">=":
		return poetrySpec{from}
	case "", "=", "==", "!=":
	default:
		panic(bad)
	}
	if wild {
		next := v
		switch {
		case v.hasPost:
			if !v.hasDev {
				next.post++
			}
			next.hasDev, next.dev = false, 0
		case !v.IsPrerelease():
			next = stepRelease(v, len(v.release)-1)
		default:
			panic(bad)
		}
		low := v
		if !marker {
			low, next = firstDev(low), firstDev(next)
		}
		in := poetrySpec{{min: &low, max: &next, inMin: true}}
		if op == "!=" {
			return anyPoetrySpec.not(in)
		}
		return in
	}
	if op == "!=" {
		return poetrySpec{{max: &v}, {min: &v}}
	}
	return poetrySpec{onePoetry(v)}
}

// stepRelease is v's release with the number at i one higher and those after
// it zero.
func stepRelease(v Version, i int) Version {
	out := Version{epoch: v.epoch, release: slices.Clone(v.release)}
	for len(out.release) <= i {
		out.release = append(out.release, 0)
	}
	out.release[i]++
	clear(out.release[i+1:])
	return out
}

// nextBreaking is the version ^v ends at.
func nextBreaking(v, stable Version) Version {
	switch {
	case v.release[0] > 0 || len(v.release) < 2:
		return stepRelease(stable, 0)
	case v.release[1] > 0 || len(v.release) < 3:
		return stepRelease(stable, 1)
	}
	return stepRelease(stable, 2)
}
