package maven

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Graph is the project's resolved dependency graph, which guget builds
// itself and never asks Maven or Gradle for. Maven keeps no lockfile, so
// guget resolves the tree from POM files, as Maven does (mvngraph.go). A
// Gradle project with dependency locking is read from gradle.lockfile,
// which records every locked module but not what requires what; without
// one, guget estimates the runtime tree from the build scripts and the POMs
// (gradlegraph.go) and marks it approximate. The buildscript and settings
// lockfiles lock the build's own classpath, not the project's, so they are
// not read as its graph.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	g, err := a.graph(ctx, project)
	if err == nil {
		a.graphSources(project, &g)
	}
	return g, err
}

func (a *Adapter) graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if project.Tool == "gradle" {
		if project.Lockfile != "" && filepath.Base(project.Lockfile) == "gradle.lockfile" {
			data, err := os.ReadFile(project.Lockfile)
			if err != nil {
				return ecosystem.Graph{}, err
			}
			return lockfileGraph(project, data), nil
		}
		return a.gradleGraph(ctx, project)
	}
	return a.mavenGraph(ctx, project)
}

// topAggregator is the outermost POM that lists pom as a module, directly
// or through other aggregators, or pom itself.
func (a *Adapter) topAggregator(pom string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := map[string]bool{pom: true}
	for {
		agg, ok := a.aggregators[pom]
		if !ok || agg == "" || seen[agg] {
			return pom
		}
		seen[agg] = true
		pom = agg
	}
}

// graphBuilder collects nodes once per name and version.
type graphBuilder struct {
	g     ecosystem.Graph
	index map[string]int
}

func newGraphBuilder() *graphBuilder {
	return &graphBuilder{g: ecosystem.Graph{Nodes: []ecosystem.GraphNode{}}, index: map[string]int{}}
}

func (b *graphBuilder) node(name, version string) int {
	key := name + "@" + version
	if i, ok := b.index[key]; ok {
		return i
	}
	b.g.Nodes = append(b.g.Nodes, ecosystem.GraphNode{Name: name, Version: version})
	b.index[key] = len(b.g.Nodes) - 1
	return len(b.g.Nodes) - 1
}

// require adds from -> to with the version from asks for, keeping the
// first edge when there are several.
func (b *graphBuilder) require(from, to int, spec string) {
	if from == to {
		return
	}
	for _, r := range b.g.Nodes[from].Requires {
		if r.Node == to {
			return
		}
	}
	b.g.Nodes[from].Requires = append(b.g.Nodes[from].Requires, ecosystem.Edge{Node: to, Spec: spec})
}

// lockfileGraph lists every module gradle.lockfile locks, in any
// configuration, marking those the project declares as direct. The
// lockfile does not say what requires what.
func lockfileGraph(project ecosystem.Project, data []byte) ecosystem.Graph {
	declared := map[string]bool{}
	for _, d := range project.Dependencies {
		declared[d.Name] = true
	}
	b := newGraphBuilder()
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "empty=") {
			continue
		}
		coord, _, _ := strings.Cut(line, "=")
		parts := strings.Split(coord, ":")
		if len(parts) < 3 {
			continue
		}
		name := parts[0] + ":" + parts[1]
		i := b.node(name, parts[2])
		if declared[name] {
			b.g.Nodes[i].Direct = true
		}
	}
	b.g.From = "gradle.lockfile"
	return b.g
}
