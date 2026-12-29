package main

import (
	"encoding/json"
	"net/http"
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
	bubble(testWhyShowsPathsFromTheLockfile)(t)
}

func testWhyShowsPathsFromTheLockfile(t *testing.T) {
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

	// A Python project without a lockfile gets guget's estimate; when its
	// index cannot answer there is no graph: a warning says so and the
	// result is partial.
	unreachablePyPI(t)
	mustWriteFile(t, filepath.Join(root, "tool", "pyproject.toml"), "[project]\nname = \"tool\"\nversion = \"0.1.0\"\ndependencies = [\"leaf>=1\"]\n")
	code, stdout, stderr = runHermetic(t, "why", "leaf", "--project", root, "--format", "json")
	document = decodeWhy(t, stdout)
	if code != ExitPartial || !strings.Contains(stderr, "cannot show transitive paths to leaf") || !strings.Contains(whyChains(document), "tool: leaf >=1") {
		t.Fatalf("code=%d paths=%q stderr=%s", code, whyChains(document), stderr)
	}

	// Once the package is found in npm, the Python project that does not
	// declare it is not mentioned, and the result is whole.
	code, stdout, stderr = runHermetic(t, "why", "middle", "--project", root, "--format", "json")
	document = decodeWhy(t, stdout)
	if code != ExitSuccess || strings.Contains(stderr, "cannot show transitive paths") || whyChains(document) != "web: app-kit 1.0.0 > middle 3.0.0" {
		t.Fatalf("code=%d paths=%q stderr=%s", code, whyChains(document), stderr)
	}

	code, stdout, stderr = runHermetic(t, "why", "absent", "--project", root, "--ecosystem", "npm", "--format", "json")
	if document := decodeWhy(t, stdout); code != ExitSuccess || len(document.Paths) != 0 || !strings.Contains(stderr, "absent is not installed") {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// NuGet's paths come from the project.assets.json restore wrote: a direct
// package is a path of one, a ProjectReference is a step on the way, and a
// package whose paths differ between target frameworks names them.
func TestWhyNuGetShowsPathsFromTheAssetsFile(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /><ProjectReference Include="../Lib/Lib.csproj" /></ItemGroup></Project>`)
	lib := writeCLIProject(t, root, "Lib", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	writeAssetsFile(t, lib, assetsTarget{framework: "net8.0"})
	libraries := func(leaf string) map[string]map[string]string {
		return map[string]map[string]string{
			"Top/1.0.0":         {"Leaf": "1.0.0"},
			"project:Lib/1.0.0": {"Mid": "1.0.0"},
			"Mid/1.0.0":         {"Leaf": leaf},
			"Leaf/" + leaf:      nil,
		}
	}
	refs := map[string]string{"Top": "1.0.0"}
	writeAssetsFile(t, project,
		assetsTarget{framework: "net8.0", refs: refs, libraries: libraries("1.0.0")},
		assetsTarget{framework: "net9.0", refs: refs, libraries: libraries("2.0.0")})
	calls := noDotnet(t)
	code, stdout, stderr := runCLIWith(t, &cliRuntime{}, "why", "leaf", "--project", root, "--format", "json")
	document := decodeWhy(t, stdout)
	if code != ExitSuccess {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	var got []string
	for _, row := range document.Paths {
		framework := "-"
		if row.TargetFramework != nil {
			framework = *row.TargetFramework
		}
		if row.From == nil || *row.From != "project.assets.json" {
			t.Errorf("row from %v", row.From)
		}
		got = append(got, framework+": "+*row.Chain)
	}
	want := []string{
		"net8.0: Top 1.0.0 > Leaf 1.0.0",
		"net8.0: Lib > Mid 1.0.0 > Leaf 1.0.0",
		"net9.0: Top 1.0.0 > Leaf 2.0.0",
		"net9.0: Lib > Mid 1.0.0 > Leaf 2.0.0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("paths:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if ran := calls(); len(ran) != 0 {
		t.Errorf("why ran dotnet: %q", ran)
	}
	// Paths the same in every framework name none.
	code, stdout, _ = runCLIWith(t, &cliRuntime{}, "why", "Top", "--project", root, "--format", "json")
	document = decodeWhy(t, stdout)
	if code != ExitSuccess || len(document.Paths) != 1 || !document.Paths[0].Direct || document.Paths[0].TargetFramework != nil || whyChains(document) != "App.csproj: Top 1.0.0" {
		t.Fatalf("code=%d paths=%+v", code, document.Paths)
	}
	// The table names the frameworks only where they differ.
	code, stdout, _ = runCLIWith(t, &cliRuntime{}, "why", "leaf", "--project", root)
	if code != ExitSuccess || !strings.Contains(stdout, "FRAMEWORK") || !strings.Contains(stdout, "net9.0") {
		t.Fatalf("code=%d table:\n%s", code, stdout)
	}
}

// A NuGet project without a restore has no graph: why says so and how to
// restore it, and still names a direct package.
func TestWhyNuGetSaysRestoreFirst(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /></ItemGroup></Project>`)
	code, stdout, _ := runHermetic(t, "why", "Top", "--project", root, "--format", "json")
	document := decodeWhy(t, stdout)
	warnings := strings.Join(document.Warnings, "\n")
	if code != ExitPartial || whyChains(document) != "App.csproj: Top 1.0.0" ||
		!strings.Contains(warnings, "App.csproj is not restored: obj/project.assets.json does not exist") || !strings.Contains(warnings, "Restore it with: guget restore") {
		t.Fatalf("code=%d paths=%q warnings=%q", code, whyChains(document), document.Warnings)
	}
}

// A Gradle project without gradle.lockfile has an estimated tree: why and
// list --include-transitive mark its rows approximate, and a lockfile's
// rows are not.
func TestEstimatedGradleTreeIsMarkedApproximate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	repo := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pom := func(artifact, deps string) string {
			return "<project><groupId>com.example</groupId><artifactId>" + artifact + "</artifactId><version>1.0</version>" + deps + "</project>"
		}
		switch r.URL.Path {
		case "/com/example/lib/1.0/lib-1.0.pom":
			w.Write([]byte(pom("lib", "<dependencies><dependency><groupId>com.example</groupId><artifactId>leaf</artifactId><version>1.0</version></dependency></dependencies>")))
		case "/com/example/leaf/1.0/leaf-1.0.pom":
			w.Write([]byte(pom("leaf", "")))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(repo.Close)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "app", "build.gradle"), `plugins { id 'java' }
repositories {
    maven {
        url '`+repo.URL+`/'
        allowInsecureProtocol = true
    }
}
dependencies { implementation 'com.example:lib:1.0' }
`)
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{"name":"web","dependencies":{"leaf":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web","dependencies":{"leaf":"^1.0.0"}},"node_modules/leaf":{"version":"1.0.0"}}}`)

	code, stdout, stderr := runHermetic(t, "why", "com.example:leaf", "--project", root, "--format", "json")
	document := decodeWhy(t, stdout)
	if code != ExitSuccess || len(document.Paths) != 1 {
		t.Fatalf("code=%d stderr=%s paths=%+v", code, stderr, document.Paths)
	}
	if row := document.Paths[0]; !row.Approximate || *row.Chain != "com.example:lib 1.0 > com.example:leaf 1.0" || *row.From != "build.gradle and POM files" {
		t.Fatalf("row = %+v", row)
	}
	code, stdout, stderr = runHermetic(t, "why", "leaf", "--project", root, "--format", "json")
	if document = decodeWhy(t, stdout); code != ExitSuccess || len(document.Paths) != 1 || document.Paths[0].Approximate {
		t.Fatalf("npm: code=%d stderr=%s paths=%+v", code, stderr, document.Paths)
	}

	code, stdout, stderr = runHermetic(t, "list", "--project", filepath.Join(root, "app"), "--include-transitive", "--format", "json")
	if code != ExitSuccess || !strings.Contains(stdout, `"approximate": true`) {
		t.Fatalf("list: code=%d stderr=%s\n%s", code, stderr, stdout)
	}
}
