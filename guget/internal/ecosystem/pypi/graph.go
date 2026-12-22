package pypi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Graph is the project's resolved graph. It comes from its lockfile:
// uv.lock, poetry.lock, pdm.lock, or a pip-tools (or uv pip compile)
// output file, and covers every extra and dependency group the lockfile
// resolved, on every platform, since a lockfile does not record which
// apply to one machine. A project without a lockfile, or that its
// lockfile no longer fits (Project.LockOutdated), gets guget's estimate
// (estimateGraph), which keeps what the lockfile still says. When that
// fails, an outdated lockfile's graph stands, with Outdated saying so.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if project.Lockfile == "" {
		return a.estimateGraph(ctx, project, nil)
	}
	if project.LockOutdated == "" {
		g, listed, err := a.lockGraph(project)
		if err != nil || listed {
			return g, err
		}
	}
	t, err := a.readTree(project)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	g, estimateErr := a.estimateGraph(ctx, project, t)
	if estimateErr == nil || ctx.Err() != nil || project.LockOutdated == "" {
		return g, estimateErr
	}
	g, listed, err := a.lockGraph(project)
	if err != nil || !listed {
		return ecosystem.Graph{}, estimateErr
	}
	g.Outdated = fmt.Sprintf("%s; guget cannot resolve it: %v", project.LockOutdated, estimateErr)
	return g, nil
}

// readTree reads project's lockfile.
func (a *Adapter) readTree(project ecosystem.Project) (*lockTree, error) {
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return nil, err
	}
	t, err := readLockTree(project.Lockfile, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Lockfile, err)
	}
	return t, nil
}

// lockGraph is the graph project's lockfile holds. listed is false when
// that is a uv.lock without the project.
func (a *Adapter) lockGraph(project ecosystem.Project) (g ecosystem.Graph, listed bool, err error) {
	t, err := a.readTree(project)
	if err != nil {
		return ecosystem.Graph{}, false, err
	}
	s := &solver{tree: t, self: -1}
	var roots []demand
	switch t.kind {
	case "uv.lock":
		dir := lockDir(project.Lockfile, project.Manifest)
		s.self = t.at(dir)
		switch {
		case s.self >= 0:
			for _, e := range t.pkgs[s.self].edges {
				roots = append(roots, e.demand())
			}
		case dir == "." && len(t.rootGroups) > 0:
			for _, group := range sortedKeys(t.rootGroups) {
				for _, e := range t.rootGroups[group] {
					roots = append(roots, e.demand())
				}
			}
		default:
			return ecosystem.Graph{}, false, nil
		}
	case "":
		declared := map[string]bool{}
		for _, dep := range project.Dependencies {
			declared[normalize(dep.Name)] = true
		}
		for i, p := range t.pkgs {
			if p.direct || declared[p.key] {
				roots = append(roots, demand{name: p.name, to: []int{i}})
			}
		}
	default:
		in := a.inputsOf(project)
		python := a.rulesFor(project).python
		for _, d := range in.decls {
			if d.member || d.kind == "build-system" || holds(d.marker, python) == no {
				continue
			}
			roots = append(roots, demand{name: d.name, extras: d.extras})
		}
	}
	w := s.walk(roots)
	if t.kind == "" {
		// A compiled file is what is installed, whatever its comments say.
		for i := range t.pkgs {
			w.visit(nil, "", demand{name: t.pkgs[i].name, to: []int{i}})
		}
		w.run()
	}
	a.graphSources(project, w.nodes)
	return ecosystem.Graph{Nodes: w.nodes, From: filepath.Base(project.Lockfile)}, true, nil
}

// lockDir is the directory of manifest as the uv.lock at lockfile writes
// it.
func lockDir(lockfile, manifest string) string {
	rel, err := filepath.Rel(filepath.Dir(lockfile), filepath.Dir(manifest))
	if err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}

// at is the uv.lock package in directory dir, or -1.
func (t *lockTree) at(dir string) int {
	for i, p := range t.pkgs {
		if p.dir != "" && p.dir == dir {
			return i
		}
	}
	return -1
}

func (e lockEdge) demand() demand {
	d := demand{name: e.name, extras: e.extras, spec: e.spec, known: e.spec != "", locked: true}
	if e.to >= 0 {
		d.to = []int{e.to}
	}
	return d
}

// graphBuilder collects nodes by a package's identity.
type graphBuilder struct {
	nodes []ecosystem.GraphNode
	index map[string]int
	edges map[[2]int]bool
}

func newGraphBuilder() graphBuilder {
	return graphBuilder{nodes: []ecosystem.GraphNode{}, index: map[string]int{}, edges: map[[2]int]bool{}}
}

// node is the node for key, added with name and version when new.
func (b *graphBuilder) node(key, name, version string) int {
	if i, ok := b.index[key]; ok {
		return i
	}
	b.nodes = append(b.nodes, ecosystem.GraphNode{Name: name, Version: version})
	b.index[key] = len(b.nodes) - 1
	return len(b.nodes) - 1
}

// edge adds from -> to with the specifier from declares, keeping the first
// edge when there are several.
func (b *graphBuilder) edge(from, to int, spec string) {
	if from == to || b.edges[[2]int{from, to}] {
		return
	}
	b.edges[[2]int{from, to}] = true
	b.nodes[from].Requires = append(b.nodes[from].Requires, ecosystem.Edge{Node: to, Spec: spec})
}

// drop removes the packages gone picks, with the edges to them.
func (w *walk) drop(gone func(*vertex) bool) {
	at := make([]int, len(w.nodes))
	for _, v := range w.order {
		if gone(v) {
			at[v.node] = -1
		}
	}
	var nodes []ecosystem.GraphNode
	for i, n := range w.nodes {
		if at[i] == 0 {
			at[i] = len(nodes)
			nodes = append(nodes, n)
		}
	}
	for i := range nodes {
		var kept []ecosystem.Edge
		for _, e := range nodes[i].Requires {
			if e.Node = at[e.Node]; e.Node >= 0 {
				kept = append(kept, e)
			}
		}
		nodes[i].Requires = kept
	}
	w.order = slices.DeleteFunc(w.order, gone)
	for _, v := range w.order {
		v.node = at[v.node]
	}
	w.nodes = nodes
}
