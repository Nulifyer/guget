package main

// Golden JSON documents of the NuGet CLI verbs over the fixture in
// nuget_golden_fixture_test.go, recorded from the code as it was before
// NuGet moved behind the ecosystem adapter interface.
//
// Re-record after a deliberate change with
//
//	GUGET_GOLDEN_RECORD=1 go test -run TestNuGetCLIJSONGolden .
//
// and review the diff of testdata/nuget-cli-golden/.
//
// Each golden file holds the exit code, stderr, and the JSON document on
// stdout. The verbs run no dotnet (one on PATH fails every command). Each
// recorded project is restored as testdata/nuget-cli-golden/graph/*.json
// says, written by hand as `dotnet package list --format json` reports a
// successful restore (the fake feed serves no .nupkg files, so the fixture
// cannot restore): goldenRestore writes the project.assets.json that
// restore would. TestGoldenFixtureMatchesDotnet (integration build) checks
// that MSBuild evaluates the fixture as guget reads it.
//
// Normalized in the recorded documents: the workspace root becomes <root>
// (also in its JSON-escaped form, with / separators below it) and the fake
// feed's port becomes PPPPP. Nothing else is: the documents carry no times.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestNuGetCLIJSONGolden(t *testing.T) {
	// The update-latest-* recordings were made with v1.12.0's update
	// --latest, the update target, which --latest means again.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"list", []string{"list", "--format", "json"}},
		{"list-outdated", []string{"list", "--outdated", "--format", "json"}},
		{"list-vulnerable-deprecated", []string{"list", "--vulnerable", "--deprecated", "--format", "json"}},
		{"show-shared", []string{"show", "Shared.Pkg", "--format", "json"}},
		{"show-shared-versions", []string{"show", "Shared.Pkg", "--versions", "--format", "json"}},
		{"show-vulnerable-versions", []string{"show", "Vuln.Pkg", "--versions", "--format", "json"}},
		{"show-global", []string{"show", "Global.Analyzer", "--format", "json"}},
		{"update-latest-all-dry-run", []string{"update", "Shared.Pkg", "--all", "--latest", "--dry-run", "--format", "json"}},
		{"update-latest-all-pinned-dry-run", []string{"update", "Pinned.Pkg", "--all", "--latest", "--dry-run", "--format", "json"}},
		{"update-latest-all-cpm-dry-run", []string{"update", "Cpm.Pkg", "--all", "--latest", "--dry-run", "--format", "json"}},
		{"add-dry-run", []string{"add", "Golden.Search", "--version", "1.0.0", "--file", "src/App/App.csproj", "--dry-run", "--format", "json"}},
		{"add-cpm-dry-run", []string{"add", "Golden.Search", "--version", "1.0.0", "--file", "central/Lib/Lib.csproj", "--dry-run", "--format", "json"}},
		{"remove-all-dry-run", []string{"remove", "Shared.Pkg", "--all", "--dry-run", "--format", "json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGitIgnores(t)
			feed := newGoldenFeed(t, goldenNuGetPackages(), false)
			root := filepath.Join(t.TempDir(), "golden-nuget")
			writeGoldenNuGetWorkspace(t, root, feed.indexURL())
			goldenRestore(t, root)
			calls := noDotnet(t)
			before := goldenWorkspaceFiles(t, root)
			args := append(append([]string{}, tc.args...), "--project", root)
			code, stdout, stderr := runCLIWith(t, &cliRuntime{}, args...)
			if ran := calls(); len(ran) != 0 {
				t.Fatalf("ran dotnet: %q", ran)
			}
			if after := goldenWorkspaceFiles(t, root); !sameGoldenFiles(before, after) {
				t.Fatal("a dry run or read verb changed the workspace")
			}
			var document map[string]any
			if err := json.Unmarshal([]byte(stdout), &document); err != nil {
				t.Fatalf("code %d: stdout is not one JSON document: %v\n%s\nstderr:\n%s", code, err, stdout, stderr)
			}
			got := "exit code: " + strconv.Itoa(int(code)) + "\n" +
				"stderr:\n" + normalizeCLIText(t, stderr, root) +
				"stdout:\n" + normalizeCLIText(t, stdout, root)
			assertGolden(t, "nuget-cli-golden/"+tc.name+".txt", got, func(s string) string { return s })
		})
	}
}

// normalizeCLIText replaces the workspace root, written plainly or escaped
// inside JSON strings, and the fake feed's port.
func normalizeCLIText(t *testing.T, s, root string) string {
	t.Helper()
	s = maskPorts(replaceRoot(s, root))
	// Paths under the root keep the platform's separator; record them with /.
	s = rootedPath.ReplaceAllStringFunc(s, func(m string) string {
		return strings.ReplaceAll(strings.ReplaceAll(m, `\\`, "/"), `\`, "/")
	})
	if tmp := os.TempDir(); strings.Contains(s, tmp) {
		t.Fatalf("output shows a temporary path that differs between machines:\n%s", s)
	}
	return s
}

var rootedPath = regexp.MustCompile(`<root>[^"\s]*`)

// recordedProjects are the fixture's restored projects, by the name of
// their graph in testdata/nuget-cli-golden/graph.
var recordedProjects = map[string]string{
	"src/App/App.csproj":     "App",
	"src/Web/Web.csproj":     "Web",
	"central/Lib/Lib.csproj": "Lib",
}

// goldenRestore writes, for each recorded project, the project.assets.json
// of the restore its graph recording reports.
func goldenRestore(t *testing.T, root string) {
	t.Helper()
	for rel, name := range recordedProjects {
		data, err := os.ReadFile(filepath.Join("testdata", "nuget-cli-golden", "graph", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var graph struct {
			Projects []struct {
				Frameworks []struct {
					Framework string `json:"framework"`
					Packages  []struct {
						ID        string `json:"id"`
						Requested string `json:"requestedVersion"`
						Resolved  string `json:"resolvedVersion"`
					} `json:"topLevelPackages"`
				} `json:"frameworks"`
			} `json:"projects"`
		}
		if err := json.Unmarshal(data, &graph); err != nil {
			t.Fatal(err)
		}
		var targets []assetsTarget
		for _, project := range graph.Projects {
			for _, framework := range project.Frameworks {
				target := assetsTarget{framework: framework.Framework, refs: map[string]string{}, libraries: map[string]map[string]string{}}
				for _, pkg := range framework.Packages {
					target.refs[pkg.ID] = pkg.Requested
					target.libraries[pkg.ID+"/"+pkg.Resolved] = nil
				}
				targets = append(targets, target)
			}
		}
		writeAssetsFile(t, filepath.Join(root, filepath.FromSlash(rel)), targets...)
	}
}

// goldenWorkspaceFiles reads every file under root, by path relative to it.
func goldenWorkspaceFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func sameGoldenFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
