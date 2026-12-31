package bunlock

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// The peers of new packages, as bun 1.4 and 1.5 resolve them once the
// other dependencies are. A copy in the tree in the peer's range serves it.
// A package above the one that asks and that depends on the name provides it,
// in range or not. What is left bun installs: first for the packages that
// dependencies reach, one version for each name, then for those that came
// only for a peer, each on its own.

// resolvePeers14 resolves the peers of the packages the graph did not have
// before, and of the packages those bring.
func (g *graph) resolvePeers14(ctx context.Context) error {
	g.beside, g.tops = map[*node]bool{}, map[*node]bool{}
	settled := map[*node]bool{}
	tops, err := g.sharedPeers(ctx, settled)
	for err == nil && len(tops) > 0 {
		g.note(peersInstalled, row{})
		if err = g.resolveNew(ctx, slices.Clone(tops)); err != nil {
			break
		}
		slices.SortStableFunc(tops, byNodeName)
		had := len(g.appended)
		for _, top := range tops {
			if err = g.ownPeers(ctx, top, settled); err != nil {
				return err
			}
		}
		tops = slices.Clone(g.appended[had:])
	}
	return err
}

// byNodeName orders packages by name, then version.
func byNodeName(a, b *node) int {
	return cmp.Or(strings.Compare(a.name(), b.name()), npmsemver.Compare(a.semver, b.semver))
}

// ownPeers resolves the peers of top, a package installed for a peer, and
// then those of the new packages its dependencies reach, each on its own.
func (g *graph) ownPeers(ctx context.Context, top *node, settled map[*node]bool) error {
	g.tops[top] = true
	settled[top] = true
	each := func(n *node, up map[*node][]row) error {
		for _, r := range g.openPeers(n) {
			if g.serve(r, up, top) {
				continue
			}
			if err := g.installPeer(ctx, r); err != nil {
				return err
			}
			g.beside[r.target()] = true
		}
		return nil
	}
	if err := each(top, g.dependents(true)); err != nil {
		return err
	}
	up := g.dependents(true)
	for _, n := range g.regularly(top) {
		if n.pkg == nil || n.pkg.Workspace || n.loaded || settled[n] {
			continue
		}
		settled[n] = true
		if err := each(n, up); err != nil {
			return err
		}
	}
	return nil
}

// sharedPeers resolves the peers of the new packages that dependencies
// reach from the root, together with what the other packages there ask for: a
// name gets one version, the pick of one of the packages asking, or of one
// with a copy already, that suits them all. When none does, the copy that suits one of them stays, else the
// first by name gets its pick, and the others take that copy out of range.
// It returns the packages it installed.
func (g *graph) sharedPeers(ctx context.Context, settled map[*node]bool) ([]*node, error) {
	had := len(g.appended)
	up := g.dependents(false)
	asks := map[string][]row{} // unserved, by name
	served := map[string][]row{}
	unmet := map[string][]row{} // of loaded packages, by name
	exposed := map[string]map[*node]bool{}
	var names []string
	for _, n := range g.regularly(g.root) {
		if n.pkg == nil || n.pkg.Workspace {
			continue
		}
		open := !n.loaded
		settled[n] = true
		for _, r := range g.openPeers(n) {
			d := r.dep()
			if open && !g.serve(r, up, g.root) {
				if len(asks[d.Name]) == 0 {
					names = append(names, d.Name)
				}
				asks[d.Name] = append(asks[d.Name], r)
				continue
			}
			if exposed[d.Name] == nil {
				exposed[d.Name] = g.exposed(d.Name)
			}
			if exposed[d.Name][n] {
				if g.highestSatisfying(d) != nil {
					served[d.Name] = append(served[d.Name], r)
				} else if n.loaded {
					unmet[d.Name] = append(unmet[d.Name], r)
				}
			}
		}
	}
	slices.Sort(names)
	for _, name := range names {
		rows := asks[name]
		suits := func(m *Manifest) bool {
			v, err := npmsemver.Parse(m.Version)
			if err != nil {
				return false
			}
			for _, r := range slices.Concat(rows, served[name], unmet[name]) {
				if rng, ok := parseRange(r.dep().Range); !ok || !rng.Satisfies(v) {
					return false
				}
			}
			return true
		}
		doc, err := g.packument(ctx, name)
		if err != nil {
			return nil, err
		}
		chosen, version := rows[0], ""
		for _, r := range slices.Concat(rows, served[name]) {
			if _, ok := parseRange(r.dep().Range); !ok {
				return nil, unsupported("%s's peer %s has range %q", r.owner.label(), name, r.dep().Range)
			}
			m, err := pick(doc, r.dep().Range, g.rel)
			if err != nil {
				return nil, err
			}
			if m != nil && suits(m) {
				chosen, version = r, m.Version
				break
			}
		}
		found := version != ""
		var to *node
		if found && chosen.target() != nil {
			// The pick of a peer a lower copy serves comes beside that.
			d := chosen.dep()
			d.Range = version
			was := maps.Clone(g.pinned)
			if to, err = g.resolve(ctx, chosen.owner, d); err != nil {
				return nil, err
			}
			g.pinned = was // no project or package asks for it exactly
		} else if !found && len(served[name]) > 0 {
			to = g.highestSatisfying(served[name][0].dep())
		} else {
			if err := g.installPeer(ctx, chosen); err != nil {
				return nil, err
			}
			to = chosen.target()
			if !found {
				g.note(noneSuits, chosen)
			}
		}
		for _, r := range rows {
			if r.target() == nil {
				r.owner.res[r.index] = to
			}
		}
		g.beside[to] = true
	}
	return slices.Clone(g.appended[had:]), nil
}

