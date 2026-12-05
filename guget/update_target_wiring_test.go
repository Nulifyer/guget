package main

import (
	"fmt"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

// TestAssessPackageMatchesTheOldComputation checks that assessPackage, now
// built on updates.Choose, gives every field the old computation gave, for
// every policy and every equivalence input, down to which entry of
// info.Versions it points at (defaultVersionCursor compares pointers).
func TestAssessPackageMatchesTheOldComputation(t *testing.T) {
	policies := []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable, "bogus"}
	inputs := append(equivalenceInputs(),
		equivalenceInput{"no metadata", nil, testRefs("1.0.0"), targetsOf("net8.0")},
		equivalenceInput{"no versions", &feed.PackageInfo{ID: "Example"}, testRefs("1.0.0-beta"), targetsOf("net8.0")},
		equivalenceInput{"advisories", advisoryPackage(), testRefs("1.0.0", "1.1.0", "1.0"), targetsOf("net8.0")},
	)
	for _, input := range inputs {
		stable := legacyAssessPackage(input.info, input.refs, input.frameworks, UpdateTargetStable)
		for _, policy := range policies {
			want := legacyAssessPackage(input.info, input.refs, input.frameworks, policy)
			got := assessPackage(input.info, input.refs, input.frameworks, policy)
			check := func(field string, w, g any) {
				if fmt.Sprint(w) != fmt.Sprint(g) {
					t.Errorf("%s under %s: %s = %v, want %v", input.name, policy, field, g, w)
				}
			}
			same := func(field string, w, g *feed.PackageVersion) {
				if w != g {
					t.Errorf("%s under %s: %s = %s, want %s (same entry)", input.name, policy, field, versionText(g), versionText(w))
				}
			}
			check("Policy", want.Policy, got.Policy)
			// With no versions nothing is chosen; the old computation still
			// reported whether prereleases would have counted.
			if input.info == nil || len(input.info.Versions) > 0 {
				check("Prerelease", want.Prerelease, got.Prerelease)
			}
			same("Candidate", want.Candidate, got.Candidate)
			if want.Candidate != nil {
				check("CandidateCompatibility", want.CandidateCompatibility, got.CandidateCompatibility)
			}
			same("Target", want.Target, got.Target)
			same("Latest", stable.Candidate, got.Latest)
			same("LatestTarget", stable.Target, got.LatestTarget)
			same("LatestStable", want.LatestStable, got.LatestStable)
			same("LatestVersion", want.LatestVersion, got.LatestVersion)
			check("Installed", want.Installed, got.Installed)
			check("Advisories", want.Advisories, got.Advisories)
			check("Deprecations", want.Deprecations, got.Deprecations)
		}
	}
}

func advisoryPackage() *feed.PackageInfo {
	info := testPackage("1.0.0", "1.1.0", "2.0.0")
	for i := range info.Versions {
		switch info.Versions[i].SemVer.String() {
		case "1.0.0":
			info.Versions[i].Vulnerabilities = []feed.PackageVulnerability{{Severity: 2, AdvisoryURL: "https://example.test/a"}}
		case "1.1.0":
			info.Versions[i].Deprecation = &feed.PackageDeprecation{Reasons: []string{"Legacy"}}
		}
	}
	return info
}

// largeFeed is a feed the size of the biggest on nuget.org, with framework
// lists, for comparing the cost of the two computations.
func largeFeed() *feed.PackageInfo {
	var specs []string
	for major := 1; major <= 40; major++ {
		for minor := 0; minor < 40; minor++ {
			specs = append(specs, fmt.Sprintf("%d.%d.0@net8.0,netstandard2.0,net48", major, minor))
			if minor%5 == 0 {
				specs = append(specs, fmt.Sprintf("%d.%d.1-beta@net9.0", major, minor))
			}
		}
	}
	return testPackage(specs...)
}

func BenchmarkAssessPackage(b *testing.B) {
	info := largeFeed()
	refs := testRefs("3.4.0", "10.0.0")
	targets := targetsOf("net8.0")
	b.Run("choose", func(b *testing.B) {
		for range b.N {
			assessPackage(info, refs, targets, UpdateTargetCompatibleStable)
		}
	})
	b.Run("legacy-two-policies", func(b *testing.B) {
		for range b.N {
			legacyAssessPackage(info, refs, targets, UpdateTargetCompatibleStable)
			legacyAssessPackage(info, refs, targets, UpdateTargetStable)
		}
	})
}
