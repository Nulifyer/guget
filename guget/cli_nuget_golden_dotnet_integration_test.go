//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild/msbuildtest"
)

// guget reads the golden fixture's versions without MSBuild. This test
// holds it to the installed SDK: each version and owner matches MSBuild's
// evaluation, and a version written at every place guget edits is the
// version MSBuild then evaluates.
func TestGoldenFixtureMatchesDotnet(t *testing.T) {
	if _, err := exec.LookPath("dotnet"); err != nil {
		t.Skip("dotnet is not installed")
	}
	isolateGitIgnores(t)
	isolateNuGetUser(t)
	root := filepath.Join(t.TempDir(), "golden-nuget")
	// Evaluation reads no source; the feed address is never asked.
	writeGoldenNuGetWorkspace(t, root, "http://127.0.0.1:9/v3/index.json")
	var projects []string
	for _, rel := range goldenSortedKeys(recordedProjects) {
		projects = append(projects, filepath.Join(root, filepath.FromSlash(rel)))
	}
	report, err := msbuildtest.RunOracle(context.Background(), msbuildtest.MSBuildInspector{Runner: msbuildtest.ExecRunner{}}, root, projects, runtime.NumCPU())
	if err != nil {
		t.Fatal(err)
	}
	requireOracleAgrees(t, report)
	if report.Uses == 0 || report.Edits == 0 {
		t.Fatalf("the oracle compared nothing: %+v", report)
	}
}

