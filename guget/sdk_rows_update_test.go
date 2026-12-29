package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A reference an MSBuild SDK package adds counts with the read-only rows
// in update --all: one quiet "left unchanged" count and exit 0, not an
// "edit refused" line and exit 7. The project's own references move.
func TestUpdateAllCountsSDKAddedReferencesReadOnly(t *testing.T) {
	files := map[string]string{
		"global.json": `{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"App/App.csproj": `<Project Sdk="Test.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
<ItemGroup><PackageReference Include="Own" Version="1.0.0"/></ItemGroup></Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.props":   `<Project><PropertyGroup><TestVersion>1.0.0</TestVersion></PropertyGroup></Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.targets": `<Project><ItemGroup><PackageReference Include="Test.Framework" Version="$(TestVersion)"/></ItemGroup></Project>`,
	}
	feed := []goldenFeedPackage{
		{id: "Own", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
		{id: "Test.Framework", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
	}
	root := linkedCLIRoot(t, files, feed)
	t.Setenv("NUGET_PACKAGES", filepath.Join(root, "packages"))
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	if strings.Contains(stderr, "edit refused") || !strings.Contains(stderr, "1 outdated read-only declaration(s) of Test.Framework left unchanged: ") {
		t.Fatalf("stderr=%s", stderr)
	}
	if app := readFile(t, filepath.Join(root, "App", "App.csproj")); !strings.Contains(app, `Include="Own" Version="2.0.0"`) {
		t.Fatalf("App.csproj:\n%s", app)
	}
}

// Before the SDK is fetched, update --all says its packages are missing,
// once, and still updates the project's own references with exit 0: the
// packages the SDK adds would be read-only anyway.
func TestUpdateAllWarnsWhenAnSDKIsNotInThePackagesFolder(t *testing.T) {
	files := map[string]string{
		"global.json": `{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"App/App.csproj": `<Project Sdk="Test.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
<ItemGroup><PackageReference Include="Own" Version="1.0.0"/></ItemGroup></Project>`,
	}
	feed := []goldenFeedPackage{
		{id: "Own", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
	}
	root := linkedCLIRoot(t, files, feed)
	t.Setenv("NUGET_PACKAGES", filepath.Join(root, "empty-packages"))
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	const want = "SDK Test.Sdk 1.2.0 is not in the NuGet global packages folder; restore the project to read the packages it adds"
	if n := strings.Count(stderr, want); n != 1 {
		t.Fatalf("stderr names the SDK %d times, want once:\n%s", n, stderr)
	}
	if app := readFile(t, filepath.Join(root, "App", "App.csproj")); !strings.Contains(app, `Include="Own" Version="2.0.0"`) {
		t.Fatalf("App.csproj:\n%s", app)
	}
}
