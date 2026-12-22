package npm

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// estimateGraph resolves project's graph from its package.json, for a
// project without a lockfile or with one its package.json has outgrown:
// what an install would lock, in outline, without running one. A package
// the lockfile has keeps its version and its dependencies wherever the
// declarations still allow it, so only what changed is looked up; for
// the rest, each range gets the version the project's package manager
// picks (resolver.version).
//
// The projects of a workspace share one lockfile, so with one they are
// all resolved together. Without one only the project and what it links
// to are, which spares looking up the packages of all the others.
//
// It writes no lockfile and refuses nothing, unlike the lockfile writers
// (WriteLock): a dependency from git, a tarball, or a registry that does
// not answer stays in the graph without a version. What it leaves out is
// where npm nests the copies of a package, and pnpm's hooks, so the graph
// is Approximate.
func (a *Adapter) estimateGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	lockDir := filepath.Dir(project.Manifest)
	if project.Lockfile != "" {
		lockDir = filepath.Dir(project.Lockfile)
	} else if project.WorkspaceRoot != "" {
		lockDir = filepath.Dir(project.WorkspaceRoot)
	}
	tool := a.client.projectFlavor(project)
	ctx, cancel := context.WithCancel(ctx)
	r := &resolver{
		a: a, ctx: ctx, cfg: a.client.projectConfig(project), tool: tool, lockDir: lockDir,
		lookups: &lookups{docs: map[string]*docLookup{}, warmed: map[string]bool{}, sem: make(chan struct{}, 32)},
		also:    map[string][]string{}, members: map[string]*member{},
	}
	// The lookups started ahead of the walk end with it.
	defer r.warm.Wait()
	defer cancel()

	all := a.membersOf(lockDir)
	r.single = project.WorkspaceRoot == "" && len(all) <= 1
	self := &member{project: project}
	projects := []*member{self}
	for _, m := range all {
		if m.project.Manifest == project.Manifest {
			self.version, self.optionalPeers = m.version, m.optionalPeers
			r.members[project.Name] = self
			continue
		}
		r.members[m.project.Name] = &m
		if project.Lockfile != "" && m.project.Lockfile == project.Lockfile {
			projects = append(projects, &m)
		}
	}
	// The workspace's root is installed first.
	slices.SortStableFunc(projects, func(a, b *member) int {
		return strings.Compare(filepath.Dir(a.project.Manifest), filepath.Dir(b.project.Manifest))
	})
	r.rules = a.projectRules(project, lockDir, nil)
	r.locked = readLocked(project, projects, tool, false)
	if was := r.locked.overrides; was != nil {
		r.rules = a.projectRules(project, lockDir, was)
		r.locked.loosen(r.rules)
	}
	root, err := r.settle(self, projects)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	g := newTree(r, root)
	if len(r.locked.nodes) > 0 {
		if before, was, ok := r.before(self, projects); ok {
			own, all := r.lockedTrees(project)
			g = g.over(newTree(before, was), own, all)
		}
	}
	return g.graph(), nil
}

// installsPeers reports whether tool installs a package's peers itself.
func installsPeers(tool string) bool { return tool != flavorYarn && tool != flavorYarnBerry }

// lockedTree is what a lockfile resolved: its packages and what each
// asks for, and for yarn its entries by name@range instead.
type lockedTree struct {
	nodes  []ecosystem.GraphNode
	local  map[string]bool // as graphBuilder's
	needs  map[int][]need
	byName map[string][]int
	// direct are each project's own dependencies, by its manifest.
	direct  map[string]map[string]need
	hoisted func(name string) int
	entries map[string]*yarnEntry
	// denoRanges is deno's lockfile, with the version of each range.
	denoRanges *denoLock
	// overrides are those the lockfile was written with, where it records
	// them, and loose the packages that lost theirs.
	overrides map[string]string
	loose     map[string]bool
	// dropped are the nodes that keep no version: deno resolves a package
	// again once a range that had its version is gone.
	dropped map[int]bool
}

