package nuget

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// The packages an SDK's own files declare are listed, named as the SDK's,
// and read-only: their files are the SDK package's, not the project's.
// A package the project declares itself stays editable.
func TestSDKPackagesAreListedReadOnly(t *testing.T) {
	root := t.TempDir()
	packages := filepath.Join(root, "packages")
	t.Setenv("NUGET_PACKAGES", packages)
	for name, content := range map[string]string{
		"repo/global.json": `{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"repo/App/App.csproj": `<Project Sdk="Test.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
<ItemGroup><PackageReference Include="Own" Version="2.0.0"/></ItemGroup></Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.props":   `<Project><PropertyGroup><TestVersion>3.1.0</TestVersion></PropertyGroup></Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.targets": `<Project><ItemGroup><PackageReference Include="Test.Framework" Version="$(TestVersion)"/></ItemGroup></Project>`,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projectPath := filepath.Join(root, "repo", "App", "App.csproj")
	project, err := msbuild.ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if support := UpdateSupport(project, "Own"); !support.Supported {
		t.Fatalf("the project's own package: %s", support.Reason)
	}
	support := UpdateSupport(project, "Test.Framework")
	if support.Supported || !strings.Contains(support.Reason, "Test.Sdk 1.2.0 SDK") {
		t.Fatalf("SDK package support = %+v", support)
	}
	for _, verb := range []string{"update", "remove"} {
		_, _, _, err := PlanPackageMutation(verb, "Test.Framework", "4.0.0", []MutationTarget{{Project: project}}, MutationOptions{})
		var sdkErr SDKPackageError
		if !errors.As(err, &sdkErr) {
			t.Fatalf("%s: %v", verb, err)
		}
	}

	adapter := New(Options{})
	projects, warnings := adapter.Load(filepath.Join(root, "repo"), []string{projectPath})
	if len(warnings) != 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	if len(projects) != 1 {
		t.Fatalf("the SDK's files are not workspace projects: %+v", projects)
	}
	var dep ecosystem.Dependency
	for _, d := range projects[0].Dependencies {
		if d.Name == "Test.Framework" {
			dep = d
		}
	}
	if dep.Edit.Supported || dep.Spec != "3.1.0" {
		t.Fatalf("dependency = %+v", dep)
	}
	noted := false
	for _, note := range dep.Notes {
		noted = noted || note.Label == "SDK" && strings.Contains(note.Text, "Test.Sdk 1.2.0")
	}
	if !noted {
		t.Fatalf("notes = %+v", dep.Notes)
	}
}
