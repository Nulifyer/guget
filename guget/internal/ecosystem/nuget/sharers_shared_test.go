package nuget

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// sharersAlone are the sharers of a project's own declaration worked out from
// that project alone: itself, then the others that take the version from the
// same place.
func sharersAlone(workspace []*msbuild.ParsedProject, p *msbuild.ParsedProject, dep ecosystem.Dependency) []*msbuild.ParsedProject {
	out := []*msbuild.ParsedProject{p}
	for _, other := range AffectedProjects(workspace, []*msbuild.ParsedProject{p}, dep.Name) {
		if other != p {
			out = append(out, other)
		}
	}
	return readersOf(out, dep.Name, siteKeys(p, groupSites(p, dep.Name, declarationFrameworks(p, dep))))
}

// The sharers of an entry are worked out once for all the projects that use
// it, not once for each, and every project gets the ones it would find alone.
func TestSharersOfAnEntryAreWorkedOutOnce(t *testing.T) {
	const cpm = `<PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><V>1.0.0</V></PropertyGroup>`
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("Directory.Packages.props", `<Project>`+cpm+`<ItemGroup><PackageVersion Include="Plain" Version="1.0.0"/><PackageVersion Include="Prop" Version="$(V)"/><PackageVersion Include="Other" Version="$(V)"/>`+
		`<PackageVersion Include="Split" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'"/><PackageVersion Include="Split" Version="2.0.0" Condition="'$(TargetFramework)' != 'net8.0'"/></ItemGroup></Project>`)
	write("sub/Directory.Packages.props", `<Project>`+cpm+`<ItemGroup><PackageVersion Include="Plain" Version="1.0.0"/></ItemGroup></Project>`)
	var files []string
	for i := range 40 {
		frameworks, folder := []string{"net8.0", "net9.0", "net8.0;net9.0"}[i%3], ""
		references := `<PackageReference Include="Plain"/><PackageReference Include="Prop"/><PackageReference Include="Other"/><PackageReference Include="Split"/>`
		switch {
		case i%8 == 7:
			folder, references = "sub/", `<PackageReference Include="Plain"/>`
		case i%5 == 4:
			references = `<PackageReference Include="Plain" VersionOverride="1.0.0"/><PackageReference Include="Split"/>`
		}
		files = append(files, write(fmt.Sprintf("%sP%d/P%d.csproj", folder, i, i), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>`+frameworks+`</TargetFrameworks></PropertyGroup><ItemGroup>`+references+`</ItemGroup></Project>`))
	}
	a := New(Options{})
	projects, warnings := a.Load(dir, files)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	text := func(of []*msbuild.ParsedProject) string {
		var out []string
		for _, p := range of {
			out = append(out, restoreKey(p))
		}
		return strings.ReplaceAll(strings.Join(out, ", "), dir, "")
	}
	asked := 0
	// The projects in both orders: whoever asks first decides nothing.
	for range 2 {
		a.sharersMemo = sharerMemo{}
		for _, project := range projects {
			for _, dep := range project.Dependencies {
				p := a.parsed[project.Manifest]
				got := a.sharers(a.graph, a.workspace, p, project, dep)
				if project.Imported || sameFile(dep.VersionOwner, project.Manifest) {
					continue
				}
				asked++
				if want := sharersAlone(a.workspace, p, dep); text(got) != text(want) {
					t.Errorf("%s %s %s: %s\nalone %s", project.Name, dep.Name, dep.Condition, text(got), text(want))
				}
			}
		}
		slices.Reverse(projects)
	}
	// Plain in two files, Prop, Other, and Split's two entries, asked for by
	// projects that read one of them or both.
	if n := len(a.sharersMemo.entries); n != 6 || asked < 200 {
		t.Errorf("worked out %d sets of sharers for %d declarations, want 6", n, asked)
	}
}