// openPeers are n's required peers.
func (g *graph) openPeers(n *node) []row {
	var out []row
	for _, r := range sortedRows(n) {
		d := r.dep()
		if _, over := g.overrides[d.Name]; d.Behavior&Peer != 0 && !d.Behavior.isOptionalPeer() && !over {
			out = append(out, r)
		}
	}
	return out
}

// serve binds peer r to the highest copy in its range, else to the copy a
// package above provides, and reports whether there was one.
func (g *graph) serve(r row, up map[*node][]row, top *node) bool {
	to := g.highestSatisfying(r.dep())
	if to == nil {
		to = g.provider(r.owner, r.dep().Name, up, top)
	}
	if to == nil {
		return false
	}
	r.owner.res[r.index] = to
	return true
}

// installPeer binds peer r to the registry's pick for its range. A peer no
// version suits stays unbound.
func (g *graph) installPeer(ctx context.Context, r row) error {
	d := r.dep()
	if _, ok := parseRange(d.Range); ok {
		doc, err := g.packument(ctx, d.Name)
		if err != nil {
			return err
		}
		m, err := pick(doc, d.Range, g.rel)
		if err != nil {
			return err
		}
		if m == nil {
			g.unmet[r] = true
			return nil
		}
	}
	n, err := g.resolve(ctx, r.owner, d)
	if err != nil {
		return err
	}
	r.owner.res[r.index] = n
	return nil
}

// brought adds to under the packages that only at brings.
func (g *graph) brought(at *node, under map[*node]bool) {
	seen := map[*node]bool{at: true}
	var walk func(n *node)
	walk = func(n *node) {
		seen[n] = true
		for i, t := range n.res {
			if t != nil && !seen[t] && !n.deps[i].Behavior.isOptionalPeer() {
				walk(t)
			}
		}
	}
	walk(g.root)
	for _, n := range g.regularly(at) {
		if n == at || !seen[n] {
			under[n] = true
		}
	}
}

// dependents are the dependencies on each package, with or without peers.
func (g *graph) dependents(peers bool) map[*node][]row {
	up := map[*node][]row{}
	seen := map[*node]bool{}
	var walk func(n *node)
	walk = func(n *node) {
		seen[n] = true
		for i, t := range n.res {
			b := n.deps[i].Behavior
			if b&Peer != 0 && !b.isOptionalPeer() && !n.loaded {
				if c := g.highestSatisfying(n.deps[i]); c != nil {
					t = c // as it binds in the end
				}
			}
			if t == nil || b.isOptionalPeer() || b&Peer != 0 && !peers {
				continue
			}
			up[t] = append(up[t], row{n, i})
			if !seen[t] {
				walk(t)
			}
		}
	}
	walk(g.root)
	return up
}

