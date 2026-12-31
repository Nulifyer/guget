package pypi

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// poetryProvider is what Poetry's solver asks of the index and the old
// lockfile.
type poetryProvider struct {
	w      *poetryWriter
	l      *poetryLogic
	r      *lockReader
	root   *poetryPkg
	python poetrySpec // of the project
	old    map[string][]*poetryPkg
	latest map[string]bool
	loaded map[string]*poetryPkg
	order  poetryOrder

	// The search under way: what it overrides, when that applies, and on
	// which Pythons.
	overrides poetryOverrides
	world     *poetryMarker
	pythons   poetrySpec
	searches  int
}

// lockStop is what a search panics with on an error.
type lockStop struct{ err error }

// poetryOrders is how many orders guget tries: an answer that depends on the
// order is not one to write.
const poetryOrders poetryOrder = 4

// noPoetryWhy is what stops a resolution Poetry fails on too.
const noPoetryWhy = lockUnread(noVersionsFit)

func (p *poetryProvider) set(o poetryOverrides) {
	p.overrides = o
	p.world = p.applies(o, true)
	p.pythons = p.python.and(p.l.python(p.world))
}

// applies is when the overrides do.
func (p *poetryProvider) applies(o poetryOverrides, rootExtras bool) *poetryMarker {
	out := anyPoetry
	for _, key := range o.order {
		in := o.of[key]
		var extras []string
		own := in.pkg != nil && !in.pkg.root
		if own {
			extras = sortedKeys(expandExtras(in.pkg, in.pkg.extras))
		}
		for _, name := range in.order {
			m := in.deps[name].marker
			if own {
				m = p.l.with(m, extras)
			} else if !rootExtras {
				m = p.l.exclude(m, "extra")
			}
			out = p.l.and(out, m)
		}
	}
	return out
}

// expandExtras are the requirements of each extra, and of those they ask for
// of the package itself.
func expandExtras(pkg *poetryPkg, extras []string) map[string][]*poetryDep {
	out := map[string][]*poetryDep{}
	open := slices.Sorted(slices.Values(extras))
	for len(open) > 0 {
		name := open[len(open)-1]
		open = open[:len(open)-1]
		if _, ok := out[name]; ok {
			continue
		}
		out[name] = nil
		for _, d := range pkg.byExtra[name] {
			if d.name == pkg.name {
				open = append(open, d.extras...)
			} else {
				out[name] = append(out[name], d)
			}
		}
	}
	return out
}

// splitBy is the overrides under way on either side of m.
func (p *poetryProvider) splitBy(m *poetryMarker) []poetryOverrides {
	var out []poetryOverrides
	for _, side := range []*poetryMarker{m, p.l.invert(m)} {
		if now := p.overrides.of[markerSplit]; now != nil {
			side = p.l.and(now.deps[markerSplit].marker, side)
		}
		d := &poetryDep{name: markerSplit, spec: anyPoetrySpec, marker: anyPoetry, python: anyPoetrySpec}
		p.mark(d, side)
		out = append(out, p.overrides.with(markerSplit, nil, d))
	}
	return out
}

// mark gives d a marker, and with it extras and Pythons.
func (p *poetryProvider) mark(d *poetryDep, m *poetryMarker) {
	d.marker = m
	if m.names("extra") {
		d.optional = true
		had := slices.Clip(d.inExtras)
		for _, x := range p.l.extrasOf(m) {
			if !slices.Contains(had, x) {
				d.inExtras = append(slices.Clip(d.inExtras), x)
			}
		}
	}
	d.python = p.l.pythonOf(m)
}

// read reads a requirement as a package or the project lists it.
func (p *poetryProvider) read(line string) *poetryDep {
	q, err := parseRequirement(line)
	if err != nil || q.url != "" {
		panic(lockUnread("guget does not read the requirement " + line))
	}
	return p.dep(q.name, q.spec, q.extras, q.marker)
}

func (p *poetryProvider) dep(name, spec string, extras []string, marker string) *poetryDep {
	d := &poetryDep{name: normalize(name), pretty: name, spec: anyPoetrySpec, raw: spec, marker: anyPoetry, python: anyPoetrySpec}
	for _, x := range extras {
		d.extras = append(d.extras, normalize(x))
	}
	slices.Sort(d.extras)
	d.extras = slices.Compact(d.extras)
	if strings.TrimSpace(spec) != "" {
		d.spec = parsePoetrySpec(spec, false)
	}
	if strings.TrimSpace(marker) != "" {
		p.mark(d, p.l.parse(marker))
	}
	return d
}

func (p *poetryProvider) stop(why string, err error) {
	if err != nil {
		panic(lockStop{err})
	} else if why != "" {
		panic(lockUnread(why))
	}
}

// locked is the old version of what d asks for, nil when it is not to be
// kept.
func (p *poetryProvider) locked(d *poetryDep) *foundPkg {
	if p.latest[d.name] || d.root {
		return nil
	}
	for _, pkg := range p.old[d.name] {
		if pkg.satisfies(d) {
			return &foundPkg{d, pkg}
		}
	}
	return nil
}

// search are the versions the index has for d, the one Poetry prefers first.
func (p *poetryProvider) search(d *poetryDep) []*foundPkg {
	if d.root {
		return []*foundPkg{{d, p.root}}
	}
	if _, _, ok := p.w.newSource(); !ok {
		panic(lockUnread("guget does not know which source Poetry takes " + d.name + " from"))
	}
	page, why, err := p.r.page(d.name)
	if err != nil {
		panic(lockStop{err})
	} else if why != "" {
		return nil
	}
	point := len(d.spec) == 1 && d.spec[0].point()
	var out, pre []*foundPkg
	for _, v := range slices.Backward(page.versions) {
		_, yanked := page.yanked[v.String()]
		if !d.spec.allows(v) || yanked && !point {
			continue
		}
		f := &foundPkg{d, &poetryPkg{name: d.name, version: v, yanked: yanked}}
		if v.IsPrerelease() && d.pre != "true" {
			pre = append(pre, f)
		} else {
			out = append(out, f)
		}
	}
	if len(out) == 0 && d.pre != "false" {
		out = pre
	}
	return out
}

