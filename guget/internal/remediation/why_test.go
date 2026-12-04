package remediation

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func named(name string) func(ecosystem.GraphNode) bool {
	return func(n ecosystem.GraphNode) bool { return n.Name == name }
}

func render(g ecosystem.Graph, paths []Path) []string {
	out := make([]string, len(paths))
	for i, path := range paths {
		names := make([]string, len(path))
		for j, node := range path {
			names[j] = g.Nodes[node].Name
		}
		out[i] = strings.Join(names, ">")
	}
	return out
}

func edges(nodes ...int) []ecosystem.Edge {
	out := make([]ecosystem.Edge, len(nodes))
	for i, n := range nodes {
		out[i] = ecosystem.Edge{Node: n}
	}
	return out
}

func TestWhyShortestPathsFromEachDirectPackage(t *testing.T) {
	// app-a -> mid -> leaf; app-b -> leaf; app-c -> other; mid -> app-a (cycle)
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "app-a", Direct: true, Requires: edges(2)},
		{Name: "app-b", Direct: true, Requires: edges(3)},
		{Name: "mid", Requires: edges(3, 0)},
		{Name: "leaf"},
		{Name: "app-c", Direct: true, Requires: edges(5)},
		{Name: "other"},
	}}
	paths, more := Why(g, named("leaf"), 0)
	got := strings.Join(render(g, paths), " | ")
	if want := "app-b>leaf | app-a>mid>leaf"; got != want || more {
		t.Fatalf("paths = %q (more %v), want %q", got, more, want)
	}
	if paths, _ := Why(g, named("app-a"), 0); strings.Join(render(g, paths), " | ") != "app-a" {
		t.Fatalf("a direct package is its own path: %q", render(g, paths))
	}
	if paths, _ := Why(g, named("absent"), 0); len(paths) != 0 {
		t.Fatalf("absent package has paths: %q", render(g, paths))
	}
}

func TestWhyLimitsAndOrdersEveryShortestPath(t *testing.T) {
	// root -> x, y -> leaf: two shortest paths, in name order.
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "root", Direct: true, Requires: edges(2, 1)},
		{Name: "y", Requires: edges(3)},
		{Name: "x", Requires: edges(3)},
		{Name: "leaf"},
	}}
	paths, more := Why(g, named("leaf"), 0)
	if got := strings.Join(render(g, paths), " | "); got != "root>x>leaf | root>y>leaf" || more {
		t.Fatalf("paths = %q", got)
	}
	paths, more = Why(g, named("leaf"), 1)
	if got := strings.Join(render(g, paths), " | "); got != "root>x>leaf" || !more {
		t.Fatalf("limited paths = %q, more %v", got, more)
	}
}
