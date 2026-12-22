// Package graphdraw lays out and draws a dependency graph on a grid of
// terminal cells: layers are columns from left to right, the packages of a
// layer stack in rows, and the lines between columns share bus columns.
// The lines of one package, the cursor, are drawn exactly over the others,
// so a highlighted line never leads into the wrong package.
//
// It knows nothing of terminals or themes: Render returns cells with a
// Class, and the caller styles them.
package graphdraw

import (
	"fmt"
	"slices"
)

// Node is one package of a Graph.
type Node struct {
	Name, Version string
	// Direct is a package the project declares itself.
	Direct bool
	// Alert marks a package the caller wants to stand out, such as a
	// vulnerable one: its name is drawn in ClassAlert, with a ▲ after it.
	Alert bool
	// Root is a node such as a project: with the cursor on it, everything
	// it leads to is lit, not only what it requires itself.
	Root bool
	// Group is the node's index in Graph.Groups.
	Group int
}

// Graph is the input: packages and what requires what (Edges[i] =
// {requirer, required}, indexes into Nodes).
type Graph struct {
	Nodes []Node
	Edges [][2]int
	// Groups name parts of the graph that no edge joins, such as one
	// ecosystem's projects. With two or more in a view, each is drawn in a
	// band of its own under a rule with its name.
	Groups []string
}

// Degrees counts each node's requirers and requirements in g, each
// distinct edge once; self edges are left out.
func (g *Graph) Degrees() (requiredBy, requires []int) {
	requiredBy, requires = make([]int, len(g.Nodes)), make([]int, len(g.Nodes))
	seen := map[[2]int]bool{}
	for _, e := range g.Edges {
		if e[0] == e[1] || seen[e] || !g.valid(e) {
			continue
		}
		seen[e] = true
		requires[e[0]]++
		requiredBy[e[1]]++
	}
	return requiredBy, requires
}

func (g *Graph) valid(e [2]int) bool {
	return e[0] >= 0 && e[1] >= 0 && e[0] < len(g.Nodes) && e[1] < len(g.Nodes)
}

// View is a graph prepared for Layout: the whole graph, or one package
// with what is a few hops from it.
type View struct {
	// Orig maps each node of the view to its index in the source Graph.
	Orig   []int
	nodes  []Node
	edges  [][2]int
	groups []string
	// fixed is each node's column when the view sets them (a focus).
	fixed []int
	// Heads names columns: "required by", "requires · 2".
	Heads map[int]string
	// Focus is the view index of the focused package, or -1.
	Focus int
	// Hops is how many steps each way a focus shows; Capped is true when
	// a side stopped earlier because the next hop was too large.
	Hops   int
	Capped bool
	// Hidden counts the source edges between nodes of the view that are
	// not drawn: in a focus, edges that skip a column or run backwards;
	// in a whole graph, the edges that close a cycle.
	Hidden int
	// Beyond counts edges that leave the view on each side: requirers
	// (Before) and requirements (After) past the last hop.
	Before, After int
	// Cycle marks nodes on an edge that closes a cycle.
	Cycle []bool
	// Total is the number of packages in the source graph.
	Total int
}

// Len is the number of packages in the view.
func (v *View) Len() int { return len(v.nodes) }

// Index is the view index of source node i, or -1.
func (v *View) Index(i int) int {
	for k, o := range v.Orig {
		if o == i {
			return k
		}
	}
	return -1
}

// Whole is the whole graph. Edges that close a cycle are not drawn; their
// nodes are marked.
func Whole(g *Graph) *View {
	n := len(g.Nodes)
	v := &View{Focus: -1, Total: n, Cycle: make([]bool, n), Heads: map[int]string{}, groups: g.Groups}
	v.Orig = make([]int, n)
	for i := range v.Orig {
		v.Orig[i] = i
	}
	v.nodes = slices.Clone(g.Nodes)
	succ := make([][]int, n)
	seen := map[[2]int]bool{}
	for _, e := range g.Edges {
		if !g.valid(e) || seen[e] {
			continue
		}
		seen[e] = true
		if e[0] == e[1] {
			v.Hidden++
			v.Cycle[e[0]] = true
			continue
		}
		succ[e[0]] = append(succ[e[0]], e[1])
	}
	// Depth-first, in name order so the same graph always breaks the
	// same edges: an edge to a node still on the path closes a cycle.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return compareNodes(g.Nodes, a, b) })
	for i := range succ {
		slices.SortStableFunc(succ[i], func(a, b int) int { return compareNodes(g.Nodes, a, b) })
	}
	state := make([]byte, n)
	type frame struct{ node, next int }
	for _, root := range order {
		if state[root] != 0 {
			continue
		}
		stack := []frame{{root, 0}}
		state[root] = 1
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if top.next == len(succ[top.node]) {
				state[top.node] = 2
				stack = stack[:len(stack)-1]
				continue
			}
			m := succ[top.node][top.next]
			top.next++
			switch state[m] {
			case 1:
				v.Hidden++
				v.Cycle[top.node], v.Cycle[m] = true, true
			case 2:
				v.edges = append(v.edges, [2]int{top.node, m})
			case 0:
				v.edges = append(v.edges, [2]int{top.node, m})
				state[m] = 1
				stack = append(stack, frame{m, 0})
			}
		}
	}
	return v
}

