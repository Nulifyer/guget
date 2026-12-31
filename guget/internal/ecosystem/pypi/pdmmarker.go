package pypi

import (
	"slices"
	"strconv"
	"strings"
)

// PDM writes the markers of pdm.lock after simplifying them, with rules of
// its own that depend on the order things are combined in. pdmLogic combines
// markers in the same steps, so that the text comes out the same.

// lockUnread is what the marker functions panic with for a marker PDM fails
// on or guget does not read. readLock recovers it.
type lockUnread string

// readLock runs f and reports what it could not read.
func readLock(f func()) (why string) {
	defer func() {
		if r := recover(); r != nil {
			u, ok := r.(lockUnread)
			if !ok {
				panic(r)
			}
			why = string(u)
		}
	}()
	f()
	return ""
}

type pdmKind int

const (
	pdmAny pdmKind = iota
	pdmEmpty
	pdmExpr // name op value
	pdmOneOf
	pdmNoneOf
	pdmAnd
	pdmOr
)

// pdmMarker is a marker. Markers are not changed once made.
type pdmMarker struct {
	kind            pdmKind
	name, op, value string
	turned          bool // written with the value first
	values          []string
	parts           []*pdmMarker
	// key is the same for markers PDM calls equal.
	key  string
	spec *pdmSpec
}

var (
	anyPDM   = &pdmMarker{kind: pdmAny, key: "*"}
	emptyPDM = &pdmMarker{kind: pdmEmpty, key: "<empty>"}
)

func pdmExpression(name, op, value string) *pdmMarker {
	return &pdmMarker{kind: pdmExpr, name: name, op: op, value: value, key: name + " " + op + " " + strconv.Quote(value)}
}

// pdmValues is a pdmOneOf or a pdmNoneOf, or what it is with fewer values.
func pdmValues(kind pdmKind, name string, values []string) *pdmMarker {
	switch {
	case len(values) == 0 && kind == pdmOneOf:
		return emptyPDM
	case len(values) == 0:
		return anyPDM
	case len(values) == 1 && kind == pdmOneOf:
		return pdmExpression(name, "==", values[0])
	case len(values) == 1:
		return pdmExpression(name, "!=", values[0])
	}
	return &pdmMarker{kind: kind, name: name, values: values, key: name + " " + strconv.Itoa(int(kind)) + " " + strings.Join(slices.Sorted(slices.Values(values)), "|")}
}

// pdmGroup is a pdmAnd or a pdmOr of parts as they are.
func pdmGroup(kind pdmKind, parts []*pdmMarker) *pdmMarker {
	m := &pdmMarker{kind: kind, parts: flattenPDM(kind, parts)}
	keys := make([]string, len(m.parts))
	for i, p := range m.parts {
		keys[i] = p.key
	}
	m.key = "(" + strings.Join(keys, map[pdmKind]string{pdmAnd: " and ", pdmOr: " or "}[kind]) + ")"
	if len(keys) < 2 {
		m.key = strconv.Itoa(int(kind)) + m.key
	}
	return m
}

func hasPDM(list []*pdmMarker, m *pdmMarker) bool {
	return slices.ContainsFunc(list, func(o *pdmMarker) bool { return o.key == m.key })
}

// flattenPDM is parts with those of the same kind in place of a group of them.
func flattenPDM(kind pdmKind, parts []*pdmMarker) []*pdmMarker {
	var out []*pdmMarker
	for _, p := range parts {
		list := []*pdmMarker{p}
		if p.kind == kind {
			list = flattenPDM(kind, p.parts)
		}
		for _, q := range list {
			if !hasPDM(out, q) {
				out = append(out, q)
			}
		}
	}
	return out
}

func (m *pdmMarker) single() bool {
	return m.kind == pdmExpr || m.kind == pdmOneOf || m.kind == pdmNoneOf
}