// load is pkg with what the index says it requires.
func (p *poetryProvider) load(pkg *poetryPkg) *poetryPkg {
	key := pkg.name + " " + pkg.version.String()
	if out := p.loaded[key]; out != nil {
		return out
	}
	if pkg.name == p.root.name {
		panic(lockUnread("the project requires itself"))
	}
	meta, why, err := p.r.meta(pkg.name, pkg.version)
	if err == nil && why != "" {
		if out := p.fromLock(pkg, why); out != nil {
			p.loaded[key] = out
			return out
		}
	}
	p.stop(why, err)
	out := &poetryPkg{name: pkg.name, version: pkg.version, yanked: pkg.yanked, python: anyPoetrySpec, description: meta.summary, byExtra: map[string][]*poetryDep{}}
	out.pythonText = poetryPython(meta.python)
	if out.pythonText != "*" {
		out.python = parsePoetrySpec(out.pythonText, true)
	}
	seen := map[string]bool{}
	for _, line := range meta.requires {
		d := p.read(line)
		for _, x := range d.inExtras {
			out.byExtra[x] = append(out.byExtra[x], d)
		}
		if key := p.item(d) + ";" + d.marker.key; !seen[key] {
			seen[key] = true
			out.deps = append(out.deps, d)
		}
	}
	p.loaded[key] = out
	return out
}

// fromLock is pkg as the old lockfile has it, for a version whose metadata the
// index does not serve. The block leaves out what did not count then, so it
// serves only while the block stays as it is: why is the reason otherwise.
func (p *poetryProvider) fromLock(pkg *poetryPkg, why string) *poetryPkg {
	for _, b := range p.w.lock.blocks {
		if v, err := ParseVersion(b.version); b.name != pkg.name || err != nil || CompareVersions(v, pkg.version) != 0 {
			continue
		}
		start, end, ok := filesSection(b.text)
		if !ok {
			return nil
		}
		out := &poetryPkg{name: pkg.name, version: pkg.version, yanked: pkg.yanked, python: anyPoetrySpec, pythonText: b.python, description: b.summary}
		out.block, out.unserved = b.text[:start]+b.text[end:], why
		if b.python != "*" {
			out.python = parsePoetrySpec(b.python, true)
		}
		for _, q := range b.asks {
			d := p.dep(q.name, q.spec, q.extras, q.marker)
			if d.optional || q.optional {
				return nil
			}
			out.deps = append(out.deps, d)
		}
		return out
	}
	return nil
}

// item is d as a package's extras list it.
func (p *poetryProvider) item(d *poetryDep) string {
	out := d.pretty
	if len(d.extras) > 0 {
		out += "[" + strings.Join(d.extras, ",") + "]"
	}
	switch _, one := d.spec.excluded(); {
	case len(d.spec) > 1 && !one && !strings.HasPrefix(d.spec.String(), "!="):
		var parts []string
		for part := range strings.SplitSeq(d.spec.String(), ",") {
			parts = append(parts, parsePoetrySpec(part, false).String())
		}
		out += " (" + strings.Join(parts, ",") + ")"
	case len(d.spec) == 1 && d.spec[0].point():
		out += " (==" + d.spec.String() + ")"
	case !d.spec.isAny():
		out += " (" + strings.ReplaceAll(d.spec.String(), " ", "") + ")"
	}
	return out
}

// asDep is the dependency on pkg alone.
func (p *poetryProvider) asDep(pkg *poetryPkg) *poetryDep {
	d := &poetryDep{name: pkg.name, pretty: pkg.name, extras: pkg.extras, spec: poetrySpec{onePoetry(pkg.version)}, marker: anyPoetry, python: anyPoetrySpec, root: pkg.root}
	if !pkg.python.isAny() {
		p.mark(d, p.l.parse(nestedPython(pkg.python)))
		d.python = pkg.python
	}
	return d
}

// overridden is deps with those of pkg the search overrides.
func (p *poetryProvider) overridden(deps []*poetryDep, pkg *poetryPkg) []*poetryDep {
	in := p.overrides.of[pkg.key()]
	if in == nil {
		return deps
	}
	var out []*poetryDep
	done := map[string]bool{}
	for _, d := range deps {
		if o := in.deps[d.name]; o == nil {
			out = append(out, d)
		} else if !done[d.name] {
			done[d.name] = true
			if !o.spec.isEmpty() {
				out = append(out, o)
			}
		}
	}
	return out
}

// clashes are what a package's requirements rule out, or the package itself
// when it does not run on the project's Pythons.
func (p *poetryProvider) clashes(at *foundPkg) []*poetryClash {
	self := func() *poetryTerm { return &poetryTerm{dep: p.asDep(at.pkg), positive: true} }
	if pkg := at.pkg; !pkg.root && !pkg.python.allowsAll(p.pythons) {
		on := p.l.python(at.dep.path())
		both := pkg.python.and(on)
		if on.isAny() || p.pythons.and(at.dep.python).isEmpty() || both.isEmpty() || !on.not(both).and(p.pythons).isEmpty() {
			return []*poetryClash{{terms: []*poetryTerm{self()}}}
		}
	}
	var out []*poetryClash
	for _, d := range p.overridden(at.pkg.deps, at.pkg) {
		c := p.l.clash([]*poetryTerm{self(), {dep: d}}, nil, nil)
		c.requires = true
		out = append(out, c)
	}
	return out
}

// relevant reports whether m can hold in this search.
func (p *poetryProvider) relevant(m *poetryMarker, extras []string, known bool) bool {
	if known {
		m = p.l.with(m, extras)
	}
	return m.kind != poetryEmpty && p.pythons.allowsAny(p.l.python(m))
}