// readLocked reads the lockfile of project, which projects share, as far
// as it goes: empty without one, or when it cannot be read.
//
// asWritten leaves it as it is; else deno's versions that nothing asks
// for any more are dropped.
func readLocked(project ecosystem.Project, projects []*member, tool string, asWritten bool) *lockedTree {
	t := &lockedTree{byName: map[string][]int{}, direct: map[string]map[string]need{}, hoisted: func(string) int { return -1 }, dropped: map[int]bool{}}
	if project.Lockfile == "" {
		return t
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return t
	}
	switch tool {
	case flavorYarn:
		t.entries = parseYarnClassicEntries(data)
		return t
	case flavorYarnBerry:
		t.entries = parseBerryEntries(data)
		return t
	}
	l, err := openLockGraph(data, project)
	if err != nil {
		return t
	}
	l.needs = map[int][]need{}
	for _, p := range projects {
		direct, err := l.roots(p.project)
		if err != nil {
			continue // the lockfile does not list it yet
		}
		mine := map[string]need{}
		for _, n := range l.walk(direct) {
			if _, twice := mine[n.name]; !twice {
				mine[n.name] = n
			}
		}
		t.direct[p.project.Manifest] = mine
	}
	t.nodes, t.needs, t.local = l.graph.Nodes, l.needs, l.local
	switch tool {
	case flavorPnpm:
		t.overrides = parsePnpmLock(data).overrides()
	case flavorBun:
		if b, err := parseBunLock(data); err == nil {
			t.overrides = b.overrides
		}
	}
	if l.hoisted != nil {
		t.hoisted = func(name string) int {
			if i, ok := l.seen[l.hoisted(name)]; ok {
				return i
			}
			return -1
		}
	}
	if tool == flavorDeno {
		if d, err := parseDenoLock(data); err == nil {
			t.denoRanges = d
			if !asWritten {
				t.unlock(projects)
			}
		}
	}
	for i, n := range t.nodes {
		if !t.dropped[i] {
			t.byName[n.Name] = append(t.byName[n.Name], i)
		}
	}
	return t
}

// loosen notes the packages an override no longer holds: what the
// lockfile has for them is what the override gave.
func (t *lockedTree) loosen(rules []depRule) {
	t.loose = map[string]bool{}
	for key := range t.overrides {
		if !slices.ContainsFunc(rules, func(r depRule) bool { return r.key == key }) {
			for _, r := range appendRule(nil, flavorPnpm, key, "*") {
				t.loose[r.name] = true
			}
		}
	}
}

// unlock drops the versions of the ranges projects no longer declare.
func (t *lockedTree) unlock(projects []*member) {
	gone := map[string]bool{}
	for _, p := range projects {
		for _, was := range t.denoRanges.removed(p.project, projectDir(p.project)) {
			gone[was] = true
		}
	}
	for _, p := range projects {
		dir := projectDir(p.project)
		removed := t.denoRanges.removed(p.project, dir)
		for _, was := range t.denoRanges.workspaces[dir] {
			if !slices.Contains(removed, was) {
				delete(gone, was)
			}
		}
	}
	for was := range gone {
		name, _ := splitDescriptor(strings.TrimPrefix(was, "npm:"))
		for i, n := range t.nodes {
			if n.Name == name && n.Version == denoBase(t.denoRanges.specifiers[was]) {
				t.dropped[i] = true
			}
		}
	}
}

// isDirect reports whether a project had node i of its own.
func (t *lockedTree) isDirect(i int) bool {
	for _, own := range t.direct {
		for _, n := range own {
			if n.to == i {
				return true
			}
		}
	}
	return false
}

func (t *lockedTree) at(name, version string) int {
	for _, i := range t.byName[name] {
		if t.nodes[i].Version == version {
			return i
		}
	}
	return -1
}

// resolved is one package of the estimate, or a project of the workspace.
type resolved struct {
	name, version string
	pkg           string // the registry's name, which an alias differs from
	source        string
	project       *member   // nil for a package
	via           *resolved // the first dependent
	direct        bool      // of any project
	// locked is the node of the lockfile's graph it is, or -1, and entry
	// its entry in yarn's.
	locked int
	entry  *yarnEntry
	deps   []resolvedDep
}

type resolvedDep struct {
	to      *resolved
	spec    string
	unknown bool
}

type docLookup struct {
	once sync.Once
	doc  *packument
	pick *arbor.Packument
	err  error
}

type resolver struct {
	a       *Adapter
	ctx     context.Context
	cfg     *registryConfig
	tool    string
	lockDir string
	rules   []depRule
	single  bool // the project has no workspaces
	past    bool // resolves what the lockfile says was declared (before)
	members map[string]*member
	locked  *lockedTree
	// also are ranges a direct dependency has to meet too: those of peers
	// that need it.
	also map[string][]string
	// under are the parents of npm's nested overrides each package is
	// below, by name@version, as the last walk had it.
	under map[string]map[string]bool

	nodes  map[string]*resolved // by name@version
	order  []*resolved
	byName map[string][]*resolved
	// top is the copy of each name npm hoists, the first one met.
	top map[string]*resolved
	// failed are the packages guget could not look up.
	failed map[string]error
	// again says the walk has to start over, with more in also.
	again bool

	*lookups
}

// lookups are the package documents an estimate asks for.
type lookups struct {
	mu     sync.Mutex
	docs   map[string]*docLookup
	warmed map[string]bool
	warm   sync.WaitGroup
	sem    chan struct{}
}

// want is one dependency to resolve for its dependent.
type want struct {
	from           *resolved
	name, spec     string
	source         string // the registry a declaration names, or ""
	peer, optional bool
	unknown        bool // the lockfile has no range: spec is the version it has
	locked         int  // the node the lockfile gave it, or -1
}

