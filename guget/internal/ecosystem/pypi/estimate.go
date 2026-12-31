package pypi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const (
	// estimateRounds bounds how often the estimate walks again after it
	// chose a version.
	estimateRounds = 300
	// estimateFetches is how many packages the estimate looks up at once.
	estimateFetches = 16
	// estimateTries is how many versions of one package it passes over
	// because they conflict with others.
	estimateTries = 300
)

// solver resolves what a project installs without running its tool: each
// package gets its locked version when every requirement on it allows
// that, else the newest version that every requirement on it, the
// constraints, the project's lowest Python, and its release-age limit
// allow. What a locked version requires comes from the lockfile, so only
// what changed since is looked up. A requirement whose marker depends on
// the platform is followed, so the graph covers every platform, as a
// lockfile's does.
type solver struct {
	a       *Adapter
	ctx     context.Context
	project ecosystem.Project
	rules   projectRules
	env     environment
	reader  *requirementReader

	// tree is the lockfile, or an empty one, and self the project's own
	// package in it, or -1.
	tree       *lockTree
	self       int
	selfMember *member
	members    map[string]*member // by normalized name
	limits     map[string][]string
	overrides  map[string]override
	// forks is set for uv, which locks a package at several versions when
	// newer Pythons can have a newer one.
	forks bool
	// own are the specifiers the project's requirements have, by package.
	own map[string][]string
	// elsewhere are the packages a declaration takes from git, a path, or
	// a URL.
	elsewhere map[string]bool

	settling bool
	picks    map[string]*pick
	// banned are versions passed over because of a conflict, and stuck the
	// packages that must live with one.
	banned map[string]map[string]bool
	stuck  map[string]bool
	// attempt is how a conflict is being settled further up, and firm the
	// packages such an attempt has failed for.
	attempt *attempt
	firm    map[string]bool
	mu      sync.Mutex
	pages   map[string]lookupResult
	// reads are what locked versions require, for what the lockfile does
	// not say.
	reads  map[int]read
	parsed map[string]constraint
	// installable is each page as one Python can install it, and floors
	// what its versions say about Python.
	installable map[pageOn]*projectPage
	floors      map[*projectPage][]pythonFloor
	// at are the places the project can run in, and where the ones each
	// marker holds in.
	at    []environment
	where map[string]places
}

type pageOn struct {
	page   *projectPage
	python string
}

// pythonFloor is the lowest Python a version's Requires-Python admits.
type pythonFloor struct {
	version  Version
	requires string
	python   *Version // nil without a lower bound
}

// places is a set of the environments in solver.at.
type places uint64

// member is a project of the uv workspace.
type member struct {
	manifest, name, version string
	in                      inputs
	env                     environment
	// locked is where the lockfile has it, or -1.
	locked int
}

// pick is the version chosen for a package, or why there is none. uv,
// Poetry and PDM can install several, each on some Pythons or platforms.
type pick struct {
	versions []pickedVersion
	// err is the failed lookup, or the conflict that version is chosen in
	// spite of.
	err error
	// sig is what it was chosen for.
	sig string
	// back is set when the locked version fits after all, and conflict
	// when no version does.
	back, conflict bool
}

type pickedVersion struct {
	version  Version
	requires []requirement
	// marker is where it is the one installed, or "" for everywhere.
	marker string
}

// attempt is one try at settling a conflict by ruling out every version of
// a package, so that what asks for it moves instead.
type attempt struct {
	of     string
	chain  []string                   // the packages it reached, in order
	banned map[string]map[string]bool // before it
}

// read is what a version of a package requires.
type read struct {
	requires []requirement
	err      error
}

