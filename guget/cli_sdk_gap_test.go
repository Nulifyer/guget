package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// Before the first restore an SDK that comes as a NuGet package is not in
// the global packages folder, so the packages it adds are missing. list
// says so, naming the SDK once however many projects use it, in the text
// output and in the JSON warnings; the NuGet adapter's load, which the TUI
// logs, says the same.
func TestListWarnsOnceWhenAnSDKIsNotInThePackagesFolder(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NUGET_PACKAGES", filepath.Join(t.TempDir(), "empty"))
	if err := os.WriteFile(filepath.Join(root, "global.json"), []byte(`{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var projects []string
	for _, name := range []string{"App", "Lib"} {
		projects = append(projects, writeCLIProject(t, root, name, `<Project Sdk="Test.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="Own" Version="2.0.0" /></ItemGroup>
</Project>
`))
	}
	const want = "SDK Test.Sdk 1.2.0 is not in the NuGet global packages folder; restore the project to read the packages it adds"

	code, stdout, stderr := runCLIForTest(t, "list", "--project", root, "--format", "json")
	if code != ExitPartial {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
	var document listDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	if document.Status != "partial" {
		t.Errorf("status = %q", document.Status)
	}
	found := 0
	for _, warning := range document.Warnings {
		if warning == want {
			found++
		}
	}
	if found != 1 {
		t.Errorf("JSON warnings name the SDK %d times, want once: %q", found, document.Warnings)
	}
	if n := strings.Count(stderr, want); n != 1 {
		t.Errorf("the JSON run's stderr names the SDK %d times, want once: %q", n, stderr)
	}

	_, stdout, stderr = runCLIForTest(t, "list", "--project", root)
	if n := strings.Count(stdout+stderr, want); n != 1 {
		t.Errorf("text output names the SDK %d times, want once:\nstdout %q\nstderr %q", n, stdout, stderr)
	}

	_, warnings := nuget.New(nuget.Options{}).Load(root, projects)
	found = 0
	for _, warning := range warnings {
		if warning == want {
			found++
		}
	}
	if found != 1 {
		t.Errorf("load warnings name the SDK %d times, want once: %q", found, warnings)
	}
}
