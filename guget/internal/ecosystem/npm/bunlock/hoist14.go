package bunlock

import "cmp"

// The tree builder of bun 1.4 and 1.5. Before it places a peer, bun binds
// it to the highest copy in its range; a package with peers is not
// hoisted above a folder whose copy of a peer would change the copy it
// loads (peer probes); and a pass that binds a peer anew starts over, so
// the result is the same as after a reload of the lockfile.

// placing is what hoisting a dependency into a folder comes to.
type placing int

const (
	// placeHoisted: a folder above already has the package; no row.
	placeHoisted placing = iota
	// placeLoop: it stays in its own package's folder.
	placeLoop
	// placeAt: a row in folder id.
	placeAt
	// placeServed: a peer a copy above serves, which it binds to after the
	// pass.
	placeServed
	// placeResolve: an unbound peer takes the copy above.
	placeResolve
	// placeReplace: the row above was an unbound peer; this one takes its
	// place.
	placeReplace
	// placeRebind: an optional peer follows the copy above.
	placeRebind
	// placeLater: an unbound peer meets another; both bind later.
	placeLater
)

type hoisted struct {
	kind    placing
	id      int
	bundled bool
	n       *node
	row     row
}

// ownerCopy is the copy of a peer that the owner of a package being
// hoisted uses too.
type ownerCopy struct {
	firstAbove bool
	n          *node
}

// probe is a peer of the package being hoisted, whether its owner
// provides it in range, and the copy its owner uses.
type probe struct {
	peer     row
	provided bool
	owner    ownerCopy
}

type served struct {
	r row
	n *node
}

// hoistPass is one pass of bun 1.4's tree builder.
type hoistPass struct {
	*hoister
	g            *graph
	walked       map[*node]bool
	served       []served
	pending      map[string][]row
	lateBound    bool
	bundlePlaced bool
	probes       []probe
	regular      map[*node]bool
}

// maxPasses bounds the passes a lockfile takes before the builder gives
// up; bun has no bound.
const maxPasses = 20

// hoist14 lays the graph out as bun 1.4 does: it hoists again while a
// pass binds a peer anew, then binds peers whose package no folder holds
// to a printed copy.
func (g *graph) hoist14() (*hoister, error) {
	for pass := 0; ; pass++ {
		if pass == maxPasses {
			return nil, unsupported("bun's hoisting does not settle")
		}
		p := &hoistPass{hoister: &hoister{root: g.root}, g: g, walked: map[*node]bool{}, pending: map[string][]row{}}
		if err := p.subtree14(-1, nil, 0); err != nil {
			return nil, err
		}
		for len(p.queue) > 0 {
			f := p.queue[0]
			p.queue = p.queue[1:]
			r := f.row
			if err := p.subtree14(f.tree, &r, f.hoistRoot); err != nil {
				return nil, err
			}
		}
		if p.bindServed() {
			p.lateBound = true
		}
		if !p.lateBound {
			if g.rebindPrinted(p.hoister) {
				continue
			}
			return p.hoister, nil
		}
	}
}

// peerByVersion is the copy bun binds a required peer to before it is
// placed: the highest version of the name in its range, or nil.
func (g *graph) peerByVersion(d Dep, ok func(*node) bool) *node {
	if d.Behavior&Peer == 0 || d.Behavior.isOptionalPeer() || d.Behavior&Bundled != 0 {
		return nil
	}
	if _, over := g.overrides[d.Name]; over {
		return nil
	}
	r, valid := parseRange(d.Range)
	if !valid {
		return nil
	}
	for _, c := range g.byName[d.Name] {
		if g.alive != nil && !g.alive[c] {
			continue
		}
		if r.Satisfies(c.semver) && (ok == nil || ok(c)) {
			return c
		}
	}
	return nil
}

func (p *hoistPass) bindPeer(r row) bool {
	if n := p.g.peerByVersion(r.dep(), nil); n != nil {
		r.owner.res[r.index] = n
		return true
	}
	return false
}

// alwaysLinked reports whether every install links d: it is neither an
// optional dependency (an optional peer is not one) nor bundled.
func alwaysLinked(d Dep) bool {
	return d.Behavior&Bundled == 0 && (d.Behavior&Optional == 0 || d.Behavior&Peer != 0)
}

