package pypi

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// poetryDep is a requirement as Poetry weighs it. Poetry changes some of
// them while it searches, so they are kept by pointer as it keeps them.
type poetryDep struct {
	name   string // normalized
	pretty string // as written
	extras []string
	spec   poetrySpec
	// raw is the constraint as the index has it, "" once it is another.
	raw    string
	marker *poetryMarker
	// transitive is the marker on the way to it, nil for marker.
	transitive *poetryMarker
	python     poetrySpec
	inExtras   []string
	optional   bool
	groups     []string
	// pre is allow-prereleases: "", "true" or "false".
	pre  string
	root bool
	// pick is set for a version the user picked of a package the project
	// does not require itself.
	pick bool
}

func (d *poetryDep) id() string { return withExtras(d.name, d.extras) }

func (d *poetryDep) path() *poetryMarker {
	if d.transitive != nil {
		return d.transitive
	}
	return d.marker
}

func (d *poetryDep) equal(o *poetryDep) bool { return d.id() == o.id() && d.spec.equal(o.spec) }

// key is the same for equal dependencies.
func (d *poetryDep) key() string {
	var b strings.Builder
	b.WriteString(d.id())
	bound := func(v *Version, in bool) {
		b.WriteByte(' ')
		if v != nil {
			short := *v
			for len(short.release) > 1 && short.release[len(short.release)-1] == 0 {
				short.release = short.release[:len(short.release)-1]
			}
			b.WriteString(short.String() + strconv.FormatBool(in))
		}
	}
	for _, r := range d.spec {
		bound(r.min, r.inMin)
		bound(r.max, r.inMax)
	}
	return b.String()
}

func (d *poetryDep) with(spec poetrySpec) *poetryDep {
	out := *d
	out.spec, out.raw = spec, ""
	return &out
}

// poetryPkg is a package at a version. The one a dependency asks for with
// extras is a package of its own, which requires the plain one.
type poetryPkg struct {
	name                    string
	version                 Version
	extras                  []string
	deps                    []*poetryDep
	byExtra                 map[string][]*poetryDep
	python                  poetrySpec
	pythonText, description string
	yanked, root            bool
	// block is the old block of a version read from it, and unserved why.
	block, unserved string
}

func (p *poetryPkg) id() string { return withExtras(p.name, p.extras) }

// key tells packages apart as Poetry does.
func (p *poetryPkg) key() string { return p.id() + " " + p.version.String() }

func (p *poetryPkg) satisfies(d *poetryDep) bool { return p.name == d.name && d.spec.allows(p.version) }

// foundPkg is a package and the dependency it was found for.
type foundPkg struct {
	dep *poetryDep
	pkg *poetryPkg
}

type poetryRelation int

const (
	overlapping poetryRelation = iota
	subset
	disjoint
)

// poetryTerm says that a package is, or is not, in a range. One of a
// solution has a level and an index, and a cause unless it is a decision.
type poetryTerm struct {
	dep          *poetryDep
	positive     bool
	level, index int
	cause        *poetryClash
	relations    map[*poetryTerm]poetryRelation
	joined       map[*poetryTerm]*poetryTerm
}

func (t *poetryTerm) inverse() *poetryTerm { return &poetryTerm{dep: t.dep, positive: !t.positive} }

func (t *poetryTerm) relation(o *poetryTerm) poetryRelation {
	if r, ok := t.relations[o]; ok {
		return r
	}
	if t.relations == nil {
		t.relations = map[*poetryTerm]poetryRelation{}
	}
	a, b := t.dep.spec, o.dep.spec
	r := overlapping
	switch {
	case o.positive && t.positive:
		if b.allowsAll(a) {
			r = subset
		} else if !a.allowsAny(b) {
			r = disjoint
		}
	case o.positive:
		if a.allowsAll(b) {
			r = disjoint
		}
	case t.positive:
		if !b.allowsAny(a) {
			r = subset
		} else if b.allowsAll(a) && t.dep.path().equal(o.dep.path()) {
			r = disjoint
		}
	default:
		if a.allowsAll(b) {
			r = subset
		}
	}
	t.relations[o] = r
	return r
}

