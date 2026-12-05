package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

func TestResolveRequestedVersionUsesRestoreChoice(t *testing.T) {
	var versions []feed.PackageVersion
	for _, v := range []string{"2.0.0", "1.5.0", "1.2.0-beta", "1.0.0"} {
		versions = append(versions, feed.PackageVersion{SemVer: nugetversion.ParseSemVer(v)})
	}
	for expression, want := range map[string]string{"1.*": "1.5.0", "*": "2.0.0", "(1.0.0,)": "1.5.0", "(,2.0.0]": "1.0.0", "[3.0.0,)": ""} {
		got, ok := feed.ResolveRequestedVersion(expression, versions)
		if (want == "") == ok || (ok && got.String() != want) {
			t.Errorf("resolve %q = %v %v, want %q", expression, got, ok, want)
		}
	}
}

func TestPackageReferenceRequestedRange(t *testing.T) {
	ref := msbuild.PackageReference{Name: "A", Version: nugetversion.RequestedVersion("[1.0.0-beta,)"), Requested: "[1.0.0-beta,)"}
	r, ok := ref.RequestedRange()
	if !ok || !r.LowerBoundIsPreRelease() || r.Min.Normalized() != "1.0.0-beta" {
		t.Fatalf("RequestedRange = %+v %v", r, ok)
	}
	bare := msbuild.PackageReference{Name: "A", Version: nugetversion.ParseSemVer("2.0.0")}
	if r, ok := bare.RequestedRange(); !ok || !r.Min.Equal(nugetversion.ParseSemVer("2.0")) || r.LowerBoundIsPreRelease() {
		t.Fatalf("RequestedRange without Requested = %+v %v", r, ok)
	}
}

func packageVersionFor(version string, frameworks ...string) feed.PackageVersion {
	v := feed.PackageVersion{SemVer: nugetversion.ParseSemVer(version)}
	for _, f := range frameworks {
		v.Frameworks = append(v.Frameworks, framework.ParsePackageFramework(f))
	}
	return v
}

func targetsOf(frameworks ...string) set.Set[framework.TargetFramework] {
	targets := set.New[framework.TargetFramework]()
	for _, f := range frameworks {
		targets.Add(framework.ParseTargetFramework(f))
	}
	return targets
}

func TestCompatibilityForTargets(t *testing.T) {
	cases := []struct {
		name       string
		version    feed.PackageVersion
		targets    set.Set[framework.TargetFramework]
		want       framework.FrameworkCompatibility
		compatible bool
	}{
		{"no declared frameworks", packageVersionFor("1.0.0"), targetsOf("net48"), framework.FrameworkCompatible, true},
		{"no targets", packageVersionFor("1.0.0", "net8.0"), targetsOf(), framework.FrameworkCompatible, true},
		{"every target compatible", packageVersionFor("1.0.0", ".NETStandard2.0"), targetsOf("net48", "net8.0"), framework.FrameworkCompatible, true},
		{"one target incompatible", packageVersionFor("1.0.0", "net8.0"), targetsOf("net48", "net8.0"), framework.FrameworkIncompatible, false},
		{"weakest target wins", packageVersionFor("1.0.0", ".NETFramework4.7.2"), targetsOf("net48", "net8.0"), framework.FrameworkFallback, true},
		{"unknown targets are skipped", packageVersionFor("1.0.0", "net8.0"), targetsOf("net8.0", "$(TargetFrameworksForLibraries)"), framework.FrameworkCompatible, true},
		{"only unknown targets", packageVersionFor("1.0.0", "net8.0"), targetsOf("$(TargetFrameworks)"), framework.FrameworkCompatible, true},
		{"platform package needs the platform", packageVersionFor("1.0.0", "net8.0-windows7.0"), targetsOf("net8.0"), framework.FrameworkIncompatible, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.version.CompatibilityFor(tc.targets); got != tc.want {
				t.Fatalf("compatibilityFor = %v, want %v", got, tc.want)
			}
		})
	}
}
