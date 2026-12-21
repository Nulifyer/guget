package pypi

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// uv prints a marker as a sum of products drawn from its diagram with
// Minato-Morreale's ISOP recurrence, extended to range variables, then
// sorts and groups the products. The steps below follow that order so the
// text comes out as uv writes it.

// mguard is a condition on one variable: a whole diagram node, or the
// edges of node that lead to child.
type mguard struct {
	node, child mref
	edge        bool
}

// mcover is a cover: false, true, a single guard, or branches of guards
// with the covers that follow them.
type mcover struct {
	kind     int8 // 0 false, 1 true, 2 guard, 3 branches
	guard    mref
	branches []mbranch
}

type mbranch struct {
	g     mguard
	cover *mcover
}

var (
	coverFalse = &mcover{kind: 0}
	coverTrue  = &mcover{kind: 1}
)

type isopResult struct {
	f     mref
	cover *mcover
}

func (a *markerAlg) isop(x mref) *mcover {
	return a.isopCached(x, x, map[[2]mref]isopResult{}).cover
}

func (a *markerAlg) guardNode(g mguard) mref {
	if !g.edge {
		return g.node
	}
	n := a.nodes[g.node]
	if n.v.kind == mvExtra {
		return a.extraNode(n.v.name, n.hi == g.child)
	}
	var r mset
	for _, e := range n.edges {
		if e.to == g.child {
			r = union(n.v.kind, r, e.r)
		}
	}
	return a.rangeNode(n.v, r)
}

type mcofactor struct {
	g            mguard
	lower, upper mref
}

func (a *markerAlg) isopCached(lower, upper mref, cache map[[2]mref]isopResult) isopResult {
	if lower == mFalse {
		return isopResult{mFalse, coverFalse}
	}
	if upper == mTrue {
		return isopResult{mTrue, coverTrue}
	}
	key := [2]mref{lower, upper}
	if r, ok := cache[key]; ok {
		return r
	}
	if lower == upper && a.allTerminal(lower) {
		return isopResult{lower, &mcover{kind: 2, guard: lower}}
	}
	exact := lower == upper
	cofactors := a.coverCofactors(lower, upper)
	commonUpper := mTrue
	for _, c := range cofactors {
		commonUpper = a.and(commonUpper, c.upper)
	}
	commonLower, function := mFalse, mFalse
	var order []mref
	branches := map[mref]*mbranch{}
	for _, c := range cofactors {
		required := a.and(c.lower, a.not(commonUpper))
		sub := a.isopCached(required, c.upper, cache)
		commonLower = a.or(commonLower, a.and(c.lower, a.not(sub.f)))
		if sub.f == mFalse {
			continue
		}
		if !exact {
			function = a.or(function, a.and(a.guardNode(c.g), sub.f))
		}
		if b, ok := branches[sub.f]; ok {
			b.g = mguard{node: a.or(a.guardNode(b.g), a.guardNode(c.g))}
			continue
		}
		branches[sub.f] = &mbranch{g: c.g, cover: sub.cover}
		order = append(order, sub.f)
	}
	common := a.isopCached(commonLower, commonUpper, cache)
	if exact {
		function = lower
	} else {
		function = a.or(function, common.f)
	}
	if common.f != mFalse {
		if b, ok := branches[common.f]; ok {
			b.g, b.cover = mguard{node: mTrue}, common.cover
		} else {
			branches[common.f] = &mbranch{g: mguard{node: mTrue}, cover: common.cover}
			order = append(order, common.f)
		}
	}
	out := &mcover{kind: 3}
	for _, f := range order {
		out.branches = append(out.branches, *branches[f])
	}
	r := isopResult{function, out}
	cache[key] = r
	return r
}