// settle resolves projects and returns self's node.
func (r *resolver) settle(self *member, projects []*member) (*resolved, error) {
	var node *resolved
	for range 8 {
		r.again = false
		roots, err := r.walk(self, projects)
		if err != nil {
			return nil, err
		}
		node = roots[slices.Index(projects, self)]
		if r.tool == flavorDeno && (r.locked.denoRanges == nil || r.locked.denoRanges.version != "4") {
			r.dedupe(roots)
		}
		if r.tool == flavorBun {
			r.takeHoisted(roots)
		}
		if r.tool == flavorNPM && r.spreadRules() {
			r.again = true
		}
		if !r.again {
			break
		}
	}

	return node, nil
}

// walk resolves projects and everything they reach, and returns their
// nodes. It fails when no dependency of self could be looked up.
func (r *resolver) walk(self *member, projects []*member) ([]*resolved, error) {
	r.failed = map[string]error{}
	r.nodes, r.byName, r.top, r.order = map[string]*resolved{}, map[string][]*resolved{}, map[string]*resolved{}, nil
	var roots []*resolved
	var queue, peers, optionalPeers []want
	for _, p := range projects {
		n := &resolved{name: p.project.Name, version: p.version, project: p, locked: -1}
		r.nodes[p.project.Manifest] = n
		roots = append(roots, n)
		for _, w := range r.declared(n) {
			if w.peer && w.optional {
				optionalPeers = append(optionalPeers, w)
			} else {
				queue = append(queue, w)
			}
		}
	}
	for _, w := range queue {
		r.ahead(w)
	}
	asked, failed := 0, 0
	var firstErr error
	for len(queue) > 0 || len(peers) > 0 {
		if len(queue) == 0 {
			// Peers come after every plain dependency, so that a package
			// the project has serves one.
			queue, peers = peers, nil
		}
		var w want
		w, queue = r.next(queue)
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		n, fresh, err := r.resolve(w)
		if w.from.project == self {
			asked++
			if err != nil {
				failed++
				firstErr = cmp.Or(firstErr, err)
			}
		}
		if n == nil {
			continue // an optional dependency nothing publishes
		}
		n.direct = n.direct || w.from.project != nil
		w.from.deps = append(w.from.deps, resolvedDep{n, w.spec, w.unknown})
		if !fresh {
			continue
		}
		n.via = w.from
		for _, d := range r.dependencies(n) {
			switch {
			case d.peer && d.optional:
				optionalPeers = append(optionalPeers, d)
			case d.peer:
				peers = append(peers, d)
			default:
				queue = append(queue, d)
			}
		}
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	if failed > 0 && failed == asked {
		return nil, firstErr
	}
	// An optional peer is an edge only where something else installs it.
	for _, w := range optionalPeers {
		if n := r.present(w); n != nil && n != w.from {
			w.from.deps = append(w.from.deps, resolvedDep{n, w.spec, false})
		}
	}
	return roots, nil
}

// dedupe moves every requirement to the newest version in the graph that
// it allows, as deno does after an install, and drops what nothing
// requires any more.
func (r *resolver) dedupe(roots []*resolved) {
	for range 8 {
		changed := false
		versions := map[string][]*resolved{}
		for _, n := range r.order {
			versions[n.name] = append(versions[n.name], n)
		}
		for _, n := range slices.Concat(roots, r.order) {
			for i := range n.deps {
				d := &n.deps[i]
				if len(versions[d.to.name]) < 2 {
					continue
				}
				if d.unknown {
					d.spec, d.unknown = cmp.Or(r.declaredRange(n, d.to), d.spec), false
				}
				s, ok := parseYarnSpec(d.to.name, d.spec)
				if !ok {
					continue
				}
				for _, v := range versions[d.to.name] {
					if v != d.to && newerVersion(v.version, d.to.version) && satisfiesRange(s.rng, v.version) {
						d.to, changed = v, true
					}
				}
			}
		}
		if !changed {
			return
		}
		reached := map[*resolved]bool{}
		for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
			for _, d := range queue[0].deps {
				if !reached[d.to] {
					reached[d.to] = true
					queue = append(queue, d.to)
				}
			}
		}
		r.order = slices.DeleteFunc(r.order, func(n *resolved) bool { return !reached[n] })
	}
}

// next takes the next dependency to resolve off queue. npm goes through
// node_modules, the top folder first and each by name, so a package it
// hoisted late can come before one it met early.
func (r *resolver) next(queue []want) (want, []want) {
	at := 0
	if r.tool == flavorNPM {
		for i := 1; i < len(queue); i++ {
			if r.placed(queue[i].from, queue[at].from) < 0 {
				at = i
			}
		}
	}
	w := queue[at]
	if at == 0 {
		return w, queue[1:]
	}
	return w, slices.Delete(queue, at, at+1)
}

// placed orders packages as npm's node_modules has them.
func (r *resolver) placed(a, b *resolved) int {
	depth := func(n *resolved) int {
		if n.project != nil {
			return 0
		}
		if r.top[n.name] == n {
			return 1
		}
		return 2
	}
	return cmp.Or(depth(a)-depth(b), map[bool]int{false: strings.Compare(a.name, b.name)}[a.project != nil])
}

