package arbor

import (
	"fmt"
	"slices"
)

// placement is CanPlaceDep's verdict for one target.
type placement int

const (
	canConflict placement = iota
	canOK
	canReplace
	canKeep
)

// canPlaceDep is Arborist's CanPlaceDep: whether dep, for edge, can go in
// target's node_modules, and its peers with it.
type canPlaceDep struct {
	dep, target, current *Node
	edge, targetEdge     *Edge
	parent               *canPlaceDep
	peerPath             []*Node
	preferDedupe         bool
	explicit             bool // npm install names the package
	edgeOverride         bool
	children             []*canPlaceDep
	canPlace             placement
	canPlaceSelf         placement
	selfSet              bool
	peersDone            bool
	peersResult          placement
}

func newCanPlaceDep(dep *Node, edge *Edge, target *Node, parent *canPlaceDep, peerPath []*Node, preferDedupe, explicit bool) *canPlaceDep {
	c := &canPlaceDep{dep: dep, target: target, edge: edge, parent: parent, peerPath: peerPath,
		preferDedupe: preferDedupe || edge.peer(), explicit: explicit, current: target.Children[edge.Name], targetEdge: target.EdgesOut[edge.Name]}
	c.edgeOverride = !dep.satisfies(edge)
	c.canPlace = c.check()
	if !c.selfSet {
		c.canPlaceSelf = c.canPlace
	}
	return c
}

func (c *canPlaceDep) top() *canPlaceDep {
	if c.parent != nil {
		return c.parent.top()
	}
	return c
}

func (c *canPlaceDep) peerEntryEdge() *Edge { return c.top().edge }

func (c *canPlaceDep) check() placement {
	if c.targetEdge != nil && c.targetEdge.peer() && !c.target.isTop() {
		return canConflict
	}
	if c.current == nil && c.targetEdge != nil && !c.dep.satisfies(c.targetEdge) && c.targetEdge != c.edge {
		return canConflict
	}
	if c.current != nil {
		return c.checkCurrent()
	}
	return c.checkNoCurrent()
}

func (c *canPlaceDep) checkCurrent() placement {
	current, dep, edge, target := c.current, c.dep, c.edge, c.target
	if dep.matches(current) && (current.satisfies(edge) || c.edgeOverride) {
		if c.explicit {
			return canReplace
		}
		return canKeep
	}
	curVer, newVer := current.Version(), dep.Version()
	tryReplace := curVer != "" && newVer != "" && versionGTE(newVer, curVer)
	if tryReplace && dep.canReplace(current, nil) {
		if cpp := c.canPlacePeers(canReplace); cpp != canConflict {
			return cpp
		}
	}
	if current.satisfies(edge) && (!c.explicit || c.preferDedupe) {
		return canKeep
	}
	if c.preferDedupe && !tryReplace && dep.canReplace(current, nil) {
		if cpp := c.canPlacePeers(canReplace); cpp != canConflict {
			return cpp
		}
	}
	if target != c.deepestNestingTarget() {
		return canConflict
	}
	if !edge.peer() && target == edge.From {
		return c.canPlacePeers(canReplace)
	}
	if c.parent == nil && !edge.peer() {
		return canConflict
	}
	canReplaceAll := true
	for _, es := range peerEntrySets(current) {
		entryEdge, currentPeers := es.edge, es.set
		if entryEdge == c.edge || entryEdge == c.peerEntryEdge() {
			continue
		}
		entryNode := entryEdge.To
		vr := dep.Parent
		var entryRep *Node
		if vr != nil {
			entryRep = vr.Children[entryNode.Name]
		}
		if entryRep != nil {
			var names []string
			for name := range vr.Children {
				names = append(names, name)
			}
			if entryRep.canReplace(entryNode, names) {
				continue
			}
		}
		canClobber := entryRep == nil
		if entryRep == nil && vr != nil {
			walk := []*Node{entryNode}
			seen := map[*Node]bool{entryNode: true}
		outer:
			for i := 0; i < len(walk); i++ {
				for _, e := range sortedEdges(walk[i]) {
					if !e.peer() || !e.valid() {
						continue
					}
					rep := vr.Children[e.Name]
					if rep == nil {
						if e.To != nil && !seen[e.To] {
							seen[e.To] = true
							walk = append(walk, e.To)
						}
						continue
					}
					if !rep.satisfies(e) {
						canClobber = false
						break outer
					}
				}
			}
		}
		if canClobber {
			continue
		}
		for _, peer := range currentPeers {
			curDeep := deepestNestingTarget(entryEdge.From, peer.Name)
			if curDeep == target || target.isDescendantOf(curDeep) {
				canReplaceAll = false
				break
			}
		}
	}
	if canReplaceAll {
		return c.canPlacePeers(canReplace)
	}
	return canConflict
}