func (m *pdmMarker) String() string {
	switch m.kind {
	case pdmAny:
		return ""
	case pdmEmpty:
		return "<empty>"
	case pdmExpr:
		if m.turned {
			return `"` + m.value + `" ` + turnedOp(m.op) + " " + m.name
		}
		return m.name + " " + m.op + ` "` + m.value + `"`
	case pdmOneOf, pdmNoneOf:
		op, glue := " == ", " or "
		if m.kind == pdmNoneOf {
			op, glue = " != ", " and "
		}
		parts := make([]string, len(m.values))
		for i, v := range m.values {
			parts[i] = m.name + op + `"` + v + `"`
		}
		return strings.Join(parts, glue)
	}
	parts := make([]string, len(m.parts))
	for i, p := range m.parts {
		parts[i] = p.String()
		if m.kind == pdmAnd && p.kind != pdmExpr && p.kind != pdmAnd {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	if m.kind == pdmAnd {
		return strings.Join(parts, " and ")
	}
	return strings.Join(parts, " or ")
}

func turnedOp(op string) string {
	if t := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[op]; t != "" {
		return t
	}
	return op
}

// weight is how PDM ranks two forms of a marker: the comparisons in it, then
// the parts.
func (m *pdmMarker) weight() [2]int {
	switch m.kind {
	case pdmOneOf, pdmNoneOf:
		return [2]int{len(m.values), 1}
	case pdmAnd, pdmOr:
		var w [2]int
		for _, p := range m.parts {
			pw := p.weight()
			w[0], w[1] = w[0]+pw[0], w[1]+pw[1]
		}
		return w
	}
	return [2]int{1, 1}
}

// pdmLogic combines markers. It keeps what PDM keeps between steps: the
// first of several equal results is the one used again.
type pdmLogic struct {
	parsed         map[string]*pdmMarker
	cnfs, dnfs     map[string]*pdmMarker
	merges         map[string]*pdmMarker
	alone, inverse map[string]bool // comparisons seen, by how they are written
}

func newPDMLogic() *pdmLogic {
	return &pdmLogic{parsed: map[string]*pdmMarker{}, cnfs: map[string]*pdmMarker{}, dnfs: map[string]*pdmMarker{}, merges: map[string]*pdmMarker{},
		alone: map[string]bool{}, inverse: map[string]bool{}}
}

func (l *pdmLogic) and(a, b *pdmMarker) *pdmMarker { return l.combine(pdmAnd, a, b) }
func (l *pdmLogic) or(a, b *pdmMarker) *pdmMarker  { return l.combine(pdmOr, a, b) }

func (l *pdmLogic) combine(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	// neutral leaves the other side as it is, final settles the result.
	neutral, final := pdmAny, pdmEmpty
	if kind == pdmOr {
		neutral, final = pdmEmpty, pdmAny
	}
	switch {
	case a.kind == neutral:
		return b
	case a.kind == final:
		return a
	case a.kind == pdmAnd || a.kind == pdmOr:
		return l.join(kind, a, b)
	case b.kind == neutral:
		return a
	case b.kind == final:
		return b
	case b.kind == pdmAnd || b.kind == pdmOr:
		return l.join(kind, b, a)
	case a.kind == pdmExpr && b.kind == pdmExpr:
		if m := l.merge(kind, a, b); m != nil {
			return m
		}
		return pdmGroup(kind, []*pdmMarker{a, b})
	case a.kind == pdmExpr:
		a, b = b, a
	}
	if a.name != b.name {
		return pdmGroup(kind, []*pdmMarker{a, b})
	}
	if a.kind == pdmOneOf && b.kind == pdmNoneOf {
		a, b = b, a
	}
	return combineValues(kind, a, b)
}

// combineValues joins a, a set of values, with b, a comparison or a set.
func combineValues(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	keep := func(list []string, f func(string) bool) []string {
		return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return !f(v) })
	}
	in := func(list []string) func(string) bool {
		return func(v string) bool { return slices.Contains(list, v) }
	}
	not := func(f func(string) bool) func(string) bool { return func(v string) bool { return !f(v) } }
	add := func(more ...string) *pdmMarker {
		return pdmValues(a.kind, a.name, append(slices.Clone(a.values), keep(more, not(in(a.values)))...))
	}
	if b.kind != pdmExpr {
		switch {
		case a.kind == b.kind && (a.kind == pdmOneOf) == (kind == pdmOr):
			return add(b.values...)
		case a.kind == b.kind:
			return pdmValues(a.kind, a.name, keep(b.values, in(a.values)))
		case kind == pdmAnd:
			return pdmValues(pdmOneOf, a.name, keep(b.values, not(in(a.values))))
		}
		return pdmValues(pdmNoneOf, a.name, keep(a.values, not(in(b.values))))
	}
	fits := b.specifier().has
	switch {
	case a.kind == pdmOneOf && kind == pdmAnd:
		return pdmValues(pdmOneOf, a.name, keep(a.values, fits))
	case a.kind == pdmNoneOf && kind == pdmOr:
		return pdmValues(pdmNoneOf, a.name, keep(a.values, not(fits)))
	case a.kind == pdmOneOf && b.op == "==", a.kind == pdmNoneOf && b.op == "!=":
		return add(b.value)
	case a.kind == pdmOneOf && b.op == "!=":
		if in(a.values)(b.value) {
			return anyPDM
		}
		return b
	case a.kind == pdmNoneOf && b.op == "==":
		if in(a.values)(b.value) {
			return emptyPDM
		}
		return b
	case a.kind == pdmOneOf && len(keep(a.values, fits)) == len(a.values), a.kind == pdmNoneOf && len(keep(a.values, fits)) == 0:
		return b
	}
	return pdmGroup(kind, []*pdmMarker{a, b})
}

