package arbor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// Request is what the builder changes besides what the manifests ask for.
type Request struct {
	// Update names packages to update wherever the tree has them, as npm
	// update does: each dependency on the name is resolved again, to the
	// newest version its spec allows. A version forces the root's and the
	// workspaces' own dependencies on the name to that version, when their
	// spec allows it.
	Update map[string]string
	// Pin forces the root's and the workspaces' own dependencies on a
	// name to a version, when their spec allows it, without npm update's
	// refresh of the name elsewhere: a manifest edit to that version.
	Pin map[string]string
	// Install has the packages npm install NAME@VERSION -w DIR names: the
	// version by name for each top directory ("" for the root). Its own
	// dependency on the name takes exactly that version, whatever the
	// lockfile holds.
	Install map[string]map[string]string
	// Exact has the version each dependency on a name takes, wherever the
	// tree has it. The build is refused when one cannot.
	Exact map[string]string
	// StrictPeers has the build refused over any peer npm would override
	// (strict-peer-deps), not the project's own alone.
	StrictPeers bool
	// Lockfile is the lockfile's file name, for Held.
	Lockfile string
}

// Result is a built tree's lockfile and what changed in it.
type Result struct {
	Lockfile []byte
	// Changed reports whether the tree differs from the lockfile read.
	Changed bool
	// Held lists the updates the tree could not make, each "name stays at
	// version in lockfile: why".
	Held []string
}

// builder is Arborist's buildIdealTree over a tree loaded from its
// lockfile, with npm's defaults: the hoisted install strategy, peer
// dependencies installed, no preferDedupe, saving to the lockfile.
type builder struct {
	ctx  context.Context
	reg  Registry
	tree *Tree
	req  Request

	queue []*Node
	seen  map[*Node]bool
	// visits counts the steps of each package at each place.
	visits map[string]int

	mu        sync.Mutex
	docs      map[string]*docResult
	manifests map[string]*manifestResult
	// failed are the packages and name@versions the build was refused; a
	// lookahead that starts late doesn't ask for them again.
	failed map[string]bool
	// ahead are the lookahead fetches still running, aheadSem bounds them.
	ahead    sync.WaitGroup
	aheadSem chan struct{}
	// virtualRoots are the virtual roots made for a node, reused while
	// placing its peers.
	virtualRoots  map[*Node]*Node
	peerSetSource map[*Node]*Node
	links         []*Node
	// explicit are the edges of req.Install and req.Exact, with the spec each has in its
	// manifest.
	explicit map[*Edge]string
}

// Build resolves what tree's manifests and req ask for, as npm install
// --package-lock-only (or npm update with req.Update) does, and writes the
// lockfile in the format f.
func Build(ctx context.Context, reg Registry, tree *Tree, req Request, f Format) (Result, error) {
	b := &builder{ctx: ctx, reg: reg, tree: tree, req: req, seen: map[*Node]bool{}, visits: map[string]int{},
		docs: map[string]*docResult{}, manifests: map[string]*manifestResult{}, failed: map[string]bool{}, aheadSem: make(chan struct{}, 16),
		virtualRoots: map[*Node]*Node{}, peerSetSource: map[*Node]*Node{}, explicit: map[*Edge]string{}}
	before := Stringify(tree.commit(), swKeyOrder, f)
	b.request()
	b.initQueue()
	err := b.run()
	b.ahead.Wait()
	if err != nil {
		if trouble := tree.overrideTrouble(); trouble != nil {
			return Result{}, trouble
		}
		return Result{}, err
	}
	b.fixDepFlags()
	b.save()
	if err := tree.overrideTrouble(); err != nil {
		return Result{}, err
	}
	if err := b.missed(); err != nil {
		return Result{}, err
	}
	out := Stringify(tree.commit(), swKeyOrder, f)
	res := Result{Lockfile: out, Changed: string(out) != string(before) || tree.topEntriesChanged(f)}
	res.Held = b.held()
	return res, nil
}

