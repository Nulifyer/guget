package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// testDataDir returns the absolute path to the test-dotnet directory.
func testDataDir(t *testing.T) string {
	t.Helper()
	// guget/ is the module dir; test-dotnet/ is a sibling
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(wd), "test-dotnet")
}

func TestCompatibleCandidate_UnknownTargetDoesNotBlock(t *testing.T) {
	pkg := &feed.PackageInfo{
		ID: "Some.Package",
		Versions: []feed.PackageVersion{
			{
				SemVer: nugetversion.ParseSemVer("2.0.0"),
				Frameworks: []framework.TargetFramework{
					framework.ParseTargetFramework("netstandard2.0"),
					framework.ParseTargetFramework("net8.0"),
				},
			},
		},
	}

	targets := set.New[framework.TargetFramework]()
	targets.Add(framework.ParseTargetFramework("net8.0"))
	targets.Add(framework.ParseTargetFramework("$(TargetFrameworksForLibraries)"))

	v := assessPackage(pkg, nil, targets, UpdateTargetCompatibleStable).Candidate
	if v == nil {
		t.Fatal("compatible candidate is nil with a FamilyUnknown target; want a compatible version")
	}
	if v.SemVer.String() != "2.0.0" {
		t.Errorf("expected version 2.0.0, got %s", v.SemVer.String())
	}
}

func TestUpdatePackageVersionPreservesExactLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "App.csproj")
	if err := os.WriteFile(path, []byte(`<Project><ItemGroup><PackageReference Include="Example.Core" Version="[1.0.0]" /></ItemGroup></Project>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := projectedit.UpdatePackageVersion(path, "Example.Core", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `Version="[2.0.0]"`) {
		t.Fatalf("exact lock was not preserved: %s", data)
	}
}

func TestAddPackageVersion(t *testing.T) {
	content := `<Project>
  <PropertyGroup>
    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Newtonsoft.Json" Version="13.0.4" />
  </ItemGroup>
</Project>`
	tmp := filepath.Join(t.TempDir(), "Directory.Packages.props")
	os.WriteFile(tmp, []byte(content), 0644)

	if err := projectedit.AddPackageVersion(tmp, "Polly", "8.5.2"); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(tmp)
	result := string(data)
	if !strings.Contains(result, `<PackageVersion Include="Polly" Version="8.5.2" />`) {
		t.Fatalf("expected PackageVersion element, got:\n%s", result)
	}
	if !strings.Contains(result, `<PackageVersion Include="Newtonsoft.Json" Version="13.0.4" />`) {
		t.Fatalf("original PackageVersion missing:\n%s", result)
	}
}

func TestAddPackageReference_NoVersion(t *testing.T) {
	content := `<Project Sdk="Microsoft.NET.Sdk">
  <ItemGroup>
    <PackageReference Include="Newtonsoft.Json" />
  </ItemGroup>
</Project>`
	tmp := filepath.Join(t.TempDir(), "Test.csproj")
	os.WriteFile(tmp, []byte(content), 0644)

	if err := projectedit.AddPackageReference(tmp, "Polly", ""); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(tmp)
	result := string(data)
	if !strings.Contains(result, `<PackageReference Include="Polly" />`) {
		t.Fatalf("expected version-less PackageReference, got:\n%s", result)
	}
	if strings.Contains(result, `Include="Polly" Version=`) {
		t.Fatalf("should not have Version attribute for CPM package:\n%s", result)
	}
}

func TestUpdatePackageVersionSupportsUpdateOverrideAndChildMetadata(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name: "central update",
			content: `<Project><ItemGroup>
  <PackageVersion Update="Example.Core" Version="1.0.0" />
</ItemGroup></Project>`,
			want: `PackageVersion Update="Example.Core" Version="2.0.0"`,
		},
		{
			name: "version override",
			content: `<Project><ItemGroup>
  <PackageReference Include="Example.Core" VersionOverride="1.0.0" />
</ItemGroup></Project>`,
			want: `PackageReference Include="Example.Core" VersionOverride="2.0.0"`,
		},
		{
			name: "child version",
			content: `<Project><ItemGroup>
  <PackageReference Include="Example.Core">
    <Version>1.0.0</Version>
    <PrivateAssets>all</PrivateAssets>
  </PackageReference>
</ItemGroup></Project>`,
			want: `<Version>2.0.0</Version>`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "Test.csproj")
			if err := os.WriteFile(path, []byte(tt.content), 0o640); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := projectedit.UpdatePackageVersion(path, "example.core", "2.0.0"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tt.want) {
				t.Fatalf("updated file missing %q:\n%s", tt.want, data)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := info.Mode().Perm(), before.Mode().Perm(); got != want {
				t.Fatalf("mode = %o, want preserved mode %o", got, want)
			}
		})
	}
}

func TestRemovePackageReferencePreservesOtherElementsAndCentralVersion(t *testing.T) {
	content := `<Project><ItemGroup><PackageReference Include="Remove.Me" Version="1.0.0" /><PackageReference Include="Keep.Me" Version="2.0.0" /></ItemGroup>
  <ItemGroup>
    <PackageVersion Include="Remove.Me" Version="1.0.0" />
  </ItemGroup>
</Project>`
	path := filepath.Join(t.TempDir(), "Test.csproj")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := projectedit.RemovePackageReference(path, "remove.me"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, `<PackageReference Include="Remove.Me"`) {
		t.Fatalf("reference still present:\n%s", got)
	}
	if !strings.Contains(got, `<PackageReference Include="Keep.Me"`) {
		t.Fatalf("neighboring reference was removed:\n%s", got)
	}
	if !strings.Contains(got, `<PackageVersion Include="Remove.Me"`) {
		t.Fatalf("shared central version was removed:\n%s", got)
	}
}

func TestUpdatePackageVersionRefusesVersionlessReference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Test.csproj")
	if err := os.WriteFile(path, []byte(`<Project><ItemGroup><PackageReference Include="Example.Core" /></ItemGroup></Project>`), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if err := projectedit.UpdatePackageVersion(path, "Example.Core", "2.0.0"); err == nil {
		t.Fatal("expected an unsupported literal-version error")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatalf("unsupported edit changed the file:\nbefore: %s\nafter: %s", before, after)
	}
}

func TestUpdatePackageVersionRefusesMSBuildExpressionTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "App.csproj")
	original := `<Project><ItemGroup><PackageReference Include="Example.Core" Version="1.0.0" /></ItemGroup></Project>`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := projectedit.UpdatePackageVersion(path, "Example.Core", "$(ExampleVersion)"); err == nil {
		t.Fatal("expected property-expression target to be refused")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("refused edit changed the file: %s", data)
	}
}

func TestUpdatePackageVersionRefusesExistingMSBuildExpression(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "App.csproj")
	original := `<Project><ItemGroup><PackageReference Include="Example.Core" Version="$(ExampleVersion)" /></ItemGroup></Project>`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := projectedit.UpdatePackageVersion(path, "Example.Core", "2.0.0"); err == nil {
		t.Fatal("expected existing property expression to be refused")
	}
	data, _ := os.ReadFile(path)
	if string(data) != original {
		t.Fatalf("refused edit changed the file: %s", data)
	}
}

func TestMutationRefusesDuplicatePackageNodes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "App.csproj")
	original := `<Project><ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Example.Core" Version="1.0.0" /></ItemGroup><ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Update="Example.Core" Version="2.0.0" /></ItemGroup></Project>`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := projectedit.UpdatePackageVersion(path, "Example.Core", "3.0.0"); err == nil {
		t.Fatal("expected duplicate conditional update to be refused")
	}
	if err := projectedit.RemovePackageReference(path, "Example.Core"); err == nil {
		t.Fatal("expected duplicate conditional removal to be refused")
	}
	data, _ := os.ReadFile(path)
	if string(data) != original {
		t.Fatalf("refused mutations changed the file: %s", data)
	}
}

