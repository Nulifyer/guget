package pypi

import (
	"math"
	"slices"
)

// uvCut is a place between versions: before v, after v itself, or after v and
// its local versions, and for an end of its own before or after all.
type uvCut struct {
	end int8 // -1 before every version, 1 after
	v   Version
	// side is 0 before v, 1 after v, and past its local versions 2 for where
	// ==v ends and 3 for <=v, which uv tells apart.
	side int8
}

func (c uvCut) compare(o uvCut) int {
	if c.end != 0 || o.end != 0 {
		return int(c.end) - int(o.end)
	}
	if n := CompareVersions(c.v, o.v); n != 0 {
		a, b := c.v, o.v
		a.local, b.local = nil, nil
		if c.side < 2 && o.side < 2 || CompareVersions(a, b) != 0 {
			return n
		}
	}
	return int(c.side) - int(o.side)
}

// uvRange is a set of versions as uv computes with it: runs of them from one
// cut to another, the lowest first, that do not touch.
type uvRange [][2]uvCut

var (
	uvLowest, uvHighest = uvCut{end: -1}, uvCut{end: 1}
	uvAny               = uvRange{{uvLowest, uvHighest}}
)

func uvOne(v Version) uvRange { return uvRange{{{v: v}, {v: v, side: 1}}} }

func (r uvRange) not() uvRange {
	var out uvRange
	at := uvLowest
	for _, s := range r {
		if at.compare(s[0]) < 0 {
			out = append(out, [2]uvCut{at, s[0]})
		}
		at = s[1]
	}
	if at.compare(uvHighest) < 0 {
		out = append(out, [2]uvCut{at, uvHighest})
	}
	return out
}

func (r uvRange) and(o uvRange) uvRange {
	var out uvRange
	for i, j := 0, 0; i < len(r) && j < len(o); {
		lo, hi := r[i][0], r[i][1]
		if lo.compare(o[j][0]) < 0 {
			lo = o[j][0]
		}
		if o[j][1].compare(hi) < 0 {
			hi = o[j][1]
			j++
		} else {
			i++
		}
		if lo.compare(hi) < 0 {
			out = append(out, [2]uvCut{lo, hi})
		}
	}
	return out
}

func (r uvRange) equal(o uvRange) bool {
	return slices.EqualFunc(r, o, func(a, b [2]uvCut) bool { return a[0].compare(b[0]) == 0 && a[1].compare(b[1]) == 0 })
}

func (r uvRange) allows(v Version) bool { return len(r.and(uvOne(v))) > 0 }

// one reports whether r is a single version, as ==v is to uv.
func (r uvRange) one() bool {
	return len(r) == 1 && r[0][0].side == 0 && (r[0][1].side == 1 || r[0][1].side == 2) && r[0][0].end == 0 && r[0][1].end == 0 && CompareVersions(r[0][0].v, r[0][1].v) == 0
}

// uvRangeOf is the range of c. ok is false for a comparison guget does not
// read as uv does.
func uvRangeOf(c constraint) (r uvRange, ok bool) {
	if len(c.alts) != 1 {
		return nil, false
	}
	r = uvAny
	for _, cl := range c.alts[0] {
		v := cl.v
		exact := cl.op == "===" || (cl.op == "==" || cl.op == "!=") && !cl.wildcard && len(v.local) > 0
		if cl.op == "===" {
			var err error
			if v, err = ParseVersion(cl.text); err != nil {
				return nil, false
			}
		}
		if cl.any || len(v.local) > 0 && !exact {
			return nil, false
		}
		// first is where the versions of a release start, its development
		// releases included.
		first := func(v Version) uvCut {
			if !v.IsPrerelease() && !v.hasPost {
				v = firstDev(v)
			}
			return uvCut{v: v}
		}
		next := func(rel []int) uvCut {
			return first(stepRelease(Version{epoch: v.epoch, release: rel}, len(rel)-1))
		}
		var in uvRange
		switch op := cl.op; {
		case exact:
			in = uvOne(v)
		case cl.wildcard && (op == "==" || op == "!="):
			if v.IsPrerelease() || v.hasPost {
				return nil, false
			}
			in = uvRange{{first(v), next(v.release)}}
		case op == "==" || op == "!=":
			in = uvRange{{{v: v}, {v: v, side: 2}}}
		case op == ">=":
			in = uvRange{{{v: v}, uvHighest}}
		case op == "~=":
			in = uvRange{{{v: v}, next(v.release[:len(v.release)-1])}}
		case op == "<":
			in = uvRange{{uvLowest, first(v)}}
		case op == "<=":
			in = uvRange{{uvLowest, {v: v, side: 3}}}
		case op == ">":
			if !v.hasPost && !v.IsPrerelease() {
				v.hasPost, v.post = true, math.MaxInt
			}
			in = uvRange{{{v: v, side: 3}, uvHighest}}
		default:
			return nil, false
		}
		if cl.op == "!=" {
			in = in.not()
		}
		r = r.and(in)
	}
	return r, true
}

// sameUVRange reports whether two specifiers are the same range to uv.
func sameUVRange(a, b string) bool {
	if a == b {
		return true
	}
	x, err := parseConstraint(a)
	y, err2 := parseConstraint(b)
	if err != nil || err2 != nil {
		return false
	}
	r, ok := uvRangeOf(x)
	o, fine := uvRangeOf(y)
	return ok && fine && r.equal(o)
}

// uvClaim says that a package is in a range, or that it is not.
type uvClaim struct {
	positive bool
	in       uvRange
}

func (t uvClaim) not() uvClaim { return uvClaim{!t.positive, t.in} }

func (t uvClaim) and(o uvClaim) uvClaim {
	switch {
	case t.positive && o.positive:
		return uvClaim{true, t.in.and(o.in)}
	case t.positive:
		return uvClaim{true, t.in.and(o.in.not())}
	case o.positive:
		return uvClaim{true, o.in.and(t.in.not())}
	}
	return uvClaim{false, t.in.not().and(o.in.not()).not()}
}

func (t uvClaim) or(o uvClaim) uvClaim { return t.not().and(o.not()).not() }

func (t uvClaim) equal(o uvClaim) bool { return t.positive == o.positive && t.in.equal(o.in) }

// relation is how o stands when t holds.
func (t uvClaim) relation(o uvClaim) poetryRelation {
	switch both := t.and(o); {
	case both.equal(t):
		return subset
	case both.positive && len(both.in) == 0:
		return disjoint
	}
	return overlapping
}