// estimateGraph is guget's own resolution of project, seeded with what its
// lockfile t says when it has one. pip can choose otherwise, and a
// machine's Python and platform can change what it installs, so the graph
// is Approximate.
//
// A package that cannot be looked up stays in the graph without a version
// or requirements (Graph.Incomplete); when no declared package has either
// a locked version or an answer, the graph is refused with the first
// error.
func (a *Adapter) estimateGraph(ctx context.Context, project ecosystem.Project, t *lockTree) (ecosystem.Graph, error) {
	s := &solver{a: a, ctx: ctx, project: project, rules: a.rulesFor(project), tree: t, self: -1,
		reader:  newRequirementReader(a),
		members: map[string]*member{}, own: map[string][]string{}, elsewhere: map[string]bool{}, picks: map[string]*pick{},
		banned: map[string]map[string]bool{}, stuck: map[string]bool{}, firm: map[string]bool{}, pages: map[string]lookupResult{},
		reads: map[int]read{}, parsed: map[string]constraint{}, where: map[string]places{},
		installable: map[pageOn]*projectPage{}, floors: map[*projectPage][]pythonFloor{}}
	from := filepath.Base(project.Manifest) + " and package metadata"
	if t == nil {
		s.tree = newLockTree("")
	} else {
		from = filepath.Base(project.Manifest) + ", " + filepath.Base(project.Lockfile) + ", and package metadata"
	}
	s.env = environment{python: s.rules.python}
	if t != nil && t.kind == "" {
		// A compiled file is for the Python it was compiled with, and,
		// unless uv was asked for every platform, for one platform.
		if t.python != nil {
			s.rules.python = t.python
			s.env = environment{python: t.python, exact: true}
		}
		if !t.universal {
			s.env.goos = a.goos
		}
	}
	s.forks = toolOf(project) == "uv" && s.env.goos == "" && !s.env.exact
	s.at = s.env.places(project.Platforms, s.allows)
	own := s.addMembers()
	s.limits, s.overrides = own.in.limits, own.in.overrides
	workspace := maps.Clone(s.members) // without the path dependencies found from here on
	roots := s.demandsOf(own, true)
	all := roots
	if t != nil && t.kind == "uv.lock" {
		// uv resolves a workspace together: another member's requirements
		// hold here too.
		for _, name := range sortedKeys(workspace) {
			if m := workspace[name]; m != own {
				all = append(all, s.demandsOf(m, true)...)
			}
		}
	}
	for i, p := range s.tree.pkgs {
		// What another input file of the same compile brought in stays.
		if s.tree.kind == "" && slices.ContainsFunc(p.inputs, func(in string) bool { return !s.inputNames()[filepath.Base(filepath.FromSlash(in))] }) {
			d := demand{name: p.name, to: []int{i}}
			roots, all = append(roots, d), append(all, d)
		}
	}
	for _, d := range all {
		if d.declared {
			s.own[normalize(d.name)] = append(s.own[normalize(d.name)], d.spec)
		}
		if d.elsewhere != "" {
			s.elsewhere[normalize(d.name)] = true
		}
	}
	if err := s.settle(all); err != nil {
		return ecosystem.Graph{}, err
	}
	w := s.walk(roots)
	w.drop(func(v *vertex) bool { return v.locked < 0 && !w.installs(v) })
	declares := map[string]bool{}
	for _, d := range own.in.decls {
		declares[normalize(d.name)] = d.kind != "build-system" || declares[normalize(d.name)]
	}
	for _, v := range w.order {
		if declares[normalize(v.name)] {
			w.nodes[v.node].Direct = true // also one only a group the lockfile leaves out declares
		}
	}

	failed := map[string]error{}
	for _, v := range w.order {
		switch {
		case v.pick != nil && v.pick.err != nil:
			failed[v.name] = v.pick.err
		case v.pick == nil && v.member == nil && v.locked < 0:
			failed[v.name] = errors.New("not from an index, so not read")
		}
	}
	for i, r := range s.reads {
		if r.err != nil && w.vertices[lockedID(i)] != nil {
			failed[s.tree.pkgs[i].name] = r.err
		}
	}
	var first error
	answered := len(roots) == 0
	for _, d := range roots {
		if p := s.picks[normalize(d.name)]; p == nil || len(p.versions) > 0 {
			answered = true
		} else if first == nil {
			first = p.err
		}
	}
	if !answered {
		return ecosystem.Graph{}, fmt.Errorf("couldn't estimate the dependency tree: %w", first)
	}
	g := ecosystem.Graph{Nodes: w.nodes, From: from, Approximate: true, Incomplete: ecosystem.Incompletion(failed)}
	for i := range g.Nodes {
		ecosystem.SortEdges(g.Nodes[i].Requires)
	}
	a.graphSources(project, g.Nodes)
	return g, nil
}

// addMembers finds the projects of project's uv workspace that Load
// found, and returns the one for project itself.
func (s *solver) addMembers() *member {
	p := s.project
	own := &member{manifest: p.Manifest, name: p.Name, in: s.a.inputsOf(p), env: s.env, locked: -1}
	s.selfMember = own
	if toolOf(p) != "uv" || filepath.Base(p.Manifest) != "pyproject.toml" {
		if own.in.name != "" {
			s.members[normalize(own.in.name)] = own
		}
		return own
	}
	root := cmp.Or(p.WorkspaceRoot, p.Manifest)
	s.a.mu.Lock()
	var others []ecosystem.Project
	for _, q := range s.a.loaded {
		if q.Manifest != p.Manifest && cmp.Or(q.WorkspaceRoot, q.Manifest) == root {
			others = append(others, q)
		}
	}
	s.a.mu.Unlock()
	for _, q := range others {
		m := &member{manifest: q.Manifest, name: q.Name, in: s.a.inputsOf(q), env: environment{python: s.a.rulesFor(q).python}}
		m.version = m.in.version
		m.locked = s.tree.at(lockDir(p.Lockfile, q.Manifest))
		if m.locked >= 0 {
			m.name, m.version = s.tree.pkgs[m.locked].name, s.tree.pkgs[m.locked].version
		}
		s.members[normalize(q.Name)] = m
	}
	own.locked = s.tree.at(lockDir(p.Lockfile, p.Manifest))
	s.self = own.locked
	s.members[normalize(p.Name)] = own
	return own
}

// inputNames are the names of the files project's requirements are in.
func (s *solver) inputNames() map[string]bool {
	names := map[string]bool{filepath.Base(s.project.Manifest): true, "setup.py": true, "setup.cfg": true, "pyproject.toml": true}
	for _, f := range s.project.Inputs {
		names[filepath.Base(f)] = true
	}
	return names
}