// subtree14 is bun 1.4's processSubtree.
func (p *hoistPass) subtree14(parent int, edge *row, hoistRoot int) error {
	t := &tree{id: len(p.trees), parent: parent, placed: map[string]row{}}
	n := p.root
	if edge == nil {
		t.parent = -1
	} else {
		n = edge.target()
		t.owner, t.index = edge.owner, edge.index
		pt := p.trees[parent]
		t.depth = pt.depth + 1
		t.path = edge.dep().Name
		if pt.path != "" {
			t.path = pt.path + "/" + t.path
		}
		if t.depth > 64 {
			return unsupported("%s nests too deep", n.label())
		}
	}
	if n == nil || len(n.deps) == 0 {
		return nil
	}
	if edge != nil && edge.dep().Behavior&Workspace == 0 && n.pkg != nil && n.pkg.Workspace {
		for id := parent; id >= 0; id = p.trees[id].parent {
			o := p.trees[id]
			if o.owner != nil && o.owner.res[o.index] == n {
				return nil
			}
		}
	}
	p.trees = append(p.trees, t)
	firstWalk := !p.walked[n]
	p.walked[n] = true
	for _, r := range sortedRows(n) {
		bound := p.bindPeer(r)
		pkg := r.target()
		d := r.dep()
		var res hoisted
		switch {
		case d.Behavior&Bundled != 0:
			p.bundlePlaced = true
			res = hoisted{kind: placeAt, id: t.id, bundled: true}
		case pkg == nil && d.Behavior&Peer == 0:
			continue
		default:
			res = p.hoist14(t.id, hoistRoot, pkg, r, true)
		}
		staysOn := func(x *node) bool {
			return firstWalk && !p.bundlePlaced && p.hoist14(t.id, hoistRoot, x, r, true).kind == placeHoisted
		}
		switch res.kind {
		case placeHoisted, placeLoop:
		case placeServed:
			if firstWalk && bound {
				p.served = append(p.served, served{r, res.n})
			}
		case placeResolve:
			if firstWalk || !d.Behavior.isOptionalPeer() {
				r.owner.res[r.index] = res.n
				if !staysOn(res.n) {
					p.lateBound = true
				}
			}
		case placeReplace:
			if res.row.dep().Behavior&Workspace != 0 {
				return unsupported("%s is a dependency and a workspace", d.Name)
			}
			p.lateBound = true
			res.row.owner.res[res.row.index] = pkg
			p.bindPending(d.Name, pkg)
			dest := p.trees[res.id]
			for i := range dest.rows {
				if dest.rows[i] == res.row {
					dest.rows[i] = r
				}
			}
			if dest.placed[d.Name] == res.row {
				dest.placed[d.Name] = r
			}
			if len(pkg.deps) > 0 {
				p.queue = append(p.queue, fill{res.id, r, hoistRoot})
			}
		case placeRebind:
			if firstWalk {
				r.owner.res[r.index] = res.n
				if !staysOn(res.n) {
					p.lateBound = true
				}
			}
		case placeLater:
			p.pending[d.Name] = append(p.pending[d.Name], r)
		case placeAt:
			if d.Behavior&Peer != 0 && !res.bundled {
				own := -1
				for j, o := range n.deps {
					if o.Name == d.Name && o.Behavior&Peer == 0 && n.res[j] != nil {
						own = j
						break
					}
				}
				if own >= 0 {
					o, on := n.deps[own], n.res[own]
					if firstWalk && bound && alwaysLinked(o) && inRange(d, on) {
						p.served = append(p.served, served{r, on})
					}
					continue
				}
			}
			dest := p.trees[res.id]
			dest.rows = append(dest.rows, r)
			if _, exists := dest.placed[d.Name]; !exists {
				dest.placed[d.Name] = r
			}
			if pkg != nil && len(pkg.deps) > 0 {
				root := hoistRoot
				if res.bundled {
					root = res.id
				}
				p.queue = append(p.queue, fill{res.id, r, root})
			}
		}
	}
	if len(t.rows) == 0 && t.id == len(p.trees)-1 {
		p.trees = p.trees[:len(p.trees)-1]
	}
	return nil
}

func (p *hoistPass) bindPending(name string, n *node) {
	for _, r := range p.pending[name] {
		r.owner.res[r.index] = n
	}
	delete(p.pending, name)
}

