package nuget

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
)

func readingsProject(t *testing.T, files map[string]string) (*Adapter, ecosystem.Project) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := New(Options{})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "App.csproj")})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	return a, projects[0]
}

// planMoves plans moving each dependency of project to versions[i%len] one
// on top of another, as a bulk update does, and calls check after each.
func planMoves(t *testing.T, a *Adapter, project ecosystem.Project, versions []string, check func(pending []edit.Change)) {
	t.Helper()
	var pending []edit.Change
	for i, dep := range project.Dependencies {
		update, err := a.UpdateVersion(context.Background(), pending, project, i, versions[i%len(versions)])
		if err != nil {
			if strings.Contains(err.Error(), "already") || strings.Contains(err.Error(), "change where") {
				continue
			}
			t.Fatalf("%s: %v", dep.Name, err)
		}
		for _, change := range update.Changes {
			if change.ReadOnly {
				continue
			}
			at := slices.IndexFunc(pending, func(c edit.Change) bool { return c.Path == change.Path })
			if at < 0 {
				pending = append(pending, change)
			} else {
				pending[at] = change
			}
		}
		check(slices.Clone(pending))
	}
}

const pendingHead = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup>`

// The places a plan finds the versions at are the ones evaluating the files
// again finds, after every step, however a version is written.
func TestPlanReadingFindsWhatEvaluatingFinds(t *testing.T) {
	const tail = "</ItemGroup></Project>\n"
	for name, files := range map[string]map[string]string{
		"attributes": {"App.csproj": "\ufeff" + pendingHead + "\r\n" +
			`<PackageReference Include="A" Version="1.0.0" />` + "\r\n<!-- 1.0.0 -->" +
			`<PackageReference Include="B" Version=' 1.0.0 '/><PackageReference Version="1.0.0" Include="C"></PackageReference>` +
			`<PackageReference Include="D;E" Version="[1.0.0]"/><PackageReference Include="F" PrivateAssets="all" Version="1.0.0"/>` + tail},
		"elements": {"App.csproj": pendingHead +
			"<PackageReference Include=\"A\"><Version>\n 1.0.0\n</Version></PackageReference><PackageReference Include=\"B\"><Version>1.0.0</Version></PackageReference>" +
			`<PackageReference Include="C" Version="1.0.0"/>` + tail},
		"frameworks": {"App.csproj": pendingHead +
			`<PackageReference Include="A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'"/><PackageReference Include="B" Version="1.0.0"/>` +
			`<PackageReference Include="A" Version="1.1.0" Condition="'$(TargetFramework)' == 'net9.0'"/><PackageReference Include="C" Version="1.0.0"/>` + tail},
		"shared property": {"App.csproj": pendingHead +
			`<PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="$(V)"/><PackageReference Include="D" Version="1.0.0"/>` + tail,
			"Directory.Build.props": `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`},
		// A property that also decides which declarations there are.
		"property in a condition": {"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><V>1.0.0</V></PropertyGroup><ItemGroup>` +
			`<PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0" Condition="'$(V)' == '1.0.0'"/>` + tail},
		"central and override": {"App.csproj": pendingHead +
			`<PackageReference Include="A"/><PackageReference Include="B" VersionOverride="1.0.0"/><PackageReference Include="C"/><PackageReference Include="D" VersionOverride="1.0.0"/>` + tail,
			"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup>` +
				`<PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="B" Version="1.0.0"/><PackageVersion Include="C" Version="1.0.0"/><PackageVersion Include="D" Version="1.0.0"/></ItemGroup></Project>`},
	} {
		// Longer, shorter and as long.
		for _, versions := range [][]string{{"10.20.30-preview.1", "2.0.0"}, {"2.0", "3.0.0", "11.0.0"}} {
			t.Run(name+" to "+strings.Join(versions, ", "), func(t *testing.T) {
				a, project := readingsProject(t, files)
				steps := 0
				planMoves(t, a, project, versions, func(pending []edit.Change) {
					steps++
					got, err := a.planReading(project, pending, true)
					if err != nil {
						t.Fatal(err)
					}
					want, err := parseReading(project, func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) })
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got.Versions, want.Versions) {
						t.Errorf("step %d:\n%+v\nevaluated:\n%+v", steps, got.Versions, want.Versions)
					}
				})
				if steps < 2 {
					t.Errorf("%d steps planned", steps)
				}
			})
		}
	}
}