// both is both terms at once, nil for none.
func (l *poetryLogic) both(t, o *poetryTerm) *poetryTerm {
	if out, ok := t.joined[o]; ok {
		return out
	}
	if t.joined == nil {
		t.joined = map[*poetryTerm]*poetryTerm{}
	}
	var spec poetrySpec
	positive := t.positive || o.positive
	switch {
	case t.positive && o.positive:
		spec = t.dep.spec.and(o.dep.spec)
	case t.positive:
		spec = t.dep.spec.not(o.dep.spec)
	case o.positive:
		spec = o.dep.spec.not(t.dep.spec)
	default:
		spec = t.dep.spec.or(o.dep.spec)
	}
	var out *poetryTerm
	if !spec.isEmpty() {
		dep := t.dep.with(spec)
		if positive && o.positive {
			dep.transitive = l.or(t.dep.path(), o.dep.path())
		}
		out = &poetryTerm{dep: dep, positive: positive}
	}
	t.joined[o] = out
	return out
}

// poetryClash is a set of terms that do not hold together, and why: two
// other clashes, or a requirement.
type poetryClash struct {
	terms    []*poetryTerm
	from     [2]*poetryClash
	requires bool
}

func (l *poetryLogic) clash(terms []*poetryTerm, a, b *poetryClash) *poetryClash {
	if len(terms) != 1 && a != nil {
		terms = slices.DeleteFunc(slices.Clone(terms), func(t *poetryTerm) bool { return t.positive && t.dep.root })
	}
	if len(terms) != 1 && (len(terms) != 2 || terms[0].dep.id() == terms[1].dep.id()) {
		var out []*poetryTerm
		for _, t := range terms {
			i := slices.IndexFunc(out, func(o *poetryTerm) bool { return o.dep.id() == t.dep.id() })
			if i < 0 {
				out = append(out, t)
			} else if out[i] = l.both(out[i], t); out[i] == nil {
				panic(lockUnread(t.dep.name + " requires itself"))
			}
		}
		terms = out
	}
	return &poetryClash{terms: terms, from: [2]*poetryClash{a, b}}
}

func (c *poetryClash) fails() bool {
	return len(c.terms) == 0 || len(c.terms) == 1 && c.terms[0].dep.root
}

// facts are the clashes c follows from.
func (c *poetryClash) facts() []*poetryClash {
	if c.from[0] == nil {
		return []*poetryClash{c}
	}
	return append(c.from[0].facts(), c.from[1].facts()...)
}

// orderedTerms are terms by package, in the order they came to.
type orderedTerms struct {
	of    map[string]*poetryTerm
	order []string
}

func (o *orderedTerms) set(id string, t *poetryTerm) {
	if o.of[id] == nil {
		o.order = append(o.order, id)
	}
	o.of[id] = t
}

func (o *orderedTerms) drop(id string) {
	if o.of[id] != nil {
		delete(o.of, id)
		o.order = slices.DeleteFunc(o.order, func(s string) bool { return s == id })
	}
}

// poetrySearch is one run of Poetry's version solver.
type poetrySearch struct {
	p *poetryProvider
	l *poetryLogic

	clashes map[string][]*poetryClash
	done    map[*poetryClash]bool
	doneAt  map[int]map[*poetryClash]bool

	assigned []*poetryTerm
	decided  map[string]*poetryPkg
	decision []string
	positive orderedTerms
	negative map[string]*poetryTerm

	keys map[string][]int

	// found are the versions found for a package at each level, the last
	// search's results by dependency, and which level added which.
	found   map[string][]*[]*foundPkg
	last    map[string]*[]*foundPkg
	recent  []string
	foundAt map[int][]string
	steps   int
}

// poetrySplit is what a search panics with when it needs one for each side
// of a requirement that differs by environment.
type poetrySplit struct{ sides []poetryOverrides }

// noPoetrySolution is what it panics with when no versions fit.
type noPoetrySolution struct{}

func newPoetrySearch(p *poetryProvider) *poetrySearch {
	return &poetrySearch{p: p, l: p.l, clashes: map[string][]*poetryClash{}, done: map[*poetryClash]bool{}, doneAt: map[int]map[*poetryClash]bool{},
		decided: map[string]*poetryPkg{}, positive: orderedTerms{of: map[string]*poetryTerm{}}, negative: map[string]*poetryTerm{}, keys: map[string][]int{},
		found: map[string][]*[]*foundPkg{}, last: map[string]*[]*foundPkg{}, foundAt: map[int][]string{}}
}

