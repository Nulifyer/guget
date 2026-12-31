package pypi

import (
	"slices"
	"strings"
)

// Poetry writes the markers of poetry.lock after simplifying them, with rules
// that depend on the order things are combined in. poetryLogic combines them
// in the same steps, so that the text comes out the same.

type poetryKind int

const (
	poetryAny poetryKind = iota
	poetryEmpty
	poetryOne   // name op value
	poetryAtoms // one name with several values: text says which
	poetryAnd
	poetryOr
)

// poetryMarker is a marker. Markers are not changed once made.
type poetryMarker struct {
	kind            poetryKind
	name, op, value string
	spec            poetrySpec  // of a Python version
	text            *poetryText // of another value
	parts           []*poetryMarker
	key             string // the same for equal markers
}

var (
	anyPoetry   = &poetryMarker{kind: poetryAny, key: "*"}
	emptyPoetry = &poetryMarker{kind: poetryEmpty, key: "<empty>"}
)

// poetryLoop is what a marker panics with that Poetry finds itself combining
// again while it combines it. Poetry then does without the step.
const (
	poetryLoop    = lockUnread("a marker goes in circles")
	poetryTooLong = lockUnread("a marker is too long to simplify")
)

func isPythonMarker(name string) bool {
	return name == "python_version" || name == "python_full_version"
}

func (m *poetryMarker) single() bool { return m.kind == poetryOne || m.kind == poetryAtoms }

func (m *poetryMarker) equal(o *poetryMarker) bool { return m.key == o.key }

func hasPoetry(list []*poetryMarker, m *poetryMarker) bool {
	return slices.ContainsFunc(list, m.equal)
}

func withoutPoetry(list, out []*poetryMarker) []*poetryMarker {
	return slices.DeleteFunc(slices.Clone(list), func(m *poetryMarker) bool { return hasPoetry(out, m) })
}

func (m *poetryMarker) String() string {
	switch m.kind {
	case poetryAny:
		return ""
	case poetryEmpty:
		return "<empty>"
	case poetryOne:
		return m.name + " " + m.op + ` "` + m.value + `"`
	}
	var texts []string
	glue := " and "
	if m.kind == poetryAtoms {
		for _, c := range m.text.parts {
			op := "=="
			if c.not {
				op = "!="
			}
			texts = append(texts, m.name+" "+op+` "`+c.value+`"`)
		}
		if m.text.kind == textUnion {
			glue = " or "
		}
		return strings.Join(texts, glue)
	}
	for _, p := range m.parts {
		text := p.String()
		if m.kind == poetryAnd && (p.kind == poetryOr || p.kind == poetryAtoms && p.text.kind == textUnion || p.kind == poetryAny || p.kind == poetryEmpty) {
			text = "(" + text + ")"
		}
		texts = append(texts, text)
	}
	if m.kind == poetryOr {
		glue = " or "
	}
	return strings.Join(texts, glue)
}

// weight is the number of comparisons, with a set counted whole and as one.
func (m *poetryMarker) weight() [2]int {
	switch m.kind {
	case poetryAtoms:
		return [2]int{len(m.text.parts), 1}
	case poetryAnd, poetryOr:
		var out [2]int
		for _, p := range m.parts {
			w := p.weight()
			out[0] += w[0]
			out[1] += w[1]
		}
		return out
	}
	return [2]int{1, 1}
}

func (m *poetryMarker) small() bool {
	w := m.weight()
	return slices.Compare(w[:], []int{2, 2}) <= 0
}