// Planning many moves of a project evaluates it once, and once more for each
// property a move writes, which conditions can read.
func TestPlanningAProjectEvaluatesItOnce(t *testing.T) {
	var plain, shared strings.Builder
	for i := range 40 {
		fmt.Fprintf(&plain, `<PackageReference Include="P%d" Version="1.0.0"/>`, i)
		version := "1.0.0"
		if i%4 == 0 {
			version = "$(V)"
		}
		fmt.Fprintf(&shared, `<PackageReference Include="P%d" Version="%s"/>`, i, version)
	}
	props := `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`
	for name, tc := range map[string]struct {
		references string
		want       int
	}{"literal": {plain.String(), 1}, "one shared property": {shared.String(), 2}} {
		t.Run(name, func(t *testing.T) {
			a, project := readingsProject(t, map[string]string{"App.csproj": pendingHead + tc.references + "</ItemGroup></Project>", "Directory.Build.props": props})
			planMoves(t, a, project, []string{"2.0.0"}, func([]edit.Change) {})
			if a.evaluated != tc.want {
				t.Errorf("evaluated %d times for %d moves, want %d", a.evaluated, len(project.Dependencies), tc.want)
			}
		})
	}
}

// A file that changes, appears or goes away between two steps is seen,
// whatever its path was read as before.
func TestPlanReadingSeesFilesChange(t *testing.T) {
	app := pendingHead + `<PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="$(V)"/></ItemGroup></Project>`
	a, project := readingsProject(t, map[string]string{"App.csproj": app, "Directory.Build.props": `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`})
	dir := filepath.Dir(project.Manifest)
	step, err := a.UpdateVersion(context.Background(), nil, project, 0, "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, text string }{
		{"Directory.Build.props", `<Project><PropertyGroup><V>3.0.0</V></PropertyGroup></Project>`},
		{"Directory.Packages.props", `<Project><PropertyGroup><V>4.0.0</V></PropertyGroup></Project>`}, // absent until now
		{"Directory.Build.props", ""}, // removed
		{"App.csproj", strings.Replace(app, `"1.0.0"`, `"5.0.0"`, 1)},
	} {
		path := filepath.Join(dir, change.name)
		if change.text == "" {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, []byte(change.text), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, onPending := range []bool{false, true} {
			got, err := a.planReading(project, step.Changes, onPending)
			if err != nil {
				t.Fatal(err)
			}
			read := os.ReadFile
			if onPending {
				read = func(path string) ([]byte, error) { return edit.ReadAfter(step.Changes, path) }
			}
			want, err := parseReading(project, read)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Versions, want.Versions) {
				t.Errorf("after %s changed, pending %v:\n%+v\nevaluated:\n%+v", change.name, onPending, got.Versions, want.Versions)
			}
		}
	}
}

// A file checked before is still refused when it is not a project file, and
// so is one an edit of it leaves.
func TestCheckedFilesAreStillRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "App.csproj")
	const good, bad = `<Project><V>1.0.0</V></Project>`, `<Project><V>1.0.0</V></Project>text`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	edits := []projectedit.ValueEdit{{Start: 9, TagEnd: 12, InnerEnd: 17, Old: "1.0.0", New: "2.0.0"}}
	var checked projectedit.Checked
	for range 2 {
		if _, err := projectedit.SetValues(path, []byte(good), []byte(good), edits, &checked); err != nil {
			t.Error(err)
		}
		_, want := projectedit.SetValues(path, []byte(good), []byte(bad), edits, nil)
		if _, err := projectedit.SetValues(path, []byte(good), []byte(bad), edits, &checked); err == nil || want == nil || err.Error() != want.Error() {
			t.Errorf("refused with %v, unchecked with %v", err, want)
		}
	}
}

// The projects that take a version from one owner are the ones comparing
// every project finds.
func TestTakersAreTheAffectedProjects(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("Directory.Packages.props", `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	var files []string
	for i := range 6 {
		files = append(files, write(fmt.Sprintf("P%d/P%d.csproj", i, i), pendingHead+[]string{`<PackageReference Include="A"/>`, `<PackageReference Include="a" VersionOverride="1.0.0"/>`, `<PackageReference Include="B"/>`}[i%3]+`</ItemGroup></Project>`))
	}
	a := New(Options{})
	if _, warnings := a.Load(dir, files); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	for _, id := range []string{"A", "a", "B", "Missing"} {
		for _, p := range a.workspace {
			got, want := a.takers(a.graph, a.workspace, id)[PackageOwner(p, id)], AffectedProjects(a.workspace, []*msbuild.ParsedProject{p}, id)
			if !slices.Equal(got, want) {
				t.Errorf("%s in %s: %d projects, comparing finds %d", id, p.FileName, len(got), len(want))
			}
		}
	}
}