// hoist14 is bun 1.4's hoistDependency: where row r, resolved to pkg,
// goes from folder self.
func (p *hoistPass) hoist14(self, hoistRoot int, pkg *node, r row, asDefined bool) hoisted {
	t := p.trees[self]
	d := r.dep()
	if !asDefined && len(p.probes) > 0 && p.hiddenBy(self) {
		return hoisted{kind: placeLoop}
	}
	if placed, ok := t.placed[d.Name]; ok {
		pd := placed.dep()
		res := placed.target()
		switch {
		case res == nil && pd.Behavior&Bundled != 0:
			return hoisted{kind: placeLoop}
		case res == nil && pkg == nil:
			return hoisted{kind: placeLater}
		case res == nil:
			return hoisted{kind: placeReplace, id: self, row: placed}
		case pkg == nil:
			return hoisted{kind: placeResolve, n: res}
		case res == pkg:
			return hoisted{kind: placeHoisted}
		}
		if placed.owner == r.owner {
			if pd.Behavior&Workspace != 0 {
				return hoisted{kind: placeReplace, id: self, row: placed}
			}
			if d.Behavior&Peer != 0 && !d.Behavior.isOptionalPeer() && alwaysLinked(pd) && inRange(d, res) {
				return hoisted{kind: placeServed, n: res}
			}
			return hoisted{kind: placeHoisted}
		}
		if d.Behavior&Peer != 0 {
			dedupe := hoisted{kind: placeHoisted}
			if d.Behavior.isOptionalPeer() {
				dedupe = hoisted{kind: placeRebind, n: res}
			}
			isRoot := placed.owner == p.root
			if inRange(d, res) {
				if !d.Behavior.isOptionalPeer() && ((isRoot && alwaysLinked(pd)) || ownShares(r, res)) {
					return hoisted{kind: placeServed, n: res}
				}
				return dedupe
			}
			if isRoot {
				return dedupe
			}
		}
		return hoisted{kind: placeLoop}
	}
	if t.parent >= 0 && self != hoistRoot {
		if asDefined {
			p.beginProbes(r.owner, pkg, d.Behavior&Peer != 0)
		}
		x := p.hoist14(t.parent, hoistRoot, pkg, r, false)
		if !asDefined || x.kind != placeLoop {
			return x
		}
	}
	if self == hoistRoot {
		if !asDefined && p.hoistRootResolvesElsewhere(self, pkg, d.Name) {
			return hoisted{kind: placeLoop}
		}
		if t.owner != nil && t.owner.res[t.index] == pkg && t.owner.deps[t.index].Name == d.Name {
			return hoisted{kind: placeHoisted}
		}
	}
	return hoisted{kind: placeAt, id: self}
}

// ownShares reports whether the package that lists peer r has its own
// dependency of the name, always installed, on n.
func ownShares(r row, n *node) bool {
	if r.dep().Behavior.isOptionalPeer() {
		return false
	}
	for j, o := range r.owner.deps {
		if o.Name == r.dep().Name && o.Behavior&Peer == 0 && alwaysLinked(o) && r.owner.res[j] == n {
			return true
		}
	}
	return false
}

// probed reports whether d is a peer bun's probes follow: one with a
// version range.
func probed(d Dep) bool {
	if d.Behavior&Peer == 0 {
		return false
	}
	_, ok := parseRange(d.Range)
	return ok
}

// beginProbes lists the peers of pkg, about to be hoisted out of owner's
// folder, that a folder above could serve with another copy.
func (p *hoistPass) beginProbes(owner, pkg *node, forPeer bool) {
	p.probes = p.probes[:0]
	if pkg == nil || pkg.pkg == nil || pkg.pkg.Workspace {
		return
	}
	for i, peer := range pkg.deps {
		if !probed(peer) {
			continue
		}
		regular := false
		for _, o := range pkg.deps {
			if o.Name == peer.Name && o.Behavior&Peer == 0 {
				regular = true
				break
			}
		}
		if regular {
			continue
		}
		var copy *node
		for j, o := range owner.deps {
			if o.Name == peer.Name && o.Behavior&Peer == 0 && owner.res[j] != nil {
				copy = owner.res[j]
				break
			}
		}
		listed := !peer.Behavior.isOptionalPeer()
		if copy != nil {
			listed = inRange(peer, copy)
		}
		if !listed {
			continue
		}
		var used ownerCopy
		switch {
		case forPeer:
		case copy != nil:
			used.n = copy
		default:
			for _, o := range owner.deps {
				if o.Name == peer.Name && !o.Behavior.isOptionalPeer() {
					used.firstAbove = true
					break
				}
			}
		}
		p.probes = append(p.probes, probe{peer: row{pkg, i}, provided: copy != nil, owner: used})
	}
}

