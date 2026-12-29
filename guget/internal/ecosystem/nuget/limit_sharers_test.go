package nuget

import (
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// Whether anything caps a package is asked once, not for each project that
// shares its version: rows ask for every version of every package.
func TestAnUncappedPackageCostsTheSameForAnyNumberOfSharers(t *testing.T) {
	a, project := readingsProject(t, map[string]string{"App.csproj": pendingHead + `<PackageReference Include="Sub" Version="1.0.0"/></ItemGroup></Project>`})
	to := nugetversion.ParseSemVer("2.0.0")
	allocated := func(sharers int) float64 {
		shared := make([]*msbuild.ParsedProject, sharers)
		for i := range shared {
			shared[i] = a.workspace[0]
		}
		return testing.AllocsPerRun(10, func() {
			if got := a.limitBlockers(project, "Sub", to, shared, a.graph, 0, a.sources); len(got) != 0 {
				t.Errorf("limits %+v", got)
			}
		})
	}
	if one, many := allocated(1), allocated(300); many > one {
		t.Errorf("%v allocations for 300 sharers, %v for one", many, one)
	}
}

// A cap one sharer alone has still counts.
func TestACapOfOneSharerCounts(t *testing.T) {
	reads := func(name string, packages ...string) *msbuild.ParsedProject {
		refs := set.Set[msbuild.PackageReference]{}
		for _, id := range packages {
			refs.Add(msbuild.PackageReference{Name: id, Version: nugetversion.ParseSemVer("1.0.0"), Requested: "1.0.0"})
		}
		return &msbuild.ParsedProject{FilePath: filepath.Join("/w", name), Packages: refs,
			TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net8.0"): {}}}
	}
	sharers := []*msbuild.ParsedProject{reads("A.csproj", "Sub"), reads("B.csproj", "Sub", "Auto")}
	a, project := readingsProject(t, map[string]string{"App.csproj": pendingHead + `<PackageReference Include="Sub" Version="1.0.0"/></ItemGroup></Project>`})
	a.metadata = map[string]feed.PackageMetadata{}
	scopes := a.sources.Mapping.ScopesForPaths(sharers[1].FilePath)
	a.metadata[metadataKey(a.sources.Mapping, "Auto", scopes[0])] = feed.PackageMetadata{Info: &feed.PackageInfo{Versions: []feed.PackageVersion{{
		SemVer:           nugetversion.ParseSemVer("1.0.0"),
		DependencyGroups: []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "[1.0.0, 2.0.0)"}}}},
	}}}}
	graph := NewProjectGraph(sharers, nil)
	for to, want := range map[string]int{"2.0.0": 1, "1.5.0": 0, "": 0} {
		if got := a.limitBlockers(project, "Sub", nugetversion.ParseSemVer(to), sharers, graph, 0, a.sources); len(got) != want {
			t.Errorf("to %q: limits %+v, want %d", to, got, want)
		}
	}
}