func TestParseCsproj_DoesNotEnableConditionalCPM(t *testing.T) {
	dir := t.TempDir()
	projectPath := filepath.Join(dir, "App.csproj")
	mustWriteFile(t, filepath.Join(dir, "Directory.Packages.props"), `<Project><PropertyGroup Condition="'$(UseCPM)' == 'true'"><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Example.Core" Version="2.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, projectPath, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Example.Core" /></ItemGroup></Project>`)

	project, err := msbuild.ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if nuget.ProjectCPMTarget(project) != "" {
		t.Fatal("conditional CPM was treated as unconditionally active")
	}
}

func TestParseCsproj_EnablesCPMFromDirectoryBuildProps(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "src")
	projectPath := filepath.Join(projectDir, "App.csproj")
	mustWriteFile(t, filepath.Join(dir, "Directory.Packages.props"), `<Project><ItemGroup><PackageVersion Include="Example.Core" Version="2.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(dir, "Directory.Build.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(projectDir, "Directory.Build.props"), `<Project><Import Project="$([MSBuild]::GetPathOfFileAbove('Directory.Build.props', '$(MSBuildThisFileDirectory)../'))" /></Project>`)
	mustWriteFile(t, projectPath, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Example.Core" /></ItemGroup></Project>`)

	project, err := msbuild.ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if nuget.ProjectCPMTarget(project) == "" {
		t.Fatal("expected active CPM target")
	}
	for ref := range project.Packages {
		if ref.Name == "Example.Core" && ref.Version.Raw == "2.0.0" {
			return
		}
	}
	t.Fatal("central version was not resolved")
}

func pkgNameSet(proj *msbuild.ParsedProject) map[string]bool {
	names := make(map[string]bool)
	for ref := range proj.Packages {
		names[ref.Name] = true
	}
	return names
}

func assertContains(t *testing.T, set map[string]bool, name string) {
	t.Helper()
	if !set[name] {
		t.Fatalf("expected package %q in set, got: %v", name, keys(set))
	}
}

func keys(m map[string]bool) []string {
	var result []string
	for k := range m {
		result = append(result, k)
	}
	return result
}
