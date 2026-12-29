//go:build integration

package msbuildtest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Runs the dotnet SDK, so it is built only with the integration tag and run
// in a container.
func TestMSBuildInspectorIncludesImportedPackageWithEvaluatedOwner(t *testing.T) {
	if _, err := exec.LookPath("dotnet"); err != nil {
		t.Skip("dotnet SDK required for imported ownership")
	}
	root := t.TempDir()
	project := filepath.Join(root, "App.csproj")
	owner := filepath.Join(root, "Imported.props")
	for path, data := range map[string]string{
		project: `<Project Sdk="Microsoft.NET.Sdk"><Import Project="$(MSBuildProjectDirectory)/Imported.props"/><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		owner:   `<Project><ItemGroup><PackageReference Include="Polly" Version="8.5.2"/></ItemGroup></Project>`,
	} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := (MSBuildInspector{}).InspectProject(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	for _, use := range snapshot.PackageUses {
		if use.PackageID != "Polly" {
			continue
		}
		// Windows runners can give Go an 8.3 temp path while MSBuild returns
		// its long form. Compare the actual files, not their path spelling.
		expected, err := os.Stat(owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, actual := range []string{use.ReferenceOwner, use.VersionOwner} {
			info, err := os.Stat(actual)
			if err != nil || !os.SameFile(expected, info) {
				t.Fatalf("imported owner = %q, want file %q: %v", actual, owner, err)
			}
		}
		if use.EvaluatedExpression != "8.5.2" || !use.Edit.Supported {
			t.Fatalf("imported package ownership = %+v", use)
		}
		return
	}
	t.Fatalf("imported Polly reference is missing: %+v", snapshot.PackageUses)
}