// hiddenBy reports whether folder id's copy of a probed peer keeps the
// package out: an out-of-range copy of a required peer its owner
// provides, or a copy other than its owner's that only a peer installed.
func (p *hoistPass) hiddenBy(id int) bool {
	t := p.trees[id]
	for i := 0; i < len(p.probes); {
		pr := &p.probes[i]
		peer := pr.peer.dep()
		placed, ok := t.placed[peer.Name]
		if !ok || placed.target() == nil {
			i++
			continue
		}
		held := placed.target()
		optional := peer.Behavior.isOptionalPeer()
		switch {
		case inRange(peer, held):
			switch {
			case pr.owner.n != nil && pr.owner.n != held:
				if !p.regularTargets()[held] {
					return true
				}
				pr.owner = ownerCopy{}
			case pr.owner.firstAbove:
				pr.owner = ownerCopy{n: held}
			}
			pr.provided = pr.provided || !optional
			i++
		case pr.provided && !optional:
			return true
		default:
			last := len(p.probes) - 1
			p.probes[i] = p.probes[last]
			p.probes = p.probes[:last]
		}
	}
	return false
}

// regularTargets are the packages a dependency other than a peer
// resolves to.
func (p *hoistPass) regularTargets() map[*node]bool {
	if p.regular != nil {
		return p.regular
	}
	p.regular = map[*node]bool{}
	for _, n := range p.g.live() {
		for i, d := range n.deps {
			if d.Behavior&Peer == 0 && n.res[i] != nil {
				p.regular[n.res[i]] = true
			}
		}
	}
	return p.regular
}

// hoistRootResolvesElsewhere reports whether a dependency on name inside
// the bundle at folder root resolves to a package other than pkg, which
// a copy of pkg at the bundle's top would shadow.
func (p *hoistPass) hoistRootResolvesElsewhere(root int, pkg *node, name string) bool {
	if pkg == nil || p.trees[root].parent < 0 {
		return false
	}
	elsewhere := func(o *node) bool {
		for j, d := range o.deps {
			if d.Name != name || d.Behavior&Bundled != 0 {
				continue
			}
			to := p.g.peerByVersion(d, nil)
			if to == nil {
				to = o.res[j]
			}
			if to != pkg {
				return true
			}
		}
		return false
	}
	nested := func(id int, owner *node) []*node {
		var out []*node
		for _, r := range p.trees[id].rows {
			if r.owner == owner && r.dep().Behavior&Bundled == 0 && r.target() != nil {
				out = append(out, r.target())
			}
		}
		return out
	}
	rt := p.trees[root]
	owner := rt.owner.res[rt.index]
	if elsewhere(owner) {
		return true
	}
	ns := nested(root, owner)
	for _, n := range ns {
		if elsewhere(n) {
			return true
		}
	}
	if len(ns) == 0 {
		return false
	}
	type scoped struct {
		id    int
		owner *node
	}
	scope := []scoped{{root, owner}}
	for id := root + 1; id < len(p.trees); id++ {
		tr := p.trees[id]
		var parentOwner *node
		for _, s := range scope {
			if s.id == tr.parent {
				parentOwner = s.owner
				break
			}
		}
		if parentOwner == nil || tr.owner != parentOwner || tr.owner.deps[tr.index].Behavior&Bundled != 0 {
			continue
		}
		treeOwner := tr.owner.res[tr.index]
		for _, n := range nested(id, treeOwner) {
			if elsewhere(n) {
				return true
			}
		}
		scope = append(scope, scoped{id, treeOwner})
	}
	return false
}

// bindServed binds each peer a pass recorded as served to its copy,
// unless the peer is a row of some folder. It reports whether a package
// goes with that: one nothing resolves to any more.
func (p *hoistPass) bindServed() bool {
	if len(p.served) == 0 {
		return false
	}
	rows, printed := map[row]bool{}, map[*node]bool{}
	for _, t := range p.trees {
		for _, r := range t.rows {
			printed[r.target()] = true
			if r.dep().Behavior&Peer != 0 {
				rows[r] = true
			}
		}
	}
	was := map[*node]bool{}
	for _, s := range p.served {
		if rows[s.r] {
			continue
		}
		if n := s.r.target(); n != nil && n != s.n && !printed[n] && p.g.alive[n] {
			was[n] = true
		}
		if s.r.owner.loaded && s.r.target() != s.n {
			p.g.note(lockedRebinds, s.r)
		}
		s.r.owner.res[s.r.index] = s.n
	}
	return p.g.drop(was)
}

// drop takes the packages of was that nothing resolves to any more out of
// the graph, and reports whether there was one.
func (g *graph) drop(was map[*node]bool) bool {
	for _, n := range g.live() {
		for _, t := range n.res {
			delete(was, t)
		}
	}
	for n := range was {
		delete(g.alive, n)
	}
	return len(was) > 0
}