func (a *markerAlg) coverCofactors(lower, upper mref) []mcofactor {
	if lower == upper {
		n := a.nodes[lower]
		if n.v.kind == mvExtra {
			return []mcofactor{{mguard{node: lower, child: n.lo, edge: true}, n.lo, n.lo}, {mguard{node: lower, child: n.hi, edge: true}, n.hi, n.hi}}
		}
		var out []mcofactor
		seen := map[mref]bool{}
		for _, e := range n.edges {
			if !seen[e.to] {
				seen[e.to] = true
				out = append(out, mcofactor{mguard{node: lower, child: e.to, edge: true}, e.to, e.to})
			}
		}
		return out
	}
	// The first variable of either bound.
	var v mvar
	switch {
	case lower == mTrue || lower == mFalse:
		v = a.nodes[upper].v
	case upper == mTrue || upper == mFalse:
		v = a.nodes[lower].v
	default:
		v = a.nodes[lower].v
		if cmpVar(a.nodes[upper].v, v) < 0 {
			v = a.nodes[upper].v
		}
	}
	tests := func(r mref) bool { return r != mTrue && r != mFalse && a.nodes[r].v == v }
	if v.kind == mvExtra {
		ll, lh, ul, uh := lower, lower, upper, upper
		if tests(lower) {
			ll, lh = a.nodes[lower].lo, a.nodes[lower].hi
		}
		if tests(upper) {
			ul, uh = a.nodes[upper].lo, a.nodes[upper].hi
		}
		g := a.extraNode(v.name, true)
		return []mcofactor{{mguard{node: a.not(g)}, ll, ul}, {mguard{node: g}, lh, uh}}
	}
	le := []medge{{r: fullSet(), to: lower}}
	if tests(lower) {
		le = a.nodes[lower].edges
	}
	ue := []medge{{r: fullSet(), to: upper}}
	if tests(upper) {
		ue = a.nodes[upper].edges
	}
	type pair struct{ l, u mref }
	var order []pair
	regions := map[pair]mset{}
	i, j := 0, 0
	for i < len(le) && j < len(ue) {
		l, u := le[i], ue[j]
		if in := intersect(v.kind, l.r, u.r); len(in) > 0 {
			p := pair{l.to, u.to}
			if r, ok := regions[p]; ok {
				regions[p] = union(v.kind, r, in)
			} else {
				regions[p] = in
				order = append(order, p)
			}
		}
		lend, uend := l.r[len(l.r)-1].hi, u.r[len(u.r)-1].hi
		switch c := upperLess(v.kind, lend, uend); {
		case c < 0:
			i++
		case c > 0:
			j++
		default:
			i++
			j++
		}
	}
	var out []mcofactor
	for _, p := range order {
		if p.l == mFalse {
			out = append(out, mcofactor{mguard{node: mFalse}, p.l, p.u})
			continue
		}
		out = append(out, mcofactor{mguard{node: a.rangeNode(v, regions[p])}, p.l, p.u})
	}
	return out
}

// mexpr is one comparison of a product.
type mexpr struct {
	kind  int // uv's sort rank: the Python version, string keys, then extras
	key   string
	op    string
	value string
}

func (e mexpr) String() string {
	switch {
	case e.key == "extra":
		return "extra " + e.op + " '" + e.value + "'"
	case e.kind == 0:
		return e.key + " " + e.op + " '" + e.value + "'"
	}
	q := "'"
	if strings.Contains(e.value, "'") {
		q = `"`
	}
	return e.key + " " + e.op + " " + q + e.value + q
}

func (a *markerAlg) dnf(x mref) [][]mexpr {
	var out [][]mexpr
	a.collectCover(a.isop(x), &out, nil)
	for _, c := range out {
		sort.SliceStable(c, func(i, j int) bool { return c[i].kind < c[j].kind })
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		for k := 0; k < len(x) && k < len(y); k++ {
			if x[k].kind != y[k].kind {
				return x[k].kind < y[k].kind
			}
		}
		return len(x) < len(y)
	})
	return out
}

func (a *markerAlg) collectCover(c *mcover, out *[][]mexpr, path []mexpr) {
	switch c.kind {
	case 1:
		if len(path) > 0 {
			*out = append(*out, slices.Clone(path))
		}
	case 2:
		a.collectGuard(mguard{node: c.guard}, coverTrue, out, path)
	case 3:
		for _, b := range c.branches {
			a.collectGuard(b.g, b.cover, out, path)
		}
	}
}

func exprKind(v mvar) (int, string) {
	switch v.kind {
	case mvVersion:
		return 0, "python_full_version"
	case mvExtra:
		return 100, "extra"
	}
	key := mStringKeys[v.key]
	return 10 + mStringKind[key], key
}

