package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// The peers of the packages no project declares. Where the tool's install
// fails over one that is not met (peerRules.deep), it limits an update as the
// peer range of a declared package does: Blockers names it. The other tools
// install the tree, and WriteLock says what they leave unmet (unmetNote).

// peerTree is what a lockfile installs for one project: its graph, with
// what each package asks for.
type peerTree struct {
	nodes []ecosystem.GraphNode
	needs map[int][]need
	// roots are the project's own dependencies, by name.
	roots map[string]need
	// parents are what asks for each package, by the package: the node, or -1
	// for the project, and its need.
	parents map[int][]lockedParent
	named   map[string][]int // nodes by name
	// peers are what yarn 4 records of each package, by name@version.
	peers map[string]map[string]string
}

type lockedParent struct {
	node int
	need need
}

// readPeerTree is project's tree in data, its lockfile's content, with its
// manifest as manifestOf reads it.
func readPeerTree(data []byte, project ecosystem.Project, manifestOf func(string) (*manifest, error)) (*peerTree, error) {
	r, err := openLockGraphWith(data, project, manifestOf)
	if err != nil {
		return nil, err
	}
	direct, err := r.roots(project)
	if err != nil {
		return nil, err
	}
	r.needs = map[int][]need{}
	t := &peerTree{roots: map[string]need{}, parents: map[int][]lockedParent{}, named: map[string][]int{}}
	for _, n := range r.walk(direct) {
		if n.to >= 0 {
			t.roots[n.name] = n
			t.parents[n.to] = append(t.parents[n.to], lockedParent{-1, n})
		}
	}
	t.nodes, t.needs, t.peers = r.graph.Nodes, r.needs, r.peers
	for i, node := range t.nodes {
		t.named[node.Name] = append(t.named[node.Name], i)
		for _, n := range t.needs[i] {
			if n.to >= 0 {
				t.parents[n.to] = append(t.parents[n.to], lockedParent{i, n})
			}
		}
	}
	return t, nil
}

// peerTreeMemo is a tree read from disk, and the file it was read from.
type peerTreeMemo struct {
	stamp string
	tree  *peerTree
}

// peerTreeOf is project's tree in its lockfile as it is now, or nil when it
// has none guget reads.
func (a *Adapter) peerTreeOf(project ecosystem.Project) *peerTree {
	info, err := os.Stat(project.Lockfile)
	if err != nil {
		return nil
	}
	stamp := fmt.Sprint(project.Lockfile, info.Size(), info.ModTime().UnixNano())
	a.peerTreeMu.Lock()
	defer a.peerTreeMu.Unlock()
	if memo, ok := a.peerTrees[project.Manifest]; ok && memo.stamp == stamp {
		return memo.tree
	}
	var tree *peerTree
	if data, err := os.ReadFile(project.Lockfile); err == nil {
		tree, _ = readPeerTree(data, project, readManifest)
	}
	if a.peerTrees == nil {
		a.peerTrees = map[string]peerTreeMemo{}
	}
	a.peerTrees[project.Manifest] = peerTreeMemo{stamp, tree}
	return tree
}

// unmetPeer is a package that takes a peer outside its range.
type unmetPeer struct {
	name, version string
	peer, spec    string
	at            string // the version it gets
}

// peerMemo keeps what the walks of lockedBlockers work out, which it asks for
// each version an update may take. It holds until Load or the next document.
type peerMemo struct {
	mu    sync.Mutex
	docs  int64
	walks map[peerWalkKey]*peerWalk
	metas map[peerMetaKey]*peerMeta
	picks map[peerPickKey]string
	fits  map[[2]string]bool
}

type peerWalkKey struct {
	cfg   *registryConfig
	tree  *peerTree
	state string // the versions the walk is at, and where it starts
}

type peerMetaKey struct {
	doc     *packument
	version string
}

type peerPickKey struct {
	cfg  *registryConfig
	doc  *packument
	spec string
}

// peerMeta is what a version asks for: the packages it brings in and its
// peers.
type peerMeta struct {
	requires, peers         map[string]string
	requireNames, peerNames []string
}

