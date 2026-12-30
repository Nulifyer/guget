package nuget

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// Graph is the project's resolved graph. It is the restored one
// (RestoredGraph) when that is current; for a project that is not restored
// or whose restore is out of date, guget resolves one from the project
// files as they are (estimateGraph). When that fails too, a restore that is
// out of date is shown as it was (Graph.Outdated), and a project without
// one is a NotRestoredError with why. A packages.config project's is the
// packages its file lists (configRequires).
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	graph, err := a.RestoredGraph(ctx, project)
	if parsed, _ := a.parsedProject(project); err == nil && parsed != nil && parsed.UsesPackagesConfig() {
		return a.configRequires(ctx, project, parsed, graph)
	}
	var notRestored *NotRestoredError
	if !errors.As(err, &notRestored) {
		return graph, err
	}
	estimate, estimateErr := a.estimateGraph(ctx, project)
	switch {
	case ctx.Err() != nil:
		return ecosystem.Graph{}, ctx.Err()
	case estimateErr == nil:
		return estimate, nil
	case len(graph.Nodes) > 0:
		graph.Outdated = fmt.Sprintf("%s; guget cannot resolve it: %v", notRestored.Problems, estimateErr)
		return graph, nil
	}
	return ecosystem.Graph{}, &NotRestoredError{Problems: fmt.Sprintf("%s; guget cannot estimate its graph: %v", notRestored.Problems, estimateErr), Estimate: estimateErr.Error()}
}

// estimateGraph resolves the project's graph from its files the way
// restore does, from the NuGet package folder and the project's sources,
// and runs no dotnet. The graph is Approximate: restore also reads what
// guget does not, such as a condition only MSBuild evaluates or the list
// of packages an older SDK prunes.
func (a *Adapter) estimateGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	// The lookups started ahead of the walk end with it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	parsed, err := a.parsedProject(project)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	src, why, err := a.lockSource(ctx, parsed, nil)
	if err == nil && why != "" {
		err = errors.New(why)
	}
	if err != nil {
		return ecosystem.Graph{}, err
	}
	ev := &lockEvaluator{read: os.ReadFile, cache: msbuild.NewParseCache(), projects: map[string]*lockProject{}, dir: filepath.Dir(parsed.FilePath), estimate: true}
	root, why, err := ev.project(parsed.FilePath)
	var plan *lockPlan
	if err == nil && why == "" {
		plan, why, err = ev.plan(ctx, root, src, nil)
	}
	if err == nil && why != "" {
		err = errors.New(why)
	}
	if err != nil {
		return ecosystem.Graph{}, err
	}
	if project.Lockfile != "" {
		if data, err := os.ReadFile(project.Lockfile); err == nil {
			if old, err := lockgraph.Parse(data); err == nil {
				lockFloats(plan, old)
			}
		}
	}

	// The result as restore would record it.
	doc := assetsDocument{
		Targets:                     map[string]map[string]assetsLibrary{},
		ProjectFileDependencyGroups: map[string][]string{},
		Libraries:                   map[string]assetsLocation{},
	}
	doc.Project.Frameworks = map[string]assetsFramework{}
	packages, failed := map[string]bool{}, map[string]error{}
	for _, fw := range plan.Frameworks {
		req := lockgraph.Request{Root: fw.Root, Prune: fw.Prune, Estimate: true}
		if fw.Pinning {
			req.Pinned = map[string]nugetversion.VersionRange{}
			for key, c := range fw.Central {
				req.Pinned[key] = c.Range
			}
		}
		res, err := lockgraph.Resolve(ctx, fw.Provider, req)
		if why, err := unsupportedWhy(err); err != nil {
			return ecosystem.Graph{}, err
		} else if why != "" {
			return ecosystem.Graph{}, errors.New(why)
		}
		target := map[string]assetsLibrary{}
		for id, err := range res.Failed {
			why, _ := unsupportedWhy(err)
			failed[id] = errors.New(cmp.Or(why, err.Error()))
		}
		for _, p := range res.Packages {
			packages[p.ID] = true
			target[p.ID+"/"+p.Version.Normalized()] = assetsLibrary{Type: "package", Dependencies: assetsRanges(p.Dependencies)}
		}
		for _, p := range res.Projects {
			id := p.Name + "/" + p.Version.Normalized()
			target[id] = assetsLibrary{Type: "project", Dependencies: assetsRanges(p.Dependencies)}
			if of := ev.byName(p.Name); of != nil {
				doc.Libraries[id] = assetsLocation{MSBuildProject: of.path}
			}
		}
		doc.Targets[fw.Name] = target
		for _, d := range fw.Root.Dependencies {
			doc.ProjectFileDependencyGroups[fw.Name] = append(doc.ProjectFileDependencyGroups[fw.Name], d.Name)
		}
		doc.Project.Frameworks[fw.Name] = assetsFramework{TargetAlias: fw.Name}
	}
	if len(failed) > 0 && len(failed) == len(packages) {
		return ecosystem.Graph{}, errors.New(ecosystem.Incompletion(failed))
	}
	graph := doc.graph(project.Manifest)
	graph.From, graph.Approximate, graph.Incomplete = "the project files", true, ecosystem.Incompletion(failed)
	for i, node := range graph.Nodes {
		if failed[node.Name] != nil {
			graph.Nodes[i].Version = ""
		}
	}
	a.fillGraphSources(project, &graph)
	return a.withConfigPackages(project, parsed, graph), nil
}

// assetsRanges are deps as a library in project.assets.json lists them: a
// PrivateAssets="All" dependency is not one of them.
func assetsRanges(deps []lockgraph.Dependency) map[string]string {
	out := map[string]string{}
	for _, d := range deps {
		if d.Suppress {
			continue
		}
		out[d.Name] = ""
		if d.HasRange {
			out[d.Name] = lockgraph.ShortRangeString(d.Range)
		}
	}
	return out
}