// request makes each edge of req.Install and req.Exact ask for its version
// alone, as npm install NAME@VERSION does until it saves the range. An edge that does not
// come from a registry, or whose spec leaves the version out, stays as it is.
func (b *builder) request() {
	for _, n := range inventory(b.tree.Root) {
		if n.Link || n.InBundle {
			continue
		}
		asked := maps.Clone(b.req.Exact)
		if n.isTop() {
			if asked == nil {
				asked = map[string]string{}
			}
			maps.Copy(asked, b.req.Install[n.Location()])
		}
		for name, version := range asked {
			e := n.EdgesOut[name]
			if e == nil || e.Type == edgeWorkspace || e.Spec != e.rawSpec {
				continue
			}
			p := parseSpec(name, e.rawSpec)
			probe := newNode(name, NewObject())
			probe.Pkg.Set("version", version)
			if p.kind != specRange || !depValid(probe, e.rawSpec, n) {
				continue
			}
			b.explicit[e] = e.rawSpec
			e.rawSpec = version
			if p.alias {
				e.rawSpec = "npm:" + p.name + "@" + version
			}
			e.Spec = e.rawSpec
		}
	}
	if len(b.explicit) > 0 {
		reload(b.tree.Root)
	}
}

// missed is why a package of req.Exact is not at its version, or nil.
func (b *builder) missed() error {
	for _, n := range inventory(b.tree.Root) {
		if want := b.req.Exact[n.PackageName()]; want != "" && !n.Link && n.Version() != want {
			return unsupported("%s stays at %s, not %s", n.Location(), n.Version(), want)
		}
	}
	return nil
}

// save gives the edges request changed the spec their manifest has.
func (b *builder) save() {
	for e, spec := range b.explicit {
		e.Spec, e.rawSpec = spec, spec
	}
	if len(b.explicit) > 0 {
		reload(b.tree.Root)
	}
}

func (b *builder) isExplicit(e *Edge) bool {
	_, ok := b.explicit[e]
	return ok
}

// initQueue queues every node a missing or invalid edge leaves wanting, as
// initTree does, the root, and, for npm update, every dependent of a
// named package.
func (b *builder) initQueue() {
	visited := map[*Node]bool{}
	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil || visited[n] {
			return
		}
		visited[n] = true
		for _, e := range sortedEdges(n) {
			if e.To == nil || !e.valid() {
				b.push(n)
				break
			}
		}
		for _, e := range sortedEdges(n) {
			walk(e.To)
		}
	}
	walk(b.tree.Root)
	for _, n := range inventory(b.tree.Root) {
		if _, ok := b.req.Update[n.Name]; ok && !n.isTop() && !n.InBundle {
			for _, e := range sortedEdgesIn(n) {
				b.push(e.From)
			}
		}
	}
	b.push(b.tree.Root)
}

func (b *builder) push(n *Node) {
	if !slices.Contains(b.queue, n) {
		b.queue = append(b.queue, n)
	}
}

// pop takes the shallowest node, then the first by path.
func (b *builder) pop() *Node {
	slices.SortStableFunc(b.queue, func(x, y *Node) int {
		if d := x.depth() - y.depth(); d != 0 {
			return d
		}
		return LocaleCompare(x.Location(), y.Location())
	})
	n := b.queue[0]
	b.queue = b.queue[1:]
	return n
}

// maxVisits is how often one package at one place may be stepped before the
// build is given up. Some peers replace each other forever, in npm too. A
// build that ends steps a package once, or up to 4 times in 6,000 random
// graphs. Tests change it.
var maxVisits = 100

func (b *builder) run() error {
	for {
		for len(b.queue) > 0 {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			if err := b.step(b.pop()); err != nil {
				return err
			}
		}
		// resolveLinks: a workspace is built once something links to it.
		links := b.links
		b.links = nil
		for _, l := range links {
			if l.gone || l.Target == nil || l.Target.gone {
				continue
			}
			if !b.seen[l.Target] {
				b.push(l.Target)
			}
		}
		if len(b.queue) == 0 {
			return nil
		}
	}
}

