package nuget

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// An imported file lists the version its projects' frameworks read, not an
// earlier entry for a framework none of them targets.
func TestImportedFileListsTheEntryItsProjectsRead(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"Shared.props": `<Project>
  <ItemGroup Condition="'$(TargetFramework)' == 'net6.0'"><PackageReference Include="Db" Version="1.0.0" /></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Db" Version="2.0.0" /></ItemGroup>
</Project>`,
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><Import Project="Shared.props" /></Project>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projects, warnings := New(Options{}).Load(dir, []string{filepath.Join(dir, "App.csproj")})
	if len(warnings) > 0 || len(projects) != 2 {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	if deps := projects[1].Dependencies; len(deps) != 1 || deps[0].Spec != "2.0.0" || deps[0].Condition != "" {
		t.Errorf("Shared.props: %+v, want Db 2.0.0 alone", deps)
	}
}

// An imported file lists each entry its projects' frameworks read once,
// however its conditions are written.
func TestImportedFileListsEachEntryOnce(t *testing.T) {
	const net6, net8, net9 = `Condition="'$(TargetFramework)' == 'net6.0'"`, `Condition="'$(TargetFramework)' == 'net8.0'"`, `Condition="'$(TargetFramework)' == 'net9.0'"`
	for _, tc := range []struct {
		name, items string
		want        []string
	}{
		{"conditions on items", `<ItemGroup><PackageReference Include="Db" Version="1.0.0" ` + net8 + ` /><PackageReference Include="Db" Version="2.0.0" ` + net9 + ` /></ItemGroup>`,
			[]string{"PackageVersion 1.0.0 TargetFramework net8.0", "PackageVersion 2.0.0 TargetFramework net9.0"}},
		{"conditions on groups", `<ItemGroup ` + net8 + `><PackageReference Include="Db" Version="1.0.0" /></ItemGroup><ItemGroup ` + net9 + `><PackageReference Include="Db" Version="2.0.0" /></ItemGroup>`,
			[]string{"PackageVersion 1.0.0 TargetFramework net8.0", "PackageVersion 2.0.0 TargetFramework net9.0"}},
		{"one version", `<ItemGroup><PackageReference Include="Db" Version="1.0.0" ` + net8 + ` /><PackageReference Include="Db" Version="1.0.0" ` + net9 + ` /></ItemGroup>`,
			[]string{"PackageVersion 1.0.0 TargetFramework net8.0", "PackageVersion 1.0.0 TargetFramework net9.0"}},
		{"an entry no project reads", `<ItemGroup><PackageReference Include="Db" Version="1.0.0" ` + net6 + ` /><PackageReference Include="Db" Version="2.0.0" ` + net8 + ` /></ItemGroup>`,
			[]string{"PackageVersion 2.0.0 "}},
		{"a global reference for one framework", `<ItemGroup><GlobalPackageReference Include="Db" Version="1.0.0" ` + net8 + ` /><PackageReference Include="Db" Version="2.0.0" ` + net9 + ` /></ItemGroup>`,
			[]string{"GlobalPackageReference 1.0.0 TargetFramework net8.0", "PackageVersion 2.0.0 TargetFramework net9.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, dep := range loadShared(t, tc.items)[1].Dependencies {
				got = append(got, dep.Kind+" "+dep.Spec+" "+dep.Condition)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Shared.props:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// loadShared loads App.csproj, for net8.0 and net9.0, and the Shared.props
// with items that it imports, in that order.
func loadShared(t *testing.T, items string) []ecosystem.Project {
	t.Helper()
	return loadSharedFor(t, items, "net8.0;net9.0")
}

// loadSharedFor is loadShared with a project for each of targets, the first
// App.csproj and the others App1.csproj and on.
func loadSharedFor(t *testing.T, items string, targets ...string) []ecosystem.Project {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("Shared.props", `<Project>`+items+`</Project>`)
	var files []string
	for i, frameworks := range targets {
		name := "App.csproj"
		if i > 0 {
			name = "App" + strconv.Itoa(i) + ".csproj"
		}
		files = append(files, write(name, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>`+frameworks+`</TargetFrameworks></PropertyGroup><Import Project="Shared.props" /></Project>`))
	}
	projects, warnings := New(Options{}).Load(dir, files)
	if len(warnings) > 0 || len(projects) != len(targets)+1 {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	return projects
}

// An entry only some frameworks read is named for its package, numbered in
// file order, in the projects' rows and in the file's own.
func TestFrameworkEntriesAreNamedForTheirPackage(t *testing.T) {
	const items = `<ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="2.0.0" /><PackageReference Include="B" Version="2.0.0" /></ItemGroup>` +
		`<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0" /><PackageReference Include="B" Version="1.0.0" /></ItemGroup>`
	want := []string{"A 1.0.0 A #2", "A 2.0.0 A #1", "B 1.0.0 B #2", "B 2.0.0 B #1"}
	for _, project := range loadShared(t, items) {
		var got []string
		for _, dep := range project.Dependencies {
			got = append(got, dep.Name+" "+dep.Spec+" "+dep.VersionRef)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", project.Name, got, want)
		}
	}
}

// A version one framework reads from a property is the property's, numbered
// when the property has a definition for each framework, so other packages
// that read the same definition move with it.
func TestFrameworkEntriesNameTheirProperty(t *testing.T) {
	const net8, net9 = ` Condition="'$(TargetFramework)' == 'net8.0'"`, ` Condition="'$(TargetFramework)' == 'net9.0'"`
	for _, tc := range []struct {
		name, items string
		want        []string
	}{
		{"a property for each framework",
			`<PropertyGroup><V8>1.0.0</V8><V9>2.0.0</V9></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V8)"` + net8 + ` /><PackageReference Include="A" Version="$(V9)"` + net9 + ` /><PackageReference Include="B" Version="$(V8)" /></ItemGroup>`,
			[]string{"A 1.0.0 property V8", "A 2.0.0 property V9", "B 1.0.0 property V8"}},
		{"a property defined for each framework",
			`<PropertyGroup><V` + net8 + `>1.0.0</V><V` + net9 + `>2.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)" /><PackageReference Include="B" Version="$(V)" /></ItemGroup>`,
			[]string{"A 1.0.0 property V #1", "A 2.0.0 property V #2", "B 1.0.0 property V #1", "B 2.0.0 property V #2"}},
		{"a property for one framework",
			`<PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"` + net8 + ` /><PackageReference Include="A" Version="2.0.0"` + net9 + ` /></ItemGroup>`,
			[]string{"A 1.0.0 property V", "A 2.0.0 import A"}},
		{"a property named for a package",
			`<PropertyGroup><A>1.0.0</A></PropertyGroup><ItemGroup><PackageReference Include="A" Version="2.0.0" /><PackageReference Include="B" Version="$(A)"` + net8 + ` /><PackageReference Include="B" Version="2.0.0"` + net9 + ` /></ItemGroup>`,
			[]string{"A 2.0.0 import A", "B 1.0.0 property A", "B 2.0.0 import B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := entryNames(loadShared(t, tc.items)[0]); !slices.Equal(got, tc.want) {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}

// An imported file's own rows name the property and the file defining it as
// the projects' rows do.
func TestImportedFileNamesTheProperty(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"Versions.props": `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`,
		"Shared.props":   `<Project><Import Project="Versions.props" /><ItemGroup><PackageReference Include="A" Version="$(V)" /><PackageReference Include="B" Version="2.0.0" /></ItemGroup></Project>`,
		"App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><Import Project="Shared.props" /></Project>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projects, warnings := New(Options{}).Load(dir, []string{filepath.Join(dir, "App.csproj")})
	if len(warnings) > 0 || len(projects) != 2 {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	if got, want := entryNames(projects[1]), []string{"A 1.0.0 property V", "B 2.0.0  "}; !slices.Equal(got, want) {
		t.Errorf("Shared.props: %q, want %q", got, want)
	}
	for _, project := range projects {
		if got, want := project.Dependencies[0].VersionOwner, filepath.Join(dir, "Versions.props"); got != want {
			t.Errorf("%s: A's version owner is %s, want %s", project.Name, got, want)
		}
	}
}

// A project with one target framework names the definition it reads as a
// project with several does. Two projects reading different definitions of
// one property share none.
func TestSingleFrameworkProjectsNameTheDefinitionTheyRead(t *testing.T) {
	const items = `<PropertyGroup><V Condition="'$(TargetFramework)' == 'net8.0'">1.0.0</V><V Condition="'$(TargetFramework)' == 'net9.0'">2.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)" /></ItemGroup>`
	projects := loadSharedFor(t, items, "net8.0;net9.0", "net8.0", "net9.0")
	for i, want := range [][]string{{"A 1.0.0 property V #1", "A 2.0.0 property V #2"}, {"A 1.0.0 property V #1"}, {"A 2.0.0 property V #2"}} {
		if got := entryNames(projects[i]); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", projects[i].Name, got, want)
		}
	}
}

// entryNames are "A 1.0.0 property V #1" for each of project's
// declarations.
func entryNames(project ecosystem.Project) []string {
	var out []string
	for _, dep := range project.Dependencies {
		out = append(out, strings.Join([]string{dep.Name, dep.Spec, string(dep.Via), dep.VersionRef}, " "))
	}
	return out
}