// join is a and b, or a or b, when one of them has parts.
func (l *pdmLogic) join(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	if kind == pdmAnd {
		return l.dnf(pdmGroup(pdmAnd, []*pdmMarker{a, b}))
	}
	plain := pdmGroup(pdmOr, []*pdmMarker{a, b})
	for (plain.kind == pdmAnd || plain.kind == pdmOr) && len(plain.parts) == 1 {
		plain = plain.parts[0]
	}
	all := l.cnf(plain)
	if all.kind != pdmAnd {
		return all
	}
	either := l.dnf(all)
	if either.kind != pdmOr {
		return either
	}
	best := either
	for _, m := range []*pdmMarker{all, plain} {
		w, b := m.weight(), best.weight()
		if slices.Compare(w[:], b[:]) < 0 {
			best = m
		}
	}
	return best
}

func (l *pdmLogic) cnf(m *pdmMarker) *pdmMarker { return l.normal(l.cnfs, pdmAnd, pdmOr, m) }
func (l *pdmLogic) dnf(m *pdmMarker) *pdmMarker { return l.normal(l.dnfs, pdmOr, pdmAnd, m) }

// normal is m as an outer of inners.
func (l *pdmLogic) normal(known map[string]*pdmMarker, outer, inner pdmKind, m *pdmMarker) *pdmMarker {
	if out := known[m.key]; out != nil {
		return out
	}
	out := m
	switch m.kind {
	case inner:
		lists := make([][]*pdmMarker, len(m.parts))
		n := 1
		for i, p := range m.parts {
			lists[i] = []*pdmMarker{l.normal(known, outer, inner, p)}
			if lists[i][0].kind == outer {
				lists[i] = lists[i][0].parts
			}
			if n *= len(lists[i]); n > 4096 {
				panic(lockUnread("a marker is too long to simplify"))
			}
		}
		var terms []*pdmMarker
		for i := range n {
			pick := make([]*pdmMarker, len(lists))
			for j := len(lists) - 1; j >= 0; j-- {
				pick[j] = lists[j][i%len(lists[j])]
				i /= len(lists[j])
			}
			terms = append(terms, l.of(inner, pick))
		}
		out = l.of(outer, terms)
	case outer:
		parts := make([]*pdmMarker, len(m.parts))
		for i, p := range m.parts {
			parts[i] = l.normal(known, outer, inner, p)
		}
		out = l.of(outer, parts)
	}
	known[m.key] = out
	return out
}