func (c *canPlaceDep) checkNoCurrent() placement {
	target, dep, name := c.target, c.dep, c.edge.Name
	if target != c.peerEntryEdge().From {
		if current := target.resolve(name); current != nil {
			for _, e := range sortedEdgesIn(current) {
				if e.From.isDescendantOf(target) && e.valid() && !dep.satisfies(e) {
					return canConflict
				}
			}
		}
	}
	return c.canPlacePeers(canOK)
}

func (c *canPlaceDep) deepestNestingTarget() *Node {
	start := c.edge.From
	if c.parent != nil {
		start = c.parent.deepestNestingTarget()
	}
	return deepestNestingTarget(start, c.edge.Name)
}

// canPlacePeers checks dep's peers at the same target; any conflict among
// them is a conflict of the set.
func (c *canPlaceDep) canPlacePeers(state placement) placement {
	c.canPlaceSelf, c.selfSet = state, true
	if c.peersDone {
		return c.peersResult
	}
	c.peersDone = true
	peerPath := append(slices.Clone(c.peerPath), c.dep)
	saw := false
	for _, pe := range sortedEdges(c.dep) {
		if !pe.peer() || pe.To == nil || slices.Contains(peerPath, pe.To) {
			continue
		}
		peer := pe.To
		target := deepestNestingTarget(c.target, peer.Name)
		cpp := newCanPlaceDep(peer, pe, target, c, peerPath, true, false)
		c.children = append(c.children, cpp)
		if cpp.canPlace == canConflict {
			saw = true
		}
	}
	c.peersResult = state
	if saw {
		c.peersResult = canConflict
	}
	return c.peersResult
}

type entrySet struct {
	edge *Edge
	set  []*Node
}

// peerEntrySets is Arborist's peerEntrySets: for node's peer group, each
// edge into it from outside and the peers that edge brings in.
func peerEntrySets(node *Node) []entrySet {
	union := []*Node{node}
	in := map[*Node]bool{node: true}
	for i := 0; i < len(union); i++ {
		n := union[i]
		for _, e := range sortedEdges(n) {
			if e.valid() && e.peer() && e.To != nil && !in[e.To] {
				in[e.To] = true
				union = append(union, e.To)
			}
		}
		for _, e := range sortedEdgesIn(n) {
			if e.valid() && e.peer() && !in[e.From] {
				in[e.From] = true
				union = append(union, e.From)
			}
		}
	}
	var out []entrySet
	for _, peer := range union {
		for _, e := range sortedEdgesIn(peer) {
			if !e.valid() || e.peer() && !e.From.isTop() {
				continue
			}
			sub := []*Node{peer}
			has := map[*Node]bool{peer: true}
			for i := 0; i < len(sub); i++ {
				for _, pe := range sortedEdges(sub[i]) {
					if pe.valid() && pe.peer() && pe.To != nil && !has[pe.To] {
						has[pe.To] = true
						sub = append(sub, pe.To)
					}
				}
			}
			if has[node] {
				out = append(out, entrySet{e, sub})
			}
		}
	}
	return out
}

// placeDep is Arborist's PlaceDep: it puts dep, for edge, at the
// shallowest place in the tree where it conflicts with nothing, then its
// peers beside it.
type placeDep struct {
	b              *builder
	edge           *Edge
	dep            *Node
	parent         *placeDep
	canPlace       *canPlaceDep
	canPlaceSelf   *canPlaceDep
	placed         *Node
	placeType      placement
	children       []*placeDep
	needEvaluation []*Node
	// explicit is set for a package npm install names, and its peers.
	explicit bool
}