// step is buildDepStep for one node: resolve each problem edge, then place
// what was resolved.
func (b *builder) step(n *Node) error {
	if b.seen[n] || n.gone || n.root() != b.tree.Root {
		return nil
	}
	if n.HasShrinkwrap {
		return nil
	}
	b.seen[n] = true
	at := n.Location() + "@" + n.Version()
	if b.visits[at]++; b.visits[at] > maxVisits {
		return unsupported("the tree does not settle: %s resolved %d times", at, maxVisits)
	}
	type task struct {
		edge *Edge
		dep  *Node
	}
	var tasks []task
	peerSource := b.peerSetSource[n]
	if peerSource == nil {
		peerSource = n
	}
	problems := b.problemEdges(n)
	b.prefetch(problems)
	for _, e := range problems {
		if e.PeerConflicted {
			continue
		}
		source := n
		if e.peer() {
			source = peerSource
		}
		vr := b.virtualRoot(source, true)
		var dep *Node
		if vrEdge := vr.EdgesOut[e.Name]; vrEdge != nil && vrEdge.valid() && vrEdge.To != nil && vrEdge.To.satisfies(e) {
			dep = vrEdge.To
		}
		if dep == nil && e.Type == edgePeerOptional {
			if _, named := b.req.Update[e.Name]; !named && !b.isExplicit(e) {
				start := e.From.resolveParent()
				if start == nil {
					start = e.From
				}
				dep = findHoistableNode(start, e)
			}
		}
		if dep == nil {
			var parent *Node
			if e.peer() {
				parent = vr
			}
			var err error
			dep, err = b.nodeFromEdge(e, parent, nil, map[*Node]bool{e.From: true})
			if err != nil {
				if e.optional() && b.ctx.Err() == nil && !errors.Is(err, ErrUnsupported) {
					// An optional dependency that fails to load is left
					// out, as npm does.
					continue
				}
				return err
			}
		}
		tasks = append(tasks, task{e, dep})
	}
	slices.SortStableFunc(tasks, func(x, y task) int { return LocaleCompare(x.edge.Name, y.edge.Name) })
	var placed []*Node
	for _, t := range tasks {
		pd, err := b.placeDep(t.edge, t.dep, nil)
		if err != nil {
			return err
		}
		b.visitPlaced(pd)
		for _, c := range append([]*placeDep{pd}, pd.allChildren()...) {
			if c.placed != nil {
				placed = append(placed, c.placed)
			}
		}
	}
	b.lookahead(placed)
	for _, e := range n.EdgesOut {
		if e.To != nil && e.To.Link && e.To.Target != nil {
			b.links = append(b.links, e.To)
		}
	}
	return nil
}

// visitPlaced queues what a placement left wanting: dependents its new
// node no longer meets, the new node itself, and everything under it.
func (b *builder) visitPlaced(pd *placeDep) {
	for _, child := range append([]*placeDep{pd}, pd.allChildren()...) {
		placed := child.placed
		if placed == nil {
			continue
		}
		for _, in := range sortedEdgesIn(placed) {
			if in == child.edge || in.valid() || in.PeerConflicted {
				continue
			}
			// npm install saves, so a dependent already built is built
			// again.
			delete(b.seen, in.From)
			b.push(in.From)
		}
		b.push(placed)
		for _, n := range child.needEvaluation {
			delete(b.seen, n)
			b.push(n)
		}
	}
}

func findHoistableNode(root *Node, e *Edge) *Node {
	queue := sortedChildren(root)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n.Name == e.Name && !n.InBundle && n.satisfies(e) {
			return n
		}
		queue = append(queue, sortedChildren(n)...)
	}
	return nil
}