// nearby is a version that fits among the dependencies of w's dependents,
// from the closest up.
func (r *resolver) nearby(w want, name string, fits func(string) bool) *resolved {
	for n := w.from; n != nil; n = n.via {
		for _, d := range n.deps {
			if d.to.name == name && fits(d.to.version) {
				return d.to
			}
		}
	}
	return nil
}

// takeHoisted moves every requirement to the hoisted copy of its package
// where that fits, as bun does when it lays out node_modules.
func (r *resolver) takeHoisted(roots []*resolved) {
	for _, n := range slices.Concat(roots, r.order) {
		for i := range n.deps {
			d := &n.deps[i]
			top := r.top[d.to.name]
			if top == nil || top == d.to || d.to.project != nil {
				continue
			}
			if s, ok := parseYarnSpec(d.to.name, d.spec); ok && satisfiesRange(s.rng, top.version) {
				d.to = top
			}
		}
	}
}

// spreadRules notes which packages are below the parents npm's nested
// overrides name, at any depth, and reports whether that changed: the
// walk before did not know.
func (r *resolver) spreadRules() bool {
	was := r.under
	// Lookups ahead of the walk (ahead) may still read the last one.
	under := underRules(r.rules, r.order, func(n *resolved) (string, string, []*resolved) {
		kids := make([]*resolved, len(n.deps))
		for i, d := range n.deps {
			kids[i] = d.to
		}
		return n.name, n.version, kids
	})
	r.mu.Lock()
	r.under = under
	r.mu.Unlock()
	return !maps.EqualFunc(was, under, maps.Equal[map[string]bool])
}

// declaredRange is the range n's own manifest has for the package to, or
// "" when no registry says.
func (r *resolver) declaredRange(n, to *resolved) string {
	registry := cmp.Or(n.source, r.cfg.registryFor(n.name))
	doc := r.doc(n.name, registry)
	if doc.err != nil {
		return ""
	}
	for _, w := range r.requires(n, doc.doc.Versions[n.version]) {
		if s, ok := parseYarnSpec(w.name, w.spec); ok && s.name == to.name && satisfiesRange(s.rng, to.version) {
			return s.rng
		}
	}
	return ""
}

// declared are the dependencies of the project n, each name once: an
// install's section before a peer range, which only says what a consumer
// brings.
func (r *resolver) declared(n *resolved) []want {
	var out []want
	at := map[string]int{}
	project := n.project.project
	if r.tool == flavorYarn && !r.single && n.project.version == "" && filepath.Dir(project.Manifest) != r.lockDir {
		return nil // yarn 1 passes over a workspace without a version
	}
	was, listed := r.locked.direct[project.Manifest]
	if r.past {
		// In the order of the declarations now, so that only what changed
		// can make a difference.
		names := slices.Sorted(maps.Keys(was))
		slices.SortStableFunc(names, func(a, b string) int {
			at := func(name string) int {
				i := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
				return cmp.Or(max(i, 0), map[bool]int{true: len(project.Dependencies)}[i < 0])
			}
			return at(a) - at(b)
		})
		for _, name := range names {
			if w, ok := r.asked(n, was[name]); ok {
				out = append(out, w)
			}
		}
		return out
	}
	for _, d := range project.Dependencies {
		peer := d.Role == ecosystem.RolePeer
		if peer && !installsPeers(r.tool) || peer && r.cfg.peers.legacy {
			continue
		}
		w := want{from: n, name: d.Name, spec: cmp.Or(d.EffectiveSpec, d.Spec), source: d.Source, optional: d.Role == ecosystem.RoleOptional || peer && n.project.optionalPeers[d.Name], peer: peer, locked: -1}
		if was, ok := was[d.Name]; ok {
			w.locked = was.to
			if was.spec != "" && (sameSpec(was.spec, d.Spec) || sameSpec(was.spec, d.EffectiveSpec)) && was.to >= 0 && !r.locked.dropped[was.to] &&
				(d.Via != ecosystem.ViaCatalog || satisfiesRange(d.EffectiveSpec, r.locked.nodes[was.to].Version)) {
				w, _ = r.asked(n, was)
			}
		} else if peer && listed && r.tool == flavorPnpm {
			continue // pnpm's lockfile leaves out the peers it did not install
		}
		if i, ok := at[d.Name]; ok {
			if out[i].peer || w.optional && !w.peer {
				out[i] = w
			}
			continue
		}
		at[d.Name] = len(out)
		out = append(out, w)
	}
	if r.tool == flavorDeno {
		// deno settles exact versions first, and ranges take them; a range
		// that lost its version comes after the new ones.
		order := func(w want) int {
			if s, ok := parseYarnSpec(w.name, w.spec); ok {
				if _, err := npmsemver.Parse(s.rng); err == nil {
					return 0
				}
			}
			if l := r.locked.denoRanges; l != nil && l.locked(w.name, w.spec) != "" {
				return 2
			}
			return 1
		}
		slices.SortStableFunc(out, func(a, b want) int { return order(a) - order(b) })
	}
	return out
}