// rebindPrinted binds a peer whose package no folder holds to the
// highest printed copy in its range, as a reload of the lockfile would, and
// reports whether a package goes with that.
func (g *graph) rebindPrinted(h *hoister) bool {
	was := map[*node]bool{}
	printed := map[*node]bool{}
	for _, t := range h.trees {
		for _, r := range t.rows {
			if n := r.target(); n != nil {
				printed[n] = true
			}
		}
	}
	for _, n := range g.live() {
		for i, d := range n.deps {
			t := n.res[i]
			if t == nil || t.pkg == nil || t.pkg.Workspace || printed[t] || d.Behavior&Peer == 0 {
				continue
			}
			if c := g.peerByVersion(d, func(c *node) bool { return printed[c] }); c != nil {
				if g.alive[t] {
					was[t] = true
				}
				n.res[i] = c
			}
		}
	}
	return g.drop(was)
}

// live lists the root, the workspaces, and the packages alive after
// bun's clean.
func (g *graph) live() []*node {
	var out []*node
	for _, n := range g.all() {
		if n == g.root || g.alive == nil || g.alive[n] {
			out = append(out, n)
		}
	}
	return out
}

// loadPeers14 binds peers as bun 1.4 loads bun.lock: an optional peer to
// what a walk from the package's keys gives it, a copy out of range first,
// else the last key's, and a required peer to the path walk's copy when that
// is in its range, else to the highest that is.
func (g *graph) loadPeers14() {
	for _, n := range g.all() {
		for i, d := range n.deps {
			switch {
			case d.Behavior.isOptionalPeer():
				if n.res[i] == nil && !(n.optMiss[i] && n.optOut[i] != nil) {
					n.res[i] = cmp.Or(n.optOut[i], n.optLast[i])
				}
			case d.Behavior&Peer != 0:
				if c := g.peerByVersion(d, nil); c != nil && (n.split[i] || !inRange(d, n.res[i])) {
					n.res[i] = c
				} else if n.split[i] {
					n.res[i] = n.last[i]
				}
				delete(n.split, i)
			}
		}
	}
	g.held = map[*node]bool{}
	for _, n := range g.all() {
		for i, t := range n.res {
			if t != nil && !g.weak(n.deps[i], t) {
				g.held[t] = true
			}
		}
	}
}

// weak reports whether a peer edge to t does not keep t in bun's clean:
// an optional peer, or a required peer out of its range.
func (g *graph) weak(d Dep, t *node) bool {
	if d.Behavior&Peer == 0 {
		return false
	}
	if d.Behavior.isOptionalPeer() {
		return true
	}
	if _, over := g.overrides[d.Name]; over {
		return false
	}
	r, ok := parseRange(d.Range)
	return ok && t.pkg != nil && !t.pkg.Workspace && !r.Satisfies(t.semver)
}

// clean14 is bun's clean after an install: the packages the root reaches
// stay, a weak peer keeps its package only when nothing held it at load
// or when it is the last of its name, and a weak peer whose package goes
// is unbound.
func (g *graph) clean14() {
	g.alive = map[*node]bool{g.root: true}
	type edge struct {
		n *node
		i int
	}
	var weak []edge
	var visit func(n *node)
	visit = func(n *node) {
		for i, t := range n.res {
			if t == nil {
				continue
			}
			if g.weak(n.deps[i], t) && (g.held[t] || !t.loaded) {
				weak = append(weak, edge{n, i})
				continue
			}
			if !g.alive[t] {
				g.alive[t] = true
				visit(t)
			}
		}
	}
	visit(g.root)
	for {
		found := false
		for k, e := range weak {
			t := e.n.res[e.i]
			if g.alive[t] || e.n.deps[e.i].Behavior.isOptionalPeer() || g.anyAlive(t.pkg.Name) {
				continue
			}
			weak = append(weak[:k], weak[k+1:]...)
			g.alive[t] = true
			visit(t)
			found = true
			break
		}
		if !found {
			break
		}
	}
	for _, e := range weak {
		if !g.alive[e.n.res[e.i]] {
			e.n.res[e.i] = nil
		}
	}
}

func (g *graph) anyAlive(name string) bool {
	for _, c := range g.byName[name] {
		if g.alive[c] {
			return true
		}
	}
	for _, m := range g.members {
		if m.pkg.Name == name && g.alive[m] {
			return true
		}
	}
	return false
}

// checkPeers14 refuses a peer bound to a workspace, which bun binds by
// rules the builder does not follow.
func (g *graph) checkPeers14() error {
	for _, n := range g.live() {
		for i, d := range n.deps {
			if d.Behavior&Peer != 0 && n.res[i] != nil && n.res[i].pkg != nil && n.res[i].pkg.Workspace {
				return unsupported("%s's peer %s is a workspace", n.label(), d.Name)
			}
		}
	}
	return nil
}
