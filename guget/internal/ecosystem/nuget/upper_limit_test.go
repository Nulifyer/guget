package nuget

import (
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
func TestGraphLimitsFollowProjectReferences(t *testing.T) {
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
			for _, need := range GraphLimits(projects, ProjectReferences(projects), mover, "Sub", to, infoFor) {
				if need.Name != "Auto" || need.Limit != "Sub < 2.0.0" {
					t.Fatalf("need %+v", need)
				}
				got += need.Project
			}
			if got != tc.want {
				t.Fatalf("capped by %q, want %q", got, tc.want)
			}
		})
	}
}
