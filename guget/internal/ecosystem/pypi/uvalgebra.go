package pypi

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// uv keeps every environment marker as a reduced, ordered decision
// diagram: one variable per node, each edge a range of the variable's
// values. Two markers that mean the same are the same diagram, and uv.lock
// shows a marker as the sum of products uv draws from the diagram. The
// types below hold markers the same way, so that guget can combine them
// (a requirement's marker with a fork's, a parent's reach with an edge's)
// and print the result as uv does.

// mref names a diagram: mTrue, mFalse, or a node of the algebra.
type mref int32

const (
	mTrue  mref = 0
	mFalse mref = 1
)

// Variable kinds in uv's order: strings first, then the Python version,
// then extras.
const (
	mvString int8 = iota
	mvVersion
	mvExtra
)

// String variables in uv's diagram order.
var mStringKeys = []string{"os_name", "sys_platform", "platform_system", "platform_machine", "platform_python_implementation", "implementation_name"}

// mStringKind is each string variable's rank where uv sorts the terms of
// a conjunction (alphabetical by its own names).
var mStringKind = map[string]int{"implementation_name": 0, "os_name": 1, "platform_machine": 3, "platform_python_implementation": 5, "platform_system": 9, "sys_platform": 12}

type mvar struct {
	kind int8
	key  int8   // index in mStringKeys
	name string // the extra
}

func cmpVar(a, b mvar) int {
	if a.kind != b.kind {
		return int(a.kind) - int(b.kind)
	}
	if a.key != b.key {
		return int(a.key) - int(b.key)
	}
	return strings.Compare(a.name, b.name)
}

// mval is a value of a variable: a release for the Python version, else a
// string.
type mval struct {
	rel []int
	s   string
}

func cmpVal(kind int8, a, b mval) int {
	if kind == mvVersion {
		n := max(len(a.rel), len(b.rel))
		for i := range n {
			x, y := 0, 0
			if i < len(a.rel) {
				x = a.rel[i]
			}
			if i < len(b.rel) {
				y = b.rel[i]
			}
			if x != y {
				if x < y {
					return -1
				}
				return 1
			}
		}
		return 0
	}
	return strings.Compare(a.s, b.s)
}

// mbound is one end of an interval.
type mbound struct {
	kind int8 // 0 unbounded, 1 included, 2 excluded
	v    mval
}

const (
	mUnbounded int8 = iota
	mIncluded
	mExcluded
)

// mspan is one interval; mset a sorted union of disjoint, non-touching
// intervals.
type mspan struct{ lo, hi mbound }
type mset []mspan

type medge struct {
	r  mset
	to mref
}

type mnode struct {
	v     mvar
	edges []medge // range variables
	hi    mref    // extras
	lo    mref
	// plat are the platform values from uv's exclusion table the node
	// or its children test (platformBits).
	plat uint32
}

// markerAlg is one set of diagrams. Diagrams of one algebra combine; it is
// not safe for concurrent use.
type markerAlg struct {
	// mixed is set once a diagram tests two platform values uv knows
	// cannot hold together (os_name 'nt' with sys_platform 'linux'):
	// uv then simplifies by that knowledge, which guget does not.
	mixed  bool
	nodes  []mnode
	unique map[string]mref
	ands   map[[2]mref]mref
	nots   map[mref]mref
}

func newMarkerAlg() *markerAlg {
	return &markerAlg{nodes: make([]mnode, 2), unique: map[string]mref{}, ands: map[[2]mref]mref{}, nots: map[mref]mref{}}
}

func (a *markerAlg) node(r mref) *mnode { return &a.nodes[r] }

// Interval comparisons. A lower bound and an upper bound are compared as
// where they put the interval's start and end.

func lowerLess(kind int8, a, b mbound) int {
	switch {
	case a.kind == mUnbounded && b.kind == mUnbounded:
		return 0
	case a.kind == mUnbounded:
		return -1
	case b.kind == mUnbounded:
		return 1
	}
	if c := cmpVal(kind, a.v, b.v); c != 0 {
		return c
	}
	if a.kind == b.kind {
		return 0
	}
	if a.kind == mIncluded {
		return -1
	}
	return 1
}