// demandsOf are m's requirements: all of them, or without those only its
// extras and dependency groups have.
func (s *solver) demandsOf(m *member, all bool) []demand {
	var out []demand
	for _, d := range m.in.decls {
		if d.kind == "build-system" || !all && d.kind != "dependencies" || !s.tree.locksGroup(d) {
			continue
		}
		if q, ok := s.demandOf(m, d); ok {
			out = append(out, q)
		}
	}
	return out
}

func (s *solver) demandOf(m *member, d declared) (demand, bool) {
	key := normalize(d.name)
	if key == normalize(m.name) || m.env.holds(d.marker) == no {
		return demand{}, false
	}
	q := demand{name: d.name, spec: d.spec, known: true, declared: true, marker: d.marker, extras: d.extras, elsewhere: d.elsewhere, member: d.member}
	if d.dir != "" && s.local(key, d.dir) {
		q.member, q.elsewhere = true, ""
	}
	if m.locked >= 0 {
		q.to = edgesTo(&s.tree.pkgs[m.locked], key, s.tree)
	}
	return q, true
}

// local makes a member of the path dependency in dir, unless the lockfile
// has it and cannot say whether it changed. It reports whether there is
// one.
func (s *solver) local(key, dir string) bool {
	if m := s.members[key]; m != nil {
		return filepath.Dir(m.manifest) == dir
	}
	at := -1
	if s.tree.kind == "uv.lock" {
		at = s.tree.at(lockDir(s.project.Lockfile, filepath.Join(dir, "pyproject.toml")))
	} else if len(s.tree.byName[key]) > 0 {
		return false
	}
	p := readPyprojectAt(filepath.Join(dir, "pyproject.toml"))
	if p == nil || normalize(p.name) != key || p.dynamic {
		return false
	}
	m := &member{manifest: p.path, name: p.name, version: p.version, in: projectInputs(p, nil, s.project.Tool), env: environment{python: lowerBound(p.requiresPython)}, locked: at}
	if at >= 0 {
		m.name, m.version = s.tree.pkgs[at].name, s.tree.pkgs[at].version
	}
	s.members[key] = m
	return true
}

// requirementsOf are what v requires for extra, or for "" on its own.
func (s *solver) requirementsOf(w *walk, v *vertex, extra string) []demand {
	switch {
	case v.member != nil:
		if extra == "" {
			return s.demandsOf(v.member, false)
		}
		var out []demand
		for _, d := range v.member.in.decls {
			if d.kind == "optional" && d.extra == extra {
				if normalize(d.name) == normalize(v.member.name) {
					// "all = [demo[a,b]]" asks for more of its own.
					w.hops[part{v, extra}] = append(w.hops[part{v, extra}], hop{v, d.extras, s.placesOf(d.marker)})
					w.queue = append(w.queue, visited{v, d.extras})
				} else if q, ok := s.demandOf(v.member, d); ok {
					out = append(out, q)
				}
			}
		}
		return out
	case v.pick != nil:
		out := s.demandsFor(v.requires, extra)
		for i := range out {
			out[i].marker = bothMarkers(out[i].marker, v.marker)
		}
		return out
	case v.locked < 0:
		return nil
	}
	pkg := &s.tree.pkgs[v.locked]
	if s.a != nil && pkg.elsewhere == "" && !s.tree.knows(v.locked, extra) {
		r, ok := s.reads[v.locked]
		if !ok {
			w.reads[v.locked] = true
		}
		return s.demandsFor(r.requires, extra)
	}
	var out []demand
	for _, e := range pkg.edges {
		if !e.group && normalize(e.extra) == extra {
			out = append(out, e.demand())
		}
	}
	return out
}

// knows reports whether the lockfile has what the package at i requires
// for extra, or for "" on its own.
func (t *lockTree) knows(i int, extra string) bool {
	switch t.kind {
	case "":
		// A compiled file does not say which extra of a package brings a
		// requirement in.
		return !t.bare && extra == "" && len(t.pkgs[i].extras) == 0
	case "poetry.lock":
		if slices.Contains(t.pkgs[i].unasked, extra) {
			return false
		}
		// It lists every extra, but locks only what one asked for needs.
		for _, e := range t.pkgs[i].edges {
			if normalize(e.extra) == extra && extra != "" && len(t.byName[normalize(e.name)]) == 0 {
				return false
			}
		}
		return true
	}
	if extra == "" {
		return true
	}
	if t.extras == nil {
		t.extras = map[int]map[string]bool{}
		mark := func(at int, extras ...string) {
			if t.extras[at] == nil {
				t.extras[at] = map[string]bool{}
			}
			for _, e := range extras {
				t.extras[at][normalize(e)] = true
			}
		}
		for at, p := range t.pkgs {
			mark(at, p.extras...)
			for _, e := range p.edges {
				if e.extra != "" {
					mark(at, e.extra)
				}
				if e.to >= 0 {
					mark(e.to, e.extras...)
					continue
				}
				for _, to := range t.byName[normalize(e.name)] {
					mark(to, e.extras...)
				}
			}
		}
	}
	return t.extras[i][extra]
}

