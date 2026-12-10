package nuget

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// With NoDowngrade, an update never writes a version older than the one a
// definition is at, whatever SelectVersion chooses: each definition is
// judged on its own, so the net8.0 one stays while net48's moves up.
// Without it, the version chosen is written.
func TestPlanPackageMutationNeverMovesADefinitionDown(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "C.csproj")
	content := `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net48'"><PackageReference Include="Db" Version="1.0.0" /></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Db" Version="8.0.0" /></ItemGroup>
</Project>
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	project, err := msbuild.ParseCsproj(path)
	if err != nil {
		t.Fatal(err)
	}
	everywhere := func(*msbuild.ParsedProject, msbuild.PackageReference) (string, bool) { return "3.0.0", true }
	written := func(options MutationOptions) []string {
		t.Helper()
		_, rows, _, err := PlanPackageMutation("update", "Db", "", []MutationTarget{{Project: project}}, options)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, row := range rows {
			out = append(out, row.Operation+" "+row.Version)
		}
		return out
	}
	if got := written(MutationOptions{SelectVersion: everywhere, NoDowngrade: true}); len(got) != 2 || got[0] != "update version 3.0.0" || got[1] != "unchanged 8.0.0" {
		t.Fatalf("NoDowngrade: %q", got)
	}
	// The two edits of one file to one version are one row.
	if got := written(MutationOptions{SelectVersion: everywhere}); len(got) != 1 || got[0] != "update version 3.0.0" {
		t.Fatalf("without NoDowngrade: %q", got)
	}
}