// Focus is node, its requirers up to hops steps to the left, and its
// requirements up to hops steps to the right. Only edges between
// neighbouring columns on the same side are drawn; the rest are counted.
// A side stops before a hop past the first that would bring its packages
// over limit (0: no limit).
func Focus(g *Graph, node, hops, limit int) *View {
	n := len(g.Nodes)
	succ, pred := make([][]int, n), make([][]int, n)
	seen := map[[2]int]bool{}
	for _, e := range g.Edges {
		if !g.valid(e) || seen[e] || e[0] == e[1] {
			continue
		}
		seen[e] = true
		succ[e[0]] = append(succ[e[0]], e[1])
		pred[e[1]] = append(pred[e[1]], e[0])
	}
	v := &View{Focus: -1, Hops: hops, Total: n, Heads: map[int]string{}, groups: g.Groups}
	walk := func(adj [][]int) (dist map[int]int, beyond int, capped bool) {
		dist = map[int]int{node: 0}
		frontier := []int{node}
		for d := 1; d <= hops && len(frontier) > 0; d++ {
			var next []int
			for _, a := range frontier {
				for _, b := range adj[a] {
					if _, ok := dist[b]; !ok && !slices.Contains(next, b) {
						next = append(next, b)
					}
				}
			}
			if d > 1 && limit > 0 && len(dist)+len(next) > limit {
				capped = true
				break
			}
			for _, b := range next {
				dist[b] = d
			}
			frontier = next
		}
		for _, a := range frontier {
			for _, b := range adj[a] {
				if _, ok := dist[b]; !ok {
					beyond++
				}
			}
		}
		return dist, beyond, capped
	}
	up, before, capUp := walk(pred)
	down, after, capDown := walk(succ)
	v.Before, v.After, v.Capped = before, after, capUp || capDown
	upHops, downHops := 0, 0
	col := map[int]int{}
	for m, d := range up {
		col[m] = -d
		upHops = max(upHops, d)
	}
	for m, d := range down {
		if _, ok := col[m]; !ok {
			col[m] = d
		}
		downHops = max(downHops, d)
	}
	members := make([]int, 0, len(col))
	for m := range col {
		members = append(members, m)
	}
	slices.Sort(members)
	index := map[int]int{}
	for k, m := range members {
		index[m] = k
		v.Orig = append(v.Orig, m)
		v.nodes = append(v.nodes, g.Nodes[m])
		v.fixed = append(v.fixed, col[m]+upHops)
	}
	v.Focus = index[node]
	v.Cycle = make([]bool, len(members))
	for e := range seen {
		a, okA := col[e[0]]
		b, okB := col[e[1]]
		if !okA || !okB {
			continue
		}
		_, aUp := up[e[0]]
		_, bUp := up[e[1]]
		_, aDown := down[e[0]]
		_, bDown := down[e[1]]
		if b-a == 1 && ((aUp && bUp) || (aDown && bDown)) {
			v.edges = append(v.edges, [2]int{index[e[0]], index[e[1]]})
		} else {
			v.Hidden++
		}
	}
	slices.SortFunc(v.edges, func(x, y [2]int) int {
		if x[0] != y[0] {
			return x[0] - y[0]
		}
		return x[1] - y[1]
	})
	for d := 1; d <= upHops; d++ {
		v.Heads[upHops-d] = head("required by", d)
	}
	for d := 1; d <= downHops; d++ {
		v.Heads[upHops+d] = head("requires", d)
	}
	return v
}

func head(word string, d int) string {
	if d == 1 {
		return word
	}
	return fmt.Sprintf("%s · %d", word, d)
}

func compareNodes(nodes []Node, a, b int) int {
	if c := compareFold(nodes[a].Name, nodes[b].Name); c != 0 {
		return c
	}
	if nodes[a].Version != nodes[b].Version {
		if nodes[a].Version < nodes[b].Version {
			return -1
		}
		return 1
	}
	return a - b
}

func compareFold(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := lower(a[i]), lower(b[i])
		if x != y {
			return int(x) - int(y)
		}
	}
	return len(a) - len(b)
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
