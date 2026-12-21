package lockgraph

import (
	"context"
	"slices"
	"strings"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// FrameworkSpec is one target framework of a project as restore sees it.
type FrameworkSpec struct {
	// Name is the lock file's key for the framework ("net8.0").
	Name string
	// Root is the project with its PackageReferences (KindPackage) and
	// ProjectReferences (KindProject) for this framework.
	Root ProjectNode
	// Central are the project's PackageVersion items under central
	// package management, by lowercase name.
	Central map[string]Central
	// Pinning is CentralPackageTransitivePinningEnabled.
	Pinning bool
	// Prune is what restore prunes (Request.Prune).
	Prune map[string]nugetversion.SemVer
	// Pruning is set when restore may prune packages for this framework
	// with data Prune does not hold.
	Pruning bool
	// Provider answers for this framework.
	Provider Provider
}

// Central is one PackageVersion.
type Central struct {
	ID    string
	Range nugetversion.VersionRange
}

// Spec is a project's restore: its frameworks, in the order the lock file
// lists them.
type Spec struct {
	// CentralManagement is central package management, which writes
	// version 2.
	CentralManagement bool
	Frameworks        []FrameworkSpec
	// ContentHash is the base64 SHA-512 of a package's .nupkg.
	ContentHash func(ctx context.Context, id string, version nugetversion.SemVer) (string, error)
	// ProjectID is the lock file's name for a referenced project.
	ProjectID func(name string) string
}

// Build resolves every framework of spec and returns the lock file
// restore writes, with the warnings restore would print.
func Build(ctx context.Context, spec Spec) (*Lockfile, []string, error) {
	out := &Lockfile{Version: 1}
	if spec.CentralManagement {
		out.Version = 2
	}
	var warnings []string
	for _, fw := range spec.Frameworks {
		req := Request{Root: fw.Root, Prune: fw.Prune}
		if fw.Pinning {
			req.Pinned = map[string]nugetversion.VersionRange{}
			for key, c := range fw.Central {
				req.Pinned[key] = c.Range
			}
		}
		res, err := Resolve(ctx, fw.Provider, req)
		if err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, res.Warnings...)
		target := Target{Name: fw.Name}
		packages := slices.Clone(res.Packages)
		slices.SortStableFunc(packages, func(a, b *Package) int {
			if c := compareFold(a.ID, b.ID); c != 0 {
				return c
			}
			return a.Version.Compare(b.Version)
		})
		direct := map[string]Dependency{}
		for _, d := range fw.Root.Dependencies {
			if d.Kind == KindPackage {
				if _, seen := direct[strings.ToLower(d.Name)]; !seen {
					direct[strings.ToLower(d.Name)] = d
				}
			}
		}
		var entries []Entry
		for _, p := range packages {
			hash, err := spec.ContentHash(ctx, p.ID, p.Version)
			if err != nil {
				return nil, nil, err
			}
			e := Entry{ID: p.ID, Resolved: p.Version.Normalized(), ContentHash: hash, Type: TypeTransitive}
			if d, ok := direct[strings.ToLower(p.ID)]; ok {
				e.Type, e.Requested = TypeDirect, RangeString(d.Range)
			} else if c, ok := fw.Central[strings.ToLower(p.ID)]; ok {
				e.Type, e.Requested = TypeCentralTransitive, RangeString(c.Range)
			}
			for _, d := range p.Dependencies {
				e.Dependencies = append(e.Dependencies, Pair{d.Name, ShortRangeString(d.Range)})
			}
			slices.SortStableFunc(e.Dependencies, func(a, b Pair) int { return strings.Compare(a.ID, b.ID) })
			entries = append(entries, e)
		}
		projects := slices.Clone(res.Projects)
		slices.SortStableFunc(projects, func(a, b *ProjectNode) int { return compareFold(a.Name, b.Name) })
		versions := map[string]nugetversion.SemVer{}
		for _, p := range projects {
			versions[strings.ToLower(p.Name)] = p.Version
		}
		for _, p := range projects {
			e := Entry{ID: spec.ProjectID(p.Name), Type: TypeProject}
			for _, d := range p.Dependencies {
				if d.Suppress {
					continue
				}
				text := "[1.0.0, )"
				if d.HasRange {
					text = RangeString(d.Range)
				} else if v, ok := versions[strings.ToLower(d.Name)]; ok && v.Raw != "" {
					text = "[" + v.Normalized() + ", )"
				}
				e.Dependencies = append(e.Dependencies, Pair{d.Name, text})
			}
			slices.SortStableFunc(e.Dependencies, func(a, b Pair) int { return strings.Compare(a.ID, b.ID) })
			entries = append(entries, e)
		}
		slices.SortStableFunc(entries, func(a, b Entry) int { return typeRank(a.Type) - typeRank(b.Type) })
		target.Entries = entries
		out.Targets = append(out.Targets, target)
	}
	return out, warnings, nil
}

// compareFold is .NET's StringComparer.OrdinalIgnoreCase: code units
// compared after upper-casing.
func compareFold(a, b string) int {
	return strings.Compare(strings.ToUpper(a), strings.ToUpper(b))
}