// resolve finds or adds the package w asks for. fresh says it is new, so
// its own dependencies are still to resolve. Without a version for it,
// the package is a node without one, or nil when w is optional.
func (r *resolver) resolve(w want) (n *resolved, fresh bool, err error) {
	if m := r.sibling(w); m != nil {
		if n, ok := r.nodes[m.project.Manifest]; ok {
			return n, false, nil
		}
		n = &resolved{name: m.project.Name, version: m.version, project: m, locked: -1}
		r.nodes[m.project.Manifest] = n
		return n, true, nil
	}
	w.spec = r.ruled(w)
	if w.spec == dropped {
		return nil, false, nil
	}
	if e := r.locked.entries[yarnDescriptor(r.locked.entries, w.name, w.spec)]; e != nil {
		source := ""
		if s, ok := parseYarnSpec(w.name, w.spec); ok {
			source = r.cfg.registryFor(s.name)
		}
		n, fresh = r.add(e.name, e.version, source, -1)
		n.entry = e
		return n, fresh, nil
	}
	s, ok := parseYarnSpec(w.name, cmp.Or(w.spec, "*"))
	if !ok {
		// Not from a registry: a folder as its package.json has it, or as
		// the lockfile has it, or without a version.
		if n, fresh, ok := r.folder(w); ok {
			return n, fresh, nil
		}
		if w.locked >= 0 {
			was := r.locked.nodes[w.locked]
			n, fresh = r.add(was.Name, was.Version, "", w.locked)
			return n, fresh, nil
		}
		n, _ = r.add(w.name, "", "", -1)
		scheme, _, _ := strings.Cut(w.spec, ":")
		r.failed[w.name] = fmt.Errorf("%s dependency not read", scheme)
		return n, false, nil
	}
	registry := w.source
	if registry == "" || s.alias {
		registry = r.cfg.registryFor(s.name)
	}
	version, locked, err := r.version(w, s, registry)
	if err != nil {
		if w.optional || r.ctx.Err() != nil {
			return nil, false, err
		}
		r.failed[s.name] = err
		n, fresh = r.add(s.name, "", registry, -1)
		return n, false, err
	}
	name := s.name
	if r.tool == flavorYarn {
		name = w.name // yarn 1 locks an alias under its own name
	}
	n, fresh = r.add(name, version, registry, locked)
	n.pkg = s.name
	return n, fresh, nil
}

// folder is the package at the folder w links to, if any. npm lists it
// under the dependent's name for it.
func (r *resolver) folder(w want) (n *resolved, fresh, ok bool) {
	scheme, dir, _ := strings.Cut(w.spec, ":")
	if scheme != "link" && scheme != "file" || w.from.project == nil {
		return nil, false, false
	}
	manifest := filepath.Join(filepath.Dir(w.from.project.project.Manifest), filepath.FromSlash(dir), "package.json")
	m := &member{}
	for _, known := range r.members {
		if known.project.Manifest == manifest {
			m = known
		}
	}
	name := w.name
	if m.project.Manifest == "" {
		read, err := readManifest(manifest)
		if err != nil {
			return nil, false, false
		}
		m.version = read.Version
	} else if r.tool != flavorNPM {
		name = m.project.Name
	}
	key := manifest
	if name != m.project.Name {
		key += "\x00" + name
	}
	if n, ok := r.nodes[key]; ok {
		return n, false, true
	}
	n = &resolved{name: name, version: m.version, project: m, locked: -1}
	r.nodes[key] = n
	return n, true, true
}

// ruled is the spec w's dependency resolves by: its own, or what the
// workspace's overrides make of it. npm refuses to override a dependency
// of the workspace's root, and yarn 1 leaves those of a project without
// workspaces alone.
func (r *resolver) ruled(w want) string {
	// A patched package is its own entry in yarn's lockfile; one that is not
	// there yet resolves by the range it patches.
	patched := func(spec string) string {
		inner, ok := berryPatchSource(spec)
		if !ok || yarnDescriptor(r.locked.entries, w.name, spec) != "" {
			return spec
		}
		_, rng := splitDescriptor(inner)
		return strings.TrimPrefix(rng, "npm:")
	}
	spec := patched(w.spec)
	if p := w.from.project; p != nil {
		if r.tool == flavorNPM && filepath.Dir(p.project.Manifest) == r.lockDir || r.tool == flavorYarn && r.single {
			return spec
		}
	}
	r.mu.Lock()
	under := r.under[w.from.name+"@"+w.from.version]
	r.mu.Unlock()
	if to, ok := ruleFor(r.rules, w.from.name, w.from.version, w.name, spec, under); ok {
		return patched(to)
	}
	return spec
}