func samePDM(a, b []*pdmMarker) bool {
	return slices.EqualFunc(a, b, func(x, y *pdmMarker) bool { return x.key == y.key })
}

// of is parts as one marker, simplified pair by pair.
func (l *pdmLogic) of(kind pdmKind, parts []*pdmMarker) *pdmMarker {
	neutral, final, other := pdmAny, pdmEmpty, pdmOr
	if kind == pdmOr {
		neutral, final, other = pdmEmpty, pdmAny, pdmAnd
	}
	now := flattenPDM(kind, parts)
	var old []*pdmMarker
	for !samePDM(old, now) {
		old, now = now, nil
	next:
		for _, m := range old {
			if hasPDM(now, m) || m.kind == neutral {
				continue
			}
			for i, have := range now {
				if have.single() {
					both := l.combine(kind, have, m)
					if both.kind == final {
						return both
					}
					if both.single() {
						now[i] = both
						now = flattenPDM(kind, now)
						continue next
					}
				} else if have.kind == other {
					if both := l.absorb(kind, have, m); both != nil {
						now[i] = both
						now = flattenPDM(kind, now)
						continue next
					}
				}
			}
			now = append(now, m)
		}
	}
	for _, m := range now {
		if m.kind == final {
			return m
		}
	}
	switch {
	case len(now) == 0 && kind == pdmAnd:
		return anyPDM
	case len(now) == 0:
		return emptyPDM
	case len(now) == 1:
		return now[0]
	}
	return pdmGroup(kind, now)
}

// absorb is a, a group of the other kind, joined with b, when what they
// share makes that simple. Else it is nil.
func (l *pdmLogic) absorb(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	if hasPDM(a.parts, b) {
		return b
	}
	if b.kind != a.kind {
		return nil
	}
	var shared, ours, theirs []*pdmMarker
	for _, m := range a.parts {
		if hasPDM(b.parts, m) {
			shared = append(shared, m)
		} else {
			ours = append(ours, m)
		}
	}
	for _, m := range b.parts {
		if !hasPDM(a.parts, m) {
			theirs = append(theirs, m)
		}
	}
	switch {
	case len(ours) == 0:
		return a
	case len(theirs) == 0:
		return b
	case len(shared) == 0:
		return nil
	}
	both := l.combine(kind, pdmGroup(a.kind, ours), pdmGroup(a.kind, theirs))
	if len(ours) > 1 || len(theirs) > 1 {
		// PDM takes these in an order that changes from run to run.
		slices.Reverse(ours)
		slices.Reverse(theirs)
		if other := l.combine(kind, pdmGroup(a.kind, ours), pdmGroup(a.kind, theirs)); other.key != both.key && (other.single() || both.single()) {
			panic(lockUnread("PDM writes a marker in one form or another"))
		}
	}
	if !both.single() && both.kind != map[pdmKind]pdmKind{pdmOr: pdmAny, pdmAnd: pdmEmpty}[kind] {
		return nil
	}
	return l.combine(a.kind, both, pdmGroup(a.kind, shared))
}

// merge is two comparisons as one, or nil.
func (l *pdmLogic) merge(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	key := strconv.Itoa(int(kind)) + a.key + "\n" + b.key
	if m, known := l.merges[key]; known {
		return m
	}
	m := mergePDM(kind, a, b)
	l.merges[key] = m
	return m
}

func mergePDM(kind pdmKind, a, b *pdmMarker) *pdmMarker {
	if a.name == "python_version" && b.name == "python_full_version" || a.name == "python_full_version" && b.name == "python_version" {
		short, full := a, b
		if a.name != "python_version" {
			short, full = b, a
		}
		spec := shortPythonSpec(short)
		both, _ := spec.combine(kind, full.specifier())
		if both.equal(spec) {
			return short
		}
		return pdmFromSpec("python_full_version", both)
	}
	if a.name != b.name || a.name == "extra" && a.value != b.value {
		return nil
	}
	both, ok := a.specifier().combine(kind, b.specifier())
	switch {
	case !ok && a.op == "==" && b.op == "==" && kind == pdmOr:
		return pdmValues(pdmOneOf, a.name, []string{a.value, b.value})
	case !ok && a.op == "!=" && b.op == "!=" && kind == pdmAnd:
		return pdmValues(pdmNoneOf, a.name, []string{a.value, b.value})
	case !ok:
		return nil
	case both.equal(a.specifier()):
		return a
	case both.equal(b.specifier()):
		return b
	}
	return pdmFromSpec(a.name, both)
}