// solve are the packages of the solution, in the order they were decided.
func (s *poetrySearch) solve() []*poetryPkg {
	root := s.p.root
	dep := &poetryDep{name: root.name, pretty: root.name, spec: poetrySpec{onePoetry(root.version)}, marker: anyPoetry, python: anyPoetrySpec, root: true}
	s.add(&poetryClash{terms: []*poetryTerm{{dep: dep}}})
	for next := root.name; next != ""; next = s.choose() {
		s.propagate(next)
	}
	var out []*poetryPkg
	for _, id := range s.decision {
		if p := s.decided[id]; !p.root {
			out = append(out, p)
		}
	}
	return out
}

func (s *poetrySearch) add(c *poetryClash) {
	for _, t := range c.terms {
		if id := t.dep.id(); !slices.Contains(s.clashes[id], c) {
			s.clashes[id] = append(s.clashes[id], c)
		}
	}
}

func (s *poetrySearch) propagate(id string) {
	changed := []string{id}
	for len(changed) > 0 {
		i := s.p.order.next(len(changed))
		id, changed = changed[i], slices.Delete(slices.Clone(changed), i, i+1)
		mark := func(id string) {
			if !slices.Contains(changed, id) {
				changed = append(changed, id)
			}
		}
		for _, c := range slices.Backward(slices.Clone(s.clashes[id])) {
			if s.done[c] {
				continue
			}
			next, conflict := s.derive(c)
			if conflict {
				next, _ = s.derive(s.resolve(c))
				changed = nil
				mark(next)
				break
			}
			if next != "" {
				mark(next)
			}
		}
	}
}

// derive adds what follows from c: the package it is about, or conflict when
// c holds.
func (s *poetrySearch) derive(c *poetryClash) (id string, conflict bool) {
	var open *poetryTerm
	for _, t := range c.terms {
		switch s.relation(t) {
		case disjoint:
			s.finish(c)
			return "", false
		case overlapping:
			if open != nil {
				return "", false
			}
			open = t
		}
	}
	if open == nil {
		return "", true
	}
	s.finish(c)
	s.assign(&poetryTerm{dep: open.dep, positive: !open.positive, level: len(s.decision), index: len(s.assigned), cause: c})
	return open.dep.id(), false
}

func (s *poetrySearch) finish(c *poetryClash) {
	level := len(s.decision)
	s.done[c] = true
	if s.doneAt[level] == nil {
		s.doneAt[level] = map[*poetryClash]bool{}
	}
	s.doneAt[level][c] = true
}

// resolve finds the root of a conflict and goes back to where it can be
// avoided.
func (s *poetrySearch) resolve(c *poetryClash) *poetryClash {
	isNew := false
	for !c.fails() {
		if s.steps++; s.steps > settleLimit {
			panic(lockUnread("too many versions conflict"))
		}
		var term, latest, rest *poetryTerm
		back := 1
		for _, t := range c.terms {
			by := s.satisfier(t)
			switch {
			case latest == nil:
				term, latest = t, by
			case latest.index < by.index:
				back = max(back, latest.level)
				term, latest, rest = t, by, nil
			default:
				back = max(back, by.level)
			}
			if term == t {
				if rest = s.l.both(latest, term.inverse()); rest != nil {
					back = max(back, s.satisfier(rest.inverse()).level)
				}
			}
		}
		if back < latest.level || latest.cause == nil {
			for level := len(s.decision); level > back; level-- {
				for done := range s.doneAt[level] {
					delete(s.done, done)
				}
				delete(s.doneAt, level)
				s.forget(level)
			}
			s.backtrack(back)
			if isNew {
				s.add(c)
			}
			return c
		}
		var terms []*poetryTerm
		for _, t := range c.terms {
			if t != term {
				terms = append(terms, t)
			}
		}
		for _, t := range latest.cause.terms {
			if !t.dep.equal(latest.dep) {
				terms = append(terms, t)
			}
		}
		if rest != nil && !rest.dep.equal(latest.dep) {
			terms = append(terms, rest.inverse())
		}
		c, isNew = s.l.clash(terms, c, latest.cause), true
	}
	s.recover(c)
	panic(noPoetrySolution{})
}

// recover splits the search when it fails over two requirements that never
// apply together.
func (s *poetrySearch) recover(c *poetryClash) {
	var names []string
	of := map[string][]*poetryDep{}
	for _, f := range c.facts() {
		if !f.requires {
			continue
		}
		for _, t := range f.terms {
			if !t.positive {
				if of[t.dep.name] == nil {
					names = append(names, t.dep.name)
				}
				of[t.dep.name] = append(of[t.dep.name], t.dep)
			}
		}
	}
	world := func(d *poetryDep) *poetryMarker {
		return s.l.and(s.l.and(s.l.exclude(d.path(), "extra"), s.l.exclude(d.marker, "extra")), s.p.world)
	}
	for _, name := range names {
		for i, a := range of[name] {
			for _, b := range of[name][i+1:] {
				if !a.spec.and(b.spec).isEmpty() {
					continue
				}
				x, y := world(a), world(b)
				if x.kind == poetryEmpty || y.kind == poetryEmpty || s.l.and(x, y).kind != poetryEmpty {
					continue
				}
				panic(poetrySplit{s.p.splitBy(x)})
			}
		}
	}
}