// problemEdges are the edges of n to resolve again: missing or invalid
// ones, and, for npm update, those on a named package. They are in npm's
// order, which decides what a peer finds in n's virtual root: resolving a
// dependency first leaves it there.
func (b *builder) problemEdges(n *Node) []*Edge {
	bundled := map[string]bool{}
	if !n.isTop() {
		if bd, ok := n.Pkg.Get("bundleDependencies").([]any); ok {
			for _, x := range bd {
				if s, ok := x.(string); ok {
					bundled[s] = true
				}
			}
		}
	}
	var out []*Edge
	for _, e := range loadedEdges(n) {
		if bundled[e.Name] {
			continue
		}
		if e.To == nil {
			// A missing optional dependency is valid, but npm install
			// still fetches it; only an optional peer is left out.
			if e.Type != edgePeerOptional || b.isExplicit(e) {
				out = append(out, e)
			}
			continue
		}
		if !e.valid() {
			out = append(out, e)
			continue
		}
		if e.To.Link && e.To.Target != nil && e.To.Target.dir != "" {
			continue // a workspace
		}
		if _, ok := b.req.Update[e.Name]; ok || b.isExplicit(e) {
			out = append(out, e)
		}
	}
	return out
}

// virtualRoot is a stand-in for node where a package is loaded with its
// peers before it is placed: a root with node's dependencies and nothing
// installed.
func (b *builder) virtualRoot(source *Node, reuse bool) *Node {
	if reuse {
		if vr := b.virtualRoots[source]; vr != nil {
			return vr
		}
	}
	vr := newNode(source.Name, source.Pkg)
	vr.isRoot, vr.virtual, vr.sourceReference = true, true, source
	vr.dir = source.Location()
	vr.EdgesOut = map[string]*Edge{}
	for name, e := range source.EdgesOut {
		vr.EdgesOut[name] = &Edge{From: vr, Name: name, Spec: e.rawSpec, rawSpec: e.rawSpec, Type: e.Type}
	}
	vr.ov = slices.Clone(source.ov)
	reload(vr)
	b.virtualRoots[source] = vr
	return vr
}

// forced is the version an update forces edge to: the root's or a
// workspace's own dependency on a name the request moves to a version
// its spec allows.
func (b *builder) forced(e *Edge) string {
	v := b.req.Update[e.Name]
	if v == "" {
		v = b.req.Pin[e.Name]
	}
	if v == "" {
		return ""
	}
	from := e.From
	if from.virtual {
		from = from.sourceReference
	}
	if from == nil || !from.isTop() {
		return ""
	}
	return v
}

// nodeFromEdge loads the package edge asks for into a virtual root
// (parent, or one made for edge's dependent), with the peers it needs.
// secondEdge is a second dependency on the same name that the pick should
// meet as well, when it can.
func (b *builder) nodeFromEdge(e *Edge, parent *Node, secondEdge *Edge, required map[*Node]bool) (*Node, error) {
	if parent == nil {
		parent = b.virtualRoot(e.From, false)
	}
	first, err := b.nodeFromSpec(e.Name, e.Spec, b.forced(e))
	if err != nil {
		return nil, err
	}
	node := first
	if secondEdge != nil && !(first.satisfies(secondEdge)) {
		second, err := b.nodeFromSpec(e.Name, secondEdge.Spec, "")
		if err == nil && second.satisfies(e) {
			node = second
		}
	}
	setParent(node, parent)
	reload(parent)
	if required[e.From] && e.Type != edgePeerOptional || secondEdge != nil && required[secondEdge.From] && secondEdge.Type != edgePeerOptional {
		required[node] = true
	}
	src := parent.sourceReference
	if src == nil {
		src = parent
	}
	b.peerSetSource[node] = src
	return b.loadPeerSet(node, required)
}