// shortPythonSpec is what a python_version comparison says of the full
// version.
func shortPythonSpec(m *pdmMarker) *pdmSpec {
	op, parts := m.op, strings.Split(m.value, ".")
	if op == "in" || op == "not in" || len(parts) > 2 || slices.Contains(parts, "*") {
		return m.specifier()
	}
	switch op {
	case "==", "!=":
		parts = append(parts, "*")
	case ">", "<=":
		n, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
		if err != nil {
			panic(lockUnread("a marker compares python_version with " + m.value))
		}
		parts[len(parts)-1] = strconv.Itoa(n + 1)
		op = map[string]string{">": ">=", "<=": "<"}[op]
	}
	return parsePDMSpec(op + strings.Join(parts, "."))
}

// pdmFromSpec is a comparison of name that says what spec does, or nil.
func pdmFromSpec(name string, spec *pdmSpec) *pdmMarker {
	switch {
	case spec.isAny():
		return anyPDM
	case spec.isEmpty():
		return emptyPDM
	case spec.op != "":
		m := pdmExpression(name, spec.op, spec.value)
		m.spec = spec
		return m
	}
	text, simple := spec.simple()
	clauses := pdmClauses(text)
	if !simple || len(clauses) != 1 {
		return nil
	}
	op, version := clauses[0][0], clauses[0][1]
	if n := strings.Count(version, "."); n < 2 && name == "python_full_version" {
		version += strings.Repeat(".0", 2-n)
	}
	m := pdmExpression(name, op, version)
	m.spec = spec
	return m
}

// specifier is what m, a comparison, says of its variable.
func (m *pdmMarker) specifier() *pdmSpec {
	if m.spec == nil {
		m.spec = m.readSpec()
	}
	return m.spec
}

func (m *pdmMarker) readSpec() *pdmSpec {
	if m.name != "python_version" && m.name != "python_full_version" && m.name != "platform_release" {
		if m.op == "~=" || m.op == "===" {
			panic(lockUnread("a marker compares " + m.name + " with " + m.op))
		}
		return &pdmSpec{op: m.op, value: m.value}
	}
	if m.op != "in" && m.op != "not in" {
		return parsePDMSpec(m.op + m.value)
	}
	op, kind := "==", pdmOr
	if m.op == "not in" {
		op, kind = "!=", pdmAnd
	}
	var out *pdmSpec
	for _, part := range strings.Fields(strings.ReplaceAll(m.value, ",", " ")) {
		if n := strings.Count(part, "."); n < 2 {
			if m.name == "python_version" {
				part += ".*"
			} else {
				part += ".0.0"
			}
		}
		s := parsePDMSpec(op + part)
		if out == nil {
			out = s
		} else {
			out, _ = out.combine(kind, s)
		}
	}
	if out == nil {
		return &pdmSpec{ranges: []pdmRange{{}}}
	}
	return out
}

