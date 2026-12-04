//go:build integration

package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// The MSBuild evaluations goldenDotnet replays must be what the installed
// .NET SDK reports for the fixture. With GUGET_GOLDEN_RECORD=1 this test
// writes them instead:
//
//	GUGET_GOLDEN_RECORD=1 go test -tags integration -run TestGoldenMSBuildRecordingsMatchDotnet .
func TestGoldenMSBuildRecordingsMatchDotnet(t *testing.T) {
	if _, err := exec.LookPath("dotnet"); err != nil {
		t.Skip("dotnet is not installed")
	}
	isolateGitIgnores(t)
	root := filepath.Join(t.TempDir(), "golden-nuget")
	// Evaluation reads no source; the feed address is never asked.
	writeGoldenNuGetWorkspace(t, root, "http://127.0.0.1:9/v3/index.json")
	for _, rel := range goldenSortedKeys(recordedProjects) {
		name := recordedProjects[rel]
		t.Run(name, func(t *testing.T) {
			runner := &capturingRunner{}
			if _, err := (msbuild.MSBuildInspector{Runner: runner}).InspectProject(context.Background(), filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Fatal(err)
			}
			if len(runner.msbuild) != 1 {
				t.Fatalf("MSBuild ran %d times; the recordings hold one evaluation per project", len(runner.msbuild))
			}
			assertGolden(t, "nuget-cli-golden/msbuild/"+name+".json", trimMSBuildOutput(t, runner.msbuild[0], root), func(s string) string { return s })
		})
	}
}

// capturingRunner runs dotnet and keeps the output of each msbuild call.
type capturingRunner struct {
	msbuild [][]byte
}

func (r *capturingRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := msbuild.ExecRunner{}.Run(ctx, name, args...)
	if err == nil && len(args) > 0 && args[0] == "msbuild" {
		r.msbuild = append(r.msbuild, out)
	}
	return out, err
}

// trimMSBuildOutput keeps the item metadata MSBuildInspector reads, writes
// the workspace root as <root> with / separators, and the SDK's
// NuGet.targets as <sdk>/NuGet.targets.
func trimMSBuildOutput(t *testing.T, raw []byte, root string) string {
	t.Helper()
	type item struct {
		Identity                string `json:"Identity"`
		Version                 string `json:"Version,omitempty"`
		VersionOverride         string `json:"VersionOverride,omitempty"`
		PrivateAssets           string `json:"PrivateAssets,omitempty"`
		DefiningProjectFullPath string `json:"DefiningProjectFullPath"`
		IsImplicitlyDefined     string `json:"IsImplicitlyDefined,omitempty"`
	}
	var output struct {
		Properties map[string]string `json:"Properties"`
		Items      map[string][]item `json:"Items"`
	}
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatalf("MSBuild output: %v\n%s", err, raw)
	}
	for kind, items := range output.Items {
		for i := range items {
			path := items[i].DefiningProjectFullPath
			switch {
			case strings.EqualFold(filepath.Base(path), "NuGet.targets"):
				path = "<sdk>/NuGet.targets"
			default:
				path = filepath.ToSlash(replaceRoot(path, root))
			}
			items[i].DefiningProjectFullPath = path
		}
		output.Items[kind] = items
	}
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(output); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
