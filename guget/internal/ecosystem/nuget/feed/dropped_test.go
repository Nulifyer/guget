package feed

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// A version is Dropped for a .NET target when it builds for newer ones
// only, while the nearest older stable version that does not was built for
// the target.
func TestCompatibilityAtDropped(t *testing.T) {
	// versions are "version: frameworks", newest first; "-" before the
	// version marks it unlisted.
	sqlClient := []string{"8.0.0: net10.0 net462 netstandard2.0", "7.1.2: net8.0 net9.0 net462 netstandard2.0", "5.2.3: net6.0 net8.0 net462 netstandard2.0"}
	for _, tc := range []struct {
		name, targets string
		versions      []string
		want          string // the newest version's level
		by            string
	}{
		{"net8.0", "net8.0", sqlClient, "dropped", "net8.0"},
		{"built for it", "net10.0", sqlClient, "compatible", ""},
		{"platform target", "net8.0-windows", sqlClient, "dropped", "net8.0-windows"},
		{".NET Framework", "net48", sqlClient, "compatible", ""},
		{".NET Standard library", "netstandard2.0", sqlClient, "compatible", ""},
		{"one of two targets", "net8.0 net10.0", sqlClient, "dropped", "net8.0"},
		{"never built for it", "net5.0", []string{"8.0.0: net10.0 netstandard2.0", "7.0.0: net8.0 netstandard2.0"}, "compatible", ""},
		{".NET Standard in between", "net8.0", []string{"3.0.0: net10.0 netstandard2.0", "2.0.0: netstandard2.0", "1.0.0: net8.0 netstandard2.0"}, "compatible", ""},
		{"several in a row", "net8.0", []string{"3.1.0: net10.0 netstandard2.0", "3.0.0: net10.0 netstandard2.0", "2.0.0: net8.0 netstandard2.0"}, "dropped", "net8.0"},
		{"a prerelease is no evidence", "net8.0", []string{"2.0.0: net10.0 netstandard2.0", "2.0.0-rc.1: net8.0 netstandard2.0", "1.0.0: netstandard2.0"}, "compatible", ""},
		{"nor is an unlisted version", "net8.0", []string{"2.0.0: net10.0 netstandard2.0", "-1.5.0: net8.0 netstandard2.0", "1.0.0: netstandard2.0"}, "compatible", ""},
		{"a group for any version", "net8.0", []string{"2.0.0: any net10.0", "1.0.0: net8.0"}, "dropped", "net8.0"},
		{"no .NET Standard build", "net8.0", []string{"2.0.0: net10.0", "1.0.0: net8.0"}, "incompatible", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &PackageInfo{}
			for _, line := range tc.versions {
				version, frameworks, _ := strings.Cut(line, ": ")
				version, unlisted := strings.CutPrefix(version, "-")
				v := PackageVersion{SemVer: nugetversion.ParseSemVer(version), Unlisted: unlisted}
				for _, name := range strings.Fields(frameworks) {
					v.Frameworks = append(v.Frameworks, framework.ParsePackageFramework(name))
				}
				info.Versions = append(info.Versions, v)
			}
			targets := set.New[framework.TargetFramework]()
			for _, name := range strings.Fields(tc.targets) {
				targets.Add(framework.ParseTargetFramework(name))
			}
			got := map[framework.FrameworkCompatibility]string{
				framework.FrameworkCompatible: "compatible", framework.FrameworkFallback: "fallback",
				framework.FrameworkDropped: "dropped", framework.FrameworkIncompatible: "incompatible",
			}[info.CompatibilityAt(0, targets)]
			if got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
			if by := strings.Join(info.DroppedTargets(0, targets), " "); tc.want != "incompatible" && by != tc.by {
				t.Errorf("dropped by %q, want %q", by, tc.by)
			}
		})
	}
}
