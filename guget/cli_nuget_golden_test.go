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
// stdout. dotnet is replaced by goldenDotnet, which replays:
//   - testdata/nuget-cli-golden/msbuild/*.json: the evaluation the CLI asks
//     MSBuild for, recorded from .NET SDK 10.0.114 over the fixture by
//     TestGoldenMSBuildRecordingsMatchDotnet (integration build), keeping
//     only the item metadata guget reads, with the workspace root written as
//     <root> and the SDK's NuGet.targets as <sdk>/NuGet.targets;
//   - testdata/nuget-cli-golden/graph/*.json: `dotnet package list --format
//     json` output, written by hand as a successful restore would report it
//     (the fake feed serves no .nupkg files, so the fixture cannot restore).
//
// Normalized in the recorded documents: the workspace root becomes <root>
// (also in its JSON-escaped form, with / separators below it) and the fake
// feed's port becomes PPPPP. Nothing else is: the documents carry no times.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestNuGetCLIJSONGolden(t *testing.T) {
	// The update-latest-* recordings were made with update --latest when it
	// meant the update target. update without a selector means that now
	// (--latest is the latest stable version), so they run without one and
	// the recordings stay as they were.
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
		{"update-latest-all-dry-run", []string{"update", "Shared.Pkg", "--all", "--dry-run", "--format", "json"}},
		{"update-latest-all-pinned-dry-run", []string{"update", "Pinned.Pkg", "--all", "--dry-run", "--format", "json"}},
		{"update-latest-all-cpm-dry-run", []string{"update", "Cpm.Pkg", "--all", "--dry-run", "--format", "json"}},
		{"add-dry-run", []string{"add", "Golden.Search", "--version", "1.0.0", "--file", "src/App/App.csproj", "--dry-run", "--format", "json"}},
		{"add-cpm-dry-run", []string{"add", "Golden.Search", "--version", "1.0.0", "--file", "central/Lib/Lib.csproj", "--dry-run", "--format", "json"}},
		{"remove-all-dry-run", []string{"remove", "Shared.Pkg", "--all", "--dry-run", "--format", "json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGitIgnores(t)
			feed := newGoldenFeed(t, goldenNuGetPackages(), false)
			root := filepath.Join(t.TempDir(), "golden-nuget")
			writeGoldenNuGetWorkspace(t, root, feed.indexURL())
			before := goldenWorkspaceFiles(t, root)
			args := append(append([]string{}, tc.args...), "--project", root)
			code, stdout, stderr := runCLIWith(t, &cliRuntime{runner: newGoldenDotnet(t, root)}, args...)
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

// goldenDotnet answers the dotnet calls of the CLI from the recordings in
// testdata/nuget-cli-golden, with <root> replaced by the test's workspace.
type goldenDotnet struct {
	root string
}

func newGoldenDotnet(t *testing.T, root string) *goldenDotnet {
	t.Helper()
	return &goldenDotnet{root: root}
}

var recordedProjects = map[string]string{
	"src/App/App.csproj":     "App",
	"src/Web/Web.csproj":     "Web",
	"central/Lib/Lib.csproj": "Lib",
}

func (d *goldenDotnet) recording(kind, project string) ([]byte, bool) {
	rel, err := filepath.Rel(d.root, project)
	if err != nil {
		return nil, false
	}
	name, ok := recordedProjects[filepath.ToSlash(rel)]
	if !ok {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join("testdata", "nuget-cli-golden", kind, name+".json"))
	if err != nil {
		return nil, false
	}
	// <root>/a/b becomes the platform path of a/b under the root, escaped
	// for JSON.
	return rootPlaceholder.ReplaceAllFunc(data, func(m []byte) []byte {
		path := filepath.Join(d.root, filepath.FromSlash(strings.TrimPrefix(string(m), "<root>")))
		escaped, _ := json.Marshal(path)
		return []byte(strings.Trim(string(escaped), `"`))
	}), true
}

var rootPlaceholder = regexp.MustCompile(`<root>[^"]*`)

func (d *goldenDotnet) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name != "dotnet":
	case len(args) == 1 && args[0] == "--version":
		return []byte("10.0.114\n"), nil
	case len(args) > 1 && args[0] == "msbuild":
		if data, ok := d.recording("msbuild", args[1]); ok {
			return data, nil
		}
	case len(args) > 3 && args[0] == "package" && args[1] == "list" && args[2] == "--project":
		if data, ok := d.recording("graph", args[3]); ok {
			return data, nil
		}
	}
	return nil, errors.New("no recorded answer for " + name + " " + strings.Join(args, " "))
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
