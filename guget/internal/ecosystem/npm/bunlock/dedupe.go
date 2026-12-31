package bunlock

import (
	"maps"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// binding is the package each dependency of each node is bound to.
type binding map[*node][]*node

// dedupeEdge is dependency i of owner.
type dedupeEdge struct {
	owner *node
	i     int
}

// deduper collapses the versions resolved in this build onto the fewest
// that serve the packages depending on them, as bun does once everything is
// resolved. A project's own dependencies and those on a package bun.lock
// had stay.
type deduper struct {
	g     *graph
	names []string // the names with a new version and another one
	// closed are versions no dependency may move onto: only a package the
	// move itself removed asked for them.
	closed map[*node]bool
}

// dedupe rebinds the graph's dependencies and reports whether any moved.
func (g *graph) dedupe() bool {
	d := &deduper{g: g, closed: map[*node]bool{}}
	fresh := map[string]bool{}
	for _, n := range g.appended {
		fresh[n.pkg.Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(fresh)) {
		if len(g.byName[name]) > 1 {
			d.names = append(d.names, name)
		}
	}
	if len(d.names) == 0 {
		return false
	}
	first := binding{}
	for _, n := range g.all() {
		first[n] = n.res
	}
	// What a locked copy brings that a new one was taken over counts at first.
	initial := d.reachable(first, g.alt)
	var cur binding
	for {
		live := initial
		cur = first
		for {
			cur = d.settle(cur, live)
			after := d.reachable(cur, nil)
			if maps.Equal(after, live) {
				break
			}
			live = after
		}
		held := map[*node]bool{}
		for n := range live {
			for i, t := range first[n] {
				if b := n.deps[i].Behavior; b&Bundled == 0 && (b&Peer == 0 || !n.loaded || t == nil || t.loaded) {
					held[t] = true
				}
			}
		}
		before := len(d.closed)
		for _, name := range d.names {
			for _, v := range g.byName[name] {
				if live[v] && !held[v] {
					d.closed[v] = true
				}
			}
		}
		if len(d.closed) == before {
			break
		}
	}
	moved := false
	for _, n := range g.all() {
		res, ok := cur[n]
		if !ok {
			continue
		}
		for i, t := range res {
			if n.res[i] != t {
				moved = true
				g.note(deduped, row{n, i})
			}
		}
		n.res = res
	}
	return moved
}

// reachable are the packages the projects reach through b, and through also.
func (d *deduper) reachable(b binding, also map[row]*node) map[*node]bool {
	seen := map[*node]bool{}
	var walk func(n *node)
	walk = func(n *node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		for i, t := range b[n] {
			if n.deps[i].Behavior&Bundled == 0 {
				walk(t)
				walk(also[row{n, i}])
			}
		}
	}
	walk(d.g.root)
	for _, m := range d.g.memberList() {
		walk(m)
	}
	return seen
}

// settle votes until the packages that voted are those that stay: one the
// outcome removes has no say.
func (d *deduper) settle(cur binding, live map[*node]bool) binding {
	voters := maps.Clone(live)
	var best binding
	for {
		next, voted := d.vote(cur, live, voters)
		after := d.reachable(next, nil)
		for n := range after {
			if !voters[n] {
				if best != nil {
					return best
				}
				return next
			}
		}
		gone := false
		for n := range voted {
			if !after[n] {
				delete(voters, n)
				gone = true
			}
		}
		if !gone {
			return next
		}
		best = next
	}
}

// vote binds the dependencies of voters on each name to the fewest live
// versions of it that allow them all.
func (d *deduper) vote(cur binding, live, voters map[*node]bool) (binding, map[*node]bool) {
	next, voted := binding{}, map[*node]bool{}
	edges := map[string][]dedupeEdge{}
	for _, n := range d.g.all() {
		next[n] = slices.Clone(cur[n])
		if !voters[n] {
			continue
		}
		for i, t := range cur[n] {
			if t != nil && t.pkg != nil && !t.pkg.Workspace && n.deps[i].Behavior&Bundled == 0 && slices.Contains(d.names, t.pkg.Name) {
				edges[t.pkg.Name] = append(edges[t.pkg.Name], dedupeEdge{n, i})
				voted[n] = true
			}
		}
	}
	for _, name := range d.names {
		var candidates []*node // highest version first
		for _, c := range d.g.byName[name] {
			if live[c] {
				candidates = append(candidates, c)
			}
		}
		if len(candidates) > 1 {
			d.voteOn(candidates, edges[name], cur, next)
		}
	}
	return next, voted
}

func (d *deduper) voteOn(candidates []*node, edges []dedupeEdge, cur, next binding) {
	allows := make([][]bool, len(edges)) // edge -> candidate
	movable := make([]bool, len(edges))
	required := make([]bool, len(candidates))
	canMove := false
	for e, edge := range edges {
		dep := edge.owner.deps[edge.i]
		at := slices.Index(candidates, cur[edge.owner][edge.i])
		allows[e] = make([]bool, len(candidates))
		project := edge.owner.isProject()
		if was := d.g.before[row{edge.owner, edge.i}]; was != nil {
			// A project's peer still has the copy it had.
			if c := slices.Index(candidates, was); c >= 0 {
				at = c
			}
		}
		var r npmsemver.Range
		ranged := false
		if !project && !candidates[at].loaded {
			r, ranged = parseRange(d.g.want(dep))
		}
		if ranged {
			for c, n := range candidates {
				if (c == at || !d.closed[n]) && r.Satisfies(n.semver) {
					allows[e][c], movable[e] = true, true
					canMove = canMove || c != at
				}
			}
			if !movable[e] && dep.Behavior&Peer != 0 {
				// A peer no version suits follows the others.
				movable[e], canMove = true, true
				for c, n := range candidates {
					allows[e][c] = c == at || !d.closed[n]
				}
			}
		}
		if !movable[e] {
			allows[e][at], required[at] = true, true
		}
	}
	if !canMove {
		return
	}
	stays := cover(allows, required)
	place := func(e int, among []bool) int {
		for c := range candidates {
			if among[c] && allows[e][c] {
				return c
			}
		}
		return -1
	}
	for e, edge := range edges {
		if !movable[e] {
			continue
		}
		to := -1
		if !edge.owner.loaded && edge.owner.deps[edge.i].Behavior&Peer == 0 {
			// A new package was resolved before all versions were known: it
			// prefers one that stays whatever else is resolved.
			if to = place(e, required); to < 0 {
				to = place(e, stays)
			}
		} else if !stays[slices.Index(candidates, cur[edge.owner][edge.i])] {
			to = place(e, stays)
		}
		if to >= 0 {
			next[edge.owner][edge.i] = candidates[to]
		}
	}
}

// cover is the fewest candidates that allow every edge, required ones
// included, picked greedily: the one most edges allow first, then the
// highest.
func cover(allows [][]bool, required []bool) []bool {
	chosen := slices.Clone(required)
	for {
		count := make([]int, len(chosen))
		for _, row := range allows {
			covered := false
			for c := range chosen {
				covered = covered || chosen[c] && row[c]
			}
			for c := range chosen {
				if !covered && row[c] {
					count[c]++
				}
			}
		}
		best := 0
		for c := range count {
			if count[c] > count[best] {
				best = c
			}
		}
		if count[best] == 0 {
			return chosen
		}
		chosen[best] = true
	}
}