func (s *poetrySearch) assign(t *poetryTerm) {
	s.assigned = append(s.assigned, t)
	s.register(t)
}

func (s *poetrySearch) register(t *poetryTerm) {
	id := t.dep.id()
	if old := s.positive.of[id]; old != nil {
		both := s.l.both(old, t)
		if both == nil {
			panic(lockUnread("guget lost track of " + id))
		}
		s.positive.set(id, both)
		return
	}
	if old := s.negative[id]; old != nil {
		if t = s.l.both(t, old); t == nil {
			panic(lockUnread("guget lost track of " + id))
		}
	}
	if t.positive {
		delete(s.negative, id)
		s.positive.set(id, t)
	} else {
		s.negative[id] = t
	}
}

func (s *poetrySearch) backtrack(level int) {
	gone := map[string]bool{}
	for n := len(s.assigned) - 1; s.assigned[n].level > level; n-- {
		t := s.assigned[n]
		s.assigned = s.assigned[:n]
		id := t.dep.id()
		gone[id] = true
		if t.cause == nil {
			delete(s.decided, id)
			s.decision = slices.DeleteFunc(s.decision, func(d string) bool { return d == id })
		}
	}
	for id := range gone {
		s.positive.drop(id)
		delete(s.negative, id)
	}
	for _, t := range s.assigned {
		if gone[t.dep.id()] {
			s.register(t)
		}
	}
}

func (s *poetrySearch) relation(t *poetryTerm) poetryRelation {
	if have := s.positive.of[t.dep.id()]; have != nil {
		return have.relation(t)
	}
	if have := s.negative[t.dep.id()]; have != nil {
		return have.relation(t)
	}
	return overlapping
}

// satisfier is the first assignment after which t holds.
func (s *poetrySearch) satisfier(t *poetryTerm) *poetryTerm {
	var have *poetryTerm
	id := t.dep.id()
	for _, a := range s.assigned {
		if a.dep.id() != id {
			continue
		}
		if have == nil {
			have = a
		} else {
			have = s.l.both(have, a)
		}
		if have == nil {
			break
		}
		if have.relation(t) == subset {
			return a
		}
	}
	panic(lockUnread("guget lost track of " + id))
}

// search are the versions for d at the current level.
func (s *poetrySearch) search(d *poetryDep) []*foundPkg {
	plain := d
	if len(d.extras) > 0 {
		c := *d
		c.extras = nil
		plain = &c
	}
	key := plain.key()
	list := s.last[key]
	if list != nil {
		s.recent = append(slices.DeleteFunc(s.recent, func(k string) bool { return k == key }), key)
	} else {
		var out []*foundPkg
		if have := s.found[d.name]; len(have) > 0 {
			for _, f := range *have[len(have)-1] {
				if d.spec.allows(f.pkg.version) {
					out = append(out, f)
				}
			}
		}
		if len(out) == 0 {
			out = s.p.search(plain)
		}
		list = &out
		s.last[key] = list
		if s.recent = append(s.recent, key); len(s.recent) > 128 {
			delete(s.last, s.recent[0])
			s.recent = s.recent[1:]
		}
	}
	if have := s.found[d.name]; len(have) == 0 || have[len(have)-1] != list {
		s.found[d.name] = append(have, list)
		level := len(s.decision)
		s.foundAt[level] = append(s.foundAt[level], d.name)
	}
	if len(d.extras) == 0 || len(*list) == 0 {
		return *list
	}
	dep := *(*list)[0].dep
	dep.extras = d.extras
	out := make([]*foundPkg, len(*list))
	for i, f := range *list {
		out[i] = &foundPkg{&dep, f.pkg}
	}
	return out
}

func (s *poetrySearch) forget(level int) {
	names, ok := s.foundAt[level]
	if !ok {
		return
	}
	clear(s.last)
	s.recent = nil
	for _, name := range names {
		s.found[name] = s.found[name][:len(s.found[name])-1]
	}
	delete(s.foundAt, level)
}