// memoized is the value of key in the map that of returns, worked out with
// work when it has none.
func memoized[K comparable, V any](a *Adapter, of func(*peerMemo) *map[K]V, key K, work func() V) V {
	m := &a.peerMemo
	m.mu.Lock()
	docs := a.client.fetched.Load()
	if m.docs != docs {
		m.docs, m.walks, m.metas, m.picks = docs, nil, nil, nil
	}
	v, ok := (*of(m))[key]
	m.mu.Unlock()
	if ok {
		return v
	}
	v = work()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.docs == docs {
		kept := of(m)
		if *kept == nil {
			*kept = map[K]V{}
		}
		(*kept)[key] = v
	}
	return v
}

// clear forgets everything.
func (m *peerMemo) clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.walks, m.metas, m.picks, m.fits = nil, nil, nil, nil
}

// peerSatisfies is satisfiesRange, kept.
func (a *Adapter) peerSatisfies(spec, version string) bool {
	return memoized(a, func(m *peerMemo) *map[[2]string]bool { return &m.fits }, [2]string{spec, version},
		func() bool { return satisfiesRange(spec, version) })
}

// metaOf is what version of doc asks for, or nil when it is not published.
func (a *Adapter) metaOf(doc *packument, version string) *peerMeta {
	return memoized(a, func(m *peerMemo) *map[peerMetaKey]*peerMeta { return &m.metas }, peerMetaKey{doc, version},
		func() *peerMeta {
			v, ok := doc.Versions[version]
			if !ok {
				return nil
			}
			m := &peerMeta{requires: v.requires(), peers: v.PeerDependencies.strings()}
			m.requireNames, m.peerNames = slices.Sorted(maps.Keys(m.requires)), slices.Sorted(maps.Keys(m.peers))
			return m
		})
}

// walkPeers is the walk of project at the versions of at from names, kept.
// outer and outerWas are the walk's.
func (a *Adapter) walkPeers(cfg *registryConfig, project ecosystem.Project, tree *peerTree, at, outer, outerWas map[string]string, names ...string) *peerWalk {
	var state strings.Builder
	for _, versions := range []map[string]string{at, outer, outerWas} {
		for _, name := range slices.Sorted(maps.Keys(versions)) {
			state.WriteString(name + "@" + versions[name] + "\x00")
		}
		state.WriteByte(1)
	}
	state.WriteString(strings.Join(names, "\x00"))
	return memoized(a, func(m *peerMemo) *map[peerWalkKey]*peerWalk { return &m.walks }, peerWalkKey{cfg, tree, state.String()},
		func() *peerWalk {
			w := a.newPeerWalk(cfg, project, tree, at)
			w.outer, w.outerWas = outer, outerWas
			return w.run(names...)
		})
}

// peerWalk goes through what a project's install leaves once its declarations
// are at the versions of at, and collects the peers its undeclared packages do
// not get in their range. A package keeps the locked version of what it asks
// for where that fits, and the rest is what the registry has.
type peerWalk struct {
	a       *Adapter
	cfg     *registryConfig
	project ecosystem.Project
	tree    *peerTree
	rules   []depRule
	at      map[string]string
	// outer are the versions the workspace root's declarations end at, for
	// a member under pnpm, which resolves a peer the member lacks from
	// there; outerWas are the locked ones.
	outer, outerWas map[string]string
	npm             bool

	unmet  []unmetPeer
	unread map[string]bool // packages whose document is not read
	seen   map[string]bool // those fresh walked, by name@version
	passed []bool          // the locked ones kept walked
}

func (a *Adapter) newPeerWalk(cfg *registryConfig, project ecosystem.Project, tree *peerTree, at map[string]string) *peerWalk {
	w := &peerWalk{a: a, cfg: cfg, project: project, tree: tree, at: at, npm: project.Tool == flavorNPM,
		unread: map[string]bool{}, seen: map[string]bool{}, passed: make([]bool, len(tree.nodes))}
	if project.Tool != "" {
		w.rules = a.projectRules(project, filepath.Dir(project.Lockfile), nil)
	}
	return w
}

// declaredVersions are the versions project's declarations are at.
func (a *Adapter) declaredVersions(cfg *registryConfig, project ecosystem.Project) map[string]string {
	at := map[string]string{}
	for _, d := range project.Dependencies {
		if d.Role == ecosystem.RolePeer || d.Source == "" {
			continue
		}
		version := d.Resolved
		if version == "" || behind(d) {
			if doc := a.cachedDocFor(cfg, d.Source, d.Name); doc != nil {
				version = cfg.installs(doc, d)
			}
		}
		if version != "" {
			at[d.Name] = version
		}
	}
	return at
}

