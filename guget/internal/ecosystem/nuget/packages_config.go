package nuget

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/parallel"
)

// packagesConfigKind is the Kind of a dependency from a packages.config,
// also when the file is packages.<ProjectName>.config.
const packagesConfigKind = "packages.config"

const (
	// PackagesConfigReason is why a package of a packages.config project is
	// read-only.
	PackagesConfigReason = "guget does not edit packages.config"
	// PackagesConfigRestore is why guget restore leaves the project out.
	PackagesConfigRestore = "dotnet restore does not restore packages.config; use nuget.exe restore or Visual Studio"
)

// UsesPackagesConfig reports whether NuGet restores project from its
// packages.config.
func (a *Adapter) UsesPackagesConfig(project ecosystem.Project) bool {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	a.mu.Unlock()
	return p != nil && p.UsesPackagesConfig()
}

// InPackagesConfig reports whether dep is an entry of a packages.config. It
// is at exactly the version written there, and takes part in no restore of
// PackageReference items, so nothing limits it or is limited by it.
func InPackagesConfig(dep ecosystem.Dependency) bool { return dep.Kind == packagesConfigKind }

// ConfigDependencies are the entries of p's packages.config, read-only.
// allowedVersions, the range nuget.exe update stays in, is the effective spec
// when it has the version in use, so that it holds the package as a range
// does.
func ConfigDependencies(p *msbuild.ParsedProject) []ecosystem.Dependency {
	if p.PackagesConfig == nil {
		return nil
	}
	var deps []ecosystem.Dependency
	for _, entry := range p.PackagesConfig.Packages {
		dep := ecosystem.Dependency{
			Name:           entry.ID,
			Kind:           packagesConfigKind,
			Spec:           entry.Version,
			EffectiveSpec:  entry.Version,
			Resolved:       entry.Version,
			ReferenceOwner: p.PackagesConfig.Path,
			VersionOwner:   p.PackagesConfig.Path,
			Edit:           ecosystem.EditSupport{Reason: PackagesConfigReason},
		}
		if entry.Development {
			dep.Role = ecosystem.RoleDev
		}
		if allowed, ok := nugetversion.ParseVersionRange(entry.AllowedVersions); ok && entry.AllowedVersions != "" {
			pinned, held := msbuild.IsExactLock(entry.AllowedVersions), nugetversion.Held(entry.AllowedVersions)
			if (pinned || held) && allowed.Satisfies(nugetversion.ParseSemVer(entry.Version)) {
				dep.EffectiveSpec, dep.Pinned, dep.Held = entry.AllowedVersions, pinned, held && !pinned
			} else {
				dep.Notes = append(dep.Notes, ecosystem.Note{Label: "allowedVersions", Text: entry.AllowedVersions})
			}
		}
		if entry.TargetFramework != "" {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: "targetFramework", Text: entry.TargetFramework})
		}
		if p.PackagesConfig.Ignored {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: filepath.Base(p.PackagesConfig.Path), Text: "not restored: the project uses PackageReference"})
		}
		deps = append(deps, dep)
	}
	return deps
}

// withConfigPackages is graph with the entries of p's packages.config after
// its own nodes, each direct.
func (a *Adapter) withConfigPackages(project ecosystem.Project, p *msbuild.ParsedProject, graph ecosystem.Graph) ecosystem.Graph {
	if p.PackagesConfig == nil {
		return graph
	}
	if graph.From == "" {
		graph.From = filepath.Base(p.PackagesConfig.Path)
	}
	own := ecosystem.Graph{}
	frameworks := graph.Frameworks()
	for _, entry := range p.PackagesConfig.Packages {
		own.Nodes = append(own.Nodes, ecosystem.GraphNode{Name: entry.ID, Version: entry.Version, Direct: true, Frameworks: frameworks})
	}
	a.fillGraphSources(project, &own)
	graph.Nodes = append(graph.Nodes, own.Nodes...)
	return graph
}

// configRequires is graph, the packages p's packages.config lists, with
// which of them requires which: the dependency group the sources give each
// version for p's framework. A package that is required and not listed is
// left out, as NuGet does not restore it.
func (a *Adapter) configRequires(ctx context.Context, project ecosystem.Project, p *msbuild.ParsedProject, graph ecosystem.Graph) (ecosystem.Graph, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	listed := make(map[string]int, len(graph.Nodes))
	for i, node := range graph.Nodes {
		listed[strings.ToLower(node.Name)] = i
	}
	edges, problems := make([][]ecosystem.Edge, len(graph.Nodes)), make([]error, len(graph.Nodes))
	parallel.For(len(graph.Nodes), func(i int) {
		node := graph.Nodes[i]
		var needs []feed.PackageDependency
		if needs, problems[i] = s.dependenciesOf(ctx, node.Name, node.Version, configTarget(p, node.Name)); problems[i] != nil {
			return
		}
		for _, need := range needs {
			at, ok := listed[strings.ToLower(need.ID)]
			if ok && at != i && !slices.ContainsFunc(edges[i], func(e ecosystem.Edge) bool { return e.Node == at }) {
				edges[i] = append(edges[i], ecosystem.Edge{Node: at, Spec: need.Range})
			}
		}
	})
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	failed := map[string]error{}
	for i := range graph.Nodes {
		graph.Nodes[i].Requires = edges[i]
		if problems[i] != nil {
			failed[graph.Nodes[i].Name] = problems[i]
		}
	}
	graph.Incomplete = ecosystem.Incompletion(failed)
	return graph, nil
}

// configTarget is the framework whose dependencies NuGet took for the entry
// of id: the project's, or the one the entry records when guget cannot tell
// the project's.
func configTarget(p *msbuild.ParsedProject, id string) framework.TargetFramework {
	for target := range p.TargetFrameworks {
		if !target.IsUnsupported() {
			return target
		}
	}
	for _, entry := range p.PackagesConfig.Packages {
		if strings.EqualFold(entry.ID, id) {
			return framework.ParseTargetFramework(entry.TargetFramework)
		}
	}
	return framework.TargetFramework{}
}

// dependenciesOf are what name at version requires in target.
func (s scope) dependenciesOf(ctx context.Context, name, version string, target framework.TargetFramework) ([]feed.PackageDependency, error) {
	metadata := s.metadata(ctx, name)
	if metadata.Info == nil {
		if metadata.Err != nil {
			return nil, metadata.Err
		}
		return nil, feed.ErrPackageNotFound
	}
	want := nugetversion.ParseSemVer(version)
	at := slices.IndexFunc(metadata.Info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.Equal(want) })
	if at < 0 {
		return nil, fmt.Errorf("no source has %s", version)
	}
	groups := metadata.Info.Versions[at].DependencyGroups
	candidates := make([]framework.TargetFramework, len(groups))
	for i, group := range groups {
		candidates[i] = framework.ParsePackageFramework(group.TargetFramework)
	}
	pick, err := framework.Nearest(target, candidates)
	if errors.Is(err, framework.ErrNearestUnsure) {
		return nil, fmt.Errorf("its dependencies for %s are not covered", target)
	}
	if err != nil || pick < 0 {
		return nil, err
	}
	return groups[pick].Dependencies, nil
}
