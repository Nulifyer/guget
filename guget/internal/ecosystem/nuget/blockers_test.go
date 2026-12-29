package nuget

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// An update of A to a version whose dependency group asks for more of B
// than the project requests is blocked until B is updated; the framework
// rule picks which groups count.
func TestBlockersDependencyGroups(t *testing.T) {
	group := func(target, expression string) feed.DependencyGroup {
		g := feed.DependencyGroup{TargetFramework: target}
		if expression != "" {
			g.Dependencies = []feed.PackageDependency{{ID: "b", Range: expression}}
		}
		return g
	}
	tests := []struct {
		name      string
		groups    []feed.DependencyGroup
		requested string
		target    string
		conflict  bool
	}{
		{"exact group wins", []feed.DependencyGroup{group("net8.0", "[2.0.0,)"), group(".NETStandard2.0", "1.0.0")}, "1.0.0", "net8.0", true},
		{"exact group has no dependency", []feed.DependencyGroup{group("net8.0", ""), group(".NETStandard2.0", "[2.0.0,)")}, "1.0.0", "net8.0", false},
		{"all compatible groups conflict", []feed.DependencyGroup{group(".NETStandard2.0", "[2.0.0,)"), group(".NETStandard2.1", "[3.0.0,)")}, "1.0.0", "net8.0", true},
		{"one compatible group permits", []feed.DependencyGroup{group(".NETStandard2.0", "[2.0.0,)"), group(".NETStandard2.1", "1.0.0")}, "1.0.0", "net8.0", false},
		{"incompatible group ignored", []feed.DependencyGroup{group("net9.0", "[2.0.0,)"), group(".NETStandard2.0", "1.0.0")}, "1.0.0", "net8.0", false},
		{"unknown group is ambiguous", []feed.DependencyGroup{group("unknownfx1.0", ""), group(".NETStandard2.0", "[2.0.0,)")}, "1.0.0", "net8.0", false},
		{"platform group does not apply to plain target", []feed.DependencyGroup{group("net8.0-windows", ""), group(".NETStandard2.0", "[2.0.0,)")}, "1.0.0", "net8.0", true},
		{"exact group matches long framework name", []feed.DependencyGroup{group(".NETFramework4.7.2", "[2.0.0,)"), group(".NETStandard2.0", "1.0.0")}, "1.0.0", "net472", true},
		{"fallback group applies without a compatible group", []feed.DependencyGroup{group(".NETFramework4.7.2", "[2.0.0,)")}, "1.0.0", "net8.0", true},
		{"unknown target", []feed.DependencyGroup{group("", "[2.0.0,)")}, "1.0.0", "$(Framework)", false},
		{"no dependency metadata", nil, "1.0.0", "net8.0", false},
		{"exact direct request", []feed.DependencyGroup{group("net8.0", "[2.0.0,)")}, "[1.0.0]", "net8.0", true},
		{"higher direct request", []feed.DependencyGroup{group("net8.0", "[2.0.0,)")}, "3.0.0", "net8.0", false},
		{"matching inclusive bound", []feed.DependencyGroup{group("net8.0", "[1.0.0,)")}, "1.0.0", "net8.0", false},
		{"matching exclusive bound", []feed.DependencyGroup{group("net8.0", "(1.0.0,2.0.0]")}, "1.0.0", "net8.0", true},
		{"floating direct request", []feed.DependencyGroup{group("net8.0", "[2.0.0,)")}, "1.*", "net8.0", false},
		{"range direct request", []feed.DependencyGroup{group("net8.0", "[2.0.0,)")}, "[1.0.0,)", "net8.0", false},
		{"property direct request", []feed.DependencyGroup{group("net8.0", "[2.0.0,)")}, "$(Version)", "net8.0", false},
		{"invalid dependency range", []feed.DependencyGroup{group("net8.0", "[3.0.0,2.0.0)")}, "1.0.0", "net8.0", false},
		{"empty dependency range", []feed.DependencyGroup{group("net8.0", "(2.0.0,2.0.0)")}, "1.0.0", "net8.0", false},
		{"unbounded lower range", []feed.DependencyGroup{group("net8.0", "(,2.0.0]")}, "1.0.0", "net8.0", false},
		{"floating dependency", []feed.DependencyGroup{group("net8.0", "2.*")}, "1.0.0", "net8.0", false},
		{"duplicate dependency metadata", []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "B", Range: "[2.0.0,)"}, {ID: "b", Range: "[3.0.0,)"}}}}, "1.0.0", "net8.0", false},
		{"prerelease lower bound", []feed.DependencyGroup{group("net8.0", "[2.0.0-rc.2,)")}, "2.0.0-rc.1", "net8.0", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &msbuild.ParsedProject{
				FilePath:         "/workspace/App.csproj",
				TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework(tt.target): {}},
				Packages: set.Set[msbuild.PackageReference]{
					{Name: "A", Version: nugetversion.ParseSemVer("1.0.0"), Requested: "1.0.0"}:           {},
					{Name: "B", Version: nugetversion.ParseSemVer(tt.requested), Requested: tt.requested}: {},
				},
			}
			project := ecosystem.Project{Manifest: p.FilePath, Dependencies: []ecosystem.Dependency{{Name: "A"}, {Name: "B"}}}
			got := blockersFor(nil, project, Needs(p, "A", tt.groups, unreadInfo))
			if (len(got) > 0) != tt.conflict {
				t.Fatalf("blockers=%+v, want conflict=%v", got, tt.conflict)
			}
			if tt.conflict && (got[0].Dep != 1 || got[0].Requested != tt.requested) {
				t.Fatalf("blocker=%+v, want B requested %s", got[0], tt.requested)
			}
		})
	}
}