// complete is a found package with the requirements that count in this
// search.
func (p *poetryProvider) complete(at *foundPkg) *foundPkg {
	dep, pkg := at.dep, at.pkg
	if !pkg.root {
		pkg = p.load(pkg)
	}
	requires := pkg.deps
	var list []*poetryDep
	var extras []string
	optional := map[string]bool{}
	if len(dep.extras) > 0 {
		if pkg.block != "" {
			panic(lockUnread(pkg.unserved))
		}
		asked := expandExtras(pkg, dep.extras)
		extras = sortedKeys(asked)
		for _, deps := range asked {
			for _, d := range deps {
				optional[d.name] = true
			}
		}
		base := p.asDep(pkg)
		p.mark(base, dep.marker)
		list = append(list, base)
		with := *pkg
		with.extras = dep.extras
		pkg = &with
	}
	for _, d := range requires {
		if !p.pythons.allowsAny(d.python) || p.l.and(p.world, d.marker).kind == poetryEmpty {
			continue
		}
		if !pkg.root && (d.optional && !optional[d.name] || len(d.inExtras) > 0 && !slices.ContainsFunc(d.inExtras, func(x string) bool { return slices.Contains(extras, x) })) {
			continue
		}
		if pkg.root && len(d.inExtras) > 0 {
			d = p.inExtras(d)
		}
		list = append(list, d)
	}
	var names []string
	byName := map[string][]*poetryDep{}
	for _, d := range p.overridden(list, pkg) {
		if byName[d.name] == nil {
			names = append(names, d.name)
		}
		byName[d.name] = append(byName[d.name], d)
	}
	list = nil
	for _, name := range names {
		if deps := byName[name]; len(deps) > 1 {
			list = append(list, p.alternatives(pkg, deps, extras)...)
		} else {
			list = append(list, deps...)
		}
	}
	way := p.l.exclude(dep.path(), "extra")
	var clean []*poetryDep
	for _, d := range list {
		if way.kind != poetryAny {
			both := p.l.and(way, p.l.exclude(d.marker, "extra"))
			if both.kind == poetryEmpty {
				continue
			}
			d.transitive = both
		}
		if !dep.python.isAny() && d.python.and(dep.python).isEmpty() {
			continue
		}
		clean = append(clean, d)
	}
	out := *pkg
	out.deps = clean
	return &foundPkg{dep, &out}
}

// inExtras is a requirement of the project with its extras in the marker.
func (p *poetryProvider) inExtras(d *poetryDep) *poetryDep {
	out := *d
	p.mark(&out, p.l.and(d.marker, extrasMarker(p.l, d.inExtras)))
	return &out
}

func extrasMarker(l *poetryLogic, extras []string) *poetryMarker {
	parts := make([]string, len(extras))
	for i, x := range extras {
		parts[i] = `extra == "` + x + `"`
	}
	return l.parse(strings.Join(parts, " or "))
}

// alternatives are the requirements to use for deps, which all ask pkg for
// one package. When several apply it splits the search.
func (p *poetryProvider) alternatives(pkg *poetryPkg, deps []*poetryDep, extras []string) (out []*poetryDep) {
	var ids []string
	byID := map[string][]*poetryDep{}
	for _, d := range deps {
		if id := d.id(); byID[id] == nil {
			ids = append(ids, id)
		}
		byID[d.id()] = append(byID[d.id()], d)
	}
	if len(ids) == 1 {
		deps = p.apart(deps, extras, !pkg.root)
	} else {
		var all []*poetryDep
		single := true
		for _, id := range ids {
			if len(byID[id]) > 1 {
				byID[id] = p.apart(byID[id], extras, !pkg.root)
			}
			single = single && len(byID[id]) == 1
			all = append(all, byID[id]...)
		}
		for i := 0; single && i < len(all); i++ {
			for _, d := range all[i+1:] {
				single = single && p.l.and(all[i].marker, d.marker).kind == poetryEmpty
			}
		}
		if !single {
			return all
		}
		deps = all
	}
	covered := emptyPoetry
	var on []*poetryDep
	for _, d := range deps {
		m := d.marker
		if !pkg.root {
			m = p.l.with(m, extras)
		}
		if p.l.and(p.world, m).kind != poetryEmpty {
			on = append(on, d)
			covered = p.l.or(covered, m)
		}
	}
	if len(on) > 0 && (len(ids) == 1 || !pkg.root) {
		if rest := p.l.invert(covered); p.relevant(p.l.and(p.world, rest), nil, false) {
			d := on[0].with(nil)
			p.mark(d, rest)
			on = append(on, d)
		}
	}
	if len(on) < 2 {
		return slices.DeleteFunc(on, func(d *poetryDep) bool { return d.spec.isEmpty() })
	}
	var sides []poetryOverrides
	for _, d := range on {
		sides = append(sides, p.overrides.with(pkg.key(), pkg, d))
	}
	panic(poetrySplit{sides})
}

// joined merges the requirements with one constraint.
func (p *poetryProvider) joined(deps []*poetryDep) (out []*poetryDep) {
	var groups [][]*poetryDep
	for _, d := range deps {
		if i := slices.IndexFunc(groups, func(g []*poetryDep) bool { return g[0].spec.equal(d.spec) }); i >= 0 {
			groups[i] = append(groups[i], d)
		} else {
			groups = append(groups, []*poetryDep{d})
		}
	}
	for _, g := range groups {
		if len(g) > 1 {
			markers := make([]*poetryMarker, len(g))
			for i, d := range g {
				markers[i] = d.marker
			}
			p.mark(g[0], p.l.normal(poetryOr, markers...))
		}
		out = append(out, g[0])
	}
	return out
}

