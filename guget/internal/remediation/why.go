// Package remediation answers questions about a project's resolved
// dependency graph that lead to a fix: why a package is installed, and
// (later) which edit would move it.
package remediation

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Path is a chain of nodes of one Graph, root first: a package the project
// declares, then each package it requires on the way to the package asked
// about, which is last. A path of one node is a direct package.
type Path []int

// Why returns the shortest paths in g from each direct node to a node that
// target accepts, at most limit of them (0 means no limit). Shorter paths
// come first, then paths in the order of the names along them. more reports
// that limit left paths out.
//
// Only shortest paths are followed from each direct node, so cycles in the
// graph cannot make the search run away.
func Why(g ecosystem.Graph, target func(ecosystem.GraphNode) bool, limit int) (paths []Path, more bool) {
	n := len(g.Nodes)
	// dist[i] is the number of edges from node i to the nearest target, or
	// -1 when no target is reachable from it.
	dist := make([]int, n)
	parents := make([][]int, n)
	var queue []int
	for i, node := range g.Nodes {
		dist[i] = -1
		if target(node) {
			dist[i] = 0
			queue = append(queue, i)
		}
		for _, edge := range node.Requires {
			if edge.Node >= 0 && edge.Node < n {
				parents[edge.Node] = append(parents[edge.Node], i)
			}
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		for _, parent := range parents[i] {
			if dist[parent] < 0 {
				dist[parent] = dist[i] + 1
				queue = append(queue, parent)
			}
		}
	}

	var roots []int
	for i, node := range g.Nodes {
		if node.Direct && dist[i] >= 0 {
			roots = append(roots, i)
		}
	}
	less := func(a, b int) int {
		if c := strings.Compare(strings.ToLower(g.Nodes[a].Name), strings.ToLower(g.Nodes[b].Name)); c != 0 {
			return c
		}
		return strings.Compare(g.Nodes[a].Version, g.Nodes[b].Version)
	}
	slices.SortStableFunc(roots, func(a, b int) int {
		if dist[a] != dist[b] {
			return dist[a] - dist[b]
		}
		return less(a, b)
	})

	full := func() bool { return limit > 0 && len(paths) >= limit }
	var walk func(path Path)
	walk = func(path Path) {
		if more {
			return
		}
		last := path[len(path)-1]
		if dist[last] == 0 {
			if full() {
				more = true
				return
			}
			paths = append(paths, slices.Clone(path))
			return
		}
		var next []int
		for _, edge := range g.Nodes[last].Requires {
			if edge.Node >= 0 && edge.Node < n && dist[edge.Node] == dist[last]-1 && !slices.Contains(next, edge.Node) {
				next = append(next, edge.Node)
			}
		}
		slices.SortStableFunc(next, less)
		for _, child := range next {
			walk(append(path, child))
		}
	}
	for _, root := range roots {
		walk(Path{root})
	}
	return paths, more
}
