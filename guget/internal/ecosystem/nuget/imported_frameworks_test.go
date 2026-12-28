package nuget

import (
	"os"
	"path/filepath"
	"testing"
)

// An imported file lists the version its projects' frameworks read, not an
// earlier entry for a framework none of them targets.
func TestImportedFileListsTheEntryItsProjectsRead(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"Shared.props": `<Project>
  <ItemGroup Condition="'$(TargetFramework)' == 'net6.0'"><PackageReference Include="Db" Version="1.0.0" /></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Db" Version="2.0.0" /></ItemGroup>
</Project>`,
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><Import Project="Shared.props" /></Project>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projects, warnings := New(Options{}).Load(dir, []string{filepath.Join(dir, "App.csproj")})
	if len(warnings) > 0 || len(projects) != 2 {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	if deps := projects[1].Dependencies; len(deps) != 1 || deps[0].Spec != "2.0.0" || deps[0].Condition != "" {
		t.Errorf("Shared.props: %+v, want Db 2.0.0 alone", deps)
	}
}