func upperLess(kind int8, a, b mbound) int {
	switch {
	case a.kind == mUnbounded && b.kind == mUnbounded:
		return 0
	case a.kind == mUnbounded:
		return 1
	case b.kind == mUnbounded:
		return -1
	}
	if c := cmpVal(kind, a.v, b.v); c != 0 {
		return c
	}
	if a.kind == b.kind {
		return 0
	}
	if a.kind == mExcluded {
		return -1
	}
	return 1
}

// spanEmpty reports an interval with no values.
func spanEmpty(kind int8, s mspan) bool {
	if s.lo.kind == mUnbounded || s.hi.kind == mUnbounded {
		return false
	}
	c := cmpVal(kind, s.lo.v, s.hi.v)
	return c > 0 || c == 0 && (s.lo.kind == mExcluded || s.hi.kind == mExcluded)
}

// touches reports whether an interval ending at hi and one starting at lo
// leave no gap, or overlap.
func touches(kind int8, hi, lo mbound) bool {
	if hi.kind == mUnbounded || lo.kind == mUnbounded {
		return true
	}
	c := cmpVal(kind, hi.v, lo.v)
	return c > 0 || c == 0 && (hi.kind == mIncluded || lo.kind == mIncluded)
}

func fullSet() mset { return mset{{}} }