// version is the version w's range gets, and the locked node it is, or
// -1. Each package manager keeps what the lockfile resolved while the
// range allows it, and beyond that:
//   - npm takes the hoisted copy when it fits;
//   - pnpm prefers a version the lockfile or a project itself has;
//   - bun takes any fitting version already in the tree, unless the
//     registry has a newer major;
//   - deno takes any fitting version already in the tree;
//   - yarn resolves every range it has not locked on its own.
//
// Otherwise it is the registry's: the latest dist-tag when it fits, else
// the newest version that does.
func (r *resolver) version(w want, s yarnSpec, registry string) (string, int, error) {
	var also []string
	if w.from.project != nil {
		also = r.also[s.name]
	}
	fits := func(v string) bool {
		return v != "" && satisfiesRange(s.rng, v) && !slices.ContainsFunc(also, func(rng string) bool { return !satisfiesRange(rng, v) })
	}
	top := r.top[s.name]
	if r.tool == flavorNPM && top != nil && fits(top.version) {
		return top.version, top.locked, nil
	}
	if w.peer {
		// A package the tree has serves a peer.
		if n := r.present(want{from: w.from, name: s.name, spec: s.rng, optional: w.optional}); n != nil {
			if r.tool == flavorNPM && n.direct && !fits(n.version) {
				r.meetBoth(s.name, s.rng, registry)
			}
			return n.version, n.locked, nil
		}
	}
	if w.unknown && r.tool == flavorPnpm && w.locked >= 0 {
		// pnpm's lockfile has the version, not the range. Only when a
		// project moved the package, or its override changed, may another
		// version take its place.
		was := r.locked.nodes[w.locked]
		moved := top != nil && top.direct && newerVersion(top.version, was.Version)
		if loose := r.locked.loose[s.name]; moved || loose {
			if rng := r.declaredRange(w.from, &resolved{name: was.Name, version: was.Version}); rng != "" {
				if loose || satisfiesRange(rng, top.version) {
					w.spec, w.unknown, w.locked = rng, false, -1
					s.rng = rng
				}
			}
		}
	}
	if i := w.locked; i >= 0 && !r.locked.loose[s.name] && !r.locked.dropped[i] && r.locked.nodes[i].Name == s.name && (w.unknown && w.spec == r.locked.nodes[i].Version || fits(r.locked.nodes[i].Version)) {
		return r.locked.nodes[i].Version, i, nil
	}
	best, at := "", -1
	better := func(v string, i int) {
		if fits(v) && (best == "" || newerVersion(v, best)) {
			best, at = v, i
		}
	}
	switch r.tool {
	case flavorNPM:
		if n := r.nearby(w, s.name, fits); n != nil {
			return n.version, n.locked, nil
		}
		if i := r.locked.hoisted(s.name); i >= 0 && top == nil {
			better(r.locked.nodes[i].Version, i)
		}
	case flavorPnpm, flavorBun, flavorDeno:
		if r.locked.loose[s.name] {
			break
		}
		for _, i := range r.locked.byName[s.name] {
			better(r.locked.nodes[i].Version, i)
		}
	}
	if r.tool == flavorPnpm {
		if top != nil && top.direct {
			better(top.version, top.locked)
		}
		if n := r.nearby(w, s.name, fits); n != nil {
			better(n.version, n.locked)
		}
	}
	if r.tool == flavorDeno {
		for _, n := range r.byName[s.name] {
			better(n.version, n.locked)
		}
	}
	if best != "" {
		return best, at, nil
	}
	doc := r.doc(s.name, registry)
	if doc.err != nil {
		return "", -1, doc.err
	}
	picked, ok := r.pick(doc.pick, s.rng)
	if ok && !fits(picked) && len(also) > 0 {
		for _, v := range doc.pick.Versions {
			if !v.Hidden {
				better(v.Version, -1)
			}
		}
		picked = cmp.Or(best, picked)
		best, at = "", -1
	}
	if !ok {
		return "", -1, fmt.Errorf("no version of %s matches %q", s.name, s.rng)
	}
	if r.tool == flavorBun {
		for _, n := range r.byName[s.name] {
			if major(n.version) >= major(picked) {
				better(n.version, n.locked)
			}
		}
		if best != "" {
			return best, at, nil
		}
	}
	return picked, r.locked.at(s.name, picked), nil
}

// meetBoth has the next walk give the projects' own name a version that
// a peer's rng allows too, when there is one: npm moves a dependency
// within its range for that.
func (r *resolver) meetBoth(name, rng, registry string) {
	doc := r.doc(name, registry)
	if doc.err != nil || slices.Contains(r.also[name], rng) {
		return
	}
	ranges := append(slices.Clone(r.also[name]), rng)
	for _, root := range r.nodes {
		if root.project == nil {
			continue
		}
		for _, d := range root.deps {
			if d.to.name == name {
				if s, ok := parseYarnSpec(name, d.spec); ok {
					ranges = append(ranges, s.rng)
				}
			}
		}
	}
	for _, v := range doc.pick.Versions {
		if !v.Hidden && !slices.ContainsFunc(ranges, func(rng string) bool { return !satisfiesRange(rng, v.Version) }) {
			r.also[name], r.again = append(r.also[name], rng), true
			return
		}
	}
}

