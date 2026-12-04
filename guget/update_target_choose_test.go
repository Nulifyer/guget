package main

import (
	"fmt"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/updates"
)

// nugetCompatibility maps NuGet's framework compatibility to the shared
// scale.
func nugetCompatibility(c FrameworkCompatibility) ecosystem.Compatibility {
	switch c {
	case FrameworkCompatible:
		return ecosystem.Compatible
	case FrameworkFallback:
		return ecosystem.Fallback
	}
	return ecosystem.Incompatible
}

// nugetUpdateInput is what assessPackage's inputs become for updates.Choose:
// every version with its framework compatibility, and one floor per
// reference at the version restore uses (rowVersion), spec as requested.
// NuGet specs name one version and dotnet package update crosses majors,
// so the spec never limits an update.
func nugetUpdateInput(info *PackageInfo, refs []PackageReference, frameworks set.Set[TargetFramework]) updates.Input {
	in := updates.Input{V: nugetversion.Versioning{}, PastSpec: true}
	for _, v := range info.Versions {
		in.Versions = append(in.Versions, ecosystem.PublishedVersion{
			Version:    v.SemVer.String(),
			Prerelease: v.SemVer.IsPreRelease(),
			Unlisted:   v.Unlisted,
			Compat:     nugetCompatibility(v.compatibilityFor(frameworks)),
		})
	}
	for _, ref := range refs {
		f := updates.Floor{Spec: ref.Requested, Pinned: ref.Locked}
		if f.Spec == "" {
			f.Spec = ref.Version.Raw
		}
		if v := rowVersion(ref, info); v.IsValid() {
			f.Version = v.String()
		}
		in.Floors = append(in.Floors, f)
	}
	return in
}

type equivalenceInput struct {
	name       string
	info       *PackageInfo
	refs       []PackageReference
	frameworks set.Set[TargetFramework]
}

// equivalenceInputs are every input of update_target_test.go, then every
// single reference and pair of references from a set of expressions over
// feeds with prereleases, unlisted versions and framework limits.
func equivalenceInputs() []equivalenceInput {
	var inputs []equivalenceInput
	for _, c := range updateTargetCases() {
		inputs = append(inputs, equivalenceInput{c.name, testPackage(c.versions...), testRefs(c.refs...), targetsOf(c.frameworks)})
	}
	add := func(name string, info *PackageInfo, refs []PackageReference, frameworks set.Set[TargetFramework]) {
		inputs = append(inputs, equivalenceInput{name, info, refs, frameworks})
	}
	add("latest versions", testPackage("1.0.0", "2.0.0", "3.0.0-beta", "4.0.0!"), testRefs("1.0.0"), targetsOf("net8.0"))
	prerelease := testPackage("10.7.0", "11.0.0-preview.6", "11.0.0-preview.7", "11.0.0", "12.0.0-preview.1")
	for _, ref := range []string{"11.0.0-preview.6", "11.0.0", "12.0.0-preview.1", "10.7.0"} {
		add("prerelease counted "+ref, prerelease, testRefs(ref), targetsOf("net8.0"))
	}
	floating := testPackage("1.0.0", "1.5.0", "2.0.0")
	add("float restores", floating, testRefs("1.*"), nil)
	add("restored newer than lower bound", floating, []PackageReference{{Name: "Example", Requested: "1.0.0", Version: ParseSemVer("2.0.0")}}, nil)
	add("no lower bound", floating, testRefs("(,3.0.0)"), nil)
	for _, refs := range [][]string{{"1.0"}, {"1.0.1"}, {"1.0.0", "1.0.1"}} {
		add(fmt.Sprint("nuget equality ", refs), testPackage("1.0.0", "1.0.1", "2.0.0"), testRefs(refs...), nil)
	}
	pinned := testRefs("[1.0.0]")
	pinned[0].Locked = true
	add("exact pin", testPackage("1.0.0", "1.1.0", "2.0.0@net9.0"), pinned, targetsOf("net8.0"))

	feeds := map[string]*PackageInfo{
		"mixed": testPackage("1.0.0", "1.1.0@net48", "2.0.0-beta", "2.0.0-rc!", "2.0.0@net9.0", "2.1.0", "3.0.0-alpha@net9.0", "3.0.0-beta"),
		"previews": testPackage("10.6.0", "10.7.0", "11.0.0-preview.6", "11.0.0-preview.7@net9.0", "11.0.0@net9.0", "11.0.1",
			"12.0.0-preview.1"),
		"unlisted": testPackage("1.0.0!", "2.0.0-beta", "2.0.0!", "3.0.0-beta!"),
	}
	expressions := []string{"1.0.0", "1.1.0", "2.0.0-beta", "[2.0.0-beta,)", "*-*", "1.*", "*", "(,3.0.0)", "2.0.0", "[1.0.0]",
		"(1.0.0,2.0.0)", "3.0.0", "11.0.0-preview.6", "10.6.0", "11.0.0", "12.0.0-preview.1", "2.0.0-*", "not a version"}
	frameworkSets := []string{"net8.0", "net9.0", "net48", "$(Unknown)", ""}
	for feedName, info := range feeds {
		for _, frameworks := range frameworkSets {
			targets := targetsOf(frameworks)
			if frameworks == "" {
				targets = nil
			}
			for i, a := range expressions {
				add(fmt.Sprintf("%s %s [%s]", feedName, a, frameworks), info, testRefs(a), targets)
				for _, b := range expressions[i+1:] {
					add(fmt.Sprintf("%s %s+%s [%s]", feedName, a, b, frameworks), info, testRefs(a, b), targets)
				}
			}
			add(fmt.Sprintf("%s adding [%s]", feedName, frameworks), info, nil, targets)
		}
	}
	return inputs
}

