package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	bothFrameworks = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>`
	net8Framework  = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>`
	importsShared  = `<Import Project="Shared.props"/></Project>`
)

// sharedProperties is a Shared.props whose references to each of packages
// take their version from the property name8 for net8.0 and name9 for net9.0.
func sharedProperties(name8, name9 string, packages ...string) string {
	const net8, net9 = ` Condition="'$(TargetFramework)' == 'net8.0'"`, ` Condition="'$(TargetFramework)' == 'net9.0'"`
	out := `<Project><PropertyGroup><` + name8 + net8 + `>1.0.0</` + name8 + `><` + name9 + net9 + `>1.1.0</` + name9 + `></PropertyGroup><ItemGroup>`
	for _, id := range packages {
		out += `<PackageReference Include="` + id + `" Version="$(` + name8 + `)"` + net8 + `/><PackageReference Include="` + id + `" Version="$(` + name9 + `)"` + net9 + `/>`
	}
	return out + `</ItemGroup></Project>`
}

// u on a version one framework reads from a property asks once, naming the
// other package that takes its version from the property.
func TestUpdateAsksAboutWhatSharesAFrameworksProperty(t *testing.T) {
	const single = `<PropertyGroup><V8>1.0.0</V8></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V8)" Condition="'$(TargetFramework)' == 'net8.0'"/>` +
		`<PackageReference Include="A" Version="1.1.0" Condition="'$(TargetFramework)' == 'net9.0'"/><PackageReference Include="B" Version="$(V8)"/></ItemGroup></Project>`
	for _, tc := range []struct {
		name, file string
		files      map[string]string
	}{
		{"a property for each framework", "Shared.props", map[string]string{"Shared.props": sharedProperties("V8", "V9", "A", "B"), "One.csproj": bothFrameworks + importsShared}},
		{"a property defined for each framework", "Shared.props", map[string]string{"Shared.props": sharedProperties("V", "V", "A", "B"), "One.csproj": bothFrameworks + importsShared}},
		{"a property every framework of the other reads", "Shared.props", map[string]string{"Shared.props": "<Project>" + single, "One.csproj": bothFrameworks + importsShared}},
		{"in the project file", "One.csproj", map[string]string{"One.csproj": bothFrameworks + single}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, tc.files, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, "One.csproj"))
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u', "B 2.0.0")
			if got, want := readFile(t, filepath.Join(root, tc.file)), strings.Replace(tc.files[tc.file], "1.0.0", "2.0.0", 1); got != want {
				t.Errorf("%s:\n%s", tc.file, got)
			}
			if !strings.Contains(m.ctx.StatusLine, "also sets B") {
				t.Errorf("status %q does not name B", m.ctx.StatusLine)
			}
		})
	}
}

// An update of the property one framework reads marks a project that reads it
// for its only framework too.
func TestUpdateMarksASingleFrameworkReaderOfAProperty(t *testing.T) {
	for _, names := range [][2]string{{"V8", "V9"}, {"V", "V"}} {
		t.Run(names[0]+" "+names[1], func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, map[string]string{
				"Shared.props": sharedProperties(names[0], names[1], "A"), "One.csproj": bothFrameworks + importsShared, "Two.csproj": net8Framework + importsShared,
			}, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, "One.csproj"))
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			for _, want := range []string{"One.csproj A", "Two.csproj A"} {
				if got := editedDeclarations(m); !slices.Contains(got, want) {
					t.Errorf("edited %q, want %s in it", got, want)
				}
			}
		})
	}
}

// editedDeclarations are "One.csproj A" for each package with a declaration
// among the pending edits.
func editedDeclarations(m *App) []string {
	var out []string
	for _, p := range m.eco.projects {
		for _, i := range m.eco.edited.indexes(p) {
			if name := fmt.Sprintf("%s %s", p.project.Name, p.project.Dependencies[i].Name); !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// u on an imported file's own row marks the projects that read what it
// wrote.
func TestUpdateOfAnImportedFileMarksItsReaders(t *testing.T) {
	const pinned = "TestUpdateMarksWhatSharesAFrameworksEntry expects the file alone to be marked for a version written on the reference; not decided"
	for _, tc := range []struct{ name, shared, skip string }{
		{"a property for each framework", sharedProperties("V8", "V9", "A"), ""},
		{"a property defined for each framework", sharedProperties("V", "V", "A"), ""},
		{"a property", `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup></Project>`, ""},
		{"a version for each framework", `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'"/><PackageReference Include="A" Version="1.1.0" Condition="'$(TargetFramework)' == 'net9.0'"/></ItemGroup></Project>`, pinned},
		{"a version", `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`, pinned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			m, messages, root := newActionTestAppFiles(t, map[string]string{
				"Shared.props": tc.shared, "One.csproj": bothFrameworks + importsShared, "Two.csproj": net8Framework + importsShared,
			}, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, "Shared.props"))
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			if got, want := editedDeclarations(m), []string{"One.csproj A", "Two.csproj A", "Shared.props A"}; !slices.Equal(got, want) {
				t.Errorf("edited %q, want %q", got, want)
			}
		})
	}
}

// u on an imported file's own row asks about the other packages on its
// property, as u on a project's row does.
func TestUpdateOfAnImportedFileAsksAboutItsProperty(t *testing.T) {
	const one = `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="$(V)"/></ItemGroup></Project>`
	for name, shared := range map[string]string{"a property for each framework": sharedProperties("V8", "V9", "A", "B"), "a property": one} {
		t.Run(name, func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, map[string]string{"Shared.props": shared, "One.csproj": bothFrameworks + importsShared}, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, "Shared.props"))
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u', "B 2.0.0 One.csproj")
			if !strings.Contains(m.ctx.StatusLine, "also sets B") {
				t.Errorf("status %q does not name B", m.ctx.StatusLine)
			}
		})
	}
}