// provider is the copy of name that a package above n depends on, or is. A
// package installed for a peer sits beside the one that asks for it, so
// that one's dependencies provide it nothing, and what only that package
// brings is not above it. Past the first round (top is not the root) the
// peers of the packages above provide too.
func (g *graph) provider(n *node, name string, up map[*node][]row, top *node) *node {
	asker := map[*node]bool{}
	seen, under := map[*node]bool{n: true}, map[*node]bool{}
	queue := []*node{n}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if g.tops[at] {
			g.brought(at, under)
		}
		for _, r := range up[at] {
			if r.dep().Behavior&Peer != 0 && !at.loaded && g.beside[at] && inRange(r.dep(), at) {
				asker[r.owner] = true
			}
		}
		for _, r := range up[at] {
			peer := r.dep().Behavior&Peer != 0
			if !peer && under[r.owner] || peer && !at.loaded && !(g.beside[at] && inRange(r.dep(), at)) {
				continue
			}
			if r.owner != n && r.owner.name() == name && (!peer || !at.loaded) {
				return r.owner
			}
			if r.owner != n && !asker[r.owner] && !peer {
				peers := top != g.root || r.owner.isProject()
				for i, d := range r.owner.deps {
					if d.Name == name && r.owner.res[i] != nil && (d.Behavior&Peer == 0 || peers && !d.Behavior.isOptionalPeer()) {
						return r.owner.res[i]
					}
				}
			}
			if !seen[r.owner] {
				seen[r.owner] = true
				queue = append(queue, r.owner)
			}
		}
	}
	return nil
}

// isProject reports whether n is the root or a workspace, whose own peers
// are installed beside its other dependencies.
func (n *node) isProject() bool {
	return n.pkg == nil || n.pkg.Workspace
}

// exposed are the packages dependencies other than peers reach from the
// root past none that provides name.
func (g *graph) exposed(name string) map[*node]bool {
	seen := map[*node]bool{g.root: true}
	queue := []*node{g.root}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n.name() == name || slices.ContainsFunc(n.deps, func(d Dep) bool {
			return d.Name == name && (d.Behavior&Peer == 0 || n.isProject() && !d.Behavior.isOptionalPeer())
		}) {
			continue
		}
		for i, t := range n.res {
			if t != nil && !seen[t] && n.deps[i].Behavior&Peer == 0 {
				seen[t] = true
				queue = append(queue, t)
			}
		}
	}
	return seen
}

// regularly lists the packages that dependencies other than peers reach from
// top, by name.
func (g *graph) regularly(top *node) []*node {
	seen := map[*node]bool{}
	var out []*node
	var walk func(n *node)
	walk = func(n *node) {
		seen[n] = true
		out = append(out, n)
		for i, t := range n.res {
			if t != nil && !seen[t] && n.deps[i].Behavior&Peer == 0 {
				walk(t)
			}
		}
	}
	walk(top)
	slices.SortStableFunc(out, byNodeName)
	return out
}

// A sign is something a build did that alone is as bun does, and of which
// a few together are not.
type sign int

const (
	tookLower       sign = iota // a range took a copy below the registry's pick
	newFollows                  // a new package has the old copy of a moved dependency
	optionalFollows             // an optional peer out of range follows a moved dependency
	lockedMoves                 // a locked package's peer moves to another copy
	lockedRebinds               // the same, once the packages are placed
	peersInstalled              // a package was installed for a peer
	noneSuits                   // no version suits all who ask, and one is installed
	passedLocked                // a range of theirs took a new copy above a locked one
	deduped                     // a new package takes another new version of a dependency
)

func (g *graph) note(s sign, r row) {
	if _, ok := g.saw[s]; !ok {
		g.saw[s] = r
	}
}

// checkUnsure refuses the builds in which bun gave a package another copy
// than the builder in random projects, though in few of them.
func (g *graph) checkUnsure() error {
	for _, c := range [][2]sign{
		{newFollows, newFollows},
		{optionalFollows, tookLower},
		{optionalFollows, lockedRebinds},
		{deduped, peersInstalled},
		{passedLocked, peersInstalled},
		{noneSuits, lockedMoves},
	} {
		r, ok := g.saw[c[0]]
		if _, both := g.saw[c[1]]; ok && both {
			return unsupported("bun may give %s another copy of %s", r.owner.label(), r.dep().Name)
		}
	}
	// An optional peer in range of different copies from one key of the
	// package to the next.
	for _, n := range g.live() {
		for i, t := range n.optRes {
			if t != n.optLast[i] && n.optOut[i] == nil && n.res[i] != nil {
				return unsupported("bun may give %s another copy of %s", n.label(), n.deps[i].Name)
			}
		}
	}
	return nil
}