// run walks from the declarations of names, or from every one without any.
func (w *peerWalk) run(names ...string) *peerWalk {
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(w.at))
		for _, name := range slices.Sorted(maps.Keys(w.tree.roots)) {
			if w.at[name] == "" { // a workspace link, for one
				names = append(names, name)
			}
		}
	}
	for _, name := range names {
		root, locked := w.tree.roots[name]
		if version := w.at[name]; !locked || version != "" && version != w.tree.nodes[root.to].Version {
			w.fresh(name, version, -1, nil)
		} else {
			w.kept(root.to)
		}
	}
	return w
}

// provided is the version the peer n, of a locked package, gets from the
// project, or "" when something else provides it.
func (w *peerWalk) provided(n need) string {
	if n.to < 0 {
		return ""
	}
	if root, ok := w.tree.roots[n.name]; ok {
		if root.to != n.to {
			return ""
		}
		return cmp.Or(w.at[n.name], w.tree.nodes[n.to].Version)
	}
	if was := w.outerWas[n.name]; was != "" && was == w.tree.nodes[n.to].Version {
		return w.outer[n.name]
	}
	return ""
}

// kept walks a locked package.
func (w *peerWalk) kept(i int) {
	if w.passed[i] {
		return
	}
	w.passed[i] = true
	node := w.tree.nodes[i]
	_, declared := w.tree.roots[node.Name]
	if !declared {
		for _, n := range w.tree.needs[i] {
			if !n.peer || n.spec == "" {
				continue
			}
			got := w.provided(n)
			if got == "" || w.fits(node.Name, node.Version, n.name, n.spec, got) {
				continue
			}
			if w.npm && w.replaced(i, n.name) {
				return
			}
			w.add(unmetPeer{node.Name, node.Version, n.name, n.spec, got})
		}
	}
	for _, n := range w.tree.needs[i] {
		if root, ok := w.tree.roots[n.name]; n.to >= 0 && !(ok && root.to == n.to) {
			w.kept(n.to)
		}
	}
}

// replaced reports whether npm gives the dependents of the locked package i
// another copy, as its peer is out of range: it resolves the package again,
// which can bring a version that fits, and puts the package and its peer
// below a dependent that does not share the peer. It walks the versions npm
// takes.
func (w *peerWalk) replaced(i int, peer string) bool {
	node := w.tree.nodes[i]
	picks := map[string]int{}
	for _, p := range w.tree.parents[i] {
		if p.node < 0 {
			return false
		}
		if p.need.peer || !w.shares(p.node, peer, map[int]bool{}) {
			continue
		}
		doc := w.doc(node.Name)
		if doc == nil {
			return false
		}
		pick := w.takes(doc, node.Name, w.asked(w.tree.nodes[p.node], node.Name, p.need.spec))
		if pick == "" || pick == node.Version {
			return false
		}
		picks[pick] = p.node
	}
	if len(picks) == 0 && w.shares(i, peer, map[int]bool{}) {
		return false
	}
	for _, pick := range slices.Sorted(maps.Keys(picks)) {
		w.fresh(node.Name, pick, picks[pick], nil)
	}
	return true
}

// shares reports whether the locked package i takes peer from the project
// itself, so that npm cannot put another version of it below i: it asks for
// the peer as well, or something at its place does.
func (w *peerWalk) shares(i int, peer string, seen map[int]bool) bool {
	if seen[i] {
		return false
	}
	seen[i] = true
	for _, p := range w.tree.parents[i] {
		if p.node < 0 {
			if slices.ContainsFunc(w.tree.needs[i], func(n need) bool { return n.peer && n.name == peer }) {
				return true
			}
			continue
		}
		if p.need.peer && w.shares(p.node, peer, seen) {
			return true
		}
		if !p.need.peer && slices.ContainsFunc(w.tree.needs[p.node], func(n need) bool { return n.peer && n.name == peer }) {
			return true
		}
	}
	return false
}