func (a *markerAlg) collectGuard(g mguard, suffix *mcover, out *[][]mexpr, path []mexpr) {
	node, child := g.node, mTrue
	if g.edge {
		child = g.child
	}
	switch node {
	case mFalse:
		return
	case mTrue:
		a.collectCover(suffix, out, path)
		return
	}
	n := a.nodes[node]
	kind, key := exprKind(n.v)
	if n.v.kind == mvExtra {
		for _, side := range []struct {
			to mref
			op string
		}{{n.hi, "=="}, {n.lo, "!="}} {
			if side.to == child {
				a.collectCover(suffix, out, append(path, mexpr{kind, key, side.op, n.v.name}))
			}
		}
		return
	}
	var r mset
	for _, e := range n.edges {
		if e.to == child {
			r = union(n.v.kind, r, e.r)
		}
	}
	if excluded, ok := rangeInequality(n.v.kind, r); ok {
		p := path
		for _, v := range excluded {
			p = append(p, mexpr{kind, key, "!=", valueText(n.v.kind, v)})
		}
		a.collectCover(suffix, out, p)
		return
	}
	if n.v.kind == mvVersion {
		if v, ok := notStar(r); ok {
			a.collectCover(suffix, out, append(path, mexpr{kind, key, "!=", v + ".*"}))
			return
		}
	}
	for _, s := range r {
		p := path
		for _, t := range boundTerms(n.v.kind, s) {
			p = append(p, mexpr{kind, key, t[0], t[1]})
		}
		a.collectCover(suffix, out, p)
	}
}

func valueText(kind int8, v mval) string {
	if kind == mvVersion {
		return releaseString(v.rel)
	}
	return v.s
}

