package nuget

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
)

// scope is one project's source configuration: its scope index in the
// workspace view of the sources, and the services for its HTTP sources.
type scope struct {
	project  *msbuild.ParsedProject
	sources  nugetconfig.Workspace
	index    int
	services []*feed.NugetService
}

// scopeOf resolves project's own source configuration. It fails when the
// configuration cannot be read, so no package name is sent to a source
// the project's mapping would not allow.
func (a *Adapter) scopeOf(project ecosystem.Project) (scope, error) {
	parsed, err := a.parsedProject(project)
	if err != nil {
		return scope{}, err
	}
	sources, err := resolveSources([]*msbuild.ParsedProject{parsed})
	if err != nil {
		return scope{}, fmt.Errorf("NuGet configuration: %w", err)
	}
	return scope{
		project:  parsed,
		sources:  sources,
		index:    sources.Mapping.ScopesForPaths(parsed.FilePath)[0],
		services: metadataServices(sources.Sources),
	}, nil
}

// metadata is name's metadata from the sources the project may get it from.
func (s scope) metadata(ctx context.Context, name string) feed.PackageMetadata {
	byScope := feed.FetchScopedPackageMetadata(ctx, s.services, s.sources.Mapping, name, []int{s.index})
	byScope = feed.AuditScopedMetadata(ctx, s.sources.Mapping, byScope)
	return feed.IntersectScopedMetadata([]int{s.index}, byScope)
}

// Search asks every HTTP source the project restores from, in parallel,
// and merges the results by package ID in source order. The query is the
// user's text, not a declared package, so package source mapping, which
// maps package IDs, does not limit which sources hear it, as dotnet
// package search does not; except that a query the mapping sends to
// private sources alone, which names a private package, is not sent to
// nuget.org (SearchServices).
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil, err
	}
	if len(s.services) == 0 {
		return nil, errors.New("no HTTP NuGet source to search")
	}
	services := SearchServices(s.services, query, func(service *feed.NugetService, id string) bool {
		return len(nugetconfig.EligibleServices(s.sources.Mapping, []*feed.NugetService{service}, s.index, id)) > 0
	})
	answers := make([][]feed.SearchResult, len(services))
	errs := make([]error, len(services))
	var wg sync.WaitGroup
	for i, service := range services {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], errs[i] = service.SearchContext(ctx, query, limit)
		}()
	}
	wg.Wait()
	var results []ecosystem.SearchResult
	seen := make(map[string]bool)
	for i, answer := range answers {
		for _, r := range answer {
			key := strings.ToLower(r.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			result := ecosystem.SearchResult{Name: r.ID, Description: r.Description, Latest: r.Version, Source: services[i].SourceURL()}
			if r.TotalDownloads != nil {
				result.Downloads = *r.TotalDownloads
			}
			results = append(results, result)
		}
	}
	if len(results) == 0 {
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

// Package is what the sources the project may get name from say about it.
// Versions leave out unlisted ones, which restore never picks for a new
// reference; each version's Compat is against the project's frameworks.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	metadata := s.metadata(ctx, name)
	info := metadata.Info
	if info == nil {
		if metadata.Err != nil {
			return ecosystem.PackageInfo{}, metadata.Err
		}
		return ecosystem.PackageInfo{}, fmt.Errorf("package %q %w", name, feed.ErrPackageNotFound)
	}
	out := ecosystem.PackageInfo{
		Name:        info.ID,
		Description: info.Description,
		Repository:  info.RepositoryURL,
		Homepage:    info.ProjectURL,
		Source:      sourceURL(s.sources.Sources, metadata.Source),
		Versions:    []ecosystem.PublishedVersion{},
	}
	if out.Homepage == out.Repository {
		out.Homepage = ""
	}
	for author := range info.Authors {
		out.Authors = append(out.Authors, author)
	}
	sort.Strings(out.Authors)
	if info.Deprecated {
		out.Deprecated = info.DeprecationMessage
		if out.Deprecated == "" {
			out.Deprecated = "deprecated"
		}
	}
	for _, v := range withCompat(publishedVersions(info), info, s.project.TargetFrameworks) {
		if !v.Unlisted {
			out.Versions = append(out.Versions, v)
		}
	}
	return out, nil
}

// Dependencies are the dependency groups version of name declares, one
// entry per dependency and target framework, the framework as Condition.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil, err
	}
	metadata := s.metadata(ctx, name)
	if metadata.Info == nil {
		if metadata.Err != nil {
			return nil, metadata.Err
		}
		return nil, fmt.Errorf("package %q %w", name, feed.ErrPackageNotFound)
	}
	want := nugetversion.ParseSemVer(version)
	for _, v := range metadata.Info.Versions {
		if v.SemVer.Equal(want) {
			return requires(v.DependencyGroups), nil
		}
	}
	return nil, fmt.Errorf("%s %s is not published by the project's NuGet sources", name, version)
}

