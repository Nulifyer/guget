package nuget

import (
	"os"
	"path/filepath"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// Restore asks no source for a package the .NET of the project provides, from
// .NET 10 on, up to the version it provides.
func TestAPackageDotnetProvidesIsNotMissing(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "sdk", "10.0.100", "PrunePackageData", "10.0", "Microsoft.NETCore.App", "PackageOverrides.txt")
	if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(data, []byte("System.Provided|10.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := dotnetRoot
	dotnetRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { dotnetRoot = before })
	x := (&Adapter{}).indirectLocked(&limitMemo{graph: NewProjectGraph(nil, nil)}, nugetconfig.Workspace{})
	for _, tc := range []struct {
		target, id, at string
		want           bool
	}{
		{"net10.0", "system.provided", "9.0.0", true},
		{"net10.0", "system.provided", "11.0.0", false},
		{"net10.0", "ghost", "1.0.0", false},
		{"net8.0", "system.provided", "8.0.0", false},
	} {
		got := x.provided(&msbuild.ParsedProject{}, framework.ParseTargetFramework(tc.target), minimum{id: tc.id, at: nugetversion.ParseSemVer(tc.at)})
		if got != tc.want {
			t.Errorf("%s provides %s %s: %v, want %v", tc.target, tc.id, tc.at, got, tc.want)
		}
	}
}