func normSet(kind int8, spans []mspan) mset {
	var in []mspan
	for _, s := range spans {
		if !spanEmpty(kind, s) {
			in = append(in, s)
		}
	}
	sort.SliceStable(in, func(i, j int) bool { return lowerLess(kind, in[i].lo, in[j].lo) < 0 })
	var out mset
	for _, s := range in {
		if n := len(out); n > 0 && touches(kind, out[n-1].hi, s.lo) {
			if upperLess(kind, s.hi, out[n-1].hi) > 0 {
				out[n-1].hi = s.hi
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func intersect(kind int8, x, y mset) mset {
	var out []mspan
	for _, a := range x {
		for _, b := range y {
			s := mspan{lo: a.lo, hi: a.hi}
			if lowerLess(kind, b.lo, s.lo) > 0 {
				s.lo = b.lo
			}
			if upperLess(kind, b.hi, s.hi) < 0 {
				s.hi = b.hi
			}
			if !spanEmpty(kind, s) {
				out = append(out, s)
			}
		}
	}
	return normSet(kind, out)
}

func union(kind int8, x, y mset) mset {
	return normSet(kind, append(append([]mspan(nil), x...), y...))
}

func flip(b mbound) mbound {
	switch b.kind {
	case mIncluded:
		return mbound{kind: mExcluded, v: b.v}
	case mExcluded:
		return mbound{kind: mIncluded, v: b.v}
	}
	return b
}

func complement(kind int8, x mset) mset {
	var out []mspan
	lo := mbound{}
	for _, s := range x {
		if s.lo.kind != mUnbounded {
			out = append(out, mspan{lo: lo, hi: flip(s.lo)})
		}
		if s.hi.kind == mUnbounded {
			return normSet(kind, out)
		}
		lo = flip(s.hi)
	}
	out = append(out, mspan{lo: lo})
	return normSet(kind, out)
}

// boundKey writes a bound for the intern table.
func boundKey(b *strings.Builder, x mbound) {
	b.WriteByte('0' + byte(x.kind))
	if x.kind == mUnbounded {
		return
	}
	for _, n := range x.v.rel {
		b.WriteString(strconv.Itoa(n))
		b.WriteByte('.')
	}
	b.WriteString(x.v.s)
	b.WriteByte(0)
}

// create interns a node, applying uv's reduction: a node whose children
// are all one diagram is that diagram.
func (a *markerAlg) create(v mvar, edges []medge, hi, lo mref) mref {
	var b strings.Builder
	b.WriteByte('0' + byte(v.kind))
	b.WriteString(strconv.Itoa(int(v.key)))
	b.WriteString(v.name)
	b.WriteByte(0)
	if v.kind == mvExtra {
		if hi == lo {
			return hi
		}
		b.WriteString(strconv.Itoa(int(hi)) + "," + strconv.Itoa(int(lo)))
	} else {
		same := true
		for _, e := range edges[1:] {
			if e.to != edges[0].to {
				same = false
			}
		}
		if same {
			return edges[0].to
		}
		for _, e := range edges {
			for _, s := range e.r {
				boundKey(&b, s.lo)
				boundKey(&b, s.hi)
			}
			b.WriteString(">" + strconv.Itoa(int(e.to)) + ";")
		}
	}
	key := b.String()
	if r, ok := a.unique[key]; ok {
		return r
	}
	r := mref(len(a.nodes))
	plat := a.platformBits(v, edges)
	if v.kind == mvExtra {
		plat |= a.nodes[hi].plat | a.nodes[lo].plat
	}
	for _, e := range edges {
		plat |= a.nodes[e.to].plat
	}
	if excludedPair(plat) {
		a.mixed = true
	}
	a.nodes = append(a.nodes, mnode{v: v, edges: edges, hi: hi, lo: lo, plat: plat})
	a.unique[key] = r
	return r
}

// rangeEdges are the edges of a variable true on r: its intervals lead to
// true and the gaps to false, in order.
func rangeEdges(kind int8, r mset) []medge {
	var out []medge
	for _, s := range r {
		out = append(out, medge{r: mset{s}, to: mTrue})
	}
	for _, s := range complement(kind, r) {
		out = append(out, medge{r: mset{s}, to: mFalse})
	}
	sort.SliceStable(out, func(i, j int) bool { return lowerLess(kind, out[i].r[0].lo, out[j].r[0].lo) < 0 })
	return out
}

func (a *markerAlg) rangeNode(v mvar, r mset) mref {
	return a.create(v, rangeEdges(v.kind, r), 0, 0)
}

func (a *markerAlg) extraNode(name string, value bool) mref {
	if value {
		return a.create(mvar{kind: mvExtra, name: name}, nil, mTrue, mFalse)
	}
	return a.create(mvar{kind: mvExtra, name: name}, nil, mFalse, mTrue)
}

// mapEdges applies f to each child, joining touching edges that end up
// with one child.
func (a *markerAlg) mapEdges(kind int8, edges []medge, f func(mref) mref) []medge {
	var out []medge
	for _, e := range edges {
		to := f(e.to)
		if n := len(out); n > 0 && out[n-1].to == to && canConjoin(kind, out[n-1].r, e.r) {
			out[n-1].r = union(kind, out[n-1].r, e.r)
			continue
		}
		out = append(out, medge{r: e.r, to: to})
	}
	return out
}

func canConjoin(kind int8, x, y mset) bool {
	if len(x) == 0 || len(y) == 0 {
		return false
	}
	end, start := x[len(x)-1].hi, y[0].lo
	if end.kind == mUnbounded || start.kind == mUnbounded || cmpVal(kind, end.v, start.v) != 0 {
		return false
	}
	return end.kind != start.kind
}

// applyEdges splits two partitions of one variable into their common
// pieces and combines the children on each.
func (a *markerAlg) applyEdges(kind int8, x, y []medge, f func(mref, mref) mref) []medge {
	var out []medge
	for _, l := range x {
		for _, r := range y {
			in := intersect(kind, r.r, l.r)
			if len(in) == 0 {
				continue
			}
			to := f(l.to, r.to)
			if n := len(out); n > 0 && out[n-1].to == to && canConjoin(kind, out[n-1].r, in) {
				out[n-1].r = union(kind, out[n-1].r, in)
				continue
			}
			out = append(out, medge{r: in, to: to})
		}
	}
	return out
}

func (a *markerAlg) mapNode(r mref, f func(mref) mref) mref {
	n := a.nodes[r]
	if n.v.kind == mvExtra {
		hi := f(n.hi)
		lo := f(n.lo)
		return a.create(n.v, nil, hi, lo)
	}
	return a.create(n.v, a.mapEdges(n.v.kind, n.edges, f), 0, 0)
}

func (a *markerAlg) not(x mref) mref {
	switch x {
	case mTrue:
		return mFalse
	case mFalse:
		return mTrue
	}
	if r, ok := a.nots[x]; ok {
		return r
	}
	r := a.mapNode(x, a.not)
	a.nots[x] = r
	a.nots[r] = x
	return r
}

func (a *markerAlg) and(x, y mref) mref {
	switch {
	case x == mTrue:
		return y
	case y == mTrue || x == y:
		return x
	case x == mFalse || y == mFalse:
		return mFalse
	}
	key := [2]mref{min(x, y), max(x, y)}
	if r, ok := a.ands[key]; ok {
		return r
	}
	xn, yn := a.nodes[x], a.nodes[y]
	var r mref
	switch c := cmpVar(xn.v, yn.v); {
	case c < 0:
		r = a.mapNode(x, func(c mref) mref { return a.and(c, y) })
	case c > 0:
		r = a.mapNode(y, func(c mref) mref { return a.and(c, x) })
	case xn.v.kind == mvExtra:
		hi := a.and(xn.hi, yn.hi)
		lo := a.and(xn.lo, yn.lo)
		r = a.create(xn.v, nil, hi, lo)
	default:
		r = a.create(xn.v, a.applyEdges(xn.v.kind, xn.edges, yn.edges, a.and), 0, 0)
	}
	a.ands[key] = r
	return r
}

func (a *markerAlg) or(x, y mref) mref {
	return a.not(a.and(a.not(x), a.not(y)))
}

func (a *markerAlg) disjoint(x, y mref) bool { return a.and(x, y) == mFalse }

func (a *markerAlg) children(r mref) []mref {
	n := a.nodes[r]
	if n.v.kind == mvExtra {
		return []mref{n.hi, n.lo}
	}
	out := make([]mref, len(n.edges))
	for i, e := range n.edges {
		out[i] = e.to
	}
	return out
}

// restrict simplifies value assuming assumption holds, as uv does: the
// result agrees with value wherever assumption is true, and decisions
// needed only to restate the assumption go.
func (a *markerAlg) restrict(value, assumption mref) mref {
	return a.restrictCached(value, assumption, map[[2]mref]mref{})
}

func (a *markerAlg) restrictCached(value, assumption mref, cache map[[2]mref]mref) mref {
	if assumption == mTrue || value == mTrue || value == mFalse {
		return value
	}
	if assumption == mFalse {
		return mFalse
	}
	if value == assumption {
		return mTrue
	}
	if value == a.not(assumption) {
		return mFalse
	}
	key := [2]mref{value, assumption}
	if r, ok := cache[key]; ok {
		return r
	}
	vn, an := a.nodes[value], a.nodes[assumption]
	var r mref
	switch c := cmpVar(vn.v, an.v); {
	case c < 0:
		r = a.mapNode(value, func(c mref) mref { return a.restrictCached(c, assumption, cache) })
	case c > 0:
		q := mFalse
		for _, ch := range a.children(assumption) {
			q = a.or(q, ch)
		}
		r = a.restrictCached(value, q, cache)
	case vn.v.kind == mvExtra:
		pairs := [][2]mref{{vn.hi, an.hi}, {vn.lo, an.lo}}
		fallback, found := mref(0), false
		var res [2]mref
		for i, p := range pairs {
			if p[1] == mFalse {
				continue
			}
			res[i] = a.restrictCached(p[0], p[1], cache)
			if !found {
				fallback, found = res[i], true
			}
		}
		if !found {
			return mFalse
		}
		for i, p := range pairs {
			if p[1] == mFalse {
				res[i] = fallback
			}
		}
		r = a.create(vn.v, nil, res[0], res[1])
	default:
		kind := vn.v.kind
		fallback, found := mref(0), false
		a.applyEdges(kind, vn.edges, an.edges, func(v, s mref) mref {
			if s == mFalse {
				return mFalse
			}
			res := a.restrictCached(v, s, cache)
			if !found {
				fallback, found = res, true
			}
			return res
		})
		if !found {
			return mFalse
		}
		edges := a.applyEdges(kind, vn.edges, an.edges, func(v, s mref) mref {
			if s == mFalse {
				return fallback
			}
			return a.restrictCached(v, s, cache)
		})
		r = a.create(vn.v, edges, 0, 0)
	}
	cache[key] = r
	return r
}

var mPython = mvar{kind: mvVersion}

// pyRange is the interval of Pythons [lo, hi).
func pyRange(lo, hi mbound) mset { return normSet(mvVersion, []mspan{{lo: lo, hi: hi}}) }

// simplifyPython drops what a Python range already says from x, as uv
// writes markers under requires-python: the Python decisions outside the
// range go, and the outer pieces reach to either end.
func (a *markerAlg) simplifyPython(x mref, lo, hi mbound) mref {
	if x == mTrue || x == mFalse || lo.kind == mUnbounded && hi.kind == mUnbounded {
		return x
	}
	n := a.nodes[x]
	if n.v != mPython {
		if n.v.kind == mvExtra || cmpVar(n.v, mPython) > 0 {
			return x
		}
		return a.mapNode(x, func(c mref) mref { return a.simplifyPython(c, lo, hi) })
	}
	py := pyRange(lo, hi)
	if len(py) == 0 {
		return mFalse
	}
	var edges []medge
	for _, e := range n.edges {
		if in := intersect(mvVersion, e.r, py); len(in) > 0 {
			edges = append(edges, medge{r: in, to: e.to})
		}
	}
	first := edges[0].r
	edges[0].r = mset{{hi: first[len(first)-1].hi}}
	last := edges[len(edges)-1].r
	edges[len(edges)-1].r = mset{{lo: last[0].lo}}
	return a.create(n.v, edges, 0, 0)
}

// complexifyPython undoes simplifyPython: x within the Python range.
func (a *markerAlg) complexifyPython(x mref, lo, hi mbound) mref {
	if x == mFalse || lo.kind == mUnbounded && hi.kind == mUnbounded {
		return x
	}
	return a.and(x, a.rangeNode(mPython, pyRange(lo, hi)))
}

// withoutExtras is x with every extra assumed to hold either way.
func (a *markerAlg) withoutExtras(x mref) mref {
	if x == mTrue || x == mFalse {
		return x
	}
	n := a.nodes[x]
	if n.v.kind == mvExtra {
		return a.withoutExtras(a.or(n.hi, n.lo))
	}
	return a.mapNode(x, a.withoutExtras)
}

// pythonOnly reports whether x decides on the Python version alone.
func (a *markerAlg) pythonOnly(x mref) bool {
	return x == mTrue || x == mFalse || a.nodes[x].v == mPython && a.allTerminal(x)
}

func (a *markerAlg) allTerminal(x mref) bool {
	for _, c := range a.children(x) {
		if c != mTrue && c != mFalse {
			return false
		}
	}
	return true
}

// pythonBounds is the lowest and highest Python x allows, for a marker of
// the Python version alone: the span from the first true interval to the
// last.
func (a *markerAlg) pythonBounds(x mref) (mbound, mbound, bool) {
	if x == mTrue {
		return mbound{}, mbound{}, true
	}
	if !a.pythonOnly(x) || x == mFalse {
		return mbound{}, mbound{}, false
	}
	var r mset
	for _, e := range a.nodes[x].edges {
		if e.to == mTrue {
			r = union(mvVersion, r, e.r)
		}
	}
	return r[0].lo, r[len(r)-1].hi, true
}

// parse reads a PEP 508 marker into a diagram as uv lowers it. ok is false
// for a marker guget does not lower as uv does: "in" comparisons,
// platform_release and other version-like strings, and syntax it cannot
// read.
func (a *markerAlg) parse(marker string) (mref, bool) {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return mTrue, true
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) {
		return 0, false
	}
	return a.lower(node)
}

func (a *markerAlg) lower(n *markerNode) (mref, bool) {
	switch n.op {
	case "and", "or":
		acc := mTrue
		if n.op == "or" {
			acc = mFalse
		}
		for _, c := range n.children {
			r, ok := a.lower(c)
			if !ok {
				return 0, false
			}
			if n.op == "and" {
				acc = a.and(acc, r)
			} else {
				acc = a.or(acc, r)
			}
		}
		return acc, true
	}
	variable, value, op := n.lhs, n.rhs, n.cmp
	if !markerVariable(variable) && markerVariable(value) {
		variable, value = value, variable
		op = map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<=", "==": "==", "!=": "!=", "~=": "", "===": ""}[op]
		if op == "" {
			return 0, false
		}
	}
	if strings.ContainsAny(value, "'\"\\") {
		return 0, false
	}
	switch variable {
	case "python_version", "python_full_version":
		r, ok := pythonSpecRange(variable == "python_version", op, value)
		if !ok {
			return 0, false
		}
		return a.rangeNode(mPython, r), true
	case "extra":
		if op != "==" && op != "!=" {
			return 0, false
		}
		return a.extraNode(normalize(value), op == "=="), true
	case "platform_system":
		if v, ok := map[string]string{"Windows": "win32", "Darwin": "darwin", "Linux": "linux", "AIX": "aix", "Emscripten": "emscripten", "Android": "android"}[value]; ok {
			variable, value = "sys_platform", v
		}
	}
	key := slices.Index(mStringKeys, variable)
	if key < 0 {
		return 0, false
	}
	v := mval{s: value}
	var r mset
	switch op {
	case "==", ">=", "<=":
		r = mset{{lo: mbound{mIncluded, v}, hi: mbound{mIncluded, v}}}
	case "!=":
		r = complement(mvString, mset{{lo: mbound{mIncluded, v}, hi: mbound{mIncluded, v}}})
	case "<", ">":
		return mFalse, true
	default:
		return 0, false
	}
	return a.rangeNode(mvar{kind: mvString, key: int8(key)}, r), true
}

func markerVariable(s string) bool {
	switch s {
	case "python_version", "python_full_version", "extra", "os_name", "sys_platform", "platform_system", "platform_machine",
		"platform_python_implementation", "implementation_name", "platform_release", "platform_version", "implementation_version":
		return true
	}
	return false
}

func relBound(kind int8, rel []int) mbound { return mbound{kind: kind, v: mval{rel: trimRelease(rel)}} }

// pythonSpecRange is the Pythons a python_version or python_full_version
// comparison allows, as uv lowers it: release numbers alone, trailing
// zeros trimmed, python_version's two parts widened to whole minors.
func pythonSpecRange(short bool, op, value string) (mset, bool) {
	value = strings.TrimSpace(value)
	star := strings.HasSuffix(value, ".*")
	if star {
		if op != "==" && op != "!=" {
			return nil, false
		}
		value = strings.TrimSuffix(value, ".*")
	}
	v, err := ParseVersion(value)
	if err != nil || v.epoch != 0 {
		return nil, false
	}
	rel := v.release
	if short {
		if v.IsPrerelease() || v.hasPost || v.hasDev || len(v.local) > 0 {
			return nil, false
		}
		return shortPythonRange(op, star, rel)
	}
	return fullPythonRange(op, star, rel)
}

func fullPythonRange(op string, star bool, rel []int) (mset, bool) {
	t := trimRelease(rel)
	single := func(b mbound) mset { return mset{{lo: b, hi: b}} }
	switch {
	case star:
		hi := append([]int(nil), rel...)
		hi[len(hi)-1]++
		r := mset{{lo: relBound(mIncluded, rel), hi: relBound(mExcluded, hi)}}
		if op == "!=" {
			r = complement(mvVersion, r)
		}
		return r, true
	case op == "==" || op == "===":
		return single(relBound(mIncluded, t)), true
	case op == "!=":
		return complement(mvVersion, single(relBound(mIncluded, t))), true
	case op == "<":
		return mset{{hi: relBound(mExcluded, t)}}, true
	case op == "<=":
		return mset{{hi: relBound(mIncluded, t)}}, true
	case op == ">":
		return mset{{lo: relBound(mExcluded, t)}}, true
	case op == ">=":
		return mset{{lo: relBound(mIncluded, t)}}, true
	case op == "~=":
		if len(rel) < 2 {
			return nil, false
		}
		hi := append([]int(nil), rel[:len(rel)-1]...)
		hi[len(hi)-1]++
		return mset{{lo: relBound(mIncluded, t), hi: relBound(mExcluded, hi)}}, true
	}
	return nil, false
}

func shortPythonRange(op string, star bool, rel []int) (mset, bool) {
	allZero := func(xs []int) bool {
		for _, x := range xs {
			if x != 0 {
				return false
			}
		}
		return true
	}
	if star {
		switch {
		case len(rel) == 1:
			return fullPythonRange(op, true, rel)
		case allZero(rel[2:]):
			return fullPythonRange(op, true, rel[:2])
		}
		if op == "==" {
			return nil, true
		}
		return fullSet(), true
	}
	if op == "~=" {
		switch {
		case len(rel) == 2:
			return fullPythonRange("~=", false, rel)
		case allZero(rel[2:]):
			return fullPythonRange("==", true, rel[:2])
		}
		return nil, true
	}
	t := trimRelease(rel)
	if len(t) <= 2 {
		major, minor := t[0], 0
		if len(t) == 2 {
			minor = t[1]
		}
		mm := []int{major, minor}
		next := []int{major, minor + 1}
		switch op {
		case "==", "===":
			return fullPythonRange("==", true, mm)
		case "!=":
			return fullPythonRange("!=", true, mm)
		case ">":
			return fullPythonRange(">=", false, next)
		case "<":
			if major == 0 && minor == 0 {
				return nil, true
			}
			return fullPythonRange("<", false, mm)
		case ">=":
			if major == 0 && minor == 0 {
				return fullSet(), true
			}
			return fullPythonRange(">=", false, mm)
		case "<=":
			return fullPythonRange("<", false, next)
		}
		return nil, false
	}
	next := []int{rel[0], rel[1] + 1}
	switch op {
	case "==", "===":
		return nil, true
	case "!=":
		return fullSet(), true
	case "<", "<=":
		return fullPythonRange("<", false, next)
	case ">", ">=":
		return fullPythonRange(">=", false, next)
	}
	return nil, false
}

// platformValues are the values of uv's platform exclusion table, one bit
// each.
var platformValues = map[string]map[string]uint{
	"os_name":          {"nt": 0, "posix": 1},
	"sys_platform":     {"linux": 2, "darwin": 3, "ios": 4, "win32": 5, "aix": 6, "android": 7, "emscripten": 8, "cygwin": 9, "wasi": 10},
	"platform_machine": {"aarch64": 11},
	"platform_system":  {"FreeBSD": 12, "NetBSD": 13, "OpenBSD": 14, "SunOS": 15, "iOS": 16, "iPadOS": 17},
}

// platformExclusions are the pairs uv knows never hold together.
var platformExclusions = func() []uint32 {
	pair := func(a, b uint) uint32 { return 1<<a | 1<<b }
	out := []uint32{pair(0, 2), pair(0, 3), pair(0, 4), pair(1, 5), pair(3, 11)}
	for s := uint(12); s <= 17; s++ {
		for p := uint(2); p <= 10; p++ {
			if p == 4 && (s == 16 || s == 17) {
				continue
			}
			out = append(out, pair(s, p))
		}
	}
	return out
}()

func (a *markerAlg) platformBits(v mvar, edges []medge) uint32 {
	if v.kind != mvString {
		return 0
	}
	values := platformValues[mStringKeys[v.key]]
	var out uint32
	for _, e := range edges {
		for _, s := range e.r {
			for _, b := range []mbound{s.lo, s.hi} {
				if bit, ok := values[b.v.s]; ok && b.kind != mUnbounded {
					out |= 1 << bit
				}
			}
		}
	}
	return out
}

func excludedPair(bits uint32) bool {
	for _, p := range platformExclusions {
		if bits&p == p {
			return true
		}
	}
	return false
}