// loadPeerSet loads the peers node needs into its virtual root, choosing
// for each a version that also meets the root's own dependency on it.
func (b *builder) loadPeerSet(node *Node, required map[*Node]bool) (*Node, error) {
	var peers []*Edge
	for _, e := range sortedEdges(node) {
		if e.peer() && !(e.valid() && e.To != nil) {
			peers = append(peers, e)
		}
	}
	for _, e := range peers {
		if node.Parent == nil {
			break
		}
		vr := node.Parent
		reload(vr)
		if e.valid() && e.To != nil {
			continue
		}
		parentEdge := vr.EdgesOut[e.Name]
		src := vr.sourceReference
		isMine := src != nil && (src.isRoot || src.isTop())
		if e.To == nil {
			if parentEdge == nil {
				if e.Type == edgePeerOptional {
					cur := (*Node)(nil)
					if src != nil {
						cur = src.resolve(e.Name)
					}
					if cur == nil || cur.satisfies(e) {
						continue
					}
				}
				if _, err := b.nodeFromEdge(e, vr, nil, required); err != nil {
					return nil, err
				}
				continue
			}
			dep, err := b.nodeFromEdge(parentEdge, vr, e, required)
			if err != nil {
				return nil, err
			}
			reload(vr)
			if e.valid() {
				continue
			}
			if !isMine && !b.req.StrictPeers || !required[dep] {
				e.PeerConflicted = true
				continue
			}
			return nil, peerConflict(e, parentEdge)
		}
		current := e.To
		dep, err := b.nodeFromEdge(e, nil, nil, required)
		if err != nil {
			return nil, err
		}
		if dep.canReplace(current, nil) {
			if _, err := b.nodeFromEdge(e, vr, nil, required); err != nil {
				return nil, err
			}
			continue
		}
		if !isMine && !b.req.StrictPeers || !required[e.From] {
			continue
		}
		return nil, peerConflict(e, parentEdge)
	}
	return node, nil
}

func peerConflict(e, other *Edge) error {
	from := e.From.PackageName()
	if from == "" {
		from = e.From.Name
	}
	msg := fmt.Sprintf("%s needs peer %s@%s", from, e.Name, e.Spec)
	if other != nil {
		msg += fmt.Sprintf(", but the project wants %s@%s", other.Name, other.Spec)
	}
	return fmt.Errorf("%w: %s (npm's ERESOLVE)", ErrPeerConflict, msg)
}

// nodeFromSpec is a new node for name from the registry: version when
// given and allowed by spec, else the version npm picks for spec.
func (b *builder) nodeFromSpec(name, spec, version string) (*Node, error) {
	p := parseSpec(name, spec)
	if !p.registry() {
		return nil, unsupported("%s@%s does not come from a registry", name, spec)
	}
	doc, err := b.packument(p.name)
	if err != nil {
		return nil, err
	}
	picked := ""
	if version != "" {
		probe := newNode(name, NewObject())
		probe.Pkg.Set("name", p.name)
		probe.Pkg.Set("version", version)
		if depValid(probe, spec, b.tree.Root) {
			picked = version
		}
	}
	if picked == "" {
		v, ok := pick(doc, p)
		if !ok {
			return nil, fmt.Errorf("no version of %s matches %q", p.name, p.fetch)
		}
		picked = v
	}
	mani, err := b.manifest(p.name, picked)
	if err != nil {
		return nil, err
	}
	n := newNode(name, mani.Clone())
	normalize(n.Pkg)
	n.Resolved, n.Integrity, err = distOf(mani)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", p.name, picked, err)
	}
	if n.Pkg.String("name") == "" {
		n.Pkg.Set("name", p.name)
	}
	n.loadRegistryDeps()
	return n, nil
}

type docResult struct {
	once sync.Once
	doc  *Packument
	err  error
}

type manifestResult struct {
	once sync.Once
	m    *Object
	err  error
}

// errFailedBefore ends a lookahead for what the build was already refused.
var errFailedBefore = errors.New("asked for before and failed")

