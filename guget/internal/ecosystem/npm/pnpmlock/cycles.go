package pnpmlock

import (
	"maps"
	"slices"
)

// Since 11.28.12 pnpm names the packages of a cycle of peers once it has
// resolved every project: it finds the cycles among all packages, and among
// their names, and writes each peer of a cycle by name and version. Where
// that gives two packages with different peers one name, it adds the peers
// they differ in. Before, it finds cycles among siblings (groupCycles).

// components numbers the strongly connected components of edges.
func components[K comparable](keys []K, edges func(K) []K) map[K]int {
	idx, low, comp := map[K]int{}, map[K]int{}, map[K]int{}
	var stack []K
	n := 0
	var connect func(k K)
	connect = func(k K) {
		idx[k], low[k] = len(idx), len(idx)
		stack = append(stack, k)
		for _, w := range edges(k) {
			if _, seen := idx[w]; !seen {
				connect(w)
				low[k] = min(low[k], low[w])
			} else if _, done := comp[w]; !done {
				low[k] = min(low[k], idx[w])
			}
		}
		if low[k] != idx[k] {
			return
		}
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp[w] = n
			if w == k {
				break
			}
		}
		n++
	}
	for _, k := range keys {
		if _, seen := idx[k]; !seen {
			connect(k)
		}
	}
	return comp
}

// nameCycles sets the peers pnpm writes by name and version for vs, every
// package reached, and adds those it tells packages apart by.
func (g *peerPass) nameCycles(vs []*variant) {
	names := map[string]map[string]bool{}
	for _, v := range vs {
		v.plain = map[string]bool{}
		for alias := range v.resolved {
			if names[v.pkg.name] == nil {
				names[v.pkg.name] = map[string]bool{}
			}
			names[v.pkg.name][alias] = true
		}
	}
	nameEdges := func(n string) []string { return slices.Sorted(maps.Keys(names[n])) }
	nameComp := components(slices.Sorted(maps.Keys(names)), nameEdges)
	cyclic := map[string]bool{}
	for n := range names {
		cyclic[n] = slices.ContainsFunc(nameEdges(n), func(m string) bool { return nameComp[n] == nameComp[m] })
	}
	comp := components(vs, func(v *variant) []*variant {
		var out []*variant
		for _, name := range slices.Sorted(maps.Keys(v.resolved)) {
			out = append(out, v.resolved[name])
		}
		return out
	})
	inCycle := func(v *variant, alias string, w *variant) bool { return cyclic[alias] || comp[v] == comp[w] }

	first := tellApart(vs, inCycle, false)
	// pnpm goes through them in the order of ids guget does not have.
	second := tellApart(vs, inCycle, true)
	for _, v := range vs {
		if !maps.Equal(first[v], second[v]) {
			g.fail("pnpm names the peers of %s by the order it resolves a cycle of peers", v.pkg.id)
			return
		}
		for name := range first[v] {
			if v.resolved[name] == nil {
				v.transitive = append(slices.Clip(v.transitive), name)
			}
		}
		slices.Sort(v.transitive)
		v.transitive = slices.Compact(v.transitive)
		v.resolved = first[v]
		for name, w := range v.resolved {
			v.plain[name] = inCycle(v, name, w)
		}
	}
}

// tellApart is the resolved peers of vs with those pnpm adds: a package that
// takes a peer of a cycle gets that one's own peers too, where they are not
// the same wherever the peer is used.
func tellApart(vs []*variant, inCycle func(v *variant, alias string, w *variant) bool, reverse bool) map[*variant]map[string]*variant {
	peers := map[*variant]map[string]*variant{}
	byID := map[string][]*variant{}
	for _, v := range vs {
		peers[v] = maps.Clone(v.resolved)
		byID[v.pkg.id] = append(byID[v.pkg.id], v)
	}
	order := func(m map[string]*variant) []string {
		names := slices.Sorted(maps.Keys(m))
		if reverse {
			slices.Reverse(names)
		}
		return names
	}
	same := func(a, b *variant) bool {
		seen := map[[2]*variant]bool{}
		pending := [][2]*variant{{a, b}}
		for len(pending) > 0 {
			p := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if p[0] == p[1] || seen[p] {
				continue
			}
			seen[p] = true
			l, r := peers[p[0]], peers[p[1]]
			if p[0].link != p[1].link || p[0].link == "" && p[0].pkg.id != p[1].pkg.id || len(l) != len(r) {
				return false
			}
			for name, w := range l {
				if r[name] == nil {
					return false
				}
				pending = append(pending, [2]*variant{w, r[name]})
			}
		}
		return true
	}
	vs = slices.Clone(vs)
	if reverse {
		slices.Reverse(vs)
	}
	for changed := true; changed; {
		changed = false
		for _, v := range vs {
			var targets []*variant
			for _, alias := range order(peers[v]) {
				if w := peers[v][alias]; w.link == "" && inCycle(v, alias, w) {
					targets = append(targets, w)
				}
			}
			for _, w := range targets {
				for _, alias := range order(peers[w]) {
					p := peers[w][alias]
					if _, takes := v.pkg.taken[alias]; takes || peers[v][alias] != nil || p == v || p.link == "" && alias == v.pkg.name && p.pkg.id == v.pkg.id {
						continue
					}
					if slices.ContainsFunc(byID[w.pkg.id], func(o *variant) bool { return peers[o][alias] == nil || !same(p, peers[o][alias]) }) {
						peers[v][alias] = p
						changed = true
					}
				}
			}
		}
	}
	return peers
}