func (r *resolver) pick(doc *arbor.Packument, rng string) (string, bool) {
	switch r.tool {
	case flavorYarn, flavorDeno:
		return yarnPick(doc, rng)
	case flavorYarnBerry:
		return berryPick(doc, rng)
	}
	return arbor.PickVersion(doc, rng)
}

// present is a package of the tree that serves peer w: one its range
// allows, a project's own first, else the project's own as it is. npm
// gives a package that no project names a copy of its own instead.
func (r *resolver) present(w want) *resolved {
	top := r.top[w.name]
	if r.tool == flavorBun && top != nil && top.direct && w.from.direct {
		return top
	}
	if top != nil && (satisfiesRange(w.spec, top.version) || top.direct && r.tool != flavorNPM && r.tool != flavorBun) {
		return top
	}
	for _, n := range r.byName[w.name] {
		if satisfiesRange(w.spec, n.version) {
			return n
		}
	}
	if top != nil && (top.direct && (r.tool == flavorBun || w.from.direct || w.optional) || r.tool == flavorBun && w.from.project != nil) {
		return top
	}
	return nil
}

func (r *resolver) add(name, version, source string, locked int) (*resolved, bool) {
	key := name + "@" + version
	if n, ok := r.nodes[key]; ok {
		return n, false
	}
	n := &resolved{name: name, version: version, source: source, locked: locked}
	r.nodes[key] = n
	r.order = append(r.order, n)
	r.byName[name] = append(r.byName[name], n)
	if r.top[name] == nil {
		r.top[name] = n
	}
	return n, true
}

// sibling is the project of the workspace w links to, or nil.
func (r *resolver) sibling(w want) *member {
	m := r.members[w.name]
	if m == nil || strings.HasPrefix(w.spec, "workspace:") {
		return m
	}
	s, registry := parseYarnSpec(w.name, cmp.Or(w.spec, "*"))
	if registry && (s.alias || m.version != "" && !satisfiesRange(s.rng, m.version)) {
		return nil
	}
	return m
}

// dependencies are what n requires: a project's declarations, what the
// lockfile records for a package it has, or what the registry says.
func (r *resolver) dependencies(n *resolved) []want {
	if n.project != nil {
		return r.declared(n)
	}
	var out []want
	if e := n.entry; e != nil {
		for _, name := range sortedKeys(e.deps) {
			spec := e.deps[name]
			if r.tool == flavorYarnBerry {
				spec = berrySpec(spec)
			}
			out = append(out, want{from: n, name: name, spec: spec, optional: e.optional[name], locked: -1})
		}
		return out
	}
	if n.locked >= 0 {
		for _, d := range r.locked.needs[n.locked] {
			if w, ok := r.asked(n, d); ok {
				out = append(out, w)
			}
		}
		return out
	}
	if n.version == "" {
		return nil
	}
	doc := r.doc(cmp.Or(n.pkg, n.name), n.source)
	if doc.err != nil {
		r.failed[n.name] = doc.err
		return nil
	}
	out = r.requires(n, doc.doc.Versions[n.version])
	for _, w := range out {
		if !(w.peer && w.optional) {
			r.ahead(w)
		}
	}
	return out
}

// asked is what n asks for by d, a dependency the lockfile has of it. ok
// is false for one that is not resolved.
func (r *resolver) asked(n *resolved, d need) (w want, ok bool) {
	if d.peer && r.cfg.peers.legacy {
		return w, false
	}
	w = want{from: n, name: d.name, spec: d.spec, peer: d.peer, optional: d.optional, locked: d.to}
	if r.tool == flavorBun && d.peer && d.optional && d.to >= 0 && !r.locked.isDirect(d.to) {
		// bun keeps the package it once found for an optional peer, in
		// range or not.
		w.spec, w.optional, w.unknown = r.locked.nodes[d.to].Version, false, true
	}
	if d.to < 0 && !d.peer && d.optional {
		return w, false // the lockfile leaves it out
	}
	if d.spec == "" && d.to >= 0 {
		w.spec, w.unknown = r.locked.nodes[d.to].Version, true
		if name := r.locked.nodes[d.to].Name; name != d.name {
			w.spec = "npm:" + name + "@" + w.spec
		}
	}
	return w, true
}

