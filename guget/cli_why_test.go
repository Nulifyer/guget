package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func decodeWhy(t *testing.T, stdout string) whyDocument {
	t.Helper()
	var document whyDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	return document
}

func whyChains(document whyDocument) string {
	var chains []string
	for _, row := range document.Paths {
		chain := "<nil>"
		if row.Chain != nil {
			chain = *row.Chain
		}
		chains = append(chains, row.Project+": "+chain)
	}
	return strings.Join(chains, " | ")
}

// why follows the npm lockfile from the declared package to the one asked
// about, shortest path first, and says plainly when a project has no graph.
func TestWhyShowsPathsFromTheLockfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{"name":"web","dependencies":{"app-kit":"^1.0.0","leaf":"^2.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{
  "name": "web", "lockfileVersion": 3, "requires": true,
  "packages": {
    "": {"name": "web", "dependencies": {"app-kit": "^1.0.0", "leaf": "^2.0.0"}},
    "node_modules/app-kit": {"version": "1.0.0", "dependencies": {"middle": "^3.0.0"}},
    "node_modules/middle": {"version": "3.0.0", "dependencies": {"leaf": "^2.0.0"}},
    "node_modules/leaf": {"version": "2.0.0"}
  }
}`)
	code, stdout, stderr := runHermetic(t, "why", "leaf", "--project", root, "--format", "json")
	document := decodeWhy(t, stdout)
	if code != ExitSuccess {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if got, want := whyChains(document), "web: leaf 2.0.0 | web: app-kit 1.0.0 > middle 3.0.0 > leaf 2.0.0"; got != want {
		t.Fatalf("paths = %q, want %q", got, want)
	}
	if !document.Paths[0].Direct || document.Paths[1].Direct || len(document.Paths[1].Path) != 3 || *document.Paths[1].From != "package-lock.json" {
		t.Fatalf("rows = %+v", document.Paths)
	}

	// A Python project without a lockfile has no graph: a warning says so
	// and the result is partial.
	mustWriteFile(t, filepath.Join(root, "tool", "pyproject.toml"), "[project]\nname = \"tool\"\nversion = \"0.1.0\"\ndependencies = [\"leaf>=1\"]\n")
	code, stdout, stderr = runHermetic(t, "why", "leaf", "--project", root, "--format", "json")
	document = decodeWhy(t, stdout)
	if code != ExitPartial || !strings.Contains(stderr, "cannot show transitive paths to leaf") || !strings.Contains(whyChains(document), "tool: leaf >=1") {
		t.Fatalf("code=%d paths=%q stderr=%s", code, whyChains(document), stderr)
	}

	code, stdout, stderr = runHermetic(t, "why", "absent", "--project", root, "--ecosystem", "npm", "--format", "json")
	if document := decodeWhy(t, stdout); code != ExitSuccess || len(document.Paths) != 0 || !strings.Contains(stderr, "absent is not installed") {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// NuGet's restored listing says direct or transitive but not what requires
// a package: a transitive row has no path and says where to find one.
func TestWhyNuGetNamesDirectAndTransitiveReferences(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /></ItemGroup></Project>`)
	runner := &fakeDotnet{
		msbuild: map[string]string{project: `{"Properties":{"TargetFramework":"net8.0","TargetFrameworks":""},"Items":{"PackageReference":[{"Identity":"Top","Version":"1.0.0","DefiningProjectFullPath":` + jsonString(project) + `}]}}`},
		graph: map[string]string{project: `{"version":1,"projects":[{"path":"x","frameworks":[{"framework":"net8.0",
			"topLevelPackages":[{"id":"Top","requestedVersion":"1.0.0","resolvedVersion":"1.0.0"}],
			"transitivePackages":[{"id":"Leaf","resolvedVersion":"2.0.0"}]}]}]}`},
	}
	code, stdout, stderr := runCLIWith(t, &cliRuntime{runner: runner}, "why", "leaf", "--project", root, "--format", "json")
	document := decodeWhy(t, stdout)
	if code != ExitSuccess || len(document.Paths) != 1 {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	row := document.Paths[0]
	if row.Direct || row.Path != nil || row.Chain == nil || !strings.Contains(*row.Chain, "dotnet nuget why") || *row.Version != "2.0.0" || *row.TargetFramework != "net8.0" {
		t.Fatalf("row = %+v", row)
	}
	code, stdout, _ = runCLIWith(t, &cliRuntime{runner: runner}, "why", "Top", "--project", root, "--format", "json")
	document = decodeWhy(t, stdout)
	if code != ExitSuccess || len(document.Paths) != 1 || !document.Paths[0].Direct || whyChains(document) != "App.csproj: Top 1.0.0" {
		t.Fatalf("code=%d paths=%q", code, whyChains(document))
	}
}

func jsonString(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}