// apart are deps made over so that no two apply at once.
func (p *poetryProvider) apart(deps []*poetryDep, extras []string, known bool) (out []*poetryDep) {
	deps = p.joined(deps)
	if len(deps) > 8 {
		panic(lockUnread("guget does not weigh as many requirements on " + deps[0].name))
	}
	for left := 1<<len(deps) - 1; left > 0; left-- {
		m, spec := anyPoetry, anyPoetrySpec
		var first *poetryDep
		uses := func(i int) bool { return left>>(len(deps)-1-i)&1 == 1 }
		for i, d := range deps {
			if uses(i) {
				if m = p.l.and(m, d.marker); first == nil {
					first = d
				}
				spec = spec.and(d.spec)
			}
		}
		for i, d := range deps {
			if !uses(i) {
				m = p.l.and(m, p.l.invert(d.marker))
			}
		}
		if !p.relevant(m, extras, known) {
			continue
		}
		if spec.isEmpty() {
			panic(noPoetryWhy)
		}
		d := first.with(spec)
		if spec.equal(first.spec) {
			d.raw = first.raw
		}
		p.mark(d, m)
		out = append(out, d)
	}
	return p.joined(out)
}

// warm reads what the index says of deps, all at once.
func (p *poetryProvider) warm(deps []*poetryDep) {
	names := map[string]*Version{}
	for _, d := range deps {
		if !d.root && p.locked(d) == nil {
			names[d.name] = nil
		}
	}
	p.r.warm(names)
	for _, d := range deps {
		if _, ok := names[d.name]; ok {
			if list := p.search(d); len(list) > 0 {
				names[d.name] = &list[0].pkg.version
			}
		}
	}
	p.r.warm(names)
}

// poetrySolved is a package of a solution and what needs it.
type poetrySolved struct {
	pkg      *poetryPkg
	depth    int
	optional bool
	groups   map[string]bool
	markers  map[string]*poetryMarker // by group
}

// poetryNode is a way to a package in the graph of a solution.
type poetryNode struct {
	pkg      *poetryPkg
	dep      *poetryDep // of the project, that leads to it
	marker   *poetryMarker
	depth    int
	optional bool
	parents  []*poetryNode
}

func (n *poetryNode) id() string {
	if n.dep == nil {
		return ""
	}
	return n.pkg.key() + " " + strings.Join(n.dep.groups, ",") + fmt.Sprint(n.dep.optional)
}

// solve is a resolution of the project under o, and of each side where it
// splits.
func (p *poetryProvider) solve(o poetryOverrides) []*poetrySolved {
	if p.searches++; p.searches > 60 {
		panic(lockUnread("the resolution splits too often"))
	}
	p.set(o)
	var found []*poetryPkg
	split := func() (split *poetrySplit) {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(noPoetrySolution); ok {
					panic(noPoetryWhy)
				}
				s, ok := r.(poetrySplit)
				if !ok {
					panic(r)
				}
				split = &s
			}
		}()
		found = newPoetrySearch(p).solve()
		return nil
	}()
	if split == nil {
		return p.needed(found)
	}
	var sides [][]*poetrySolved
	for _, side := range split.sides {
		sides = append(sides, p.solve(side))
	}
	return p.merge(split.sides, sides)
}

// needed are the packages of a solution the project leads to.
func (p *poetryProvider) needed(found []*poetryPkg) []*poetrySolved {
	type edge struct {
		from   string
		groups []string
		marker []*poetryMarker
	}
	edges := map[string][]*edge{}
	nodes := map[string]*poetryNode{}
	parents := map[string][]*poetryNode{}
	var order []*poetryNode
	const top = ""
	keyOf := func(n *poetryNode) string {
		if n.dep == nil {
			return top
		}
		return n.pkg.key()
	}
	var visit func(n *poetryNode)
	visit = func(n *poetryNode) {
		if nodes[n.id()] != nil {
			return
		}
		nodes[n.id()] = n
		var next []*poetryNode
		for _, d := range n.pkg.deps {
			if d.pick {
				continue
			}
			for _, pkg := range found {
				if pkg.id() != d.id() || !pkg.satisfies(d) {
					continue
				}
				m := d.marker
				if n.dep == nil && len(d.inExtras) > 0 {
					m = p.l.and(m, extrasMarker(p.l, d.inExtras))
				}
				child := &poetryNode{pkg: pkg, dep: n.dep, marker: m, depth: -1}
				if child.dep == nil {
					child.dep = d
				}
				next = append(next, child)
			}
		}
		for _, c := range next {
			parents[c.id()] = append(parents[c.id()], n)
			m := c.marker
			if n.dep != nil {
				m = p.l.exclude(m, "extra")
			}
			from, group := keyOf(n), strings.Join(c.dep.groups, ",")
			i := slices.IndexFunc(edges[c.pkg.key()], func(e *edge) bool { return e.from == from })
			if i < 0 {
				i = len(edges[c.pkg.key()])
				edges[c.pkg.key()] = append(edges[c.pkg.key()], &edge{from: from})
			}
			e := edges[c.pkg.key()][i]
			if j := slices.Index(e.groups, group); j < 0 {
				e.groups, e.marker = append(e.groups, group), append(e.marker, m)
			} else {
				e.marker[j] = p.l.or(e.marker[j], m)
			}
			visit(c)
		}
		order = append(order, n)
	}
	visit(&poetryNode{pkg: p.root, marker: anyPoetry, depth: -1})
	slices.Reverse(order)
	infos := map[string]*poetrySolved{}
	var keys []string
	for _, n := range order {
		n.depth = -2
		for _, up := range parents[n.id()] {
			d := up.depth
			if up.pkg.name == n.pkg.name && up.dep != nil {
				d--
			}
			n.depth = max(n.depth, d)
		}
		n.depth++
		key := keyOf(n)
		info := infos[key]
		if info == nil {
			info = &poetrySolved{pkg: n.pkg, depth: n.depth, optional: true, groups: map[string]bool{}, markers: map[string]*poetryMarker{}}
			infos[key] = info
			keys = append(keys, key)
		}
		info.depth = max(info.depth, n.depth)
		info.optional = info.optional && (n.dep == nil || n.dep.optional)
		if n.dep != nil {
			for _, g := range n.dep.groups {
				info.groups[g] = true
			}
		}
	}
	deepest := 0
	for _, info := range infos {
		deepest = max(deepest, info.depth)
	}
	for again := true; again; {
		again = false
		for depth := 0; depth <= deepest; depth++ {
			for _, key := range keys {
				info := infos[key]
				if info.depth != depth || key == top {
					continue
				}
				now := map[string]*poetryMarker{}
				for g := range info.groups {
					now[g] = emptyPoetry
				}
				for _, e := range edges[key] {
					up := infos[e.from]
					if e.from == top {
						for i, groups := range e.groups {
							for g := range info.groups {
								if slices.Contains(strings.Split(groups, ","), g) {
									now[g] = p.l.or(now[g], e.marker[i])
								}
							}
						}
						continue
					}
					if len(up.markers) != len(up.groups) {
						again = true
						continue
					}
					for g := range up.groups {
						for _, m := range e.marker {
							now[g] = p.l.or(now[g], p.l.and(up.markers[g], m))
						}
					}
				}
				info.markers = now
			}
		}
	}
	var out []*poetrySolved
	for _, pkg := range found {
		if len(pkg.extras) == 0 {
			if info := infos[pkg.key()]; info != nil {
				out = append(out, info)
			}
			continue
		}
		for _, base := range found {
			if len(base.extras) > 0 || base.name != pkg.name || CompareVersions(base.version, pkg.version) != 0 {
				continue
			}
			for _, d := range pkg.deps {
				if d.name != base.name && !slices.ContainsFunc(base.deps, func(o *poetryDep) bool { return o.equal(d) && o.marker.equal(d.marker) }) {
					base.deps = append(base.deps, d)
				}
			}
		}
	}
	return out
}