// parse reads a marker.
func (l *pdmLogic) parse(marker string) *pdmMarker {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return anyPDM
	}
	if m := l.parsed[marker]; m != nil {
		return m
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) || strings.Contains(marker, `\`) {
		panic(lockUnread("guget does not read the marker " + marker))
	}
	m := l.of(pdmOr, []*pdmMarker{l.build(node)})
	l.parsed[marker] = m
	return m
}

func (l *pdmLogic) build(n *markerNode) *pdmMarker {
	if n.op == "" {
		return l.expression(n)
	}
	groups := []*markerNode{n}
	if n.op == "or" {
		groups = n.children
	}
	var out []*pdmMarker
	for _, g := range groups {
		list := []*markerNode{g}
		if g.op == "and" && (g == n || g.start == g.children[0].start) {
			list = g.children
		}
		m := anyPDM
		for _, c := range list {
			m = l.and(m, l.build(c))
		}
		out = append(out, m)
	}
	return l.of(pdmOr, out)
}

func (l *pdmLogic) expression(n *markerNode) *pdmMarker {
	named := func(s string) bool { return markerNames[s] || s == "extra" }
	name, op, value, turned := n.lhs, n.cmp, n.rhs, false
	if named(value) && !named(name) {
		name, op, value, turned = value, turnedOp(op), name, true
	}
	if !named(name) || named(value) || strings.Contains(value, `"`) {
		panic(lockUnread("guget does not read a marker about " + name))
	}
	if name == "extra" {
		value = normalize(value)
		if op != "==" && op != "!=" {
			panic(lockUnread("a marker compares extra with " + op))
		}
	}
	m := pdmExpression(name, op, value)
	m.turned = turned
	seen, others := l.alone, l.inverse
	if turned {
		seen, others = others, seen
	}
	if seen[m.key] = true; others[m.key] {
		// PDM uses the one it met first for both.
		panic(lockUnread("the marker " + m.String() + " is written both ways around"))
	}
	return m
}

// each is m with f in place of each comparison and set.
func (l *pdmLogic) each(m *pdmMarker, f func(*pdmMarker) *pdmMarker) *pdmMarker {
	switch m.kind {
	case pdmAny, pdmEmpty:
		return m
	case pdmAnd, pdmOr:
		parts := make([]*pdmMarker, len(m.parts))
		for i, p := range m.parts {
			parts[i] = l.each(p, f)
		}
		return l.of(m.kind, parts)
	}
	return f(m)
}

// only is what m says of names.
func (l *pdmLogic) only(m *pdmMarker, names ...string) *pdmMarker {
	return l.each(m, func(m *pdmMarker) *pdmMarker {
		if slices.Contains(names, m.name) {
			return m
		}
		return anyPDM
	})
}

// exclude is m without what it says of name.
func (l *pdmLogic) exclude(m *pdmMarker, name string) *pdmMarker {
	switch m.kind {
	case pdmAny, pdmEmpty:
		return m
	case pdmAnd, pdmOr:
		var parts []*pdmMarker
		for _, p := range m.parts {
			if p.single() && p.name == name {
				continue
			}
			if q := l.exclude(p, name); q.kind != pdmEmpty || m.kind == pdmOr {
				parts = append(parts, q)
			}
		}
		if len(parts) == 0 {
			return anyPDM
		}
		return l.of(m.kind, parts)
	}
	if m.name == name {
		return anyPDM
	}
	return m
}

// withExtras is m once it is known which extras are asked for.
func (l *pdmLogic) withExtras(m *pdmMarker, extras []string) *pdmMarker {
	return l.each(m, func(m *pdmMarker) *pdmMarker {
		if m.name != "extra" {
			return m
		}
		if m.kind != pdmExpr {
			panic(lockUnread("a marker combines extras in a way guget does not read"))
		}
		if slices.Contains(extras, m.value) == (m.op == "==") {
			return anyPDM
		}
		return emptyPDM
	})
}

// python is what m says of the Python version.
func (l *pdmLogic) python(m *pdmMarker) *pdmSpec {
	m = l.only(m, "python_version", "python_full_version")
	if m.kind == pdmAny {
		return anyPDMSpec
	}
	return pythonSpecOf(m)
}