// demandsFor are the requirements that apply for extra, or without one
// for "", whose marker may hold where the project runs.
func (s *solver) demandsFor(requires []requirement, extra string) []demand {
	var out []demand
	for _, r := range requires {
		if r.url != "" {
			continue
		}
		extras, condition := splitExtras(r.marker)
		if (extra == "") != (len(extras) == 0) || extra != "" && !slices.ContainsFunc(extras, func(e string) bool { return normalize(e) == extra }) {
			continue
		}
		if s.env.holds(condition) != no {
			out = append(out, demand{name: r.name, spec: r.spec, known: true, extras: r.extras, marker: condition})
		}
	}
	return out
}

func lockedID(i int) string { return fmt.Sprintf("#%d", i) }

// targets are the packages d leads to. settled is false when there is none
// yet that d allows.
func (s *solver) targets(key string, d demand) (out []vertex, settled bool) {
	if m := s.members[key]; m != nil {
		// A project of the workspace is what everything there uses, however
		// a package asks for it.
		if d.member || !d.locked || slices.Contains(d.to, m.locked) {
			return []vertex{{id: "@" + key, name: m.name, version: m.version, locked: m.locked, member: m}}, true
		}
	}
	if p := s.picks[key]; p != nil {
		if len(p.versions) == 0 {
			return []vertex{{id: key, name: d.name, locked: -1, pick: p}}, true
		}
		add := func(fits func(Version) bool) {
			for _, c := range p.versions {
				if fits(c.version) {
					v := c.version.String()
					out = append(out, vertex{id: key + "@" + v, name: d.name, version: v, locked: -1, pick: p, requires: c.requires, marker: c.marker})
				}
			}
		}
		if len(p.versions) > 1 {
			add(func(v Version) bool { return s.allows([]string{d.spec}, v) })
		}
		if len(out) == 0 {
			add(func(Version) bool { return true })
		}
		return out, true
	}
	at := d.to
	if at == nil {
		at = s.tree.byName[key]
	}
	keep := func(fits func(i int) bool) {
		for _, i := range at {
			if fits(i) {
				p := &s.tree.pkgs[i]
				out = append(out, vertex{id: lockedID(i), name: p.name, version: p.version, locked: i})
			}
		}
	}
	if s.a == nil {
		keep(func(int) bool { return true })
		return out, true
	}
	switch {
	case d.elsewhere != "":
		keep(func(i int) bool { return s.tree.pkgs[i].elsewhere != "" })
		if len(out) == 0 {
			return []vertex{{id: key, name: d.name, locked: -1}}, true
		}
		return out, true
	case s.elsewhere[key]:
		// Another declaration takes it from git or a path, and so does
		// this one.
		keep(func(i int) bool { return s.tree.pkgs[i].elsewhere != "" })
		if len(out) == 0 {
			return []vertex{{id: key, name: d.name, locked: -1}}, true
		}
		return out, true
	}
	if s.overrides[key].gone && !d.locked {
		return nil, true
	}
	if len(at) == 0 && (d.locked || s.tree.leavesOut[key]) {
		// The lockfile left it out: for a Python the project does not run
		// on, or because pip-compile does.
		return nil, true
	}
	keep(func(i int) bool { return s.allowed(key, i, d) })
	return out, len(out) > 0
}

// allowed reports whether the locked package at i may stay for d.
func (s *solver) allowed(key string, i int, d demand) bool {
	p := &s.tree.pkgs[i]
	if s.banned[key][p.version] {
		return false
	}
	if d.locked {
		return true
	}
	if p.elsewhere != "" {
		// A declaration that names no source wants an index's version.
		return !d.declared
	}
	v, err := ParseVersion(p.version)
	if err != nil {
		return true
	}
	specs := s.limits[key]
	if over, ok := s.overrides[key]; ok {
		specs = append(slices.Clone(specs), over.spec)
	} else if d.known {
		specs = append(slices.Clone(specs), d.spec)
	}
	return s.allows(specs, v)
}

// constraintOf is spec parsed; one guget does not read allows anything.
func (s *solver) constraintOf(spec string) constraint {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.parsed[spec]
	if !ok {
		var err error
		if c, err = parseConstraint(spec); err != nil {
			c, _ = parseConstraint("")
		}
		s.parsed[spec] = c
	}
	return c
}

func (s *solver) allows(specs []string, v Version) bool {
	for _, spec := range specs {
		if strings.TrimSpace(spec) != "" && !s.constraintOf(spec).allows(v) {
			return false
		}
	}
	return true
}