func releaseString(rel []int) string {
	parts := make([]string, len(rel))
	for i, n := range rel {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// rangeInequality is the values r leaves out when r is everything but a
// few single values.
func rangeInequality(kind int8, r mset) ([]mval, bool) {
	if len(r) == 0 || r[0].lo.kind != mUnbounded || r[len(r)-1].hi.kind != mUnbounded {
		return nil, false
	}
	var out []mval
	for i := 1; i < len(r); i++ {
		end, start := r[i-1].hi, r[i].lo
		if end.kind != mExcluded || start.kind != mExcluded || cmpVal(kind, end.v, start.v) != 0 {
			return nil, false
		}
		out = append(out, end.v)
	}
	return out, true
}

// notStar is X.Y when r is every Python but X.Y.*.
func notStar(r mset) (string, bool) {
	if len(r) != 2 || r[0].lo.kind != mUnbounded || r[0].hi.kind != mExcluded || r[1].lo.kind != mIncluded || r[1].hi.kind != mUnbounded {
		return "", false
	}
	v1, v2 := trimRelease(r[0].hi.v.rel), r[1].lo.v.rel
	switch {
	case len(v1) == 1 && slices.Equal(v2, []int{v1[0], 1}):
		return releaseString([]int{v1[0], 0}), true
	case len(v1) == 2 && slices.Equal(v2, []int{v1[0], v1[1] + 1}):
		return releaseString(v1), true
	}
	return "", false
}

// boundTerms are the comparisons for one interval, as uv writes them.
func boundTerms(kind int8, s mspan) [][2]string {
	if kind != mvVersion {
		if s.lo.kind == mIncluded && s.hi.kind == mIncluded && cmpVal(kind, s.lo.v, s.hi.v) == 0 {
			return [][2]string{{"==", s.lo.v.s}}
		}
		return lowerUpper(kind, s)
	}
	if s.lo.kind == mIncluded && s.hi.kind == mIncluded && cmpVal(kind, s.lo.v, s.hi.v) == 0 {
		return [][2]string{{"==", releaseString(s.lo.v.rel)}}
	}
	if s.lo.kind == mIncluded && s.hi.kind == mExcluded {
		v1, v2 := trimRelease(s.lo.v.rel), trimRelease(s.hi.v.rel)
		switch {
		case len(v1) == 1 && slices.Equal(v2, []int{v1[0], 1}):
			return [][2]string{{"==", releaseString([]int{v1[0], 0}) + ".*"}}
		case len(v1) == 2 && slices.Equal(v2, []int{v1[0], v1[1] + 1}):
			return [][2]string{{"==", releaseString(v1) + ".*"}}
		}
	}
	return lowerUpper(kind, s)
}

func lowerUpper(kind int8, s mspan) [][2]string {
	var out [][2]string
	switch s.lo.kind {
	case mIncluded:
		out = append(out, [2]string{">=", valueText(kind, s.lo.v)})
	case mExcluded:
		out = append(out, [2]string{">", valueText(kind, s.lo.v)})
	}
	switch s.hi.kind {
	case mIncluded:
		out = append(out, [2]string{"<=", valueText(kind, s.hi.v)})
	case mExcluded:
		out = append(out, [2]string{"<", valueText(kind, s.hi.v)})
	}
	return out
}

// str is x as uv writes it, "" for a marker that always holds.
func (a *markerAlg) str(x mref) string {
	switch x {
	case mTrue:
		return ""
	case mFalse:
		return "python_version < '0'"
	}
	clauses := a.dnf(x)
	if len(clauses) < 2 || allSingle(clauses) {
		return disjunction(clauses)
	}
	type group struct {
		first   mexpr
		clauses [][]mexpr
	}
	var groups []*group
	byFirst := map[mexpr]*group{}
	for _, c := range clauses {
		if len(c) == 0 {
			return disjunction(clauses)
		}
		g, ok := byFirst[c[0]]
		if !ok {
			g = &group{first: c[0]}
			byFirst[c[0]] = g
			groups = append(groups, g)
		}
		g.clauses = append(g.clauses, c)
	}
	sharedPrefix := len(groups) < len(clauses)
	type bySuffix struct {
		suffixes [][]mexpr
		prefixes [][]mexpr
	}
	var order []*bySuffix
	for _, g := range groups {
		first := g.clauses[0]
		n := 1
		if len(g.clauses) > 1 {
			n = len(first)
			for _, c := range g.clauses[1:] {
				k := 0
				for k < n && k < len(c) && first[k] == c[k] {
					k++
				}
				n = k
			}
		}
		var suffixes [][]mexpr
		empty := false
		for _, c := range g.clauses {
			if len(c[n:]) == 0 {
				empty = true
			}
			suffixes = append(suffixes, c[n:])
		}
		if empty {
			suffixes = nil
		}
		var found *bySuffix
		for _, s := range order {
			if sameClauses(s.suffixes, suffixes) {
				found = s
			}
		}
		if found == nil {
			found = &bySuffix{suffixes: suffixes}
			order = append(order, found)
		}
		found.prefixes = append(found.prefixes, first[:n])
	}
	sharedSuffix := false
	for _, s := range order {
		if len(s.suffixes) > 0 && len(s.prefixes) > 1 {
			sharedSuffix = true
		}
	}
	if !sharedPrefix && !sharedSuffix {
		return disjunction(clauses)
	}
	var b strings.Builder
	for i, s := range order {
		if i > 0 {
			b.WriteString(" or ")
		}
		if len(s.suffixes) == 0 {
			b.WriteString(disjunction(s.prefixes))
		} else {
			b.WriteString(operand(s.prefixes) + " and " + operand(s.suffixes))
		}
	}
	return b.String()
}

func allSingle(clauses [][]mexpr) bool {
	for _, c := range clauses {
		if len(c) != 1 {
			return false
		}
	}
	return true
}

func sameClauses(x, y [][]mexpr) bool {
	if len(x) != len(y) || (x == nil) != (y == nil) {
		return false
	}
	for i := range x {
		if !slices.Equal(x[i], y[i]) {
			return false
		}
	}
	return true
}

func operand(clauses [][]mexpr) string {
	if len(clauses) == 1 {
		return disjunction(clauses)
	}
	return "(" + disjunction(clauses) + ")"
}

func disjunction(clauses [][]mexpr) string {
	parts := make([]string, len(clauses))
	for i, c := range clauses {
		terms := make([]string, len(c))
		for j, e := range c {
			terms[j] = e.String()
		}
		s := strings.Join(terms, " and ")
		if len(clauses) > 1 && len(c) > 1 {
			s = "(" + s + ")"
		}
		parts[i] = s
	}
	return strings.Join(parts, " or ")
}
