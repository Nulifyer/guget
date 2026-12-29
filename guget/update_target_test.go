package main

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"

	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// testVersion builds a listed version: "2.0.0" supports everything, a "@"
// suffix lists frameworks ("2.0.0@net8.0,net48"), and "!" marks it unlisted.
func testVersion(spec string) feed.PackageVersion {
	unlisted := strings.HasSuffix(spec, "!")
	spec = strings.TrimSuffix(spec, "!")
	version, frameworks, _ := strings.Cut(spec, "@")
	v := feed.PackageVersion{SemVer: nugetversion.ParseSemVer(version), Unlisted: unlisted}
	if frameworks != "" {
		for _, name := range strings.Split(frameworks, ",") {
			v.Frameworks = append(v.Frameworks, framework.ParsePackageFramework(name))
		}
	}
	return v
}

func testPackage(specs ...string) *feed.PackageInfo {
	info := &feed.PackageInfo{ID: "Example"}
	for _, spec := range specs {
		info.Versions = append(info.Versions, testVersion(spec))
	}
	feed.SortVersionsDesc(info.Versions)
	return info
}

func testRefs(expressions ...string) []msbuild.PackageReference {
	var refs []msbuild.PackageReference
	for _, expression := range expressions {
		refs = append(refs, msbuild.PackageReference{Name: "Example", Version: nugetversion.RequestedVersion(expression), Requested: expression})
	}
	return refs
}

func versionText(v *feed.PackageVersion) string {
	if v == nil {
		return "-"
	}
	return v.SemVer.String()
}

// updateTargetCase is one row of the update-target table, shared with the
// updates.Choose equivalence test.
type updateTargetCase struct {
	name       string
	versions   []string
	refs       []string
	frameworks string
	policy     UpdateTarget
	target     string // update target, "-" for none
	candidate  string
	compat     framework.FrameworkCompatibility
}

