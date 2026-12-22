package main

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/graphdraw"
)

// The kinds of a graph's nodes, as guget graph names them.
const (
	graphKindProject = "project"
	graphKindDirect  = "direct"
	graphKindPackage = "package"
	graphKindLocal   = "local"
)

// graphModel is a graph as T and guget graph draw it: graphdraw's nodes
// and edges, and what guget knows of each node.
type graphModel struct {
	draw  graphdraw.Graph
	nodes []graphModelNode
	// projects counts the project nodes of a workspace graph, which come
	// first; zero for one project's graph, whose roots are its direct
	// packages.
	projects int
}

type graphModelNode struct {
	name      string
	version   string
	ecosystem ecosystem.ID
	kind      string
	// in are the workspace graph's projects that have the node: the
	// indexes of their project nodes. Nil in one project's graph.
	in []int
	// frameworks are the target frameworks that resolve the node, when
	// a multi-targeting project resolves it in only some of its own; nil
	// when every project that has it resolves it in all.
	frameworks []string
	// unread says why a project node's graph could not be read;
	// approximate is set when guget estimated it.
	unread      string
	approximate bool
	// problem says what a project node's graph lacks (graphProblem).
	problem string
}

// graphQuality is what a graph's title adds for a graph that is not simply
// what a lockfile records.
func graphQuality(g ecosystem.Graph) string {
	out := ""
	if g.Approximate {
		out += " · approximate"
	}
	if g.Incomplete != "" {
		out += " · incomplete"
	}
	if g.Outdated != "" {
		out += " · out of date"
	}
	return out
}

// partialFrameworks are the target frameworks that resolve n, when
// they are not all of the graph's (all); nil otherwise.
func partialFrameworks(all []string, n ecosystem.GraphNode) []string {
	if len(n.Frameworks) == 0 || len(n.Frameworks) >= len(all) {
		return nil
	}
	return slices.Sorted(slices.Values(n.Frameworks))
}

// projectGraphModel is one project's resolved graph.
func projectGraphModel(g ecosystem.Graph, id ecosystem.ID) graphModel {
	var src graphModel
	all := g.Frameworks()
	for i, n := range g.Nodes {
		kind := graphKindPackage
		switch {
		case n.Local:
			kind = graphKindLocal
		case n.Direct:
			kind = graphKindDirect
		}
		src.add(graphModelNode{name: n.Name, version: n.ShownVersion(), ecosystem: id, kind: kind, frameworks: partialFrameworks(all, n)}, n.Direct)
		for _, e := range n.Requires {
			if e.Node >= 0 && e.Node < len(g.Nodes) && e.Node != i {
				src.draw.Edges = append(src.draw.Edges, [2]int{i, e.Node})
			}
		}
	}
	return src
}

// graphProject is one project of a workspace graph: its name and graph,
// and whether the graph could be read.
type graphProject struct {
	name string
	id   ecosystem.ID
	// ecosystemName is how people write the ecosystem's name; a graph of
	// several ecosystems draws each in a band under it.
	ecosystemName string
	// manifest is the project's file.
	manifest string
	graph    ecosystem.Graph
	unread   bool
	// why is why the graph could not be read.
	why string
}

// is reports whether n, a Local node of a graph of p's ecosystem, is p.
func (p graphProject) is(n ecosystem.GraphNode) bool {
	if n.Manifest != "" && p.manifest != "" {
		return projectedit.InputKey(n.Manifest) == projectedit.InputKey(p.manifest)
	}
	return samePackage(p.id, n.Name, p.name)
}

