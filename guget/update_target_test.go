package main

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/set"

	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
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

// newestFor is the newest listed stable version of info that suits
// frameworks (nil: any), or "".
func newestFor(info *feed.PackageInfo, frameworks set.Set[framework.TargetFramework]) string {
	for i, v := range info.Versions { // newest first
		compat := nuget.Compatibility(info.CompatibilityAt(i, frameworks))
		if !v.Unlisted && !v.SemVer.IsPreRelease() && (frameworks == nil || compat != ecosystem.Incompatible && compat != ecosystem.Unchecked) {
			return v.SemVer.String()
		}
	}
	return ""
}

// list gives a .NET declaration the update target of each policy: feed
// versions, declared spec and project framework in, updateTarget and its
// compatibility out.
func TestListUpdateTargetOfADeclaration(t *testing.T) {
	// The issue #14 feed: a stable line, previews of the next major, and a
	// newer major that only supports a newer framework.
	issue := []string{"10.6.0", "10.7.0", "11.0.0-preview.6", "11.0.0-preview.7"}
	// Later: 11.0.0 shipped, a patch followed, and the next major previews.
	released := append(append([]string(nil), issue...), "11.0.0", "11.0.1", "12.0.0-preview.1")
	for _, test := range []struct {
		name            string
		versions        []string // as testVersion has them
		spec, framework string
		policy          UpdateTarget
		target, compat  string // "" for none
	}{
		{"default stays stable for a stable reference", issue, "10.6.0", "net8.0", UpdateTargetCompatibleStable, "10.7.0", "compatible"},
		{"default follows a prerelease reference", issue, "11.0.0-preview.6", "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "compatible"},
		{"compatible counts prereleases", issue, "10.6.0", "net8.0", UpdateTargetCompatible, "11.0.0-preview.7", "compatible"},
		{"stable keeps the prerelease rule", issue, "11.0.0-preview.6", "net8.0", UpdateTargetStable, "11.0.0-preview.7", "compatible"},
		{"stable ignores prereleases for a stable reference", issue, "10.6.0", "net8.0", UpdateTargetStable, "10.7.0", "compatible"},
		{"a prerelease lower bound counts", issue, "[11.0.0-preview.1,)", "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "compatible"},
		{"a floating prerelease range restores the newest", issue, "*-*", "net8.0", UpdateTargetCompatibleStable, "", ""},
		{"up to date", issue, "10.7.0", "net8.0", UpdateTargetCompatibleStable, "", ""},
		{"never downgrade a newer prerelease", []string{"1.0.0", "2.0.0-beta"}, "2.0.0-beta", "net8.0", UpdateTargetStable, "", ""},
		{"never downgrade below the installed version", []string{"1.0.0", "2.0.0@net9.0"}, "3.0.0", "net8.0", UpdateTargetCompatibleStable, "", ""},
		{"incompatible newer version is skipped", []string{"1.0.0", "1.1.0", "2.0.0@net9.0"}, "1.0.0", "net8.0", UpdateTargetCompatibleStable, "1.1.0", "compatible"},
		{"stable takes an incompatible version", []string{"1.0.0", "2.0.0@net9.0"}, "1.0.0", "net8.0", UpdateTargetStable, "2.0.0", "incompatible"},
		{"nothing compatible means no target", []string{"1.0.0@net9.0", "2.0.0@net9.0"}, "1.0.0", "net8.0", UpdateTargetCompatibleStable, "", ""},
		{"fallback counts as compatible", []string{"1.0.0", "2.0.0@net48"}, "1.0.0", "net8.0", UpdateTargetCompatibleStable, "2.0.0", "fallback"},
		{"unlisted versions are never chosen", []string{"1.0.0", "2.0.0!"}, "1.0.0", "net8.0", UpdateTargetCompatibleStable, "", ""},
		// guget cannot check a version against frameworks it does not
		// know, so it offers none that declares frameworks.
		{"unknown project frameworks offer no unchecked version", []string{"1.0.0", "2.0.0@net9.0"}, "1.0.0", "$(Unknown)", UpdateTargetCompatibleStable, "", ""},
		{"unknown project frameworks under stable", []string{"1.0.0", "2.0.0@net9.0"}, "1.0.0", "$(Unknown)", UpdateTargetStable, "2.0.0", "unknown"},
		// A prerelease reference follows prereleases until a newer stable is
		// listed, then takes the newest stable, under compatible-stable and
		// stable. compatible keeps following prereleases.
		{"a prerelease moves to a newer stable", released, "11.0.0-preview.6", "net8.0", UpdateTargetCompatibleStable, "11.0.1", "compatible"},
		{"stable moves a prerelease to a newer stable", released, "11.0.0-preview.6", "net8.0", UpdateTargetStable, "11.0.1", "compatible"},
		{"compatible keeps following prereleases", released, "11.0.0-preview.6", "net8.0", UpdateTargetCompatible, "12.0.0-preview.1", "compatible"},
		{"the stable release of the same version replaces its preview", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0"}, "11.0.0-preview.7", "net8.0", UpdateTargetCompatibleStable, "11.0.0", "compatible"},
		{"an older stable never replaces a prerelease", issue, "11.0.0-preview.7", "net8.0", UpdateTargetCompatibleStable, "", ""},
		{"the newer stable must be compatible", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0@net9.0"}, "11.0.0-preview.6", "net8.0", UpdateTargetCompatibleStable, "11.0.0-preview.7", "compatible"},
		{"stable takes an incompatible newer stable", []string{"11.0.0-preview.6", "11.0.0-preview.7", "11.0.0@net9.0"}, "11.0.0-preview.6", "net8.0", UpdateTargetStable, "11.0.0", "incompatible"},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateNuGetUser(t)
			published := goldenFeedPackage{id: "Example"}
			for _, spec := range test.versions {
				spec, unlisted := strings.CutSuffix(spec, "!")
				version, frameworks, limited := strings.Cut(spec, "@")
				v := goldenFeedVersion{version: version, unlisted: unlisted}
				if limited {
					v.frameworks = []string{frameworks}
				}
				published.versions = append(published.versions, v)
			}
			feed := newGoldenFeed(t, []goldenFeedPackage{published}, false)
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "app.csproj"), strings.ReplaceAll(netProject("Example", test.spec), "net8.0", test.framework))
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			rows := listedAs(t, root, "list", "--metadata", "--update-target", string(test.policy))
			if len(rows) != 1 {
				t.Fatalf("%d rows", len(rows))
			}
			if target, compat := deref(rows[0].UpdateTarget), deref(rows[0].UpdateTargetCompatibility); target != test.target || compat != test.compat {
				t.Fatalf("updateTarget %q %q, want %q %q", target, compat, test.target, test.compat)
			}
		})
	}
}

func TestParseUpdateTarget(t *testing.T) {
	for _, value := range []string{"compatible-stable", "Compatible", " stable "} {
		if _, ok := parseUpdateTarget(value); !ok {
			t.Fatalf("%q rejected", value)
		}
	}
	if _, ok := parseUpdateTarget("newest"); ok {
		t.Fatal("unknown policy accepted")
	}
	if updateTargetOrDefault("") != UpdateTargetCompatibleStable {
		t.Fatal("empty policy is not the default")
	}
}