func (b *builder) placeDep(edge *Edge, dep *Node, parent *placeDep) (*placeDep, error) {
	pd := &placeDep{b: b, edge: edge, dep: dep, parent: parent, explicit: b.isExplicit(edge) || parent != nil && parent.explicit}
	_, named := b.req.Update[edge.Name]
	if edge.To != nil && edge.valid() && !named && !pd.explicit {
		return pd, nil
	}
	start := pd.startNode()
	var parentCheck *canPlaceDep
	if parent != nil {
		parentCheck = parent.canPlace
	}
	for _, target := range start.ancestry() {
		if te := target.EdgesOut[edge.Name]; !target.isTop() && te != nil && te.peer() {
			continue
		}
		cpd := newCanPlaceDep(dep, edge, target, parentCheck, nil, false, pd.explicit)
		if cpd.canPlaceSelf != canConflict {
			pd.canPlaceSelf = cpd
		}
		if cpd.canPlace != canConflict {
			pd.canPlace = cpd
		} else {
			break
		}
	}
	if pd.canPlace == nil {
		if pd.isMine() || b.req.StrictPeers {
			return nil, pd.conflictError()
		}
		if pd.canPlaceSelf == nil {
			edge.PeerConflicted = true
			return pd, nil
		}
		pd.canPlace = pd.canPlaceSelf
	}
	target := pd.canPlace.target
	placementType := pd.canPlace.canPlace
	if placementType == canConflict {
		placementType = pd.canPlace.canPlaceSelf
	}
	pd.placeType = placementType
	if placementType == canKeep {
		if edge.peer() && !edge.valid() {
			edge.PeerConflicted = true
		}
		pd.pruneDedupable(target, true)
		return pd, nil
	}
	for p := target; p != nil; p = p.resolveParent() {
		if p.matches(dep) && !p.isTop() {
			return nil, unsupported("%s@%s would depend on itself through a link", dep.Name, dep.Version())
		}
	}
	vr := dep.Parent
	placed := newNode(dep.Name, dep.Pkg)
	placed.Resolved, placed.Integrity = dep.Resolved, dep.Integrity
	placed.loadRegistryDeps()
	pd.placed = placed
	if old := target.Children[dep.Name]; old != nil {
		pd.replaceOldDep(old, placed)
	} else {
		setParent(placed, target)
		reload(b.tree.Root)
	}
	if edge.peer() && !placed.satisfies(edge) {
		edge.PeerConflicted = true
	}
	if edge.valid() && edge.To != nil && edge.To != placed {
		pd.pruneDedupable(edge.To, false)
	}
	for _, n := range inventory(b.tree.Root) {
		if n.Name != dep.Name || n.gone || !n.isDescendantOf(target) || n.isTop() {
			continue
		}
		pd.pruneDedupable(n, false)
		if !n.gone {
			for _, kid := range sortedChildren(n) {
				pd.pruneDedupable(kid, false)
			}
		}
	}
	for _, pe := range loadedEdges(placed) {
		if pe.valid() || !pe.peer() || pe.PeerConflicted {
			continue
		}
		if vr == nil {
			continue
		}
		peer := vr.Children[pe.Name]
		if peer == nil || !peer.satisfies(pe) {
			continue
		}
		child, err := b.placeDep(pe, peer, pd)
		if err != nil {
			return nil, err
		}
		pd.children = append(pd.children, child)
	}
	return pd, nil
}

func (pd *placeDep) startNode() *Node {
	from := pd.edge.From
	if pd.parent != nil {
		from = pd.parent.startNode()
	}
	return deepestNestingTarget(from, pd.edge.Name)
}

func (pd *placeDep) topPD() *placeDep {
	if pd.parent != nil {
		return pd.parent.topPD()
	}
	return pd
}

// isMine reports whether the conflict is the project's own: the root or a
// workspace asked for the package, or for a package that peers on it.
func (pd *placeDep) isMine() bool {
	edge := pd.topPD().edge
	node := edge.From
	if node.isRoot || node.isTop() {
		return true
	}
	if !edge.peer() {
		return false
	}
	hasPeer := false
	for _, e := range sortedEdgesIn(node) {
		if e.peer() {
			hasPeer = true
			continue
		}
		if e.From.isTop() {
			return true
		}
	}
	if hasPeer {
		for _, es := range peerEntrySets(node) {
			if es.edge.From.isTop() {
				return true
			}
		}
	}
	return false
}