// merge joins the solutions of the sides of a split.
func (p *poetryProvider) merge(sides []poetryOverrides, solved [][]*poetrySolved) []*poetrySolved {
	type part struct {
		info *poetrySolved
		on   *poetryMarker
	}
	var keys []string
	parts := map[string][]part{}
	for i, list := range solved {
		on := p.l.within(p.applies(sides[i], false), p.python)
		for _, info := range list {
			for g, m := range info.markers {
				info.markers[g] = p.l.withoutParts(m, on)
			}
			key := info.pkg.key()
			if parts[key] == nil {
				keys = append(keys, key)
			}
			parts[key] = append(parts[key], part{info, on})
		}
	}
	var out []*poetrySolved
	for _, key := range keys {
		first, rest := parts[key][0], parts[key][1:]
		info := first.info
		same := func(a, b *poetryMarker) bool { return a.equal(b) }
		if !slices.ContainsFunc(rest, func(o part) bool { return !maps.EqualFunc(o.info.markers, info.markers, same) }) {
			on := emptyPoetry
			for _, o := range parts[key] {
				on = p.l.or(on, o.on)
			}
			for g, m := range info.markers {
				info.markers[g] = p.l.and(on, m)
			}
		} else {
			for g, m := range info.markers {
				info.markers[g] = p.l.and(first.on, m)
			}
			for _, o := range rest {
				for g, m := range o.info.markers {
					have := info.markers[g]
					if have == nil {
						have = emptyPoetry
					}
					info.markers[g] = p.l.or(have, p.l.and(o.on, m))
				}
			}
		}
		for _, o := range rest {
			info.depth = max(info.depth, o.info.depth)
			maps.Copy(info.groups, o.info.groups)
			for _, d := range o.info.pkg.deps {
				if !slices.ContainsFunc(info.pkg.deps, d.equal) {
					info.pkg.deps = append(info.pkg.deps, d)
				}
			}
		}
		out = append(out, info)
	}
	return out
}

// withoutParts is m without what other says, when other is part of it.
func (l *poetryLogic) withoutParts(m, other *poetryMarker) *poetryMarker {
	parts := []*poetryMarker{other}
	if other.kind == poetryAnd {
		parts = other.parts
	} else if other.kind != poetryOne {
		return m
	}
	if m.kind != poetryAnd || len(withoutPoetry(parts, m.parts)) > 0 {
		return m
	}
	return l.of(poetryAnd, withoutPoetry(m.parts, parts)...)
}