// fresh walks a package the update brings in, name at version, which the
// locked package parent asks for, or another such one that has above beside
// its own dependencies. parent is -1 for neither.
func (w *peerWalk) fresh(name, version string, parent int, above *peerMeta) {
	key := name + "@" + version
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	doc := w.doc(name)
	if doc == nil {
		return
	}
	meta := w.a.metaOf(doc, version)
	if meta == nil {
		return
	}
	if w.at[name] == "" { // of a declared package, Blockers knows
		has, peers := map[string]string{}, map[string]string{}
		if above != nil {
			has, peers = above.requires, above.peers
		} else if parent >= 0 {
			for _, n := range w.tree.needs[parent] {
				if n.peer {
					peers[n.name] = n.spec
				} else {
					has[n.name] = n.spec
				}
			}
		}
		asks := meta.peers
		for _, peer := range meta.peerNames {
			got := w.at[peer]
			_, own := has[peer]
			_, shared := peers[peer]
			if got == "" || own || w.npm && !shared || w.fits(name, version, peer, asks[peer], got) {
				continue
			}
			w.add(unmetPeer{name, version, peer, asks[peer], got})
		}
	}
	self := ecosystem.GraphNode{Name: name, Version: version}
	for _, child := range meta.requireNames {
		spec := w.asked(self, child, meta.requires[child])
		if got := w.at[child]; got != "" && w.a.peerSatisfies(spec, got) {
			continue
		}
		if _, err := npmsemver.ParseRangeLoose(spec); err != nil {
			continue
		}
		kept := -1
		for _, i := range w.tree.named[child] {
			if v := w.tree.nodes[i].Version; w.a.peerSatisfies(spec, v) && (kept < 0 || newerVersion(v, w.tree.nodes[kept].Version)) {
				kept = i
			}
		}
		if kept >= 0 {
			w.kept(kept)
		} else if doc := w.doc(child); doc != nil {
			if pick := w.takes(doc, child, spec); pick != "" {
				w.fresh(child, pick, -1, meta)
			}
		}
	}
}

// requires are the packages m brings in: its dependencies, the optional
// ones included.
func (m *packumentVersion) requires() map[string]string {
	out := map[string]string{}
	maps.Copy(out, m.Dependencies.strings())
	maps.Copy(out, m.OptionalDependencies.strings())
	return out
}

func (w *peerWalk) add(u unmetPeer) {
	if !slices.Contains(w.unmet, u) {
		w.unmet = append(w.unmet, u)
	}
}

// asked is the range by asks name for with spec, after the project's
// overrides.
func (w *peerWalk) asked(by ecosystem.GraphNode, name, spec string) string {
	if over, ok := ruleFor(w.rules, by.Name, by.Version, name, spec, nil); ok {
		return over
	}
	return spec
}

// fits reports whether the tool takes version for the peer of parent, spec.
func (w *peerWalk) fits(parent, parentVersion, peer, spec, version string) bool {
	if w.cfg.peers.accepts(peer) {
		return true
	}
	spec = w.asked(ecosystem.GraphNode{Name: parent, Version: parentVersion}, peer, spec)
	want, err := npmsemver.ParseRangeLoose(spec)
	v, verr := npmsemver.Parse(version)
	if err != nil || verr != nil {
		return true
	}
	ranges := append([]npmsemver.Range{want}, w.cfg.peers.allowedFor(parent, parentVersion, peer)...)
	return anySatisfies(ranges, v)
}

// takes is the version of name the tool takes for spec.
func (w *peerWalk) takes(doc *packument, name, spec string) string {
	return memoized(w.a, func(m *peerMemo) *map[peerPickKey]string { return &m.picks }, peerPickKey{w.cfg, doc, spec},
		func() string { return w.cfg.takes(doc, name, spec) })
}

// doc is name's document when it is read; it goes to unread otherwise.
func (w *peerWalk) doc(name string) *packument {
	doc := w.a.cachedDocFor(w.cfg, declaredRegistry(w.project, w.cfg, name), name)
	if doc == nil {
		w.unread[name] = true
	}
	return doc
}

// failsOverLocked reports whether project's install fails over a peer an
// undeclared package does not get in its range (peerRules.deep). The pnpm that
// runs is not known when the project pins none.
func (a *Adapter) failsOverLocked(cfg *registryConfig, project ecosystem.Project) bool {
	return !cfg.peers.legacy && (cfg.peers.deep || a.client.configFlavor(project) == flavorPnpmUnpinned &&
		a.client.config(filepath.Dir(project.Manifest), flavorPnpm).peers.deep)
}

