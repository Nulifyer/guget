package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func decodeGraph(t *testing.T, stdout string) graphDocument {
	t.Helper()
	var document graphDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	return document
}

// graphWorkspace has two npm projects that share leaf 2.0.0.
func graphWorkspace(t *testing.T) string {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{"name":"web","dependencies":{"app-kit":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{
  "name": "web", "lockfileVersion": 3, "requires": true,
  "packages": {
    "": {"name": "web", "dependencies": {"app-kit": "^1.0.0"}},
    "node_modules/app-kit": {"version": "1.0.0", "dependencies": {"leaf": "^2.0.0"}},
    "node_modules/leaf": {"version": "2.0.0"}
  }
}`)
	mustWriteFile(t, filepath.Join(root, "api", "package.json"), `{"name":"api","dependencies":{"leaf":"^2.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "api", "package-lock.json"), `{
  "name": "api", "lockfileVersion": 3, "requires": true,
  "packages": {
    "": {"name": "api", "dependencies": {"leaf": "^2.0.0"}},
    "node_modules/leaf": {"version": "2.0.0"}
  }
}`)
	return root
}

// Several projects' graph starts at the projects, and a package they share
// is one node that names both.
func TestGraphJoinsTheWorkspacesProjects(t *testing.T) {
	root := graphWorkspace(t)
	code, stdout, stderr := runHermetic(t, "graph", "--project", root, "--format", "json")
	doc := decodeGraph(t, stdout)
	if code != ExitSuccess {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	byName := map[string]graphRow{}
	for _, n := range doc.Nodes {
		byName[n.Name] = n
	}
	leaf, web, kit := byName["leaf"], byName["web"], byName["app-kit"]
	if len(doc.Nodes) != 4 || web.Kind != graphKindProject || web.Version != nil || leaf.Version == nil || *leaf.Version != "2.0.0" {
		t.Fatalf("nodes %+v", doc.Nodes)
	}
	if strings.Join(leaf.Projects, ",") != "api,web" && strings.Join(leaf.Projects, ",") != "web,api" {
		t.Errorf("leaf in %v", leaf.Projects)
	}
	if len(web.Requires) != 1 || web.Requires[0] != kit.ID || len(kit.Requires) != 1 || kit.Requires[0] != leaf.ID {
		t.Errorf("edges: web %v, app-kit %v", web.Requires, kit.Requires)
	}

	// The drawing has every node once.
	code, stdout, _ = runHermetic(t, "graph", "--project", root, "--format", "table")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "All Projects · 2 projects · 2 packages\n") || strings.Count(stdout, "leaf 2.0.0") != 1 || !strings.Contains(stdout, "▶") {
		t.Fatalf("code=%d\n%s", code, stdout)
	}
}

// --file draws one project from its declared packages; PACKAGE draws what
// is --hops steps from it.
func TestGraphOfOneProjectAndAroundAPackage(t *testing.T) {
	root := graphWorkspace(t)
	code, stdout, stderr := runHermetic(t, "graph", "--project", root, "--file", filepath.Join("web", "package.json"), "--format", "table")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "web · 2 packages\n") || strings.Contains(stdout, "api") {
		t.Fatalf("code=%d stderr=%s\n%s", code, stderr, stdout)
	}
	code, stdout, stderr = runHermetic(t, "graph", "leaf", "--hops", "1", "--project", root, "--format", "table")
	if code != ExitSuccess || !strings.Contains(stdout, "All Projects · leaf · 1 hop") || !strings.Contains(stdout, "required by") || !strings.Contains(stdout, "app-kit") || strings.Contains(stdout, "web ") {
		t.Fatalf("code=%d stderr=%s\n%s", code, stderr, stdout)
	}
	code, stdout, stderr = runHermetic(t, "graph", "absent", "--project", root, "--format", "json")
	if doc := decodeGraph(t, stdout); code != ExitSuccess || len(doc.Nodes) != 0 || !strings.Contains(stderr, "absent is not in the graph") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if code, _, stderr := runHermetic(t, "graph", "--hops", "2", "--project", root); code != ExitUsage || !strings.Contains(stderr, "--hops needs PACKAGE") {
		t.Fatalf("--hops alone: code=%d stderr=%s", code, stderr)
	}
}

// A project whose graph cannot be read is named, and the result is
// partial.
func TestGraphNamesAnUnreadProject(t *testing.T) {
	bubble(testGraphNamesAnUnreadProject)(t)
}

func testGraphNamesAnUnreadProject(t *testing.T) {
	root := graphWorkspace(t)
	unreachablePyPI(t)
	mustWriteFile(t, filepath.Join(root, "tool", "pyproject.toml"), "[project]\nname = \"tool\"\nversion = \"0.1.0\"\ndependencies = [\"leaf>=1\"]\n")
	code, stdout, stderr := runHermetic(t, "graph", "--project", root, "--format", "json")
	doc := decodeGraph(t, stdout)
	if code != ExitPartial || !strings.Contains(stderr, "tool: no graph") || len(doc.Warnings) == 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A .NET project that is not restored gets guget's estimate, named in a
// warning, and a ProjectReference is that project's node.
func TestGraphEstimatesAnUnrestoredProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><ProjectReference Include="../Lib/Lib.csproj" /></ItemGroup></Project>`)
	writeCLIProject(t, root, "Lib", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><PackageId>Acme.Lib</PackageId></PropertyGroup></Project>`)
	code, stdout, stderr := runHermetic(t, "graph", "--project", root, "--format", "json")
	doc := decodeGraph(t, stdout)
	if code != ExitSuccess || !strings.Contains(stderr, "guget estimated the graphs of App.csproj, Lib.csproj") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if len(doc.Nodes) != 2 || len(doc.Nodes[0].Requires) != 1 || doc.Nodes[0].Requires[0] != doc.Nodes[1].ID {
		t.Errorf("nodes %+v, want App.csproj requiring Lib.csproj", doc.Nodes)
	}
}

// unreachablePyPI points Python projects at an index that has nothing, so
// an estimated graph fails without asking the real PyPI.
func unreachablePyPI(t *testing.T) {
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("PIP_INDEX_URL", srv.URL+"/simple/")
}
