package ecosystem_test

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// ForFramework keeps one framework's nodes and the edges that hold in it,
// renumbered; a graph with one resolution comes back as it is.
func TestGraphForFramework(t *testing.T) {
	both := []string{"net8.0", "net9.0"}
	g := ecosystem.Graph{From: "project.assets.json", Nodes: []ecosystem.GraphNode{
		{Name: "Top", Version: "1.0.0", Direct: true, Frameworks: both, Requires: []ecosystem.Edge{
			{Node: 1, Spec: "1.0.0", Frameworks: []string{"net8.0"}},
			{Node: 2, Spec: "2.0.0"},
		}},
		{Name: "Mid", Version: "1.0.0", Frameworks: both},
		{Name: "Leaf", Version: "2.0.0", Frameworks: []string{"net9.0"}},
	}}
	if got := g.Frameworks(); !slices.Equal(got, both) {
		t.Fatalf("Frameworks() = %q", got)
	}
	net8 := g.ForFramework("net8.0")
	if len(net8.Nodes) != 2 || net8.From != g.From || len(net8.Nodes[0].Requires) != 1 || net8.Nodes[net8.Nodes[0].Requires[0].Node].Name != "Mid" || net8.Nodes[0].Frameworks != nil {
		t.Errorf("net8.0 = %+v", net8)
	}
	// Mid is in net9.0 too, but Top requires it only in net8.0.
	net9 := g.ForFramework("net9.0")
	if len(net9.Nodes) != 3 || len(net9.Nodes[0].Requires) != 1 || net9.Nodes[net9.Nodes[0].Requires[0].Node].Name != "Leaf" {
		t.Errorf("net9.0 = %+v", net9)
	}
	single := ecosystem.Graph{Nodes: []ecosystem.GraphNode{{Name: "a", Version: "1", Direct: true, Requires: []ecosystem.Edge{{Node: 1}}}, {Name: "b", Version: "1"}}}
	if got := single.ForFramework("net8.0"); len(got.Nodes) != 2 || len(got.Nodes[0].Requires) != 1 || single.Frameworks() != nil {
		t.Errorf("single = %+v", got)
	}
}

// A workspace project in the graph is never assessed as a package.
func TestTransitiveProjectLeavesOutWorkspaceProjects(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Lib", Version: "1.0.0", Local: true, Requires: []ecosystem.Edge{{Node: 1}}},
		{Name: "Leaf", Version: "1.0.0"},
	}}
	tp, nodes := ecosystem.TransitiveProject(ecosystem.Project{Manifest: "/w/App.csproj"}, g)
	if len(tp.Dependencies) != 1 || tp.Dependencies[0].Name != "Leaf" || !slices.Equal(nodes, []int{1}) {
		t.Errorf("dependencies = %+v, nodes %v", tp.Dependencies, nodes)
	}
}