// lockedBlockers are what stands in the way of moving project's declaration
// dep to to among the packages no one declares, where the install fails over
// their peers: a locked one whose range for dep the move leaves, as a Limit,
// or with the declarations that bring it in and whose newest version does
// not; and the declared packages the version's own dependencies need at
// another version.
func (a *Adapter) lockedBlockers(cfg *registryConfig, project ecosystem.Project, dep int, to string) []ecosystem.Blocker {
	d := project.Dependencies[dep]
	if d.Role == ecosystem.RolePeer || !a.failsOverLocked(cfg, project) {
		return nil
	}
	tree := a.peerTreeOf(project)
	if tree == nil {
		return nil
	}
	was := a.declaredVersions(cfg, project)
	at := maps.Clone(was)
	at[d.Name] = to
	var out []ecosystem.Blocker
	add := func(b ecosystem.Blocker) {
		if !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	var before []unmetPeer
	after := a.walkPeers(cfg, project, tree, at, nil, nil)
	for _, u := range after.unmet {
		if u.peer != d.Name {
			if before == nil {
				before = append([]unmetPeer{{}}, a.walkPeers(cfg, project, tree, was, nil, nil).unmet...)
			}
			if i := peerDeclaration(project, u.peer); i >= 0 && !slices.Contains(before, u) &&
				!slices.ContainsFunc(out, func(b ecosystem.Blocker) bool { return b.Dep == i }) {
				add(ecosystem.Blocker{Dep: i, Requested: project.Dependencies[i].Spec, Minimum: u.spec})
			}
			continue
		}
		lifts := a.liftedBy(cfg, project, tree, at, u)
		for _, b := range lifts {
			add(b)
		}
		if len(lifts) == 0 {
			add(ecosystem.Blocker{Dep: -1, Project: project.Manifest, Name: u.name, Requested: u.version, Limit: u.peer + " " + u.spec})
		}
	}
	for _, u := range a.unmetInMembers(cfg, project, tree, d.Name, to) {
		add(u)
	}
	return out
}

// unmetInMembers are the limits of the packages other members of a pnpm
// workspace install, whose peer comes from the workspace root, project: a
// member that does not declare it takes the root's.
func (a *Adapter) unmetInMembers(cfg *registryConfig, project ecosystem.Project, tree *peerTree, name, to string) (out []ecosystem.Blocker) {
	root, ok := tree.roots[name]
	if project.Tool != flavorPnpm || projectDir(project) != "" || !ok {
		return nil
	}
	for _, m := range a.membersOf(filepath.Dir(project.Lockfile)) {
		member := m.project
		if member.Manifest == project.Manifest || member.Lockfile != project.Lockfile {
			continue
		}
		theirs := a.peerTreeOf(member)
		if theirs == nil {
			continue
		}
		if _, own := theirs.roots[name]; own {
			continue
		}
		w := a.walkPeers(cfg, member, theirs, a.declaredVersions(cfg, member),
			map[string]string{name: to}, map[string]string{name: tree.nodes[root.to].Version})
		for _, u := range w.unmet {
			if u.peer == name {
				out = append(out, ecosystem.Blocker{Dep: -1, Project: member.Manifest, Name: u.name, Requested: u.version, Limit: u.peer + " " + u.spec})
			}
		}
	}
	return out
}

// liftedBy are the declarations that bring in u's package, each with its
// newest version as Minimum, when that version of every one of them leaves
// the peer met; nil when one does not.
func (a *Adapter) liftedBy(cfg *registryConfig, project ecosystem.Project, tree *peerTree, at map[string]string, u unmetPeer) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for i, d := range project.Dependencies {
		if d.Name == u.peer || at[d.Name] == "" || peerDeclaration(project, d.Name) != i ||
			!slices.Contains(a.walkPeers(cfg, project, tree, at, nil, nil, d.Name).unmet, u) {
			continue
		}
		newest := a.newestUsable(cfg, d, at[d.Name])
		if newest == "" {
			return nil
		}
		moved := maps.Clone(at)
		moved[d.Name] = newest
		w := a.walkPeers(cfg, project, tree, moved, nil, nil, d.Name)
		if len(w.unread) > 0 || slices.ContainsFunc(w.unmet, func(v unmetPeer) bool { return v.peer == u.peer }) {
			return nil
		}
		out = append(out, ecosystem.Blocker{Dep: i, Requested: d.Spec, Minimum: ">=" + newest})
	}
	return out
}