func flattenPoetry(kind poetryKind, list []*poetryMarker) []*poetryMarker {
	var out []*poetryMarker
	for _, m := range list {
		parts := []*poetryMarker{m}
		if m.kind == kind {
			parts = flattenPoetry(kind, m.parts)
		}
		for _, p := range parts {
			if !hasPoetry(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// poetryGroup is parts joined as they are.
func poetryGroup(kind poetryKind, parts ...*poetryMarker) *poetryMarker {
	m := &poetryMarker{kind: kind, parts: flattenPoetry(kind, parts)}
	keys := make([]string, len(m.parts))
	for i, p := range m.parts {
		keys[i] = p.key
	}
	glue := ")&("
	if kind == poetryOr {
		glue = ")|("
	}
	m.key = "(" + strings.Join(keys, glue) + ")"
	if len(m.parts) < 2 {
		m.key = glue + m.key
	}
	return m
}

// poetryCompare is the comparison of name with value.
func poetryCompare(name, op, value string) *poetryMarker {
	bad := lockUnread("guget does not read the marker " + name + " " + op + " " + value)
	m := &poetryMarker{kind: poetryOne, name: name, op: op, value: value}
	switch {
	case value == "" || strings.ContainsAny(value, `"\`) || value != strings.TrimSpace(value) || op == "===":
		panic(bad)
	case isPythonMarker(name):
		text := op + value
		if op == "in" || op == "not in" {
			text = pythonsIn(op, value)
		} else if n := strings.Count(value, ".") + 1; name == "python_full_version" && n < 3 {
			m.value += strings.Repeat(".0", 3-n)
			text = op + m.value
		}
		m.spec = parsePoetrySpec(text, true)
	case name == "platform_release" || strings.ContainsAny(value, "|,") && op != "in" && op != "not in" || strings.ContainsAny(value[:1], "<>=!~*") || name == "extra" && strings.ContainsAny(value, " \t"):
		panic(bad)
	case op == "==" || op == "!=":
		m.text = oneText(value, op == "!=", name == "extra")
	case (op == "in" || op == "not in") && name != "extra":
		for i, v := range splitValues(value) {
			if v == "" || strings.ContainsAny(v[:1], "<>=!~*") {
				panic(bad)
			}
			switch one := oneText(v, op == "not in", false); {
			case i == 0:
				m.text = one
			case op == "in" && m.text.kind == textOne:
				m.text = manyText(textUnion, false, m.text, one)
			case op == "in":
				m.text = manyText(textUnion, false, append(slices.Clip(m.text.parts), one)...)
			default:
				m.text = m.text.and(one)
			}
		}
	default:
		panic(bad)
	}
	m.key = m.String()
	return m
}

func splitValues(s string) []string {
	var out []string
	from := 0
	for i := 0; i < len(s); {
		if !strings.ContainsRune(" ,|", rune(s[i])) {
			i++
			continue
		}
		out = append(out, s[from:i])
		for i < len(s) && strings.ContainsRune(" ,|", rune(s[i])) {
			i++
		}
		from = i
	}
	return append(out, s[from:])
}

// pythonsIn is a list of Python versions as a version range.
func pythonsIn(op, value string) string {
	var out []string
	for _, v := range splitValues(value) {
		eq := "=="
		if op == "not in" {
			eq = "!="
		}
		if strings.Count(v, ".") < 2 {
			v += ".*"
			if op == "in" {
				eq = ""
			}
		}
		out = append(out, eq+v)
	}
	if op == "in" {
		return strings.Join(out, " || ")
	}
	return strings.Join(out, ", ")
}

// poetrySays is the comparison that says spec of name.
func poetrySays(name string, spec poetrySpec) *poetryMarker {
	text := spec.String()
	value := strings.TrimLeft(text, "<>=!")
	op := text[:len(text)-len(value)]
	if op == "" {
		op = "=="
	}
	if n := strings.Count(value, ".") + 1; name == "python_full_version" && n < 3 {
		return poetryCompare(name, op, value)
	}
	m := &poetryMarker{kind: poetryOne, name: name, op: op, value: value, spec: parsePoetrySpec(text, true)}
	m.key = m.String()
	return m
}

func poetrySet(name string, text *poetryText) *poetryMarker {
	return &poetryMarker{kind: poetryAtoms, name: name, text: text, key: name + " {" + text.key + "}"}
}

// poetryLogic holds what Poetry remembers while it combines markers.
type poetryLogic struct {
	parsed     map[string]*poetryMarker
	cnfs, dnfs map[string]*poetryMarker
	open       [2]map[string]bool
	pythons    map[string]poetrySpec
}

func newPoetryLogic() *poetryLogic {
	return &poetryLogic{parsed: map[string]*poetryMarker{}, cnfs: map[string]*poetryMarker{}, dnfs: map[string]*poetryMarker{},
		open: [2]map[string]bool{{}, {}}, pythons: map[string]poetrySpec{}}
}

func (l *poetryLogic) and(a, b *poetryMarker) *poetryMarker { return l.combine(poetryAnd, a, b) }
func (l *poetryLogic) or(a, b *poetryMarker) *poetryMarker  { return l.combine(poetryOr, a, b) }

func (l *poetryLogic) combine(kind poetryKind, a, b *poetryMarker) *poetryMarker {
	keeps, gives := poetryAny, poetryEmpty
	if kind == poetryOr {
		keeps, gives = gives, keeps
	}
	switch {
	case a.kind == keeps:
		return b
	case a.kind == gives:
		return a
	case !a.single():
		return l.normal(kind, a, b)
	case !b.single():
		return l.combine(kind, b, a)
	}
	if m := l.merge(kind, a, b); m != nil {
		return m
	}
	return poetryGroup(kind, a, b)
}

// normal joins markers in the form with the fewest comparisons.
func (l *poetryLogic) normal(kind poetryKind, list ...*poetryMarker) *poetryMarker {
	keys := make([]string, len(list))
	for i, m := range list {
		keys[i] = m.key
	}
	open, key := l.open[0], strings.Join(keys, "\x00")
	first, second, outer := l.dnf, l.cnf, poetryOr
	if kind == poetryOr {
		open, first, second, outer = l.open[1], second, first, poetryAnd
	}
	if open[key] {
		panic(poetryLoop)
	}
	open[key] = true
	defer delete(open, key)
	plain := poetryGroup(kind, list...)
	for (plain.kind == poetryAnd || plain.kind == poetryOr) && len(plain.parts) == 1 {
		plain = plain.parts[0]
	}
	one := first(plain)
	if one.kind != outer {
		return one
	}
	inner := poetryAnd + poetryOr - outer
	var two *poetryMarker
	looped := func() (looped bool) {
		defer func() {
			if r := recover(); r != nil {
				if looped = r == any(poetryLoop); !looped {
					panic(r)
				}
			}
		}()
		two = second(one)
		return false
	}()
	forms := []*poetryMarker{one, plain}
	if !looped {
		if two.kind != inner {
			return two
		}
		if forms = []*poetryMarker{one, two, plain}; kind == poetryOr {
			forms = []*poetryMarker{two, one, plain}
		}
	}
	best := forms[0]
	for _, m := range forms[1:] {
		a, b := m.weight(), best.weight()
		if slices.Compare(a[:], b[:]) < 0 {
			best = m
		}
	}
	return best
}

func (l *poetryLogic) cnf(m *poetryMarker) *poetryMarker { return l.form(l.cnfs, poetryAnd, m) }
func (l *poetryLogic) dnf(m *poetryMarker) *poetryMarker { return l.form(l.dnfs, poetryOr, m) }

// form is m with outer on the outside only.
func (l *poetryLogic) form(known map[string]*poetryMarker, outer poetryKind, m *poetryMarker) *poetryMarker {
	inner := poetryAnd + poetryOr - outer
	if m.kind != outer && m.kind != inner {
		return m
	}
	if out := known[m.key]; out != nil {
		return out
	}
	parts := make([]*poetryMarker, len(m.parts))
	for i, p := range m.parts {
		parts[i] = l.form(known, outer, p)
	}
	if m.kind == inner {
		rows := [][]*poetryMarker{nil}
		for _, p := range parts {
			list := []*poetryMarker{p}
			if p.kind == outer {
				list = p.parts
			}
			var next [][]*poetryMarker
			for _, row := range rows {
				for _, c := range list {
					next = append(next, append(slices.Clip(row), c))
				}
			}
			if rows = next; len(rows) > 5000 {
				panic(poetryTooLong)
			}
		}
		seen := map[string]bool{}
		parts = nil
		for _, row := range rows {
			keys := make([]string, len(row))
			for i, c := range row {
				keys[i] = c.key
			}
			slices.Sort(keys)
			if key := strings.Join(slices.Compact(keys), "\x00"); !seen[key] {
				seen[key] = true
				parts = append(parts, l.of(inner, row...))
			}
		}
	}
	out := l.of(outer, parts...)
	known[m.key] = out
	return out
}

// of joins parts and merges those that make one comparison together.
func (l *poetryLogic) of(kind poetryKind, parts ...*poetryMarker) *poetryMarker {
	keeps, gives, other := anyPoetry, emptyPoetry, poetryOr
	if kind == poetryOr {
		keeps, gives, other = gives, keeps, poetryAnd
	}
	now := flattenPoetry(kind, parts)
	var old []*poetryMarker
	for !slices.EqualFunc(old, now, (*poetryMarker).equal) {
		old, now = now, nil
		for _, m := range old {
			if hasPoetry(now, m) || m.kind == keeps.kind {
				continue
			}
			joined := false
			for i, have := range now {
				var both *poetryMarker
				if have.kind == other {
					both = l.absorb(kind, have, m)
				} else if m.kind == other {
					both = l.absorb(kind, m, have)
				} else if have.single() {
					u := l.combine(kind, have, m)
					if u.kind == gives.kind {
						return gives
					}
					if u.single() || kind == poetryOr && u.kind == poetryAnd && u.small() {
						both = u
					}
				}
				if both != nil {
					now[i], joined = both, true
					break
				}
			}
			if joined {
				now = flattenPoetry(kind, now)
			} else {
				now = append(now, m)
			}
		}
	}
	switch {
	case slices.ContainsFunc(now, gives.equal):
		return gives
	case len(now) == 0:
		return keeps
	case len(now) == 1:
		return now[0]
	}
	return poetryGroup(kind, now...)
}

// absorb joins m, a group of the other kind, with o when that is simple.
func (l *poetryLogic) absorb(kind poetryKind, m, o *poetryMarker) *poetryMarker {
	if hasPoetry(m.parts, o) {
		return o
	}
	if o.kind == poetryOne && isPythonMarker(o.name) {
		for _, p := range m.parts {
			if p.kind == poetryOne && isPythonMarker(p.name) {
				a, b := l.python(p), l.python(o)
				if kind == poetryAnd && a.allowsAll(b) || kind == poetryOr && b.allowsAll(a) {
					return o
				}
			}
		}
	}
	if o.kind != m.kind {
		return nil
	}
	ours, theirs := withoutPoetry(m.parts, o.parts), withoutPoetry(o.parts, m.parts)
	switch {
	case len(ours) == 0:
		return m
	case len(theirs) == 0:
		return o
	case len(ours) == len(m.parts):
		return nil
	}
	one := l.normal(kind, poetryGroup(m.kind, ours...), poetryGroup(m.kind, theirs...))
	end := poetryEmpty
	if kind == poetryOr {
		end = poetryAny
	}
	if one.single() || one.kind == end || one.kind == m.kind && one.small() {
		return l.combine(m.kind, one, poetryGroup(m.kind, withoutPoetry(m.parts, ours)...))
	}
	return nil
}

// merge makes one marker of two comparisons, or nil.
func (l *poetryLogic) merge(kind poetryKind, a, b *poetryMarker) *poetryMarker {
	if a.name != b.name {
		if isPythonMarker(a.name) && isPythonMarker(b.name) {
			return l.mergePythons(kind, a, b)
		}
		return nil
	}
	if a.text != nil {
		t := a.text.and
		if kind == poetryOr {
			t = a.text.or
		}
		switch r := t(b.text); {
		case r.kind == textEmpty:
			return emptyPoetry
		case r.kind == textAny:
			return anyPoetry
		case r.equal(a.text):
			return a
		case r.equal(b.text):
			return b
		case r.kind == textOne && r.not:
			return poetryCompare(a.name, "!=", r.value)
		case r.kind == textOne:
			return poetryCompare(a.name, "==", r.value)
		case !slices.ContainsFunc(r.parts, func(p *poetryText) bool {
			return p.kind != textOne || a.name != "extra" && p.not != (r.kind == textMulti)
		}):
			return poetrySet(a.name, r)
		}
		return nil
	}
	r := a.spec.and(b.spec)
	if kind == poetryOr {
		r = a.spec.or(b.spec)
	}
	switch {
	case r.isEmpty():
		return emptyPoetry
	case r.isAny():
		return anyPoetry
	case r.equal(a.spec):
		return a
	case r.equal(b.spec):
		return b
	case r.simple():
		return poetrySays(a.name, r)
	case a.name != "python_version":
		return nil
	case kind == poetryAnd && r.isRange():
		if m := l.parse(`python_version == "` + r[0].min.String() + `"`); l.python(m).equal(r) {
			return m
		}
		if l.python(a).and(l.python(b)).isEmpty() {
			return emptyPoetry
		}
	case kind == poetryOr && len(r) > 1:
		switch r = l.python(a).or(l.python(b)); {
		case r.isAny():
			return anyPoetry
		case r.simple():
			return poetrySays(a.name, r)
		case r.isRange():
			return poetryGroup(poetryAnd, poetrySays(a.name, poetrySpec{{min: r[0].min, inMin: r[0].inMin}}), poetrySays(a.name, poetrySpec{{max: r[0].max, inMax: r[0].inMax}}))
		}
	}
	return nil
}

// mergePythons is merge for a python_version and a python_full_version.
func (l *poetryLogic) mergePythons(kind poetryKind, a, b *poetryMarker) *poetryMarker {
	short, full := a, b
	if b.name == "python_version" {
		short, full = b, a
	}
	long := poetrySays("python_full_version", l.python(short))
	m := l.merge(kind, long, full)
	if m == nil {
		return nil
	}
	if m.equal(long) {
		return short
	}
	if m.kind != poetryOne {
		return m
	}
	text := m.String()
	n, want := strings.Count(text, ".")+1, 3
	switch loose := m.op == "<" || m.op == ">="; {
	case n < want:
		if loose {
			want = 2
			text = strings.ReplaceAll(text, "python_full_version", "python_version")
		}
		text = text[:len(text)-1] + strings.Repeat(".0", max(0, want-n)) + `"`
	case n == want && loose && strings.HasSuffix(text, `.0"`):
		text = strings.TrimSuffix(strings.ReplaceAll(text, "python_full_version", "python_version"), `.0"`) + `"`
	}
	return l.parse(text)
}

// parse reads a marker.
func (l *poetryLogic) parse(marker string) *poetryMarker {
	if marker = strings.TrimSpace(marker); marker == "" || marker == "*" {
		return anyPoetry
	}
	if m := l.parsed[marker]; m != nil {
		return m
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) {
		panic(lockUnread("guget does not read the marker " + marker))
	}
	m := l.normal(poetryOr, poetryGroups(marker, node, true)...)
	l.parsed[marker] = m
	return m
}

// poetryGroups are the alternatives of n. One in parentheses is a group of
// its own unless it is the whole marker.
func poetryGroups(marker string, n *markerNode, top bool) []*poetryMarker {
	closed := marker[n.start] == '(' && (n.op == "" || n.start < n.children[0].start)
	if closed && !top {
		return []*poetryMarker{poetryGroup(poetryOr, poetryGroups(marker, n, true)...)}
	}
	switch {
	case closed && marker[n.start] == '(' && top && n.op == "":
	case n.op == "or":
		var out []*poetryMarker
		for _, c := range n.children {
			if c.op == "and" && c.start == c.children[0].start {
				out = append(out, poetryGroups(marker, c, true)...)
			} else {
				out = append(out, poetryGroups(marker, c, false)...)
			}
		}
		return out
	case n.op == "and":
		var out []*poetryMarker
		for _, c := range n.children {
			out = append(out, poetryGroups(marker, c, false)...)
		}
		return []*poetryMarker{poetryGroup(poetryAnd, out...)}
	}
	name := n.lhs
	if short := poetryAliases[name]; short != "" {
		name = short
	}
	if !markerNames[name] && name != "extra" || markerNames[n.rhs] || n.rhs == "extra" {
		panic(lockUnread("guget does not read a marker about " + name))
	}
	return []*poetryMarker{poetryCompare(name, n.cmp, n.rhs)}
}

var poetryAliases = map[string]string{"os.name": "os_name", "sys.platform": "sys_platform", "platform.version": "platform_version",
	"platform.machine": "platform_machine", "platform.python_implementation": "platform_python_implementation", "python_implementation": "platform_python_implementation"}

// exclude is m without what it says of name.
func (l *poetryLogic) exclude(m *poetryMarker, name string) *poetryMarker {
	switch {
	case m.single() && m.name == name:
		return anyPoetry
	case m.kind != poetryAnd && m.kind != poetryOr:
		return m
	}
	var out []*poetryMarker
	for _, p := range m.parts {
		if p.single() && p.name == name {
			if m.kind == poetryOr {
				return anyPoetry
			}
			continue
		}
		if p = l.exclude(p, name); m.kind == poetryOr || p.kind != poetryEmpty {
			out = append(out, p)
		}
	}
	return l.normal(m.kind, out...)
}

// onlyPython is what m says of the Python version.
func (l *poetryLogic) onlyPython(m *poetryMarker) *poetryMarker {
	switch {
	case m.single() && !isPythonMarker(m.name):
		return anyPoetry
	case m.kind != poetryAnd && m.kind != poetryOr:
		return m
	}
	parts := make([]*poetryMarker, len(m.parts))
	for i, p := range m.parts {
		parts[i] = l.onlyPython(p)
	}
	return l.of(m.kind, parts...)
}

// within is m without what holds for every Python of python.
func (l *poetryLogic) within(m *poetryMarker, python poetrySpec) *poetryMarker {
	switch m.kind {
	case poetryOne:
		if !isPythonMarker(m.name) {
			return m
		}
		switch spec := l.python(m); {
		case spec.allowsAll(python):
			return anyPoetry
		case !spec.allowsAny(python):
			return emptyPoetry
		}
		if both := l.and(m, l.parse(nestedPython(python))); both.kind == poetryOne {
			return both
		}
	case poetryOr:
		if len(python) > 1 || python.isRange() {
			var pythons []*poetryMarker
			for _, p := range m.parts {
				if p.equal(l.onlyPython(p)) {
					pythons = append(pythons, p)
				}
			}
			if l.python(l.of(poetryOr, pythons...)).allowsAll(python) {
				return anyPoetry
			}
		}
		fallthrough
	case poetryAnd:
		parts := make([]*poetryMarker, len(m.parts))
		for i, p := range m.parts {
			parts[i] = l.within(p, python)
		}
		return l.of(m.kind, parts...)
	}
	return m
}

// poetryTerms are m's alternatives, each with its comparisons of name.
func (l *poetryLogic) poetryTerms(m *poetryMarker, name string) (rows [][][2]string, all bool) {
	m = l.dnf(m)
	list := []*poetryMarker{m}
	if m.kind == poetryOr {
		list = m.parts
	}
	all = true
	for _, c := range list {
		parts := []*poetryMarker{c}
		if c.kind == poetryAnd {
			parts = c.parts
		}
		row := [][2]string{}
		for _, p := range parts {
			if p.name != name && !(name == "python_version" && isPythonMarker(p.name)) {
				continue
			}
			if p.kind == poetryAtoms {
				row = append(row, [2]string{"", p.text.String()})
			} else {
				row = append(row, [2]string{p.op, p.value})
			}
		}
		all = all && len(row) > 0
		if !slices.ContainsFunc(rows, func(have [][2]string) bool { return slices.Equal(have, row) }) {
			rows = append(rows, row)
		}
	}
	return rows, all
}

// python are the Pythons m can hold for.
func (l *poetryLogic) python(m *poetryMarker) poetrySpec {
	if spec, ok := l.pythons[m.key]; ok {
		return spec
	}
	var spec poetrySpec
	switch l.onlyPython(m).kind {
	case poetryAny:
		spec = anyPoetrySpec
	case poetryEmpty:
	default:
		spec = l.pythonOf(m)
	}
	l.pythons[m.key] = spec
	return spec
}

// pythonOf is python for a marker as a dependency has it.
func (l *poetryLogic) pythonOf(m *poetryMarker) poetrySpec {
	rows, all := l.poetryTerms(m, "python_version")
	if !all {
		return anyPoetrySpec
	}
	var ors []string
	for _, row := range rows {
		var ands []string
		for _, c := range row {
			ands = append(ands, wholePython(c[0], c[1]))
		}
		ors = append(ors, strings.Join(ands, " "))
	}
	return parsePoetrySpec(strings.Join(ors, " || "), true)
}

// wholePython is a comparison with a python_version, which has two numbers,
// as one with the version of a Python.
func wholePython(op, version string) string {
	short := !strings.Contains(version, "*") && strings.Count(version, ".") < 2
	if short && !strings.Contains(version, ".") && (op == "==" || op == "!=") {
		version += ".0"
	}
	switch {
	case op == "==" && short:
		return "~" + version
	case op == "!=" && short:
		return "!=" + version + ".*"
	case op == "<=" || op == ">":
		v, err := ParseVersion(version)
		if err != nil {
			panic(lockUnread("guget does not read the marker python_version " + op + " " + version))
		}
		if len(v.release) < 3 {
			if v.IsPrerelease() || v.hasPost {
				panic(lockUnread("guget does not read the marker python_version " + op + " " + version))
			}
			return map[string]string{"<=": "<", ">": ">="}[op] + stepRelease(v, 1).String()
		}
	case op == "in" || op == "not in":
		return pythonsIn(op, version)
	}
	return op + version
}

// nestedPython is spec as a marker, "" for any Python.
func nestedPython(spec poetrySpec) string {
	switch {
	case spec.isAny():
		return ""
	case len(spec) > 1:
		parts := make([]string, len(spec))
		for i, r := range spec {
			parts[i] = "(" + nestedPython(poetrySpec{r}) + ")"
		}
		return strings.Join(parts, " or ")
	case len(spec) == 0:
		panic(lockUnread("no Python fits"))
	}
	name := func(v Version) string {
		if len(v.release) >= 3 {
			return "python_full_version"
		}
		return "python_version"
	}
	r := spec[0]
	if r.point() {
		return name(*r.min) + ` == "` + r.min.String() + `"`
	}
	side := func(v Version, op string, in, whole bool) string {
		if v.hasPost || v.IsPrerelease() && whole {
			panic(lockUnread("the project's Python requirement names a pre-release"))
		}
		v = Version{epoch: v.epoch, release: v.release}
		if whole && len(v.release) < 3 {
			for len(v.release) < 3 {
				v.release = append(slices.Clip(v.release), 0)
			}
		}
		return name(v) + " " + boundOp(op, in) + ` "` + v.String() + `"`
	}
	var parts []string
	if r.min != nil {
		parts = append(parts, side(*r.min, ">", r.inMin, !r.inMin))
	}
	if r.max != nil {
		parts = append(parts, side(*r.max, "<", r.inMax, r.inMax))
	}
	return strings.Join(parts, " and ")
}

// extrasOf are the extras m asks for, each as often as Poetry finds it.
func (l *poetryLogic) extrasOf(m *poetryMarker) []string {
	if !m.names("extra") {
		return nil
	}
	rows, _ := l.poetryTerms(m, "extra")
	var out []string
	for _, row := range rows {
		for _, c := range row {
			for _, x := range strings.FieldsFunc(c[1], func(r rune) bool { return r == '|' || r == ',' }) {
				if x = strings.TrimSpace(x); c[0] == "!=" || strings.HasPrefix(x, "!=") {
					continue
				}
				out = append(out, normalize(x))
			}
		}
	}
	return out
}

func (m *poetryMarker) names(name string) bool {
	return m.name == name || slices.ContainsFunc(m.parts, func(p *poetryMarker) bool { return p.names(name) })
}

// invert is when m does not hold.
func (l *poetryLogic) invert(m *poetryMarker) *poetryMarker {
	switch m.kind {
	case poetryAny:
		return emptyPoetry
	case poetryEmpty:
		return anyPoetry
	case poetryAtoms:
		parts := make([]*poetryText, len(m.text.parts))
		for i, p := range m.text.parts {
			if p.kind != textOne {
				panic(lockUnread("guget does not read the opposite of the marker " + m.String()))
			}
			parts[i] = oneText(p.value, !p.not, p.extra)
		}
		return poetrySet(m.name, manyText(textMulti+textUnion-m.text.kind, m.text.extra, parts...))
	case poetryAnd, poetryOr:
		parts := make([]*poetryMarker, len(m.parts))
		for i, p := range m.parts {
			parts[i] = l.invert(p)
		}
		return poetryGroup(poetryAnd+poetryOr-m.kind, parts...)
	}
	if m.op == "~=" {
		r := m.spec[0]
		return l.invert(poetryGroup(poetryAnd, poetryCompare(m.name, ">=", r.min.String()), poetryCompare(m.name, "<", r.max.String())))
	}
	op := map[string]string{"==": "!=", "!=": "==", ">": "<=", "<=": ">", ">=": "<", "<": ">=", "in": "not in", "not in": "in"}[m.op]
	return l.parse(m.name + " " + op + ` "` + m.value + `"`)
}

// with is m once extras are asked for.
func (l *poetryLogic) with(m *poetryMarker, extras []string) *poetryMarker {
	holds := func(value string, not bool) bool { return slices.Contains(extras, normalize(value)) != not }
	switch {
	case m.kind == poetryAnd || m.kind == poetryOr:
		parts := make([]*poetryMarker, len(m.parts))
		for i, p := range m.parts {
			parts[i] = l.with(p, extras)
		}
		return l.of(m.kind, parts...)
	case m.name != "extra":
		return m
	}
	yes := false
	if m.kind == poetryAtoms {
		one := func(p *poetryText) bool {
			if p.kind != textOne {
				panic(lockUnread("guget does not read the marker " + m.String()))
			}
			return holds(p.value, p.not)
		}
		if yes = slices.ContainsFunc(m.text.parts, one); m.text.kind == textMulti {
			yes = !slices.ContainsFunc(m.text.parts, func(p *poetryText) bool { return !one(p) })
		}
	} else {
		yes = holds(m.value, m.op == "!=")
	}
	if yes {
		return anyPoetry
	}
	return emptyPoetry
}