// Two direct declarations of the dependency are ambiguous: which one
// restore raises is not known, so neither blocks.
func TestBlockersIgnoreAmbiguousDirectDeclarations(t *testing.T) {
	p := &msbuild.ParsedProject{
		FilePath:         "/workspace/App.csproj",
		TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net8.0"): {}},
		Packages: set.Set[msbuild.PackageReference]{
			{Name: "A", Version: nugetversion.ParseSemVer("1.0.0")}: {},
			{Name: "B", Version: nugetversion.ParseSemVer("1.0.0")}: {},
			{Name: "b", Version: nugetversion.ParseSemVer("3.0.0")}: {},
		},
	}
	project := ecosystem.Project{Manifest: p.FilePath, Dependencies: []ecosystem.Dependency{{Name: "A"}, {Name: "B"}, {Name: "b"}}}
	groups := []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "B", Range: "[2.0.0,)"}}}}
	if got := blockersFor(nil, project, Needs(p, "A", groups, unreadInfo)); len(got) != 0 {
		t.Fatalf("ambiguous declarations treated as known: %+v", got)
	}
}

// unreadInfo is metadata of which nothing has been read.
func unreadInfo(*msbuild.ParsedProject, string) *feed.PackageInfo { return nil }

// What restore refuses beside a range or a float, as the .NET 10 SDK's does
// with Y 8.0.1, 8.0.5, 8.5.0 and 10.0.0 in its feed.
func TestNeedsJudgeWhatRestoreTakesForARange(t *testing.T) {
	info := &feed.PackageInfo{}
	for _, v := range []string{"10.0.0", "8.5.0", "8.0.5", "8.0.1"} {
		info.Versions = append(info.Versions, feed.PackageVersion{SemVer: nugetversion.ParseSemVer(v)})
	}
	needs := []string{"8.0.1", "8.0.5", "8.0.9", "8.5.0", "8.7.0", "10.0.0"}
	for requested, refused := range map[string][]string{
		"8.0.*":         {"8.5.0", "8.7.0", "10.0.0"},
		"[8.0.*,9.0.0)": {"8.5.0", "8.7.0", "10.0.0"},
		"8.*":           {"10.0.0"},
		"*":             nil,
		"[8.0.0,9.0.0)": {"8.0.5", "8.0.9", "8.5.0", "8.7.0", "10.0.0"},
		"[8.0.0,)":      {"8.0.5", "8.0.9", "8.5.0", "8.7.0", "10.0.0"},
		"[8.0.1]":       {"8.0.5", "8.0.9", "8.5.0", "8.7.0", "10.0.0"},
		"(8.0.1,9.0.0)": {"8.0.9", "8.5.0", "8.7.0", "10.0.0"},
	} {
		p := &msbuild.ParsedProject{
			FilePath:         "/workspace/App.csproj",
			TargetFrameworks: set.Set[framework.TargetFramework]{framework.ParseTargetFramework("net8.0"): {}},
			Packages:         set.Set[msbuild.PackageReference]{{Name: "Y", Version: nugetversion.RequestedVersion(requested), Requested: requested}: {}},
		}
		var got []string
		for _, need := range needs {
			groups := []feed.DependencyGroup{{TargetFramework: "net8.0", Dependencies: []feed.PackageDependency{{ID: "Y", Range: "[" + need + ",)"}}}}
			if len(Needs(p, "X", groups, func(*msbuild.ParsedProject, string) *feed.PackageInfo { return info })) > 0 {
				got = append(got, need)
			}
		}
		if !slices.Equal(got, refused) {
			t.Errorf("Y %s refuses %v, want %v", requested, got, refused)
		}
	}
}