// rank orders the packages to decide next.
func (s *poetrySearch) rank(d *poetryDep) []int {
	key := d.key()
	if k, ok := s.keys[key]; ok {
		return k
	}
	const direct, single, latest, locked, other = 0, 1, 2, 3, 4
	kind, n := other, 1
	var deps []*poetryDep
	at := s.p.locked(d)
	if at != nil {
		kind, deps = locked, at.pkg.deps
	} else {
		list := s.search(d)
		n = len(list)
		if n > 0 {
			if deps = list[0].pkg.deps; !list[0].pkg.root {
				deps = s.p.load(list[0].pkg).deps
			}
		}
	}
	capped, has := 0, false
	for _, q := range deps {
		if !(n > 0 && d.root) && len(q.inExtras) > 0 && !slices.ContainsFunc(q.inExtras, func(x string) bool { return slices.Contains(d.extras, x) }) {
			continue
		}
		has = true
		if q.spec.capped() {
			capped++
		}
	}
	if kind == other {
		if n < 2 {
			kind = single
		} else if s.p.latest[d.name] {
			kind = latest
		}
	}
	k := []int{kind, -capped, notInt(has), -n}
	s.keys[key] = k
	return k
}

// choose decides on a version of the next package and is that package, or ""
// when all are decided.
func (s *poetrySearch) choose() string {
	if s.steps++; s.steps > settleLimit {
		panic(lockUnread("too many versions conflict"))
	}
	var open []*poetryDep
	for _, id := range s.positive.order {
		if s.decided[id] == nil {
			open = append(open, s.positive.of[id].dep)
		}
	}
	if len(open) == 0 {
		return ""
	}
	s.p.warm(slices.DeleteFunc(slices.Clone(open), func(d *poetryDep) bool { return s.keys[d.key()] != nil }))
	d := open[0]
	for _, o := range open[1:] {
		if slices.Compare(s.rank(o), s.rank(d)) < 0 {
			d = o
		}
	}
	at := s.p.locked(d)
	if at == nil {
		list := s.search(d)
		if len(list) == 0 {
			s.add(&poetryClash{terms: []*poetryTerm{{dep: d, positive: true}}})
			return d.id()
		}
		at = list[0]
		at.dep.transitive = d.path()
	}
	at = s.p.complete(at)
	conflict := false
	for _, c := range s.p.clashes(at) {
		s.add(c)
		conflict = conflict || !slices.ContainsFunc(c.terms, func(t *poetryTerm) bool { return t.dep.id() != d.id() && s.relation(t) != subset })
	}
	if !conflict {
		id := at.pkg.id()
		s.decided[id] = at.pkg
		s.decision = append(s.decision, id)
		s.assign(&poetryTerm{dep: s.p.asDep(at.pkg), positive: true, level: len(s.decision), index: len(s.assigned)})
	}
	return d.id()
}

// poetryOverrides are the requirements to use in place of a package's own, by
// package and name, in the order they were added.
type poetryOverrides struct {
	order []string
	of    map[string]*poetryOverride
}

type poetryOverride struct {
	pkg   *poetryPkg // nil for a split by marker alone
	order []string
	deps  map[string]*poetryDep
}

const markerSplit = "|marker-split|"

// with is o with dep in place of what key requires of its package.
func (o poetryOverrides) with(key string, pkg *poetryPkg, dep *poetryDep) poetryOverrides {
	out := poetryOverrides{order: slices.Clone(o.order), of: maps.Clone(o.of)}
	if out.of == nil {
		out.of = map[string]*poetryOverride{}
	}
	in := &poetryOverride{pkg: pkg, deps: map[string]*poetryDep{}}
	if old := out.of[key]; old != nil {
		in.order, in.deps = slices.Clone(old.order), maps.Clone(old.deps)
	} else {
		out.order = append(out.order, key)
	}
	if in.deps[dep.name] == nil {
		in.order = append(in.order, dep.name)
	}
	in.deps[dep.name] = dep
	out.of[key] = in
	return out
}

// poetryOrder is an order to take changed packages in, which Poetry leaves to
// chance: the oldest first for 0, the newest for 1, and mixed for others.
type poetryOrder uint32

func (o *poetryOrder) next(n int) int {
	switch {
	case *o < 2:
		return int(*o) * (n - 1)
	case n == 1:
		return 0
	}
	*o = *o*1664525 + 1013904223 | 2
	return int(*o>>16) % n
}
