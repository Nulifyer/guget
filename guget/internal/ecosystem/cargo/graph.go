package cargo

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// Graph is the project's resolved graph. Cargo.lock gives it while it fits
// the manifests; without one, or with one the project or a package it
// links to has outgrown (Project.LockOutdated), it is guget's estimate
// (estimateGraph). When the registries cannot give one, the outdated
// Cargo.lock's graph stands, with Outdated saying so.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	if project.Lockfile == "" {
		return a.estimateGraph(ctx, project)
	}
	if project.LockOutdated == "" {
		return a.lockGraph(project)
	}
	g, estimateErr := a.estimateGraph(ctx, project)
	if estimateErr == nil || ctx.Err() != nil {
		return g, estimateErr
	}
	g, err := a.lockGraph(project)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Lockfile, estimateErr)
	}
	g.Outdated = fmt.Sprintf("%s; guget cannot resolve it: %v", project.LockOutdated, estimateErr)
	return g, nil
}

// lockGraph reads the project's graph from Cargo.lock: every package the
// project reaches through its locked dependencies, of every kind and on
// every target, as cargo metadata reports them. Cargo.lock does not say
// which kind or target a dependency is for. For a virtual workspace
// manifest, the graph starts at every member, and the members are its
// direct nodes.
func (a *Adapter) lockGraph(project ecosystem.Project) (ecosystem.Graph, error) {
	lock, err := readLock(project.Lockfile)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Lockfile, err)
	}
	m, err := readManifest(project.Manifest)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Manifest, err)
	}

	locals := func(name string) []int {
		var out []int
		for i, p := range lock.Package {
			if p.Name == name && p.Source == "" {
				out = append(out, i)
			}
		}
		return out
	}
	var roots []int
	if m.hasPackage {
		found := locals(m.name)
		if len(found) > 1 {
			if v, ok := packageVersion(m.path); ok {
				for _, i := range found {
					if lock.Package[i].Version == v {
						found = []int{i}
						break
					}
				}
			}
		}
		if len(found) == 0 {
			return ecosystem.Graph{}, fmt.Errorf("%s does not list %s", project.Lockfile, m.name)
		}
		roots = found[:1]
	} else {
		ws, err := a.workspaceOf(project, os.ReadFile)
		if err != nil {
			return ecosystem.Graph{}, err
		}
		if ws != nil {
			for _, member := range ws.members {
				if mm, err := readManifest(member); err == nil && mm.hasPackage {
					roots = append(roots, locals(mm.name)...)
				}
			}
		}
		if len(roots) == 0 {
			return ecosystem.Graph{}, fmt.Errorf("%s lists none of the workspace's members", project.Lockfile)
		}
	}

	resolve := lock.resolver()
	crates := crateGraph{pkgs: lock.Package, edges: make([][]int, len(lock.Package))}
	for i, p := range lock.Package {
		for _, d := range p.Dependencies {
			if j, ok := resolve(d); ok {
				crates.edges[i] = append(crates.edges[i], j)
			}
		}
	}
	g, _ := a.graphOf(filepath.Dir(project.Manifest), crates, roots, !m.hasPackage)
	g.From = filepath.Base(project.Lockfile)
	return g, nil
}

// crateGraph is packages and, for each, those it depends on.
type crateGraph struct {
	pkgs  []lockPackage
	edges [][]int
}