// sameVersion compares NuGet's choice with Choose's: both empty, or equal
// under NuGet's version equality.
func sameVersion(want *PackageVersion, got string) bool {
	if want == nil {
		return got == ""
	}
	return got != "" && ParseSemVer(got).Equal(want.SemVer)
}

// TestChooseMatchesAssessPackage is the proof the NuGet wiring relies on:
// updates.Choose over NuGet's data gives what assessPackage gives, for
// every policy, including the a key's stable choice and the TUI's skipped
// detail.
func TestChooseMatchesAssessPackage(t *testing.T) {
	policies := []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable, "bogus"}
	inputs := equivalenceInputs()
	checked := 0
	// seen counts outcomes, so the inputs are known to reach every branch.
	seen := map[string]int{}
	for _, input := range inputs {
		stable := assessPackage(input.info, input.refs, input.frameworks, UpdateTargetStable)
		for _, policy := range policies {
			a := assessPackage(input.info, input.refs, input.frameworks, policy)
			o := updates.Choose(nugetUpdateInput(input.info, input.refs, input.frameworks), policy)
			fail := func(field string, want, got any) {
				t.Errorf("%s under %s: %s = %v, assessPackage %v", input.name, policy, field, got, want)
			}
			if !sameVersion(a.Candidate, o.Candidate) {
				fail("Candidate", versionText(a.Candidate), o.Candidate)
			}
			if a.Candidate != nil && nugetCompatibility(a.CandidateCompatibility) != o.Compat {
				fail("Compat", a.CandidateCompatibility, o.Compat)
			}
			if a.Prerelease != o.Prerelease {
				fail("Prerelease", a.Prerelease, o.Prerelease)
			}
			if !sameVersion(a.Target, o.Update) {
				fail("Update", versionText(a.Target), o.Update)
			}
			if !sameVersion(stable.Candidate, o.Latest) {
				fail("Latest", versionText(stable.Candidate), o.Latest)
			}
			if stable.Candidate != nil && nugetCompatibility(stable.CandidateCompatibility) != o.LatestCompat {
				fail("LatestCompat", stable.CandidateCompatibility, o.LatestCompat)
			}
			if !sameVersion(stable.Target, o.LatestUpdate) {
				fail("LatestUpdate", versionText(stable.Target), o.LatestUpdate)
			}
			if o.NoCommonVersion {
				fail("NoCommonVersion", false, true)
			}
			if want := nugetSkipped(input, a, stable); !sameVersion(want, o.Skipped) {
				fail("Skipped", versionText(want), o.Skipped)
			}
			checked++
			for name, hit := range map[string]bool{
				"update":           o.Update != "",
				"no update":        o.Candidate != "" && o.Update == "",
				"no candidate":     o.Candidate == "",
				"prerelease":       o.Prerelease,
				"incompatible":     o.Compat == ecosystem.Incompatible,
				"fallback":         o.Compat == ecosystem.Fallback,
				"a differs from u": o.LatestUpdate != o.Update,
				"skipped":          o.Skipped != "",
			} {
				if hit {
					seen[name]++
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("only %d comparisons", checked)
	}
	for _, name := range []string{"update", "no update", "no candidate", "prerelease", "incompatible", "fallback", "a differs from u", "skipped"} {
		if seen[name] == 0 {
			t.Errorf("no input gives %s", name)
		}
	}
	t.Logf("%d inputs, %d comparisons, outcomes %v", len(inputs), checked, seen)
}

// nugetSkipped is packageRow.skippedStable for a row built from the
// assessment: the row's version is the oldest installed one when its
// references differ, else the reference's own.
func nugetSkipped(input equivalenceInput, a, stable PackageAssessment) *PackageVersion {
	row := packageRow{latestCompatible: a.Candidate, latestStable: stable.Candidate}
	if len(input.refs) > 0 {
		row.ref = input.refs[0]
	}
	if len(a.Installed) > 1 {
		row.diverged, row.oldest = true, a.Installed[0]
	}
	return row.skippedStable()
}

// An intersection with no version left is NuGet's errNoCommonVersion.
func TestChooseReportsNoCommonVersion(t *testing.T) {
	o := updates.Choose(updates.Input{V: nugetversion.Versioning{}, Floors: []updates.Floor{{Version: "1.0.0", Spec: "1.0.0"}}, PastSpec: true}, UpdateTargetCompatibleStable)
	if !o.NoCommonVersion || o.Candidate != "" || o.Update != "" || o.Latest != "" {
		t.Fatalf("offer = %+v", o)
	}
}
