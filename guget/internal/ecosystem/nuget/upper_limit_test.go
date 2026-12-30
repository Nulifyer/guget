package nuget

import (
	"reflect"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// AutoFixture.AutoNSubstitute 4.18.1's groups: net10.0 reads
// netstandard2.0's, which allows NSubstitute < 6.0.0. Without guessing
// the nearest group, net10.0 is capped only where every group that
// applies caps it, and the loosest bound is the one given.
func TestUpperLimitTakesEveryGroupThatApplies(t *testing.T) {
	groups := []feed.DependencyGroup{
		{TargetFramework: ".NETFramework4.5.2", Dependencies: []feed.PackageDependency{{ID: "NSubstitute", Range: "[2.0.3, 6.0.0)"}}},
		{TargetFramework: ".NETStandard1.5", Dependencies: []feed.PackageDependency{{ID: "NSubstitute", Range: "[2.0.3, 5.0.0)"}}},
		{TargetFramework: ".NETStandard2.0", Dependencies: []feed.PackageDependency{{ID: "NSubstitute", Range: "[2.0.3, 6.0.0)"}}},
	}
	net10 := []framework.TargetFramework{framework.ParseTargetFramework("net10.0")}
	for _, tc := range []struct {
		to, want string
		capped   bool
	}{
		{"5.3.0", "", false},
		{"6.0.0", "< 6.0.0", true},
		{"6.2.0", "< 6.0.0", true},
	} {
		got, capped := upperLimit(groups, net10, "nsubstitute", nugetversion.ParseSemVer(tc.to))
		if got != tc.want || capped != tc.capped {
			t.Errorf("%s: %q %v, want %q %v", tc.to, got, capped, tc.want, tc.capped)
		}
	}
	// An inclusive bound allows the version it names.
	inclusive := []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "[1.0.0, 2.0.0]"}}}}
	net8 := []framework.TargetFramework{framework.ParseTargetFramework("net8.0")}
	if got, capped := upperLimit(inclusive, net8, "Sub", nugetversion.ParseSemVer("2.0.0")); capped {
		t.Errorf("2.0.0 capped by %q", got)
	}
	if got, _ := upperLimit(inclusive, net8, "Sub", nugetversion.ParseSemVer("2.0.1")); got != "<= 2.0.0" {
		t.Errorf("2.0.1: %q", got)
	}
}

// A cap split across a ProjectReference is found in both directions, and
// a private reference (PrivateAssets all) stays in its own project's
// restore: it neither caps a project that references it nor reaches one.
func TestLimitsFollowProjectReferences(t *testing.T) {
	auto := &feed.PackageInfo{Versions: []feed.PackageVersion{{
		SemVer:           nugetversion.ParseSemVer("1.0.0"),
		DependencyGroups: []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "[1.0.0, 2.0.0)"}}}},
	}}}
	infoFor := func(_ *msbuild.ParsedProject, id string) *feed.PackageInfo {
		if id == "Auto" {
			return auto
		}
		return nil
	}
	project := func(path, pkg, private string, refs ...string) *msbuild.ParsedProject {
		return &msbuild.ParsedProject{
			FilePath:          path,
			TargetFrameworks:  set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net8.0"): {}},
			Packages:          set.Set[msbuild.PackageReference]{{Name: pkg, Version: nugetversion.ParseSemVer("1.0.0"), Requested: "1.0.0", PrivateAssets: private}: {}},
			ProjectReferences: refs,
		}
	}
	to := nugetversion.ParseSemVer("2.0.0")
	for _, tc := range []struct {
		name           string
		top, below     string // T's package and L's
		private, mover string // which project's reference is private; which moves Sub
		want           string
	}{
		{name: "T1", top: "Sub", below: "Auto", mover: "T", want: "/w/L/L.csproj"},
		{name: "T2", top: "Auto", below: "Sub", mover: "L", want: "/w/T/T.csproj"},
		{name: "T1 private Auto", top: "Sub", below: "Auto", private: "L", mover: "T"},
		{name: "T2 private Sub", top: "Auto", below: "Sub", private: "L", mover: "L"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privateOf := func(name string) string {
				if tc.private == name {
					return "All"
				}
				return ""
			}
			l := project("/w/L/L.csproj", tc.below, privateOf("L"))
			top := project("/w/T/T.csproj", tc.top, privateOf("T"), "/w/L/L.csproj")
			projects := []*msbuild.ParsedProject{l, top}
			mover := map[string]*msbuild.ParsedProject{"L": l, "T": top}[tc.mover]
			got := ""
			for _, need := range NewProjectGraph(projects, nil).Limits(mover, "Sub", to, infoFor) {
				if need.Name != "Auto" || need.Limit != "Sub < 2.0.0" {
					t.Fatalf("need %+v", need)
				}
				got += need.Project
			}
			if got != tc.want {
				t.Fatalf("capped by %q, want %q", got, tc.want)
			}
			// The adapter reads only the references that bound Sub, and
			// finds the same limits.
			graph := NewProjectGraph(projects, nil)
			remembered := New(Options{}).graphLimits(graph, 0, nil, mover, "Sub", to, infoFor)
			if all := graph.Limits(mover, "Sub", to, infoFor); !reflect.DeepEqual(remembered, all) {
				t.Fatalf("remembered limits %+v, want %+v", remembered, all)
			}
		})
	}
}