func (pd *placeDep) conflictError() error {
	edge, dep := pd.topPD().edge, pd.topPD().dep
	from := edge.From.PackageName()
	if from == "" {
		from = "the project"
	}
	cur := edge.From.resolve(edge.Name)
	msg := fmt.Sprintf("%s wants %s@%s (%s)", from, edge.Name, edge.Spec, dep.Version())
	if cur != nil {
		msg += fmt.Sprintf(", and %s@%s is in the way", cur.Name, cur.Version())
	}
	return fmt.Errorf("%w: %s (npm's ERESOLVE)", ErrPeerConflict, msg)
}

func (pd *placeDep) allChildren() []*placeDep {
	var out []*placeDep
	queue := slices.Clone(pd.children)
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		out = append(out, c)
		queue = append(queue, c.children...)
	}
	return out
}

// replaceOldDep puts placed where old is, keeping old's children, and
// drops what only old needed or what no longer fits placed.
func (pd *placeDep) replaceOldDep(old, placed *Node) {
	b := pd.b
	target := old.Parent
	var oldDeps []*Node
	for _, e := range sortedEdges(old) {
		if _, still := placed.EdgesOut[e.Name]; !still && e.To != nil {
			to := e.To
			for n := range gatherDepSet([]*Node{to}, func(x *Edge) bool { return x.To != to }) {
				oldDeps = append(oldDeps, n)
			}
		}
	}
	var prune []*Node
	for _, e := range sortedEdgesIn(old) {
		if placed.satisfies(e) || !e.peer() || e.From.Parent != target || e.PeerConflicted {
			continue
		}
		for _, es := range peerEntrySets(e.From) {
			entryNode := es.edge.To
			if deepestNestingTarget(entryNode, entryNode.Name) != target && !es.edge.From.isTop() {
				for n := range gatherDepSet([]*Node{entryNode}, func(x *Edge) bool { return x.To != entryNode && !x.PeerConflicted }) {
					prune = append(prune, n)
				}
			} else {
				e.PeerConflicted = true
			}
		}
	}
	kids := sortedChildren(old)
	remove(old)
	old.Children = map[string]*Node{}
	setParent(placed, target)
	for _, kid := range kids {
		kid.gone = false
		unGone(kid)
		kid.Parent = placed
		placed.Children[kid.Name] = kid
	}
	reload(b.tree.Root)
	pd.pruneForReplacement(placed, oldDeps)
	for _, dep := range prune {
		if dep.gone {
			continue
		}
		for _, e := range sortedEdgesIn(dep) {
			pd.needEvaluation = append(pd.needEvaluation, e.From)
		}
		remove(dep)
	}
	reload(b.tree.Root)
}

func unGone(n *Node) {
	n.gone = false
	for _, c := range n.Children {
		unGone(c)
	}
}

func (pd *placeDep) pruneForReplacement(node *Node, oldDeps []*Node) {
	invalid := map[*Node]bool{}
	var order []*Node
	add := func(n *Node) {
		if !invalid[n] {
			invalid[n] = true
			order = append(order, n)
		}
	}
	for _, e := range sortedEdges(node) {
		if e.To != nil && !e.valid() {
			add(e.To)
		}
	}
	for _, dep := range oldDeps {
		if dep.gone {
			continue
		}
		for n := range gatherDepSet([]*Node{dep}, func(e *Edge) bool { return e.To != dep && e.valid() }) {
			add(n)
		}
	}
	slices.SortFunc(order, func(a, b *Node) int { return LocaleCompare(a.Location(), b.Location()) })
	deps := gatherDepSet(order, func(e *Edge) bool { return e.From != node && e.To != node && e.valid() })
	for n := range deps {
		if !n.gone {
			remove(n)
		}
	}
	reload(pd.b.tree.Root)
}

func (pd *placeDep) pruneDedupable(node *Node, descend bool) {
	if node.gone {
		return
	}
	if node.canDedupe(false, pd.explicit) {
		for n := range gatherDepSet([]*Node{node}, func(e *Edge) bool { return e.To != node && e.valid() }) {
			if !n.gone {
				remove(n)
			}
		}
		reload(pd.b.tree.Root)
		return
	}
	if descend {
		kids := sortedChildren(node)
		slices.SortFunc(kids, func(a, b *Node) int { return LocaleCompare(a.Location(), b.Location()) })
		for _, kid := range kids {
			pd.pruneDedupable(kid, true)
		}
		for _, top := range node.FsChildren {
			for _, kid := range sortedChildren(top) {
				pd.pruneDedupable(kid, true)
			}
		}
	}
}