// The recorded evaluations TestGoldenFixtureMatchesRecordedMSBuild holds
// static evaluation to are what the installed .NET SDK reports for the
// fixture. With GUGET_GOLDEN_RECORD=1 this test writes them instead:
//
//	GUGET_GOLDEN_RECORD=1 go test -tags integration -run TestGoldenMSBuildRecordingsMatchDotnet .
func TestGoldenMSBuildRecordingsMatchDotnet(t *testing.T) {
	if _, err := exec.LookPath("dotnet"); err != nil {
		t.Skip("dotnet is not installed")
	}
	isolateGitIgnores(t)
	isolateNuGetUser(t)
	root := filepath.Join(t.TempDir(), "golden-nuget")
	// Evaluation reads no source; the feed address is never asked.
	writeGoldenNuGetWorkspace(t, root, "http://127.0.0.1:9/v3/index.json")
	for _, rel := range goldenSortedKeys(recordedProjects) {
		name := recordedProjects[rel]
		t.Run(name, func(t *testing.T) {
			runner := &capturingRunner{}
			if _, err := (msbuildtest.MSBuildInspector{Runner: runner}).InspectProject(context.Background(), filepath.Join(root, filepath.FromSlash(rel))); err != nil {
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
	out, err := msbuildtest.ExecRunner{}.Run(ctx, name, args...)
	if err == nil && len(args) > 0 && args[0] == "msbuild" {
		r.msbuild = append(r.msbuild, out)
	}
	return out, err
}

// trimMSBuildOutput keeps the item metadata the recordings hold, writes
// the workspace root as <root> with / separators, and the SDK's
// NuGet.targets as <sdk>/NuGet.targets.
func trimMSBuildOutput(t *testing.T, raw []byte, root string) string {
	t.Helper()
	var output recordedMSBuild
	if err := msbuildtest.DecodeCommandJSON(raw, &output); err != nil {
		t.Fatalf("MSBuild output: %v\n%s", err, raw)
	}
	for kind, items := range output.Items {
		for i := range items {
			path := items[i].DefiningProjectFullPath
			if strings.EqualFold(filepath.Base(path), "NuGet.targets") {
				path = "<sdk>/NuGet.targets"
			} else {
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

// GUGET_ORACLE_REPOS lists repositories, separated like PATH, to hold to
// MSBuild the same way. An entry repo=dotnetRoot evaluates that repository
// with the SDK installed in dotnetRoot. The test copies each repository's
// MSBuild inputs (project, props, targets, global.json and NuGet.config
// files) and changes only the copy; it gives dotnet a new HOME and package
// folder, and runs nothing from the repository: an evaluation runs no
// targets. GUGET_ORACLE_PACKAGES names a package folder to copy into the
// new one, such as one holding the MSBuild SDK packages the repositories
// use, so neither MSBuild nor guget needs a package source.
// GUGET_ORACLE_REPORT names a directory for each repository's report as
// JSON.
//
//	GUGET_ORACLE_REPOS=$HOME/src/jellyfin=$HOME/sdk/10.0 go test -tags integration -run TestRepositoryEditsMatchDotnet .
func TestRepositoryEditsMatchDotnet(t *testing.T) {
	entries := filepath.SplitList(os.Getenv("GUGET_ORACLE_REPOS"))
	if len(entries) == 0 {
		t.Skip("GUGET_ORACLE_REPOS is not set")
	}
	for _, entry := range entries {
		repo, dotnetRoot, _ := strings.Cut(entry, "=")
		t.Run(filepath.Base(repo), func(t *testing.T) {
			base := t.TempDir()
			home := filepath.Join(base, "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, value := range map[string]string{
				"HOME": home, "USERPROFILE": home, "DOTNET_CLI_HOME": home,
				"APPDATA": filepath.Join(home, "appdata"), "LOCALAPPDATA": filepath.Join(home, "localappdata"),
				"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local", "share"),
				"NUGET_PACKAGES": filepath.Join(base, "packages"), "NUGET_HTTP_CACHE_PATH": filepath.Join(base, "http-cache"),
				"NUGET_COMMON_APPLICATION_DATA": filepath.Join(base, "machine"),
				"DOTNET_NOLOGO":                 "1", "DOTNET_CLI_TELEMETRY_OPTOUT": "1", "DOTNET_SKIP_FIRST_TIME_EXPERIENCE": "1",
				"MSBUILDDISABLENODEREUSE": "1", "DOTNET_CLI_DO_NOT_USE_MSBUILD_SERVER": "1",
			} {
				t.Setenv(name, value)
			}
			if seed := os.Getenv("GUGET_ORACLE_PACKAGES"); seed != "" {
				if err := os.CopyFS(filepath.Join(base, "packages"), os.DirFS(seed)); err != nil {
					t.Fatal(err)
				}
			}
			if dotnetRoot != "" {
				t.Setenv("DOTNET_ROOT", dotnetRoot)
				t.Setenv("DOTNET_MULTILEVEL_LOOKUP", "0")
				t.Setenv("PATH", dotnetRoot+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			if _, err := exec.LookPath("dotnet"); err != nil {
				t.Skip("dotnet is not installed")
			}
			root := filepath.Join(base, filepath.Base(repo))
			projects := copyMSBuildInputs(t, repo, root)
			report, err := msbuildtest.RunOracle(context.Background(), msbuildtest.MSBuildInspector{Runner: msbuildtest.ExecRunner{}}, root, projects, runtime.NumCPU())
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("GUGET_ORACLE_REPORT"); dir != "" {
				data, _ := json.MarshalIndent(report, "", "  ")
				if err := os.WriteFile(filepath.Join(dir, filepath.Base(repo)+".json"), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			requireOracleAgrees(t, report)
		})
	}
}

// requireOracleAgrees fails the test on any difference between guget and
// MSBuild, after logging the counts.
func requireOracleAgrees(t *testing.T, report msbuildtest.OracleReport) {
	t.Helper()
	t.Logf("projects %d (%d not evaluated), uses %d (%d undecided, %d without a version); certain %d, matched %d; versions matched %d; edits %d landed %d (certain %d/%d, ambiguous %d/%d); sites %d, outside the workspace %d; implicit %d matched %d; refused %v",
		report.Projects, len(report.Failed), report.Uses, report.Undecided, report.Unversioned, report.Certain, report.CertainMatched, report.VersionMatched,
		report.Edits, report.EditsLanded, report.CertainLanded, report.CertainEdits, report.AmbiguousLanded, report.AmbiguousEdits,
		report.SitesWritten, report.SitesOutsideRoot, report.Implicit, report.ImplicitMatched, report.Refused)
	for _, shape := range slices.Sorted(maps.Keys(report.Shapes)) {
		tally := report.Shapes[shape]
		t.Logf("shape %q: %d uses, %d landed, writes %v", shape, tally.Uses, tally.Landed, tally.Writes)
	}
	for _, file := range slices.Sorted(maps.Keys(report.DeclaredOutside)) {
		t.Logf("declared outside the workspace by %s: %d uses", file, report.DeclaredOutside[file])
	}
	for _, failed := range report.Failed {
		t.Logf("not evaluated: %s", failed)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	if report.CertainMatched != report.Certain || report.EditsLanded != report.Edits || report.ImplicitMatched != report.Implicit {
		t.Errorf("certain %d matched %d; edits %d landed %d", report.Certain, report.CertainMatched, report.Edits, report.EditsLanded)
	}
}

// copyMSBuildInputs copies the files MSBuild's evaluation reads from repo
// to root and returns the copied project files.
func copyMSBuildInputs(t *testing.T, repo, root string) []string {
	t.Helper()
	var projects []string
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := strings.ToLower(entry.Name())
		if entry.IsDir() {
			switch name {
			case ".git", "bin", "obj", "node_modules", "packages":
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(name)
		project := ext == ".csproj" || ext == ".fsproj" || ext == ".vbproj"
		if !project && ext != ".props" && ext != ".targets" && name != "global.json" && name != "nuget.config" {
			return nil
		}
		rel, err := filepath.Rel(repo, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return err
		}
		if project {
			projects = append(projects, target)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(projects)
	return projects
}

// Each update shape's edits land where MSBuild reads the version: after
// guget writes a different version at every place it would edit, MSBuild
// evaluates one of them for every use, in the Debug and the Release
// configuration (the shapes' conditions name the configuration). Shapes
// that need an SDK from a package source are left out; evaluation here
// reads no source.
func TestUpdateShapesMatchDotnet(t *testing.T) {
	if _, err := exec.LookPath("dotnet"); err != nil {
		t.Skip("dotnet is not installed")
	}
	isolateNuGetUser(t)
	for _, shape := range slices.Concat(updateShapes, unrelatedConditionShapes) {
		t.Run(shape.name, func(t *testing.T) {
			var names []string
			for name, content := range shape.files {
				if strings.Contains(content, `Sdk="Aspire.`) || strings.Contains(content, "<Sdk Name=") {
					t.Skip("the SDK comes from a package source")
				}
				if strings.HasSuffix(name, ".csproj") {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			edits, failed := 0, 0
			for _, configuration := range []string{"Debug", "Release"} {
				root := t.TempDir()
				for name, content := range shape.files {
					mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
				}
				mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/></packageSources></configuration>`)
				var projects []string
				for _, name := range names {
					projects = append(projects, filepath.Join(root, filepath.FromSlash(name)))
				}
				properties := map[string]string{"Configuration": configuration}
				maps.Copy(properties, shape.set)
				inspector := msbuildtest.MSBuildInspector{Runner: msbuildtest.ExecRunner{}, Properties: properties}
				report, err := msbuildtest.RunOracle(context.Background(), inspector, root, projects, runtime.NumCPU())
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s:", configuration)
				requireOracleAgrees(t, report)
				edits += report.Edits
				failed += len(report.Failed)
			}
			if failed == 2*len(names) {
				t.Skip("MSBuild cannot evaluate this shape; guget edits what is written")
			}
			if edits == 0 {
				t.Fatal("no edit to check")
			}
		})
	}
}
