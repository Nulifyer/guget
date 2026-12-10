package nuget

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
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