// packument is name's document, asked for once however many callers ask
// at the same time. A failure is not kept: the next caller asks again. A
// lookahead's failure is kept for the first caller that is not one.
func (b *builder) packument(name string) (*Packument, error) { return b.packumentFor(name, false) }

func (b *builder) packumentFor(name string, ahead bool) (*Packument, error) {
	b.mu.Lock()
	r := b.docs[name]
	if r == nil {
		if ahead && b.failed[name] {
			b.mu.Unlock()
			return nil, errFailedBefore
		}
		r = &docResult{}
		b.docs[name] = r
	}
	b.mu.Unlock()
	r.once.Do(func() { r.doc, r.err = b.reg.Packument(b.ctx, name) })
	if r.err != nil && !ahead {
		b.mu.Lock()
		b.failed[name] = true
		if b.docs[name] == r {
			delete(b.docs, name)
		}
		b.mu.Unlock()
	}
	return r.doc, r.err
}

// manifest is name@version's manifest, asked for as packument asks.
func (b *builder) manifest(name, version string) (*Object, error) {
	return b.manifestFor(name, version, false)
}

func (b *builder) manifestFor(name, version string, ahead bool) (*Object, error) {
	key := name + "@" + version
	b.mu.Lock()
	r := b.manifests[key]
	if r == nil {
		if ahead && b.failed[key] {
			b.mu.Unlock()
			return nil, errFailedBefore
		}
		r = &manifestResult{}
		b.manifests[key] = r
	}
	b.mu.Unlock()
	r.once.Do(func() { r.m, r.err = b.reg.Manifest(b.ctx, name, version) })
	if r.err != nil && !ahead {
		b.mu.Lock()
		b.failed[key] = true
		if b.manifests[key] == r {
			delete(b.manifests, key)
		}
		b.mu.Unlock()
	}
	return r.m, r.err
}

// prefetch asks the registry for what resolving edges will read, at the
// same time, as npm does: each package's document, then the manifest of
// the version picked. Failures are left for the resolving to meet.
func (b *builder) prefetch(edges []*Edge) {
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, e := range edges {
		if f := b.edgeFetch(e, false); f != nil {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				f()
			})
		}
	}
	wg.Wait()
}

// edgeFetch is what resolving e reads from the registry, or nil when it
// reads nothing there; ahead for a lookahead.
func (b *builder) edgeFetch(e *Edge, ahead bool) func() {
	p := parseSpec(e.Name, e.Spec)
	if !p.registry() {
		return nil
	}
	forced := b.forced(e)
	return func() {
		doc, err := b.packumentFor(p.name, ahead)
		if err != nil {
			return
		}
		v := forced
		if v == "" {
			if picked, ok := pick(doc, p); ok {
				v = picked
			}
		}
		if v != "" {
			b.manifestFor(p.name, v, ahead)
		}
	}
}

// lookahead starts fetching, in the background, what stepping the nodes
// just placed will read: what their missing dependencies resolve to. The
// steps still run in their own order and find it fetched.
func (b *builder) lookahead(placed []*Node) {
	if !lookaheadOn {
		return
	}
	for _, n := range placed {
		if n.gone || n.HasShrinkwrap || n.Link || n.isTop() {
			continue
		}
		bundled := n.Pkg.Get("bundleDependencies") != nil || n.Pkg.Get("bundledDependencies") != nil
		for _, e := range sortedEdges(n) {
			if e.To != nil || e.peer() || bundled {
				continue
			}
			if f := b.edgeFetch(e, true); f != nil {
				b.ahead.Go(func() {
					b.aheadSem <- struct{}{}
					defer func() { <-b.aheadSem }()
					f()
				})
			}
		}
	}
}

// lookaheadOn turns lookahead on; tests turn it off to compare.
var lookaheadOn = true

