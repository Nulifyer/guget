package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/set"
)

func TestResolveRequestedVersionUsesRestoreChoice(t *testing.T) {
	var versions []PackageVersion
	for _, v := range []string{"2.0.0", "1.5.0", "1.2.0-beta", "1.0.0"} {
		versions = append(versions, PackageVersion{SemVer: ParseSemVer(v)})
	}
	for expression, want := range map[string]string{"1.*": "1.5.0", "*": "2.0.0", "(1.0.0,)": "1.5.0", "(,2.0.0]": "1.0.0", "[3.0.0,)": ""} {
		got, ok := resolveRequestedVersion(expression, versions)
		if (want == "") == ok || (ok && got.String() != want) {
			t.Errorf("resolve %q = %v %v, want %q", expression, got, ok, want)
		}
	}
}

func TestPackageReferenceRequestedRange(t *testing.T) {
	ref := PackageReference{Name: "A", Version: requestedVersion("[1.0.0-beta,)"), Requested: "[1.0.0-beta,)"}
	r, ok := ref.RequestedRange()
	if !ok || !r.LowerBoundIsPreRelease() || r.Min.Normalized() != "1.0.0-beta" {
		t.Fatalf("RequestedRange = %+v %v", r, ok)
	}
	bare := PackageReference{Name: "A", Version: ParseSemVer("2.0.0")}
	if r, ok := bare.RequestedRange(); !ok || !r.Min.Equal(ParseSemVer("2.0")) || r.LowerBoundIsPreRelease() {
		t.Fatalf("RequestedRange without Requested = %+v %v", r, ok)
	}
}

func packageVersionFor(version string, frameworks ...string) PackageVersion {
	v := PackageVersion{SemVer: ParseSemVer(version)}
	for _, f := range frameworks {
		v.Frameworks = append(v.Frameworks, parsePackageFramework(f))
	}
	return v
}

func targetsOf(frameworks ...string) set.Set[TargetFramework] {
	targets := set.New[TargetFramework]()
	for _, f := range frameworks {
		targets.Add(ParseTargetFramework(f))
	}
	return targets
}

func TestCompatibilityForTargets(t *testing.T) {
	cases := []struct {
		name       string
		version    PackageVersion
		targets    set.Set[TargetFramework]
		want       FrameworkCompatibility
		compatible bool
	}{
		{"no declared frameworks", packageVersionFor("1.0.0"), targetsOf("net48"), FrameworkCompatible, true},
		{"no targets", packageVersionFor("1.0.0", "net8.0"), targetsOf(), FrameworkCompatible, true},
		{"every target compatible", packageVersionFor("1.0.0", ".NETStandard2.0"), targetsOf("net48", "net8.0"), FrameworkCompatible, true},
		{"one target incompatible", packageVersionFor("1.0.0", "net8.0"), targetsOf("net48", "net8.0"), FrameworkIncompatible, false},
		{"weakest target wins", packageVersionFor("1.0.0", ".NETFramework4.7.2"), targetsOf("net48", "net8.0"), FrameworkFallback, true},
		{"unknown targets are skipped", packageVersionFor("1.0.0", "net8.0"), targetsOf("net8.0", "$(TargetFrameworksForLibraries)"), FrameworkCompatible, true},
		{"only unknown targets", packageVersionFor("1.0.0", "net8.0"), targetsOf("$(TargetFrameworks)"), FrameworkCompatible, true},
		{"platform package needs the platform", packageVersionFor("1.0.0", "net8.0-windows7.0"), targetsOf("net8.0"), FrameworkIncompatible, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.version.compatibilityFor(tc.targets); got != tc.want {
				t.Fatalf("compatibilityFor = %v, want %v", got, tc.want)
			}
			if got := versionCompatible(tc.version, tc.targets); got != tc.compatible {
				t.Fatalf("versionCompatible = %v, want %v", got, tc.compatible)
			}
		})
	}
}

// The picker, its default cursor and the Available column must reach the
// same answer for every combination, including unknown project targets.
func TestPickerCursorAndAvailableAgree(t *testing.T) {
	versions := []PackageVersion{
		packageVersionFor("4.0.0-beta", "net8.0"),
		packageVersionFor("3.0.0", "net9.0"),
		packageVersionFor("2.1.0", ".NETFramework4.7.2"),
		packageVersionFor("2.0.0", ".NETStandard2.0"),
		packageVersionFor("1.0.0"),
	}
	for _, targets := range []set.Set[TargetFramework]{
		targetsOf("net8.0"), targetsOf("net8.0", "$(Unknown)"), targetsOf("$(Unknown)"),
		targetsOf("net48"), targetsOf("net8.0-windows"), targetsOf("netstandard1.6"), targetsOf(),
	} {
		info := &PackageInfo{Versions: versions}
		latest := assessPackage(info, nil, targets, UpdateTargetCompatibleStable).Candidate
		cursor := defaultVersionCursor(versions, targets, nil, UpdateTargetCompatibleStable)
		if latest == nil {
			t.Fatalf("%v: no compatible version", targets.ToSlice())
		}
		if !versions[cursor].SemVer.Equal(latest.SemVer) {
			t.Errorf("%v: cursor on %s, Available shows %s", targets.ToSlice(), versions[cursor].SemVer, latest.SemVer)
		}
		if !versionCompatible(versions[cursor], targets) {
			t.Errorf("%v: picker marks the default %s incompatible", targets.ToSlice(), versions[cursor].SemVer)
		}
	}
}