// plainPlatform is a platform a Poetry dependency names as it is.
var plainPlatform = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// projectDeps are the project's requirements in the order Poetry adds them,
// and the names each extra brings in.
func (p *poetryProvider) projectDeps(data []byte) (deps []*poetryDep, extras map[string][]string) {
	var doc map[string]any
	order, err := scanTOML(data)
	if err == nil {
		err = toml.Decode(data, &doc)
	}
	if err != nil {
		panic(lockStop{err})
	}
	at := func(path ...string) (map[string]any, []string) {
		m := doc
		for _, k := range path {
			m, _ = m[k].(map[string]any)
		}
		var keys []string
		for _, st := range order.stmts {
			if len(st.path) > len(path) && toml.HasPrefix(st.path, path...) && !slices.Contains(keys, st.path[len(path)]) {
				keys = append(keys, st.path[len(path)])
			}
		}
		if len(keys) != len(m) {
			panic(lockUnread("guget does not read the order of [" + strings.Join(path, ".") + "]"))
		}
		return m, keys
	}
	extras = map[string][]string{}
	add := func(d *poetryDep, group string) *poetryDep {
		d.groups = []string{normalize(group)}
		deps = append(deps, d)
		return d
	}
	lines := func(v any, group string) (out []*poetryDep) {
		list, _ := stringList(v)
		for _, line := range list {
			out = append(out, add(p.read(line), group))
		}
		return out
	}
	project, _ := at("project")
	lines(project["dependencies"], "main")
	if project["optional-dependencies"] != nil {
		optional, keys := at("project", "optional-dependencies")
		for _, extra := range keys {
			name := normalize(extra)
			extras[name] = []string{}
			for _, d := range lines(optional[extra], "main") {
				d.optional, d.inExtras = true, []string{name}
				extras[name] = append(extras[name], d.pretty)
			}
		}
	}
	mixed := len(deps) > 0
	twice := func(group string) lockUnread {
		return lockUnread("dependency group " + group + " is in [tool.poetry] and outside it")
	}
	table := func(group string, path ...string) {
		m, keys := at(path...)
		for _, name := range keys {
			if strings.ToLower(name) == "python" {
				continue
			}
			spec, marker, raw := "", "", m[name]
			var list []string
			x, _ := raw.(map[string]any)
			if x == nil {
				spec, _ = raw.(string)
			} else {
				spec, _ = x["version"].(string)
				marker, _ = x["markers"].(string)
				list, _ = stringList(x["extras"])
			}
			d := p.dep(name, spec, list, marker)
			if optional, _ := x["optional"].(bool); optional {
				d.optional = true
			}
			if pre, ok := x["allow-prereleases"].(bool); ok {
				d.pre = fmt.Sprint(pre)
			}
			if python, _ := x["python"].(string); python != "" {
				p.mark(d, p.l.and(d.marker, p.l.parse(nestedPython(parsePoetrySpec(python, false)))))
			}
			if on, _ := x["platform"].(string); on != "" {
				if !plainPlatform.MatchString(on) {
					panic(lockUnread("guget does not read the platform " + on))
				}
				p.mark(d, p.l.and(d.marker, p.l.parse(`sys_platform == "`+on+`"`)))
			}
			add(d, group)
		}
	}
	has := func(path ...string) bool {
		m := doc
		for _, k := range path {
			m, _ = m[k].(map[string]any)
		}
		return len(m) > 0
	}
	if has("tool", "poetry", "dependencies") {
		n := len(deps)
		if table("main", "tool", "poetry", "dependencies"); mixed && len(deps) > n {
			panic(twice("main"))
		}
	}
	own := map[string]bool{}
	if has("dependency-groups") {
		m, keys := at("dependency-groups")
		for _, group := range keys {
			own[normalize(group)] = len(lines(m[group], group)) > 0
		}
	}
	if has("tool", "poetry", "group") {
		_, keys := at("tool", "poetry", "group")
		for _, group := range keys {
			if has("tool", "poetry", "group", group, "dependencies") {
				if own[normalize(group)] || mixed && normalize(group) == "main" {
					panic(twice(group))
				}
				table(group, "tool", "poetry", "group", group, "dependencies")
			}
		}
	}
	if has("tool", "poetry", "dev-dependencies") {
		if own["dev"] {
			panic(twice("dev"))
		}
		table("dev", "tool", "poetry", "dev-dependencies")
	}
	if !mixed && has("tool", "poetry", "extras") {
		m, keys := at("tool", "poetry", "extras")
		for _, extra := range keys {
			name := normalize(extra)
			extras[name] = []string{}
			list, _ := stringList(m[extra])
			for _, req := range list {
				for _, d := range deps {
					if d.name == normalize(req) && d.groups[0] == "main" {
						d.inExtras = append(slices.Clip(d.inExtras), name)
						extras[name] = append(extras[name], d.pretty)
					}
				}
			}
		}
	}
	return deps, extras
}

// poetryEntry is a package as poetry.lock is to have it.
type poetryEntry struct {
	name, version string
	// text is the block, with its files left out at files.
	text  string
	files int
	// unsure are the lines an older Poetry 2 may write in another form.
	unsure []string
}