// workspaceGraphModel joins the projects' graphs into one: each project
// is a node that requires the packages it declares, and a package at one
// version is one node whatever the projects that have it, so a package
// several projects use shows which. A workspace project one graph names
// (a NuGet ProjectReference, a Cargo workspace member) is that project's
// node. nodes[p][i] is the joined node of node i of project p's graph.
// No package joins two ecosystems, so each is a part of its own, drawn
// in a band under the ecosystem's name when there are several.
func workspaceGraphModel(projects []graphProject) (graphModel, [][]int) {
	var src graphModel
	groupOf := map[ecosystem.ID]int{}
	for p, project := range projects {
		g, ok := groupOf[project.id]
		if !ok {
			g = len(src.draw.Groups)
			groupOf[project.id] = g
			name := project.ecosystemName
			if name == "" {
				name = string(project.id)
			}
			src.draw.Groups = append(src.draw.Groups, name)
		}
		src.add(graphModelNode{name: project.name, ecosystem: project.id, kind: graphKindProject, in: []int{p}, unread: project.why, approximate: project.graph.Approximate, problem: graphProblem(project.graph)}, true)
		src.draw.Nodes[p].Group = g
		if project.unread {
			// Apart from a project without packages.
			src.draw.Nodes[p].Version = "no graph"
		}
	}
	src.projects = len(projects)
	byKey := map[string]int{}
	edges := map[[2]int]bool{}
	link := func(a, b int) {
		if a != b && !edges[[2]int{a, b}] {
			edges[[2]int{a, b}] = true
			src.draw.Edges = append(src.draw.Edges, [2]int{a, b})
		}
	}
	nodes := make([][]int, len(projects))
	for p, project := range projects {
		if project.unread {
			continue
		}
		g := project.graph
		all := g.Frameworks()
		at := make([]int, len(g.Nodes))
		for i, n := range g.Nodes {
			at[i] = -1
			if n.Local {
				for q, other := range projects {
					if other.id == project.id && other.is(n) {
						at[i] = q
						break
					}
				}
			}
			if at[i] >= 0 {
				continue
			}
			kind, version := graphKindPackage, n.ShownVersion()
			if n.Local {
				kind = graphKindLocal
			}
			key := string(project.id) + "\x00" + kind + "\x00" + strings.ToLower(n.Name) + "\x00" + version
			k, ok := byKey[key]
			if !ok {
				k = src.add(graphModelNode{name: n.Name, version: version, ecosystem: project.id, kind: kind}, false)
				src.draw.Nodes[k].Group = groupOf[project.id]
				byKey[key] = k
			}
			at[i] = k
		}
		for i, n := range g.Nodes {
			node := &src.nodes[at[i]]
			if node.kind != graphKindProject {
				// A package some project resolves in all its frameworks
				// is not limited to some.
				partial := partialFrameworks(all, n)
				switch {
				case len(node.in) == 0:
					node.frameworks = partial
				case partial == nil:
					node.frameworks = nil
				case node.frameworks != nil:
					for _, f := range partial {
						if !slices.Contains(node.frameworks, f) {
							node.frameworks = append(node.frameworks, f)
						}
					}
					slices.Sort(node.frameworks)
				}
			}
			if len(node.in) == 0 || node.in[len(node.in)-1] != p {
				node.in = append(node.in, p)
			}
			if n.Direct {
				link(p, at[i])
			}
			for _, e := range n.Requires {
				if e.Node >= 0 && e.Node < len(g.Nodes) {
					link(at[i], at[e.Node])
				}
			}
		}
		nodes[p] = at
	}
	return src, nodes
}

func (src *graphModel) add(n graphModelNode, bold bool) int {
	src.nodes = append(src.nodes, n)
	src.draw.Nodes = append(src.draw.Nodes, graphdraw.Node{Name: n.name, Version: n.version, Direct: bold, Root: n.kind == graphKindProject})
	return len(src.nodes) - 1
}

// markVulnerable marks the packages g's project declares that its rows
// show as vulnerable; at[i] is the node of g's node i, or i itself when at
// is nil. The transitive ones are marked once assessed.
func (src *graphModel) markVulnerable(g ecosystem.Graph, id ecosystem.ID, at []int, declared []string) {
	for i, n := range g.Nodes {
		if !n.Direct || n.Local || !slices.ContainsFunc(declared, func(name string) bool { return samePackage(id, n.Name, name) }) {
			continue
		}
		if at != nil {
			i = at[i]
		}
		src.draw.Nodes[i].Alert = true
	}
}

// find is the first node named name, or -1.
func (src *graphModel) find(name string) int {
	for i, n := range src.nodes {
		if n.kind != graphKindProject && samePackage(n.ecosystem, n.name, name) {
			return i
		}
	}
	return -1
}

// start is the node a view of the graph opens on: in one project's graph
// the direct package that requires the most, in a workspace graph the
// project that does; -1 for an empty graph.
func (src *graphModel) start() int {
	requires := make([]int, len(src.nodes))
	for _, e := range src.draw.Edges {
		requires[e[0]]++
	}
	best := -1
	for i, n := range src.nodes {
		root := n.kind == graphKindDirect
		if src.projects > 0 {
			root = n.kind == graphKindProject
		}
		if root && (best < 0 || requires[i] > requires[best]) {
			best = i
		}
	}
	if best < 0 && len(src.nodes) > 0 {
		best = 0
	}
	return best
}