// graphOf is the graph of what roots reach, and which packages that is.
// A package project is the graph's origin, not one of its nodes; with
// keepRoots, for a virtual workspace, the roots are its direct nodes.
func (a *Adapter) graphOf(dir string, crates crateGraph, roots []int, keepRoots bool) (ecosystem.Graph, map[int]bool) {
	isRoot := map[int]bool{}
	for _, r := range roots {
		isRoot[r] = true
	}
	direct := map[int]bool{}
	reached := map[int]bool{}
	queue := []int{}
	for _, r := range roots {
		if keepRoots {
			direct[r] = true
			if !reached[r] {
				reached[r] = true
				queue = append(queue, r)
			}
			continue
		}
		for _, j := range crates.edges[r] {
			direct[j] = true
			if !reached[j] && !isRoot[j] {
				reached[j] = true
				queue = append(queue, j)
			}
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		for _, j := range crates.edges[i] {
			if !reached[j] && (keepRoots || !isRoot[j]) {
				reached[j] = true
				queue = append(queue, j)
			}
		}
	}

	order := make([]int, 0, len(reached))
	for i := range reached {
		order = append(order, i)
	}
	sort.Slice(order, func(x, y int) bool {
		p, q := crates.pkgs[order[x]], crates.pkgs[order[y]]
		if p.Name != q.Name {
			return p.Name < q.Name
		}
		if c, ok := (Versioning{}).Compare(p.Version, q.Version); ok && c != 0 {
			return c < 0
		}
		return cmp.Or(strings.Compare(p.Version, q.Version), strings.Compare(p.Source, q.Source), order[x]-order[y]) < 0
	})
	at := make(map[int]int, len(order))
	for n, i := range order {
		at[i] = n
	}
	g := ecosystem.Graph{Nodes: make([]ecosystem.GraphNode, len(order))}
	sources := map[string]string{} // by Cargo.lock source: each reads the configuration
	for n, i := range order {
		p := crates.pkgs[i]
		source, ok := sources[p.Source]
		if !ok {
			source = a.lockSource(dir, p.Source)
			sources[p.Source] = source
		}
		// A crate without a source is a path crate: a workspace member
		// or a local folder, not a registry package.
		node := ecosystem.GraphNode{Name: p.Name, Version: p.Version, Direct: direct[i], Local: p.Source == "", Source: source}
		for _, j := range crates.edges[i] {
			if k, ok := at[j]; ok {
				// Cargo.lock lists dependencies by name and version only,
				// so an edge carries no requirement.
				node.Requires = append(node.Requires, ecosystem.Edge{Node: k})
			}
		}
		ecosystem.SortEdges(node.Requires)
		g.Nodes[n] = node
	}
	return g, reached
}

// lockSource is the Source Load gives a dependency that resolves from a
// Cargo.lock source field, so that a locked crate is asked about only
// where its declaration would be: crates.io's own entry follows the
// project's [source.crates-io] replacement, and another registry is
// reached by its index. A git or path source has none.
func (a *Adapter) lockSource(dir, source string) string {
	kind, url, ok := strings.Cut(source, "+")
	if !ok {
		return ""
	}
	url, _, _ = strings.Cut(url, "#")
	switch kind {
	case "registry", "sparse":
	default:
		return ""
	}
	if isCratesIOIndex(url) {
		return a.sourceFor(dir, &depEntry{})
	}
	index := url
	if kind == "sparse" {
		index = "sparse+" + url
	}
	return a.sourceFor(dir, &depEntry{registryIndex: index})
}

// isCratesIOIndex reports whether url is crates.io's index as Cargo.lock
// writes it: the git index, or the sparse one.
func isCratesIOIndex(url string) bool {
	url = strings.TrimSuffix(url, "/")
	return url == "https://github.com/rust-lang/crates.io-index" || url == "https://index.crates.io"
}

// packageVersion is package.version when the manifest writes it as a
// string.
func packageVersion(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	doc, err := toml.Parse(data)
	if err != nil {
		return "", false
	}
	v, ok := doc.Get("package", "version")
	return v.Text, ok && v.Kind == toml.String
}

// resolver maps a Cargo.lock dependency entry ("name", "name version", or
// "name version (source)") to the index of the package it names.
func (l *lockfile) resolver() func(string) (int, bool) {
	return func(entry string) (int, bool) {
		name, rest, _ := strings.Cut(entry, " ")
		ver, source, _ := strings.Cut(rest, " ")
		source = strings.TrimSuffix(strings.TrimPrefix(source, "("), ")")
		found := -1
		for i, p := range l.Package {
			if p.Name != name || ver != "" && p.Version != ver || source != "" && p.Source != source {
				continue
			}
			if found >= 0 {
				return 0, false // ambiguous; Cargo writes enough to tell them apart
			}
			found = i
		}
		return found, found >= 0
	}
}