// settle walks from roots and chooses versions until every requirement is
// met, or known not to be.
func (s *solver) settle(roots []demand) error {
	s.settling = true
	defer func() { s.settling = false }()
	var conflicts []string
	for range estimateRounds {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		w := s.walk(roots)
		for key := range s.picks {
			if len(w.asks[key]) > 0 {
				w.todo[key] = true // its requirements may have changed
			}
		}
		keys := slices.Sorted(maps.Keys(w.todo))
		chosen := make([]*pick, len(keys))
		jobs := make([]func(), 0, len(keys)+len(w.reads))
		for i, key := range keys {
			jobs = append(jobs, func() { chosen[i] = s.choose(key, w.asks[key]) })
		}
		missing := slices.Sorted(maps.Keys(w.reads))
		reads := make([]read, len(missing))
		for i, at := range missing {
			jobs = append(jobs, func() {
				p := &s.tree.pkgs[at]
				reads[i].requires, reads[i].err = s.reader.read(s.ctx, s.project, p.name, p.version, s.a.indexesFor(s.project, p.name))
			})
		}
		s.parallel(jobs)
		changed := len(missing) > 0
		for i, at := range missing {
			s.reads[at] = reads[i]
		}
		conflicts = nil
		for i, key := range keys {
			p := chosen[i]
			switch {
			case p == nil: // nothing about it changed
			case p.back:
				delete(s.picks, key)
				changed = true
			case p.conflict:
				conflicts = append(conflicts, key)
			default:
				s.picks[key] = p
				changed = true
			}
		}
		// One conflict at a time: settling it can settle others.
		if !changed && len(conflicts) > 0 {
			key := conflicts[0]
			if s.attempt != nil {
				open := slices.DeleteFunc(slices.Clone(s.attempt.chain), func(k string) bool { return !slices.Contains(conflicts, k) })
				if len(open) > 0 {
					key = open[len(open)-1]
				} else {
					s.attempt = nil // it worked
				}
			}
			if !s.learn(w, key) {
				if s.attempt != nil {
					s.banned, s.firm[s.attempt.of], s.attempt = s.attempt.banned, true, nil
				} else {
					s.stuck[key] = true
					delete(s.banned, key)
				}
			}
			changed = true
		}
		if !changed {
			return nil
		}
	}
	for _, key := range conflicts {
		s.picks[key] = &pick{err: fmt.Errorf("no version of %s that fits every requirement on it was found", key)}
	}
	return nil
}

func (s *solver) parallel(jobs []func()) {
	sem := make(chan struct{}, estimateFetches)
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			job()
		}()
	}
	wg.Wait()
}

// specsOn are the specifiers asks put on key.
func (s *solver) specsOn(key string, asks []ask) []string {
	specs := slices.Clone(s.limits[key])
	if over, ok := s.overrides[key]; ok {
		return append(specs, over.spec)
	}
	for _, a := range asks {
		if spec := s.specOf(key, a); spec != "" && !slices.Contains(specs, spec) {
			specs = append(specs, spec)
		}
	}
	slices.Sort(specs)
	return specs
}

// specOf is what a asks of key. uv.lock and a compiled file do not say
// what a locked package asks for, so the index is asked.
func (s *solver) specOf(key string, a ask) string {
	if a.known || a.from == nil || a.from.locked < 0 {
		return a.spec
	}
	p := &s.tree.pkgs[a.from.locked]
	if p.elsewhere != "" {
		return ""
	}
	requires, err := s.reader.read(s.ctx, s.project, p.name, p.version, s.a.indexesFor(s.project, p.name))
	if err != nil {
		return ""
	}
	return onlySpec(requires, key, s.rules.python)
}

// choose picks key's version for asks: its locked version again when that
// fits after all, else the newest that does. It is nil when the answer is
// the one there is.
func (s *solver) choose(key string, asks []ask) *pick {
	specs := s.specsOn(key, asks)
	banned := s.banned[key]
	markers := make([]string, len(asks))
	for i, a := range asks {
		markers[i] = fmt.Sprintf("%s;%s;%x", a.spec, a.marker, a.where)
	}
	slices.Sort(markers)
	sig := fmt.Sprintf("%q %q %q %v", specs, slices.Compact(markers), slices.Sorted(maps.Keys(banned)), s.stuck[key])
	old := s.picks[key]
	if old != nil && old.sig == sig {
		return nil
	}
	if old != nil && !slices.ContainsFunc(asks, func(a ask) bool { return a.elsewhere != "" }) {
		for _, i := range s.tree.byName[key] {
			p := &s.tree.pkgs[i]
			if v, err := ParseVersion(p.version); err == nil && p.elsewhere == "" && !banned[p.version] && s.allows(specs, v) {
				return &pick{back: true}
			}
		}
	}
	name := asks[0].name
	indexes := s.a.indexesFor(s.project, name)
	s.mu.Lock()
	found, ok := s.pages[key]
	s.mu.Unlock()
	if !ok {
		found = s.a.lookup(s.ctx, key, indexes, s.rules.merge)
		if found.err == nil {
			found.page = limited(found.page, key, s.rules)
		}
		s.mu.Lock()
		s.pages[key] = found
		s.mu.Unlock()
	}
	if found.err != nil {
		return &pick{sig: sig, err: found.err}
	}
	p := &pick{sig: sig}
	versions, _ := s.newestEach(key, found.page, asks)
	if len(versions) == 0 {
		if !s.stuck[key] {
			return &pick{conflict: true}
		}
		p.err = fmt.Errorf("no version of %s on %s fits every requirement on it", name, displayIndex(found.from))
		// The project's own requirement decides, as it would once the
		// others are dealt with.
		own := slices.DeleteFunc(slices.Clone(asks), func(a ask) bool { return a.from != nil })
		if len(own) == 0 {
			return p
		}
		versions, _ = s.newestEach(key, found.page, own)
	}
	for _, v := range versions {
		requires, err := s.reader.read(s.ctx, s.project, name, v.version.raw, indexes)
		v.requires = requires
		p.versions = append(p.versions, v)
		if p.err == nil {
			p.err = err
		}
	}
	return p
}