func updateTargetCases() []updateTargetCase {
	// The issue #14 feed: a stable line, previews of the next major, and a
	// newer major that only supports a newer framework.
	issue := []string{"10.6.0", "10.7.0", "11.0.0-preview.6", "11.0.0-preview.7"}
	// Later: 11.0.0 shipped, a patch followed, and the next major previews.
	released := append(append([]string(nil), issue...), "11.0.0", "11.0.1", "12.0.0-preview.1")
	return []updateTargetCase{
		{"default stays stable for a stable reference", issue, []string{"10.6.0"}, "net8.0", UpdateTargetCompatibleStable, "10.7.0", "10.7.0", framework.FrameworkCompatible},
		{"default follows a prerelease reference", issue, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"compatible counts prereleases", issue, []string{"10.6.0"}, "net8.0", UpdateTargetCompatible, "11.0.0-preview.7", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"stable keeps the prerelease rule", issue, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetStable, "11.0.0-preview.7", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"stable ignores prereleases for a stable reference", issue, []string{"10.6.0"}, "net8.0", UpdateTargetStable, "10.7.0", "10.7.0", framework.FrameworkCompatible},
		{"a prerelease lower bound counts", issue, []string{"[11.0.0-preview.1,)"}, "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"a floating prerelease range restores the newest", issue, []string{"*-*"}, "net8.0", UpdateTargetCompatibleStable, "-", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"up to date", issue, []string{"10.7.0"}, "net8.0", UpdateTargetCompatibleStable, "-", "10.7.0", framework.FrameworkCompatible},
		{"never downgrade a newer prerelease", []string{"1.0.0", "2.0.0-beta"}, []string{"2.0.0-beta"}, "net8.0", UpdateTargetStable, "-", "2.0.0-beta", framework.FrameworkCompatible},
		{"never downgrade below the installed version", []string{"1.0.0", "2.0.0@net9.0"}, []string{"3.0.0"}, "net8.0", UpdateTargetCompatibleStable, "-", "1.0.0", framework.FrameworkCompatible},
		{"incompatible newer version is skipped", []string{"1.0.0", "1.1.0", "2.0.0@net9.0"}, []string{"1.0.0"}, "net8.0", UpdateTargetCompatibleStable, "1.1.0", "1.1.0", framework.FrameworkCompatible},
		{"stable takes an incompatible version", []string{"1.0.0", "2.0.0@net9.0"}, []string{"1.0.0"}, "net8.0", UpdateTargetStable, "2.0.0", "2.0.0", framework.FrameworkIncompatible},
		{"nothing compatible means no target", []string{"1.0.0@net9.0", "2.0.0@net9.0"}, []string{"1.0.0"}, "net8.0", UpdateTargetCompatibleStable, "-", "-", framework.FrameworkIncompatible},
		{"fallback counts as compatible", []string{"1.0.0", "2.0.0@net48"}, []string{"1.0.0"}, "net8.0", UpdateTargetCompatibleStable, "2.0.0", "2.0.0", framework.FrameworkFallback},
		{"unlisted versions are never chosen", []string{"1.0.0", "2.0.0!"}, []string{"1.0.0"}, "net8.0", UpdateTargetCompatibleStable, "-", "1.0.0", framework.FrameworkCompatible},
		// guget cannot check a version against frameworks it does not
		// know, so it offers none that declares frameworks.
		{"unknown project frameworks offer no unchecked version", []string{"1.0.0", "2.0.0@net9.0"}, []string{"1.0.0"}, "$(Unknown)", UpdateTargetCompatibleStable, "-", "1.0.0", framework.FrameworkCompatible},
		{"unknown project frameworks under stable", []string{"1.0.0", "2.0.0@net9.0"}, []string{"1.0.0"}, "$(Unknown)", UpdateTargetStable, "2.0.0", "2.0.0", framework.FrameworkUnknown},
		{"diverged versions converge without lowering", []string{"1.0.0", "2.0.0", "3.0.0"}, []string{"1.0.0", "3.0.0"}, "net8.0", UpdateTargetCompatibleStable, "3.0.0", "3.0.0", framework.FrameworkCompatible},
		{"diverged versions never lower the newest", []string{"1.0.0", "2.0.0"}, []string{"1.0.0", "3.0.0"}, "net8.0", UpdateTargetCompatibleStable, "-", "2.0.0", framework.FrameworkCompatible},
		{"diverged versions converge on the newest prerelease", []string{"1.0.0", "2.0.0", "3.0.0-beta"}, []string{"1.0.0", "3.0.0-beta"}, "net8.0", UpdateTargetCompatibleStable, "3.0.0-beta", "3.0.0-beta", framework.FrameworkCompatible},
		{"diverged prerelease rule follows the newest reference", []string{"1.0.0", "2.0.0", "3.0.0-beta", "3.0.0-rc"}, []string{"1.0.0", "3.0.0-beta"}, "net8.0", UpdateTargetCompatibleStable, "3.0.0-rc", "3.0.0-rc", framework.FrameworkCompatible},
		{"no reference: adding takes the candidate", issue, nil, "net8.0", UpdateTargetCompatibleStable, "10.7.0", "10.7.0", framework.FrameworkCompatible},
		// A prerelease reference follows prereleases until a newer stable is
		// listed, then takes the newest stable, under compatible-stable and
		// stable. compatible keeps following prereleases.
		{"a prerelease moves to a newer stable", released, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetCompatibleStable, "11.0.1", "11.0.1", framework.FrameworkCompatible},
		{"stable moves a prerelease to a newer stable", released, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetStable, "11.0.1", "11.0.1", framework.FrameworkCompatible},
		{"compatible keeps following prereleases", released, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetCompatible, "12.0.0-preview.1", "12.0.0-preview.1", framework.FrameworkCompatible},
		{"the stable release of the same version replaces its preview", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0"}, []string{"11.0.0-preview.7"}, "net8.0", UpdateTargetCompatibleStable, "11.0.0", "11.0.0", framework.FrameworkCompatible},
		{"an older stable never replaces a prerelease", issue, []string{"11.0.0-preview.7"}, "net8.0", UpdateTargetCompatibleStable, "-", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"the newer stable must be compatible", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0@net9.0"}, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "11.0.0-preview.7", framework.FrameworkCompatible},
		{"stable takes an incompatible newer stable", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0@net9.0"}, []string{"11.0.0-preview.6"}, "net8.0", UpdateTargetStable, "11.0.0", "11.0.0", framework.FrameworkIncompatible},
		{"diverged references move to a stable newer than the newest", []string{"1.0.0", "3.0.0-beta", "3.0.0", "4.0.0-alpha"}, []string{"1.0.0", "3.0.0-beta"}, "net8.0", UpdateTargetCompatibleStable, "3.0.0", "3.0.0", framework.FrameworkCompatible},
	}
}

func TestAssessPackageChoosesTheUpdateTarget(t *testing.T) {
	for _, test := range updateTargetCases() {
		t.Run(test.name, func(t *testing.T) {
			a := assessPackage(testPackage(test.versions...), testRefs(test.refs...), targetsOf(test.frameworks), test.policy)
			if got := versionText(a.Target); got != test.target {
				t.Fatalf("target = %s, want %s", got, test.target)
			}
			if got := versionText(a.Candidate); got != test.candidate {
				t.Fatalf("candidate = %s, want %s", got, test.candidate)
			}
			if a.Candidate != nil && a.CandidateCompatibility != test.compat {
				t.Fatalf("compatibility = %v, want %v", a.CandidateCompatibility, test.compat)
			}
		})
	}
}

func TestAssessPackageReportsLatestVersions(t *testing.T) {
	a := assessPackage(testPackage("1.0.0", "2.0.0", "3.0.0-beta", "4.0.0!"), testRefs("1.0.0"), targetsOf("net8.0"), UpdateTargetCompatibleStable)
	if versionText(a.LatestStable) != "2.0.0" || versionText(a.LatestVersion) != "3.0.0-beta" {
		t.Fatalf("latest stable %s, latest %s", versionText(a.LatestStable), versionText(a.LatestVersion))
	}
	if a.Prerelease || a.Policy != UpdateTargetCompatibleStable {
		t.Fatalf("assessment = %+v", a)
	}
}

func TestAssessPackageReportsWhetherPrereleasesCounted(t *testing.T) {
	info := testPackage("10.7.0", "11.0.0-preview.6", "11.0.0-preview.7", "11.0.0", "12.0.0-preview.1")
	for _, test := range []struct {
		ref        string
		policy     UpdateTarget
		prerelease bool
	}{
		{"11.0.0-preview.6", UpdateTargetCompatibleStable, false}, // 11.0.0 is listed
		{"11.0.0", UpdateTargetCompatibleStable, false},
		{"12.0.0-preview.1", UpdateTargetCompatibleStable, true}, // no newer stable
		{"10.7.0", UpdateTargetCompatible, true},
	} {
		if a := assessPackage(info, testRefs(test.ref), targetsOf("net8.0"), test.policy); a.Prerelease != test.prerelease {
			t.Errorf("%s under %s: prerelease = %v, want %v", test.ref, test.policy, a.Prerelease, test.prerelease)
		}
	}
}

func TestAssessPackageResolvesFloatingAndRestoredVersions(t *testing.T) {
	info := testPackage("1.0.0", "1.5.0", "2.0.0")
	// "1.*" restores 1.5.0, which is what an update compares with. It is a
	// hold, so u has nothing inside it; 2.0.0 is past it, for a to offer.
	if a := assessPackage(info, testRefs("1.*"), nil, UpdateTargetCompatibleStable); a.Target != nil || versionText(a.LatestTarget) != "2.0.0" || len(a.Installed) != 1 || a.Installed[0].String() != "1.5.0" {
		t.Fatalf("target %s latest target %s installed %v", versionText(a.Target), versionText(a.LatestTarget), a.Installed)
	}
	// A restored version newer than the lower bound is the comparison point.
	restored := msbuild.PackageReference{Name: "Example", Requested: "1.0.0", Version: nugetversion.ParseSemVer("2.0.0")}
	if a := assessPackage(info, []msbuild.PackageReference{restored}, nil, UpdateTargetCompatibleStable); a.Target != nil {
		t.Fatalf("restored 2.0.0 is up to date; target %s", versionText(a.Target))
	}
	// No lower bound: any listed version is an update.
	if a := assessPackage(info, testRefs("(,3.0.0)"), nil, UpdateTargetCompatibleStable); versionText(a.Target) != "2.0.0" {
		t.Fatalf("target %s", versionText(a.Target))
	}
}

func TestAssessPackageMatchesInstalledVersionsByNuGetEquality(t *testing.T) {
	info := testPackage("1.0.0", "1.0.1", "2.0.0")
	info.Versions[2].Vulnerabilities = []feed.PackageVulnerability{{AdvisoryURL: "https://advisory.example/1", Severity: 2}}
	info.Versions[1].Deprecation = &feed.PackageDeprecation{Reasons: []string{"Legacy"}, AlternatePackageID: "Other"}
	info.Versions[0].Deprecation = &feed.PackageDeprecation{Reasons: []string{"CriticalBugs"}}

	// "1.0" equals 1.0.0: its advisory applies, 2.0.0's deprecation does not.
	a := assessPackage(info, testRefs("1.0"), nil, UpdateTargetCompatibleStable)
	if !a.Vulnerable() || len(a.Advisories) != 1 || a.Advisories[0].SeverityLabel() != "high" {
		t.Fatalf("advisories = %+v", a.Advisories)
	}
	if a.Deprecated() {
		t.Fatalf("1.0.0 is not deprecated: %+v", a.Deprecations)
	}
	a = assessPackage(info, testRefs("1.0.1"), nil, UpdateTargetCompatibleStable)
	if a.Vulnerable() || !a.Deprecated() || a.Deprecations[0].AlternatePackageID != "Other" {
		t.Fatalf("assessment = %+v", a)
	}
	// Diverged: both installed versions count.
	a = assessPackage(info, testRefs("1.0.0", "1.0.1"), nil, UpdateTargetCompatibleStable)
	if !a.Vulnerable() || !a.Deprecated() || len(a.Installed) != 2 {
		t.Fatalf("assessment = %+v", a)
	}
}

func TestAssessPackageWithoutMetadataHasNoTarget(t *testing.T) {
	a := assessPackage(nil, testRefs("1.0.0"), nil, "bogus")
	if a.Target != nil || a.Candidate != nil || a.Policy != UpdateTargetCompatibleStable {
		t.Fatalf("assessment = %+v", a)
	}
}

func TestParseUpdateTarget(t *testing.T) {
	for _, value := range []string{"compatible-stable", "Compatible", " stable "} {
		if _, ok := parseUpdateTarget(value); !ok {
			t.Fatalf("%q rejected", value)
		}
	}
	if _, ok := parseUpdateTarget("latest"); ok {
		t.Fatal("unknown policy accepted")
	}
	if updateTargetOrDefault("") != UpdateTargetCompatibleStable {
		t.Fatal("empty policy is not the default")
	}
}

// assessPackage is assessPackageCapped with nothing capping the update.
func assessPackage(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework], policy UpdateTarget) PackageAssessment {
	return assessPackageCapped(info, refs, frameworks, policy, moveLimits{})
}