// newestUsable is the newest version of d past at that an update may take, or
// "".
func (a *Adapter) newestUsable(cfg *registryConfig, d ecosystem.Dependency, at string) string {
	doc := a.cachedDocFor(cfg, d.Source, d.Name)
	if doc == nil {
		return ""
	}
	through := cfg.through(doc, d.Name)
	for _, v := range doc.newestFirst() {
		if !newerVersion(v.raw, at) {
			break
		}
		if !v.version.IsPrerelease() && !doc.Versions[v.raw].isDeprecated() && (through == nil || through(v.raw)) {
			return v.raw
		}
	}
	return ""
}

// readLockedPeers reads the documents lockedBlockers needs for the newest
// versions of each project's declarations. It asks only for projects whose
// install fails over such peers.
func (a *Adapter) readLockedPeers(ctx context.Context, projects []ecosystem.Project) {
	tried := map[string]bool{}
	for _, project := range projects {
		cfg := a.client.projectConfig(project)
		if !a.failsOverLocked(cfg, project) {
			continue
		}
		at := a.declaredVersions(cfg, project)
		newest := maps.Clone(at)
		for _, d := range project.Dependencies {
			if v := a.newestUsable(cfg, d, at[d.Name]); at[d.Name] != "" && v != "" {
				newest[d.Name] = v
			}
		}
		states := []map[string]string{newest}
		for name, version := range newest {
			if version != at[name] {
				one := maps.Clone(at)
				one[name] = version
				states = append(states, one)
			}
		}
		a.readPeerDocs(ctx, cfg, project, tried, states...)
	}
}

// readPeerDocs reads the documents lockedBlockers needs with project's
// declarations at the versions of each of states, one level of dependencies
// after another, but for those tried. A package no registry gave stays unread.
func (a *Adapter) readPeerDocs(ctx context.Context, cfg *registryConfig, project ecosystem.Project, tried map[string]bool, states ...map[string]string) {
	tree := a.peerTreeOf(project)
	for tree != nil && ctx.Err() == nil {
		names := map[string]bool{}
		for _, state := range states {
			for name := range a.walkPeers(cfg, project, tree, state, nil, nil).unread {
				registry := declaredRegistry(project, cfg, name)
				if key := registry + "\x00" + name; !tried[key] {
					tried[key], names[name] = true, true
				}
			}
		}
		if len(names) == 0 {
			break
		}
		a.readDocs(ctx, cfg, project, slices.Sorted(maps.Keys(names)))
	}
}

// readDocs fetches the documents of names.
func (a *Adapter) readDocs(ctx context.Context, cfg *registryConfig, project ecosystem.Project, names []string) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)
	for _, name := range names {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_, _ = a.client.packument(ctx, cfg, declaredRegistry(project, cfg, name), name, cfg.gateFor(name) != nil)
		}()
	}
	wg.Wait()
}