// newestEach is the newest version of page that asks allow, or, for a tool
// that installs one version per environment, one for each: uv takes the
// newest each Python can have, and uv, Poetry and PDM follow requirements
// that hold on other Pythons or platforms apart when no version fits them
// all. When some environment has none, it is empty and lacking is that
// environment.
func (s *solver) newestEach(key string, page *projectPage, asks []ask) (out []pickedVersion, lacking environment) {
	specs := s.specsOn(key, asks)
	banned := s.banned[key]
	if s.stuck[key] {
		banned = nil
	}
	applying := func(e environment) []ask { return s.applying(e, asks) }
	python := s.env.python
	marked := s.markerPythons(asks)
	if python != nil && !s.env.exact {
		// Nothing asks for it before a later Python.
		for _, p := range append([]Version{*python}, marked...) {
			if len(applying(environment{python: &p, exact: true})) > 0 {
				python = &p
				break
			}
		}
	}
	v, ok := s.newest(key, s.on(page, python), specs, banned)
	if ok {
		out = append(out, pickedVersion{version: v})
	}
	if s.env.goos != "" {
		return out, s.env
	}
	var pythons []Version
	if !ok {
		pythons = marked
	} else if s.forks {
		pythons = s.newerPythons(page, specs, v)
	}
	if ok && len(pythons) == 0 {
		return out, lacking
	}
	envs := []environment{{python: python}}
	for _, p := range pythons {
		if python == nil || CompareVersions(p, *python) > 0 {
			envs = append(envs, environment{python: &p})
		}
	}
	out = nil
	add := func(v Version, marker string) {
		for i := range out {
			if CompareVersions(out[i].version, v) == 0 {
				if marker != "" {
					marker = "(" + out[i].marker + ") or (" + marker + ")"
				}
				out[i].marker = marker
				return
			}
		}
		out = append(out, pickedVersion{version: v, marker: marker})
	}
	for i, e := range envs {
		where := ""
		if i > 0 {
			where = "python_full_version >= '" + e.python.String() + "'"
		}
		if i+1 < len(envs) {
			where = bothMarkers(where, "python_full_version < '"+envs[i+1].python.String()+"'")
		}
		e.exact = e.python != nil
		at := s.on(page, e.python)
		here := applying(e)
		if len(here) == 0 {
			continue
		}
		if v, ok := s.newest(key, at, s.specsOn(key, here), banned); ok {
			add(v, where)
			continue
		}
		for _, goos := range []string{"linux", "darwin", "windows"} {
			e.goos = goos
			if here = applying(e); len(here) == 0 {
				continue
			}
			v, ok := s.newest(key, at, s.specsOn(key, here), banned)
			if !ok {
				return nil, e
			}
			add(v, bothMarkers(where, "sys_platform == '"+platformMarkers[goos]["sys_platform"]+"'"))
		}
	}
	if len(out) == 1 {
		out[0].marker = ""
	}
	return out, lacking
}

// applying are the asks that may hold in e.
func (s *solver) applying(e environment, asks []ask) []ask {
	at := s.placesIn(e)
	return slices.DeleteFunc(slices.Clone(asks), func(a ask) bool { return a.where&at == 0 || e.holds(a.marker) == no })
}

func (s *solver) everywhere() places { return 1<<len(s.at) - 1 }