func pythonSpecOf(m *pdmMarker) *pdmSpec {
	switch m.kind {
	case pdmAnd, pdmOr:
		out := pythonSpecOf(m.parts[0])
		for _, p := range m.parts[1:] {
			out, _ = out.combine(m.kind, pythonSpecOf(p))
		}
		return out
	case pdmExpr:
	default:
		panic(lockUnread("a marker compares Python in a way guget does not read"))
	}
	op, version := m.op, m.value
	digits := func(parts []string) []int {
		out := make([]int, len(parts))
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil
			}
			out[i] = n
		}
		return out
	}
	list := func(suffix string) []string {
		parts := strings.FieldsFunc(version, func(r rune) bool { return r == ' ' })
		if strings.Contains(version, ",") {
			parts = strings.Split(version, ",")
		}
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i]) + suffix
		}
		return parts
	}
	suffix := ""
	if m.name == "python_version" {
		switch op {
		case ">", "<=":
			n := digits(strings.Split(version, "."))
			if n == nil {
				panic(lockUnread("a marker compares python_version with " + version))
			}
			if n = n[:min(2, len(n))]; len(n) < 2 {
				n = append(n, 0)
			}
			n[len(n)-1]++
			version, op = releaseString(n), map[string]string{">": ">=", "<=": "<"}[op]
		case ">=", "<":
			if n := digits(strings.Split(version, ".")); len(n) > 2 {
				if slices.ContainsFunc(n[2:], func(i int) bool { return i != 0 }) {
					n[1]++
				}
				version = releaseString(n[:2])
			}
		case "==", "!=":
			if !strings.HasSuffix(version, ".*") && strings.Count(version, ".") < 2 {
				version += ".*"
			}
		case "in", "not in":
			suffix = ".*"
		}
	}
	if op != "in" && op != "not in" {
		return parsePDMSpec(op + version)
	}
	one, kind := "==", pdmOr
	if op == "not in" {
		one, kind = "!=", pdmAnd
	}
	var out *pdmSpec
	for _, v := range list(suffix) {
		s := parsePDMSpec(one + v)
		if out == nil {
			out = s
		} else {
			out, _ = out.combine(kind, s)
		}
	}
	if out == nil {
		panic(lockUnread("a marker compares Python with nothing"))
	}
	return out
}

// matches reports whether m can hold on a Python of python: what it says of
// platforms and implementations is left open.
func (l *pdmLogic) matches(m *pdmMarker, python *pdmSpec) bool {
	says := l.python(m)
	rest := m
	if !says.isAny() {
		rest = l.exclude(l.exclude(rest, "python_version"), "python_full_version")
	}
	rest = l.excludeOpen(rest)
	if both, _ := says.combine(pdmAnd, python); both.isEmpty() {
		return false
	}
	// Extras are left, and none is asked for here.
	rest = l.withExtras(rest, nil)
	if rest.kind == pdmAny || rest.kind == pdmEmpty {
		return rest.kind == pdmAny
	}
	// What the marker says of Python did not stand alone, and PDM judges it
	// for the Python it runs on itself, which is 3.10 or later.
	says = pythonSpecOf(rest)
	runs := parsePDMSpec(">=3.10")
	if both, _ := says.combine(pdmAnd, runs); both.isEmpty() {
		return false
	} else if both.equal(runs) {
		return true
	}
	panic(lockUnread("whether PDM counts " + m.String() + " depends on the Python it runs on"))
}

// excludeOpen is m without what it says of platforms and implementations,
// which PDM leaves out one at a time in an order that changes from run to run.
func (l *pdmLogic) excludeOpen(m *pdmMarker) *pdmMarker {
	var out *pdmMarker
	for _, name := range pdmOpenNames {
		if !m.names(name) {
			continue
		}
		rest := l.excludeOpen(l.exclude(m, name))
		if out != nil && out.key != rest.key {
			panic(lockUnread("PDM reads " + m.String() + " one way or another"))
		}
		out = rest
	}
	if out == nil {
		return m
	}
	return out
}

// names reports whether m says something of name.
func (m *pdmMarker) names(name string) bool {
	return m.name == name || slices.ContainsFunc(m.parts, func(p *pdmMarker) bool { return p.names(name) })
}

var pdmOpenNames = []string{"sys_platform", "platform_release", "platform_system", "platform_version", "os_name",
	"platform_machine", "implementation_name", "implementation_version", "platform_python_implementation"}