// Graph reads the restored graph with dotnet package list, which needs
// Options.Runner. The graph lists each framework's packages without edges,
// as dotnet reports them.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if a.opts.Runner == nil {
		return ecosystem.Graph{}, errors.New("reading the restored NuGet graph runs dotnet package list, which this NuGet adapter does not run")
	}
	uses, err := (NuGetGraphInspector{Runner: a.opts.Runner}).ResolveProject(ctx, project.Manifest, true)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	graph := ecosystem.Graph{From: "dotnet package list"}
	seen := make(map[string]int)
	for _, use := range uses {
		key := strings.ToLower(use.PackageID) + "@" + use.ResolvedVersion
		if at, ok := seen[key]; ok {
			graph.Nodes[at].Direct = graph.Nodes[at].Direct || use.Direct
			continue
		}
		seen[key] = len(graph.Nodes)
		graph.Nodes = append(graph.Nodes, ecosystem.GraphNode{Name: use.PackageID, Version: use.ResolvedVersion, Direct: use.Direct})
	}
	return graph, nil
}

// Registries are the sources the project restores from, nuget.org first,
// with the package patterns its source mapping gives each.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil
	}
	sources, patterns := s.sources.Mapping.ScopeSources(s.index)
	var out []ecosystem.Registry
	for _, source := range sources {
		r := ecosystem.Registry{
			Name:          source.Name,
			URL:           source.URL,
			Scope:         "all",
			Public:        publicSource(source.URL),
			Authenticated: source.Username != "" || source.Password != "",
		}
		if patterns != nil {
			r.Scope = strings.Join(patterns[source.Name], " ")
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Public && !out[j].Public })
	return out
}

// AddPlaces: NuGet adds a PackageReference to the project file, with its
// version in a central PackageVersion when the project uses central
// package management.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, "PackageReference")
}

// AddDependency plans adding name at version as the CLI's add does: a
// PackageReference in the project, and a PackageVersion in
// Directory.Packages.props under central package management. A project
// that static evaluation cannot read completely needs MSBuild evaluation,
// which runs only with Options.Runner.
func (a *Adapter) AddDependency(ctx context.Context, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	if kind != "" && kind != "PackageReference" {
		return nil, fmt.Errorf("NuGet adds a PackageReference, not %s", kind)
	}
	parsed, err := msbuild.ParseCsproj(project.Manifest)
	if err != nil {
		return nil, err
	}
	if _, ok := findReference(parsed, name); ok {
		return nil, fmt.Errorf("%s already references %s", parsed.FileName, name)
	}
	plan, _, _, err := PlanPackageMutation("add", name, version, []MutationTarget{{Project: parsed}}, MutationOptions{
		Context: ctx,
		Runner:  a.runner(),
	})
	if err != nil {
		return nil, err
	}
	return changesOf(plan, "adding "+name)
}

// RemoveDependency plans removing the reference as the TUI's remove does.
// It refuses a GlobalPackageReference or a reference inherited from an
// imported file, which other projects share, and a PackageDownload.
func (a *Adapter) RemoveDependency(ctx context.Context, project ecosystem.Project, dep int) ([]edit.Change, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return nil, fmt.Errorf("no dependency %d in %s", dep, project.Manifest)
	}
	d := project.Dependencies[dep]
	if d.Role == ecosystem.RoleDownload {
		return nil, fmt.Errorf("%s is a PackageDownload in %s; guget does not edit it", d.Name, filepath.Base(d.VersionOwner))
	}
	parsed, err := msbuild.ParseCsproj(project.Manifest)
	if err != nil {
		return nil, err
	}
	plan, _, _, err := PlanPackageMutation("remove", d.Name, "", []MutationTarget{{Project: parsed}}, MutationOptions{
		Context:         ctx,
		StaticOwnership: true,
		Runner:          a.runner(),
	})
	if err != nil {
		return nil, err
	}
	return changesOf(plan, "removing "+d.Name)
}