// placesOf are the places marker may hold in.
func (s *solver) placesOf(marker string) places {
	if marker == "" {
		return s.everywhere()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out, ok := s.where[marker]
	if !ok {
		out = s.placesWhere(func(e environment) bool { return e.holds(marker) != no })
		s.where[marker] = out
	}
	return out
}

// placesIn are the places that are part of e.
func (s *solver) placesIn(e environment) places {
	return s.placesWhere(func(at environment) bool {
		if e.goos != "" && at.goos != e.goos {
			return false
		}
		return e.python == nil || at.python == nil || sameMinor(*at.python, *e.python) || !e.exact && CompareVersions(*at.python, *e.python) > 0
	})
}

func (s *solver) placesWhere(is func(environment) bool) places {
	var out places
	for i, e := range s.at {
		if is(e) {
			out |= 1 << i
		}
	}
	return out
}

// on is page's versions that install on python.
func (s *solver) on(page *projectPage, python *Version) *projectPage {
	if python == nil {
		return page
	}
	at := pageOn{page, python.String()}
	s.mu.Lock()
	out, ok := s.installable[at]
	s.mu.Unlock()
	if !ok {
		out = page.within(supportsPython(page, *python))
		s.mu.Lock()
		s.installable[at] = out
		s.mu.Unlock()
	}
	return out
}

// floorsOf are the Pythons page's final releases ask for, each version and
// Requires-Python once.
func (s *solver) floorsOf(page *projectPage) []pythonFloor {
	s.mu.Lock()
	out, ok := s.floors[page]
	s.mu.Unlock()
	if ok {
		return out
	}
	type stated struct{ version, requires string }
	seen := map[stated]bool{}
	for _, f := range page.files {
		if f.requiresPython == "" || f.yanked || seen[stated{f.version, f.requiresPython}] {
			continue
		}
		seen[stated{f.version, f.requiresPython}] = true
		if v, err := ParseVersion(f.version); err == nil && !v.IsPrerelease() {
			out = append(out, pythonFloor{version: v, requires: f.requiresPython})
		}
	}
	low := map[string]*Version{}
	for i, f := range out {
		at, ok := low[f.requires]
		if !ok {
			at = lowerBound(f.requires)
			low[f.requires] = at
		}
		out[i].python = at
	}
	s.mu.Lock()
	s.floors[page] = out
	s.mu.Unlock()
	return out
}

func bothMarkers(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return "(" + a + ") and (" + b + ")"
}

var markerPython = regexp.MustCompile(`\b3\.\d+(\.\d+)?`)

// markerPythons are the Python versions past the project's lowest at which
// a requirement of asks can start or stop to hold.
func (s *solver) markerPythons(asks []ask) []Version {
	var out []Version
	for _, a := range asks {
		for i, before := 0, false; i < len(s.at) && !s.env.exact; i++ {
			at := s.at[i].python
			if i > 0 && at == s.at[i-1].python {
				continue
			}
			here := a.where&s.placesIn(environment{python: at, exact: true}) != 0
			if here != before {
				out = append(out, *at)
			}
			before = here
		}
		for _, m := range markerPython.FindAllString(a.marker, -1) {
			if v, err := ParseVersion(m); err == nil {
				out = append(out, v, bump(v, len(v.release)-1))
			}
		}
	}
	return s.runsOn(out)
}

// newerPythons are the Python versions past the project's lowest from
// which a version newer than v installs.
func (s *solver) newerPythons(page *projectPage, specs []string, v Version) []Version {
	seen := map[string]bool{}
	var out []Version
	for _, f := range s.floorsOf(page) {
		if f.python == nil || seen[f.requires] || CompareVersions(f.version, v) <= 0 || !s.allows(specs, f.version) {
			continue
		}
		seen[f.requires] = true
		out = append(out, *f.python)
	}
	return s.runsOn(out)
}

// runsOn are those of versions, in order, that the project runs on and
// that are not its lowest.
func (s *solver) runsOn(versions []Version) []Version {
	out := slices.DeleteFunc(versions, func(v Version) bool {
		return s.env.python != nil && CompareVersions(v, *s.env.python) <= 0 || !s.allows(s.project.Platforms, v)
	})
	slices.SortFunc(out, CompareVersions)
	return slices.CompactFunc(out, func(a, b Version) bool { return CompareVersions(a, b) == 0 })
}

// takesPre reports whether key's pre-releases count beside its final releases
// under specs. Poetry never takes one then, uv when the project itself names
// one, and pip when any specifier does. PDM does as pip, but only for the
// specifier it looks under first, which the order it meets them in decides.
func (s *solver) takesPre(key string, specs []string) bool {
	switch toolOf(s.project) {
	case "poetry":
		return false
	case "uv":
		specs = slices.Concat(s.limits[key], s.own[key])
	}
	return slices.ContainsFunc(specs, func(spec string) bool { return s.constraintOf(spec).explicitPrerelease() })
}

// newest is the newest version of page that specs allow.
// Pre-releases count only when takesPre says so or no final release fits.
func (s *solver) newest(key string, page *projectPage, specs []string, banned map[string]bool) (Version, bool) {
	pre := s.takesPre(key, specs)
	var top, topPre Version
	found, foundPre, passed := false, false, false
	for _, v := range page.versions {
		if !s.allows(specs, v) {
			continue
		}
		if _, yanked := page.yanked[v.String()]; yanked {
			continue
		}
		if banned[v.String()] {
			passed = passed || !v.IsPrerelease()
			continue
		}
		if v.IsPrerelease() && !pre {
			if !foundPre || CompareVersions(v, topPre) > 0 {
				topPre, foundPre = v, true
			}
			continue
		}
		if !found || CompareVersions(v, top) > 0 {
			top, found = v, true
		}
	}
	if found {
		return top, true
	}
	return topPre, foundPre && !passed
}

// learn settles that no version of key fits, by passing over versions of
// a package that asks for one. What was met first is kept, starting with
// the project's own requirements; of the packages that do not agree with
// that, the one met last moves to its newest version that does. It reports
// whether one could.
func (s *solver) learn(w *walk, key string) bool {
	page := s.pages[key].page
	if page == nil {
		return false
	}
	_, env := s.newestEach(key, page, w.asks[key])
	page = s.on(page, env.python)
	at := map[*vertex]int{nil: -1}
	for i, v := range w.order {
		at[v] = i
	}
	asks := s.applying(env, w.asks[key])
	fixed := map[*vertex]bool{nil: true}
	for range asks {
		slices.SortStableFunc(asks, func(a, b ask) int {
			if fixed[a.from] != fixed[b.from] {
				if fixed[a.from] {
					return -1
				}
				return 1
			}
			return cmp.Compare(at[a.from], at[b.from])
		})
		var keep []ask
		var last *vertex
		for _, a := range asks {
			if _, ok := s.newest(key, page, s.specsOn(key, append(slices.Clone(keep), a)), s.banned[key]); ok {
				keep = append(keep, a)
			} else if fixed[a.from] {
				return false
			} else {
				last = a.from
			}
		}
		if last == nil {
			return false
		}
		if s.retreat(w, last, key, keep, env) || s.pass(w, last, key, keep, env) {
			return true
		}
		if s.attempt != nil && slices.Contains(s.attempt.chain, normalize(last.name)) {
			return false // it moved, and still does not agree
		}
		fixed[last] = true
	}
	return false
}

// pass bans every version of v that the packages asking for v allow, and
// those newer than the newest whose requirement on key agrees with asks,
// so that the packages asking for v have to move to where it does.
func (s *solver) pass(w *walk, v *vertex, key string, asks []ask, env environment) bool {
	name := normalize(v.name)
	if v.member != nil || v.pick == nil || s.stuck[name] || s.firm[name] || s.attempt != nil && slices.Contains(s.attempt.chain, name) || slices.ContainsFunc(w.asks[name], func(a ask) bool { return a.from == nil }) {
		return false
	}
	page := s.pages[name].page
	if page == nil {
		return false
	}
	if s.attempt == nil {
		before := map[string]map[string]bool{}
		for name, versions := range s.banned {
			before[name] = maps.Clone(versions)
		}
		s.attempt = &attempt{of: name, chain: []string{key}, banned: before}
	}
	s.attempt.chain = append(s.attempt.chain, name)
	if s.banned[name] == nil {
		s.banned[name] = map[string]bool{}
	}
	all := s.candidates(s.on(page, env.python), name, nil)
	good := s.agreeing(w, v, key, all, asks, env)
	specs := s.specsOn(name, w.asks[name])
	for _, o := range page.versions {
		if good < 0 || CompareVersions(o, all[good]) > 0 || s.allows(specs, o) {
			s.banned[name][o.String()] = true
		}
	}
	s.banned[name][v.version] = true
	return true
}

// candidates are the versions of page that specs allow and that name may
// still have, newest first.
func (s *solver) candidates(page *projectPage, name string, specs []string) []Version {
	pre := s.takesPre(name, specs)
	var out []Version
	for _, v := range page.versions {
		if !s.allows(specs, v) || v.IsPrerelease() && !pre {
			continue
		}
		if _, yanked := page.yanked[v.String()]; !yanked && !s.banned[name][v.String()] {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b Version) int { return CompareVersions(b, a) })
	return out
}

// retreat bans the versions of v newer than the newest one whose
// requirement on key agrees with asks. It reports whether there is such a
// version.
func (s *solver) retreat(w *walk, v *vertex, key string, asks []ask, env environment) bool {
	name := normalize(v.name)
	if v.member != nil || s.stuck[name] || len(s.banned[name]) > estimateTries || v.locked >= 0 && s.tree.pkgs[v.locked].elsewhere != "" {
		return false
	}
	indexes := s.a.indexesFor(s.project, v.name)
	found := s.a.lookup(s.ctx, name, indexes, s.rules.merge)
	if found.err != nil {
		return false
	}
	page := s.on(limited(found.page, name, s.rules), env.python)
	older := s.candidates(page, name, s.specsOn(name, s.applying(env, w.asks[name])))
	older = slices.DeleteFunc(older, func(o Version) bool { return o.String() == v.version })
	good := s.agreeing(w, v, key, older, asks, env)
	if good < 0 {
		return false
	}
	if s.banned[name] == nil {
		s.banned[name] = map[string]bool{}
	}
	s.banned[name][v.version] = true
	for _, o := range older[:good] {
		s.banned[name][o.String()] = true
	}
	return true
}

// agreeing is where the newest of versions, newest first, of v is whose
// requirement on key agrees with asks, or -1. Requirements loosen or
// tighten over time, so it looks further and further back, then between.
func (s *solver) agreeing(w *walk, v *vertex, key string, versions []Version, asks []ask, env environment) int {
	indexes := s.a.indexesFor(s.project, v.name)
	on := s.on(s.pages[key].page, env.python)
	agrees := func(i int) bool {
		requires, err := s.reader.read(s.ctx, s.project, v.name, versions[i].raw, indexes)
		if err != nil {
			return false
		}
		var with []ask
		for extra := range v.done {
			for _, d := range s.demandsFor(requires, extra) {
				if normalize(d.name) == key {
					with = append(with, ask{v, extra, d, s.placesOf(d.marker) & w.reach[part{v, extra}]})
				}
			}
		}
		if with = s.applying(env, with); len(with) == 0 {
			return true // it does not ask for key
		}
		_, ok := s.newest(key, on, s.specsOn(key, append(with, asks...)), s.banned[key])
		return ok
	}
	last, good := -1, -1
	for i := 0; last < len(versions)-1; i = min(2*i+1, len(versions)-1) {
		if agrees(i) {
			good = i
			break
		}
		last = i
	}
	if good < 0 {
		return -1
	}
	for good-last > 1 {
		if mid := (last + good) / 2; agrees(mid) {
			good = mid
		} else {
			last = mid
		}
	}
	return good
}