// Remembered limits last only while the graph and the metadata they read
// stay the same: a limit whose package's metadata arrives later is found
// on the next generation, and a package nothing bounds has none.
func TestRememberedLimitsFollowTheMetadata(t *testing.T) {
	auto := &feed.PackageInfo{Versions: []feed.PackageVersion{{
		SemVer:           nugetversion.ParseSemVer("1.0.0"),
		DependencyGroups: []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "[1.0.0, 2.0.0)"}, {ID: "Other", Range: "1.0.0"}}}},
	}}}
	known := false
	infoFor := func(_ *msbuild.ParsedProject, id string) *feed.PackageInfo {
		if known && id == "Auto" {
			return auto
		}
		return nil
	}
	refs := set.Set[msbuild.PackageReference]{}
	for _, name := range []string{"Auto", "Sub", "Other"} {
		refs[msbuild.PackageReference{Name: name, Version: nugetversion.ParseSemVer("1.0.0"), Requested: "1.0.0"}] = struct{}{}
	}
	p := &msbuild.ParsedProject{
		FilePath:         "/w/P/P.csproj",
		TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net8.0"): {}},
		Packages:         refs,
	}
	graph := NewProjectGraph([]*msbuild.ParsedProject{p}, nil)
	a := New(Options{})
	to := nugetversion.ParseSemVer("2.0.0")
	if got := a.graphLimits(graph, 0, nil, p, "Sub", to, infoFor); len(got) != 0 {
		t.Fatalf("limits before Auto's metadata: %+v", got)
	}
	known = true
	if got := a.graphLimits(graph, 1, nil, p, "Sub", to, infoFor); len(got) != 1 || got[0].Name != "Auto" || got[0].Limit != "Sub < 2.0.0" {
		t.Fatalf("limits once Auto's metadata is known: %+v", got)
	}
	if got := a.graphLimits(graph, 1, nil, p, "Sub", nugetversion.ParseSemVer("1.5.0"), infoFor); len(got) != 0 {
		t.Fatalf("1.5.0 is under the limit: %+v", got)
	}
	if got := a.graphLimits(graph, 1, nil, p, "Other", to, infoFor); len(got) != 0 {
		t.Fatalf("Other has no upper bound: %+v", got)
	}
}

// A project limited to some of its target frameworks, for a declaration
// only those read, has limits of its own: they are not remembered for the
// whole project.
func TestRememberedLimitsTellFrameworksApart(t *testing.T) {
	auto := &feed.PackageInfo{Versions: []feed.PackageVersion{{
		SemVer: nugetversion.ParseSemVer("1.0.0"),
		DependencyGroups: []feed.DependencyGroup{
			{TargetFramework: "net6.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "[1.0.0, 2.0.0)"}}},
			{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Sub", Range: "1.0.0"}}},
		},
	}}}
	infoFor := func(_ *msbuild.ParsedProject, id string) *feed.PackageInfo {
		if id == "Auto" {
			return auto
		}
		return nil
	}
	p := &msbuild.ParsedProject{
		FilePath:         "/w/P/P.csproj",
		TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net6.0"): {}, framework.ParseTargetFramework("net8.0"): {}},
		Packages:         set.Set[msbuild.PackageReference]{{Name: "Auto", Version: nugetversion.ParseSemVer("1.0.0"), Requested: "1.0.0"}: {}},
	}
	graph := NewProjectGraph([]*msbuild.ParsedProject{p}, nil)
	a := New(Options{})
	to := nugetversion.ParseSemVer("2.0.0")
	for _, tc := range []struct {
		frameworks []string
		want       int
	}{{[]string{"net6.0"}, 1}, {[]string{"net8.0"}, 0}, {nil, 1}} {
		if got := a.graphLimits(graph, 0, nil, withFrameworks(p, tc.frameworks), "Sub", to, infoFor); len(got) != tc.want {
			t.Errorf("%v: limits %+v, want %d", tc.frameworks, got, tc.want)
		}
	}
}