// entry is the block of a package.
func (p *poetryProvider) entry(s *poetrySolved) *poetryEntry {
	pkg := s.pkg
	e := &poetryEntry{name: pkg.name, version: pkg.version.String()}
	summary, ok := tomlText(pkg.description)
	if !ok || !plainTOML(pkg.pythonText) {
		panic(lockUnread(pkg.name + " has a summary or a requires-python with a control character"))
	}
	var b strings.Builder
	line := func(sure bool, text string) {
		if b.WriteString(text); !sure && !p.w.lock.at(5) {
			e.unsure = append(e.unsure, text)
		}
	}
	marker := func(m *poetryMarker) (string, bool) {
		if m.kind == poetryEmpty {
			panic(lockUnread(pkg.name + " is needed nowhere"))
		}
		text := m.String()
		return markerTOML(text), plainMarker.MatchString(text)
	}
	groups := slices.SortedFunc(maps.Keys(s.groups), func(a, b string) int {
		if (a == "main") != (b == "main") {
			return notInt(a == "main") - notInt(b == "main")
		}
		return strings.Compare(a, b)
	})
	quoted := make([]string, len(groups))
	same := true
	for i, g := range groups {
		quoted[i] = tomlString(g)
		s.markers[g] = p.l.within(s.markers[g], p.python)
		same = same && s.markers[g].equal(s.markers[groups[0]])
	}
	fmt.Fprintf(&b, "[[package]]\nname = %s\nversion = %s\ndescription = %s\noptional = %t\npython-versions = %s\ngroups = [%s]\n",
		tomlString(e.name), tomlString(e.version), summary, s.optional, tomlString(pkg.pythonText), strings.Join(quoted, ", "))
	if !same {
		var parts []string
		for _, g := range groups {
			if m := s.markers[g]; m.kind != poetryAny {
				text, _ := marker(m)
				parts = append(parts, tomlKey(g)+" = "+text)
			}
		}
		line(false, "markers = {"+strings.Join(parts, ", ")+"}\n")
	} else if m := s.markers[groups[0]]; m.kind != poetryAny {
		text, plain := marker(m)
		line(plain, "markers = "+text+"\n")
	}
	e.files = b.Len()

	deps := slices.Clone(pkg.deps)
	slices.SortStableFunc(deps, func(a, b *poetryDep) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return strings.Compare(a.marker.String(), b.marker.String())
	})
	var names []string
	byName := map[string][]*poetryDep{}
	for _, d := range deps {
		if byName[d.pretty] == nil {
			names = append(names, d.pretty)
		}
		byName[d.pretty] = append(byName[d.pretty], d)
	}
	if len(names) > 0 {
		b.WriteString("\n[package.dependencies]\n")
	}
	for _, name := range names {
		list := byName[name]
		bare := !slices.ContainsFunc(list, func(d *poetryDep) bool {
			return len(d.extras) > 0 || d.optional || d.marker.kind != poetryAny
		})
		sure := len(list) == 1
		texts := make([]string, len(list))
		for i, d := range list {
			version := d.spec.String()
			texts[i] = tomlString(version)
			old, ok := p.w.lock.dependencyRange(d.raw)
			sure = sure && ok && old == version
			if bare {
				continue
			}
			text := "{version = " + texts[i]
			if len(d.extras) > 0 {
				text += `, extras = ["` + strings.Join(d.extras, `", "`) + `"]`
			}
			if d.optional {
				text += ", optional = true"
			}
			if d.marker.kind != poetryAny {
				m, plain := marker(d.marker)
				sure = sure && plain
				text += ", markers = " + m
			}
			texts[i] = text + "}"
		}
		text := texts[0]
		if len(list) > 1 {
			text = "[\n    " + strings.Join(texts, ",\n    ") + ",\n]"
		}
		line(sure, tomlKey(name)+" = "+text+"\n")
	}
	if len(pkg.byExtra) > 0 {
		b.WriteString("\n[package.extras]\n")
	}
	if pkg.block != "" { // as fromLock has it
		if _, extras, ok := strings.Cut(pkg.block, "\n[package.extras]\n"); ok {
			extras, _, _ = strings.Cut(extras, "\n\n")
			b.WriteString("\n[package.extras]\n" + extras + "\n")
		}
	}
	for _, name := range sortedKeys(pkg.byExtra) {
		items := make([]string, len(pkg.byExtra[name]))
		sure := true
		for i, d := range pkg.byExtra[name] {
			items[i] = p.item(d)
			old, ok := p.w.lock.dependencyRange(d.raw)
			sure = sure && ok && old == d.spec.String()
			if m := p.l.exclude(d.marker, "extra"); m.kind != poetryAny && m.kind != poetryEmpty {
				if text := m.String(); p.w.lock.at(1) {
					items[i] += " ; " + text
					sure = sure && plainMarker.MatchString(text)
				}
			}
		}
		slices.Sort(items)
		for i, item := range items {
			items[i] = `"` + strings.ReplaceAll(item, `"`, `\"`) + `"`
		}
		line(sure, tomlKey(name)+" = ["+strings.Join(items, ", ")+"]\n")
	}
	if _, src, _ := p.w.newSource(); src != nil {
		fmt.Fprintf(&b, "\n[package.source]\ntype = %s\nurl = %s\nreference = %s\n", tomlString(src.kind), tomlString(src.url), tomlString(src.reference))
	}
	b.WriteString("\n")
	e.text = b.String()
	if pkg.block != "" && e.text != pkg.block {
		panic(lockUnread(pkg.unserved))
	}
	return e
}

// resolve is what Poetry locks for the project in manifest when it
// follows changes in order.
func (w *poetryWriter) resolve(r *lockReader, manifest []byte, picks map[string]string, latest map[string]bool, order poetryOrder) ([]*poetryEntry, string) {
	p := &poetryProvider{w: w, order: order, r: r, l: newPoetryLogic(), old: map[string][]*poetryPkg{}, latest: latest, loaded: map[string]*poetryPkg{}}
	name := projectName(manifest)
	if name == "" {
		name = "|project|"
	}
	version, _ := ParseVersion("0")
	python := w.project.python
	if python == "" || python == "*" {
		python = "~2.7 || >=3.4"
	}
	p.python = parsePoetrySpec(python, true)
	deps, extras := p.projectDeps(manifest)
	direct := map[string]bool{}
	for _, d := range deps {
		if v := picks[d.name]; v != "" { // poetry add replaces the requirement
			d.spec, d.raw = parsePoetrySpec("=="+v, false), ""
			direct[d.name] = true
		}
	}
	for _, name := range sortedKeys(picks) {
		if !direct[name] {
			d := p.dep(name, "=="+picks[name], nil, "")
			d.pick, d.groups = true, []string{"main"}
			deps = append(deps, d)
		}
	}
	p.root = &poetryPkg{name: name, version: version, deps: deps, python: p.python, root: true}
	for _, b := range w.lock.blocks {
		v, err := ParseVersion(b.version)
		if err != nil || len(v.local) > 0 {
			panic(lockUnread(b.name + " is locked at a version guget does not read"))
		}
		pkg := &poetryPkg{name: b.name, version: v}
		for _, q := range b.asks {
			pkg.deps = append(pkg.deps, p.dep(q.name, q.spec, q.extras, q.marker))
		}
		p.old[b.name] = append(p.old[b.name], pkg)
	}
	for _, list := range p.old {
		slices.SortStableFunc(list, func(a, b *poetryPkg) int { return CompareVersions(b.version, a.version) })
	}
	solved := p.solve(poetryOverrides{})
	if p.searches > 1 && !w.lock.at(5) {
		panic(lockUnread("guget does not split a resolution as " + w.lock.tool() + " does"))
	}
	entries := make([]*poetryEntry, len(solved))
	for i, s := range solved {
		entries[i] = p.entry(s)
	}
	slices.SortStableFunc(entries, func(a, b *poetryEntry) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		x, _ := ParseVersion(a.version)
		y, _ := ParseVersion(b.version)
		return CompareVersions(x, y)
	})
	text := ""
	if len(extras) > 0 {
		text = "[extras]\n"
		for _, name := range sortedKeys(extras) {
			slices.Sort(extras[name])
			quoted := make([]string, len(extras[name]))
			for i, s := range extras[name] {
				quoted[i] = tomlString(s)
			}
			text += tomlKey(name) + " = [" + strings.Join(quoted, ", ") + "]\n"
		}
		text += "\n"
	}
	return entries, text
}