// unmetNote names the undeclared packages that get a peer outside their range
// in after, the lockfile's new content, and did not in before: "react-inspector
// 5.1.1 allows react ^16.8.4 || ^17.0.0 only, gets 18.3.1 (+2 more)". Empty when
// there is none, or the project accepts it.
func (a *Adapter) unmetNote(lockfile string, before, after []byte, read func(string) ([]byte, error)) string {
	dir := filepath.Dir(lockfile)
	manifests := []string{filepath.Join(dir, "package.json")}
	tool := ""
	for _, m := range a.membersOf(dir) {
		if m.project.Lockfile == lockfile && !slices.Contains(manifests, m.project.Manifest) {
			manifests = append(manifests, m.project.Manifest)
		}
	}
	for _, known := range lockfileNames {
		if known.name == filepath.Base(lockfile) {
			tool = known.tool
		}
	}
	edited := func(path string) (*manifest, error) {
		data, err := read(path)
		if err != nil {
			return nil, err
		}
		return parseManifest(path, data)
	}
	var out []unmetPeer
	for _, path := range manifests {
		project := ecosystem.Project{Ecosystem: ecosystem.NPM, Tool: tool, Manifest: path, Lockfile: lockfile}
		cfg := a.client.projectConfig(project)
		if cfg.peers.legacy {
			continue
		}
		unmet := func(data []byte, manifestOf func(string) (*manifest, error)) []unmetPeer {
			project := project
			if m, err := manifestOf(path); err == nil {
				project.Name, project.Dependencies = m.Name, m.plainDependencies()
			}
			tree, err := readPeerTree(data, project, manifestOf)
			if err != nil {
				return nil
			}
			a.addPeers(cfg, project, tree)
			return a.newPeerWalk(cfg, project, tree, map[string]string{}).keptAll()
		}
		now := unmet(after, edited)
		if len(now) == 0 {
			continue
		}
		had := unmet(before, readManifest)
		for _, u := range now {
			if !slices.Contains(had, u) && !slices.ContainsFunc(out, func(o unmetPeer) bool { return o.name == u.name && o.peer == u.peer }) {
				out = append(out, u)
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	slices.SortStableFunc(out, func(x, y unmetPeer) int { return strings.Compare(x.name, y.name) })
	u := out[0]
	note := fmt.Sprintf("%s %s allows %s %s only, gets %s", u.name, u.version, u.peer, u.spec, u.at)
	if len(out) > 1 {
		note += fmt.Sprintf(" (+%d more)", len(out)-1)
	}
	return note
}

// keptAll are the unmet peers of the tree as the lockfile has it.
func (w *peerWalk) keptAll() []unmetPeer {
	w.npm = false // npm made its choice
	return w.run().unmet
}

// plainDependencies are m's dependencies by name and range alone.
func (m *manifest) plainDependencies() []ecosystem.Dependency {
	var out []ecosystem.Dependency
	for _, section := range dependencySections {
		for _, name := range m.order[section] {
			d := ecosystem.Dependency{Name: name, Spec: m.sections[section][name], EffectiveSpec: m.sections[section][name]}
			if section == "peerDependencies" {
				d.Role = ecosystem.RolePeer
			}
			out = append(out, d)
		}
	}
	return out
}

// addPeers adds the peers of tree's packages where the lockfile records none,
// or no range: yarn 4 lists them without the package that provides them, deno
// among the dependencies, and yarn 1 not at all. The range then comes from the
// package's document when it is read, or from its package.json in
// node_modules.
func (a *Adapter) addPeers(cfg *registryConfig, project ecosystem.Project, tree *peerTree) {
	if project.Tool != flavorYarn && project.Tool != flavorDeno {
		return
	}
	peersOf := make([]map[string]string, len(tree.nodes))
	for i, node := range tree.nodes {
		if _, declared := tree.roots[node.Name]; !declared {
			if peersOf[i] = tree.peers[node.Name+"@"+node.Version]; tree.peers == nil {
				peersOf[i] = a.installedPeers(cfg, project, node)
			}
		}
	}
	for i, peers := range peersOf {
		for _, peer := range slices.Sorted(maps.Keys(peers)) {
			root, ok := tree.roots[peer]
			if !ok {
				continue
			}
			needs := tree.needs[i]
			if at := slices.IndexFunc(needs, func(n need) bool { return n.name == peer }); at >= 0 {
				if project.Tool == flavorDeno {
					needs[at].peer, needs[at].spec = true, peers[peer]
				}
				continue
			}
			// What asks for the package provides the peer, or passes on its own.
			if project.Tool == flavorDeno || slices.ContainsFunc(tree.parents[i], func(p lockedParent) bool {
				if p.node < 0 {
					return false
				}
				_, passes := peersOf[p.node][peer]
				_, declared := tree.roots[tree.nodes[p.node].Name]
				return slices.ContainsFunc(tree.needs[p.node], func(n need) bool { return n.name == peer && !n.peer }) ||
					tree.peers != nil && !passes && !declared
			}) {
				continue
			}
			tree.needs[i] = append(needs, need{graphChild{name: peer, spec: peers[peer], peer: true}, root.to})
		}
	}
}

// installedPeers are the peers of node by its document, or else by its
// package.json in node_modules.
func (a *Adapter) installedPeers(cfg *registryConfig, project ecosystem.Project, node ecosystem.GraphNode) map[string]string {
	if doc := a.cachedDocFor(cfg, cfg.registryFor(node.Name), node.Name); doc != nil {
		if meta, ok := doc.Versions[node.Version]; ok {
			return meta.PeerDependencies.strings()
		}
	}
	for _, dir := range []string{filepath.Dir(project.Manifest), filepath.Dir(project.Lockfile)} {
		var m struct {
			Version string       `json:"version"`
			Peers   looseStrings `json:"peerDependencies"`
		}
		data, err := os.ReadFile(filepath.Join(dir, "node_modules", filepath.FromSlash(node.Name), "package.json"))
		if err == nil && json.Unmarshal(data, &m) == nil && m.Version == node.Version {
			return m.Peers
		}
	}
	return nil
}