// requires are the dependencies of a version's manifest, by name.
func (r *resolver) requires(from *resolved, m packumentVersion) []want {
	var out []want
	optional := m.OptionalDependencies.strings()
	for name, spec := range m.Dependencies.strings() {
		if _, twice := optional[name]; !twice {
			out = append(out, want{from: from, name: name, spec: spec, locked: -1})
		}
	}
	for name, spec := range optional {
		out = append(out, want{from: from, name: name, spec: spec, optional: true, locked: -1})
	}
	if installsPeers(r.tool) && !r.cfg.peers.legacy {
		deps := m.Dependencies.strings()
		for name, spec := range m.PeerDependencies.strings() {
			if _, own := deps[name]; !own {
				out = append(out, want{from: from, name: name, spec: spec, peer: true, optional: m.PeerDependenciesMeta[name].Optional, locked: -1})
			}
		}
		if r.tool == flavorPnpm {
			// pnpm takes a name only the metadata lists for a peer too.
			for name, meta := range m.PeerDependenciesMeta {
				if _, listed := m.PeerDependencies.strings()[name]; !listed && deps[name] == "" && meta.Optional {
					out = append(out, want{from: from, name: name, spec: "*", peer: true, optional: true, locked: -1})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b want) int { return strings.Compare(a.name, b.name) })
	return out
}

// doc is name's package document, asked for once.
func (r *resolver) doc(name, registry string) *docLookup {
	key := registry + "\x00" + name
	r.mu.Lock()
	l := r.docs[key]
	if l == nil {
		l = &docLookup{}
		r.docs[key] = l
	}
	r.mu.Unlock()
	l.once.Do(func() {
		if l.err = validatePackageName(name); l.err != nil {
			return
		}
		gated := r.cfg.gate.active() && !r.cfg.gate.exempt(name, "")
		if l.doc, l.err = r.a.client.packument(r.ctx, r.cfg, registry, name, gated); l.err != nil {
			l.err = fmt.Errorf("%s: %w", name, l.err)
			return
		}
		var gate *releaseGate
		if gated {
			gate = &r.cfg.gate
		}
		l.pick = pickable(l.doc, name, gate)
	})
	return l
}

// pickable is doc's versions as the pickers read them.
func pickable(doc *packument, name string, gate *releaseGate) *arbor.Packument {
	allowed := gateFilter(doc, name, gate, timeNow())
	out := &arbor.Packument{DistTags: doc.DistTags}
	for v, meta := range doc.Versions {
		out.Versions = append(out.Versions, arbor.PackumentVersion{Version: v, Deprecated: meta.isDeprecated(), Hidden: !allowed(v)})
	}
	return out
}

// ahead looks up what w will most likely need while the walk is still
// elsewhere, and then what that needs, so the lookups do not wait for one
// another. The walk asks again and gets the same answers.
func (r *resolver) ahead(w want) {
	if r.members[w.name] != nil || w.locked >= 0 {
		return
	}
	spec := r.ruled(w)
	s, ok := parseYarnSpec(w.name, cmp.Or(spec, "*"))
	if !ok || spec == dropped {
		return
	}
	if yarnDescriptor(r.locked.entries, w.name, spec) != "" {
		return
	}
	for _, i := range r.locked.byName[s.name] {
		if satisfiesRange(s.rng, r.locked.nodes[i].Version) {
			return
		}
	}
	registry := w.source
	if registry == "" || s.alias {
		registry = r.cfg.registryFor(s.name)
	}
	key := registry + "\x00" + s.name + "@" + s.rng
	r.mu.Lock()
	seen := r.warmed[key]
	r.warmed[key] = true
	r.mu.Unlock()
	if seen {
		return
	}
	r.warm.Add(1)
	go func() {
		defer r.warm.Done()
		select {
		case r.sem <- struct{}{}:
		case <-r.ctx.Done():
			return
		}
		doc := r.doc(s.name, registry)
		<-r.sem
		if doc.err != nil {
			return
		}
		v, ok := r.pick(doc.pick, s.rng)
		if !ok {
			return
		}
		for _, d := range r.requires(&resolved{name: s.name, version: v}, doc.doc.Versions[v]) {
			if !(d.peer && d.optional) {
				r.ahead(d)
			}
		}
	}()
}

// berrySpec is a yarn 2+ lockfile's range as package.json writes it.
func berrySpec(spec string) string {
	if rng, ok := strings.CutPrefix(spec, "npm:"); ok && !strings.Contains(rng[min(1, len(rng)):], "@") {
		return rng
	}
	return spec
}

func newerVersion(a, b string) bool {
	x, errX := npmsemver.Parse(a)
	y, errY := npmsemver.Parse(b)
	return errX == nil && (errY != nil || npmsemver.Compare(x, y) > 0)
}

func major(version string) uint64 {
	v, err := npmsemver.Parse(version)
	if err != nil {
		return 0
	}
	return uint64(v.Major)
}

// member is a project of a workspace, for the estimates of others.
type member struct {
	project ecosystem.Project
	version string
	// optionalPeers are the peers its package.json marks optional.
	optionalPeers map[string]bool
}

func (a *Adapter) membersOf(lockDir string) []member {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.members[lockDir]
}

// memberNamed is the project named name that Load found in the workspace
// installed at lockDir.
func (a *Adapter) memberNamed(name, lockDir string) (member, bool) {
	for _, m := range a.membersOf(lockDir) {
		if m.project.Name == name {
			return m, true
		}
	}
	return member{}, false
}