func projectName(manifest []byte) string {
	var doc struct {
		Project struct {
			Name string `toml:"name"`
		} `toml:"project"`
		Tool struct {
			Poetry struct {
				Name string `toml:"name"`
			} `toml:"poetry"`
		} `toml:"tool"`
	}
	if toml.Decode(manifest, &doc) != nil {
		return ""
	}
	if doc.Project.Name != "" {
		return normalize(doc.Project.Name)
	}
	return normalize(doc.Tool.Poetry.Name)
}

// relock writes poetry.lock as Poetry's resolution of the edited project
// does. It writes nothing unless the same resolution of the project before
// the edit gives the old lockfile. fails is set when Poetry would not end
// with the edit's versions either.
func (w *poetryWriter) relock(oldManifest, manifest []byte, before *poetryProject, moves []ecosystem.LockMove) (why string, fails bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			s, ok := r.(lockStop)
			if !ok {
				panic(r)
			}
			err = s.err
		}
	}()
	index, _, ok := w.newSource()
	if !ok {
		return "guget does not know which source Poetry takes packages from", false, nil
	}
	r := newLockReader(w.ctx, w.a, func(string) string { return index })
	r.read = w.a.poetryMetadata
	warm := map[string]*Version{}
	for _, q := range slices.Concat(before.reqs, w.project.reqs) {
		warm[q.name] = nil
	}
	for _, m := range moves {
		warm[normalize(m.Name)] = nil
	}
	for _, b := range w.lock.blocks {
		if v, err := ParseVersion(b.version); err == nil {
			warm[b.name] = &v
		}
	}
	var was, now []*poetryEntry
	var extras string
	const unlike = "poetry.lock is not what Poetry writes for the project before the edit"
	r.warm(warm)
	same := func() bool {
		if len(was) != len(w.lock.blocks) || extras != w.lock.extras {
			return false
		}
		for i, e := range was {
			b := w.lock.blocks[i]
			start, end, ok := filesSection(b.text)
			if !ok || b.text[:start]+b.text[end:] != e.text {
				return false
			}
		}
		return true
	}
	for order := range poetryOrders {
		why = readLock(func() { was, extras = w.resolve(r, oldManifest, nil, nil, order) })
		if why == "" && same() {
			break
		} else if why == noVersionsFit || why == "" && order == poetryOrders-1 {
			return unlike, false, nil
		} else if why != "" {
			return why, false, nil
		}
	}
	picks, latest := lockPicks(moves), map[string]bool{}
	want := maps.Clone(picks)
	for name := range picks {
		latest[name] = true
	}
	for _, m := range moves {
		if m.Refresh {
			want[normalize(m.Name)], latest[normalize(m.Name)] = m.Version, true
		}
	}
	for order := range poetryOrders {
		last := now
		if why = readLock(func() { now, extras = w.resolve(r, manifest, picks, latest, order) }); why != "" {
			return why, why == noVersionsFit, nil
		}
		if order > 0 && !slices.EqualFunc(now, last, func(a, b *poetryEntry) bool { return a.text == b.text }) {
			return "Poetry has several answers and takes one by chance", false, nil
		}
	}
	old, locks := map[string]string{}, map[string][]string{}
	for i, b := range w.lock.blocks {
		old[b.name+" "+was[i].version] = b.text
		locks[b.name] = append(locks[b.name], was[i].version)
	}
	ends := map[string][]string{}
	for _, e := range now {
		ends[e.name] = append(ends[e.name], e.version)
	}
	for _, name := range sortedKeys(want) {
		if len(ends[name]) == 0 {
			return "Poetry leaves " + name + " out", true, nil
		}
		if v, err := ParseVersion(want[name]); err != nil || !slices.Contains(ends[name], v.String()) {
			return "Poetry picks " + name + " " + strings.Join(ends[name], ", "), true, nil
		}
	}
	for _, name := range sortedKeys(ends) {
		if locks[name] == nil && !w.lock.at(5) && !w.asks(before, name) {
			return name + " is not locked, and " + w.lock.tool() + " is not one guget adds packages for", false, nil
		}
	}
	for _, name := range sortedKeys(locks) {
		if ends[name] == nil && !w.lock.at(5) && !w.asks(before, name) {
			return name + " is no longer required, and " + w.lock.tool() + " is not one guget drops packages for", false, nil
		}
	}
	var out []*poetryBlock
	for _, e := range now {
		text := old[e.name+" "+e.version]
		for _, line := range e.unsure {
			if !strings.Contains(text, "\n"+line) {
				return "guget does not write the requirements of " + e.name + " as " + w.lock.tool() + " does", false, nil
			}
		}
		page, why, err := r.page(e.name)
		if err != nil || why != "" {
			return why, false, err
		}
		v, _ := ParseVersion(e.version)
		files, why := poetryFiles(e.name, page, v)
		if why != "" {
			return why, false, nil
		}
		out = append(out, &poetryBlock{text: e.text[:e.files] + files + e.text[e.files:], name: e.name})
	}
	for name, had := range locks {
		if has := ends[name]; len(has) > 0 && !slices.Equal(had, has) && !w.asks(before, name) {
			w.settled = true
		}
	}
	w.lock.blocks, w.lock.extras = out, extras
	return "", false, nil
}

// tool names the Poetry 2 that wrote the lock.
func (l *poetryLockFile) tool() string { return fmt.Sprintf("Poetry 2.%d", l.minor) }

// asks reports whether the edit changes the project's requirements on name.
func (w *poetryWriter) asks(before *poetryProject, name string) bool {
	of := func(p *poetryProject) (out []poetryReq) {
		for _, q := range p.reqs {
			if q.name == name {
				out = append(out, q)
			}
		}
		slices.SortFunc(out, func(a, b poetryReq) int { return strings.Compare(a.group+a.other, b.group+b.other) })
		return out
	}
	return !slices.Equal(of(before), of(w.project))
}