// fixDepFlags recomputes the dev, optional, and peer flags and drops what
// nothing needs any more. npm install does so on every run, as it passes
// its (empty) list of packages to add, and npm update names packages.
func (b *builder) fixDepFlags() {
	for _, n := range inventory(b.tree.Root) {
		if n.isRoot {
			n.Dev, n.Optional, n.DevOptional, n.Peer, n.Extraneous = false, false, false, false, false
			continue
		}
		n.Dev, n.Optional, n.DevOptional, n.Peer, n.Extraneous = true, true, true, true, true
	}
	calcDepFlags(b.tree.Root)
	for _, n := range inventory(b.tree.Root) {
		if n.Extraneous && !n.gone {
			remove(n)
		}
	}
	reload(b.tree.Root)
}

// calcDepFlags is Arborist's calcDepFlags.
func calcDepFlags(root *Node) {
	seen := map[*Node]bool{}
	queue := []*Node{root}
	for len(queue) > 0 {
		node := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		seen[node] = true
		if !node.Extraneous {
			for n := node.resolveParent(); n != nil && n.Extraneous; n = n.resolveParent() {
				n.Extraneous = false
			}
		}
		if node.Link {
			t := node.Target
			if t == nil {
				continue
			}
			changed := false
			if t.Dev && !node.Dev {
				t.Dev, changed = false, true
			}
			if t.Optional && !node.Optional {
				t.Optional, changed = false, true
			}
			if t.DevOptional && !node.DevOptional {
				t.DevOptional, changed = false, true
			}
			if t.Peer && !node.Peer {
				t.Peer, changed = false, true
			}
			if t.Extraneous && !node.Extraneous {
				t.Extraneous, changed = false, true
			}
			if changed || !seen[t] {
				queue = append(queue, t)
			}
			continue
		}
		for _, e := range sortedEdges(node) {
			to := e.To
			if to == nil {
				continue
			}
			changed := false
			if to.Extraneous && !node.Extraneous && !(e.peer() && e.optional()) {
				to.Extraneous, changed = false, true
			}
			if to.Dev && !node.Dev && !e.dev() {
				to.Dev, changed = false, true
			}
			if to.Optional && !node.Optional && !e.optional() {
				to.Optional, changed = false, true
			}
			if to.DevOptional && !node.DevOptional && !node.Dev && !node.Optional && !e.dev() && !e.optional() {
				to.DevOptional, changed = false, true
			}
			if to.Peer && !node.Peer && !e.peer() {
				to.Peer, changed = false, true
			}
			if changed {
				queue = append(queue, to)
			}
		}
	}
	delete(seen, root)
	for n := range seen {
		if n.DevOptional && (n.Dev || n.Optional) {
			n.DevOptional = false
		}
	}
}

// held lists the root's and workspaces' dependencies on an updated name
// that did not reach the version asked for.
func (b *builder) held() []string {
	var out []string
	for _, n := range inventory(b.tree.Root) {
		if !n.isTop() || n.Link {
			continue
		}
		for _, e := range sortedEdges(n) {
			want := b.req.Update[e.Name]
			if want == "" {
				want = b.req.Pin[e.Name]
			}
			if want == "" || e.To == nil || e.To.Version() == want {
				continue
			}
			probe := newNode(e.Name, NewObject())
			probe.Pkg.Set("name", e.To.PackageName())
			probe.Pkg.Set("version", want)
			if !depValid(probe, e.Spec, n) {
				continue
			}
			why := ""
			if e.valid() {
				why = ": " + e.Spec + " admits it"
			}
			for _, in := range sortedEdgesIn(e.To) {
				if in.From != n && !in.satisfiedBy(probe) {
					who := in.From.PackageName()
					if who == "" {
						who = in.From.Location()
					}
					why = fmt.Sprintf(": %s needs %s", who, in.Spec)
					break
				}
			}
			out = append(out, fmt.Sprintf("%s stays at %s in %s%s", e.Name, e.To.Version(), b.req.Lockfile, why))
		}
	}
	return out
}
