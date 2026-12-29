package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// A and B under one framework condition in one file are entries of their
// own: u on A moves and marks A alone, for every project reading its entry,
// and the detail counts no use of B. Only a property both take their version
// from moves B too, and u asks first.
func TestUpdateMarksWhatSharesAFrameworksEntry(t *testing.T) {
	const items = `
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.1.0"/><PackageReference Include="B" Version="1.1.0"/></ItemGroup>
`
	const (
		both = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>`
		net8 = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>`
		end  = `<Import Project="Shared.props"/></Project>`
	)
	// Each framework's version of both packages is one property definition.
	property := func(name8, name9 string) string {
		return `<Project><PropertyGroup><` + name8 + ` Condition="'$(TargetFramework)' == 'net8.0'">1.0.0</` + name8 + `><` + name9 + ` Condition="'$(TargetFramework)' == 'net9.0'">1.1.0</` + name9 + `></PropertyGroup>` +
			strings.NewReplacer("1.0.0", "$("+name8+")", "1.1.0", "$("+name9+")").Replace(items) + `</Project>`
	}
	shared := map[string]string{"Shared.props": "<Project>" + items + "</Project>", "One.csproj": both + end, "Two.csproj": net8 + end}
	for _, tc := range []struct {
		name, from, file string
		files            map[string]string
		uses             string
		marked           []string
	}{
		{"from a project", "One.csproj", "Shared.props", shared, "2 projects", []string{"One.csproj A", "Two.csproj A"}},
		{"from the imported file", "Shared.props", "Shared.props", shared, "", []string{"One.csproj A", "Two.csproj A", "Shared.props A"}},
		{"in a project file", "One.csproj", "One.csproj", map[string]string{"One.csproj": both + items + "</Project>"}, "", []string{"One.csproj A"}},
		{"one property for each framework", "One.csproj", "Shared.props", map[string]string{"Shared.props": property("V8", "V9"), "One.csproj": both + end}, "2 uses", []string{"One.csproj A", "One.csproj B"}},
		{"one property defined for each framework", "One.csproj", "Shared.props", map[string]string{"Shared.props": property("V", "V"), "One.csproj": both + end}, "2 uses", []string{"One.csproj A", "One.csproj B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, tc.files, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, tc.from))
			m.selectPackageByName("A")
			m.refreshDetail()
			dep := selectedRow(m).eco.Dep
			if got := m.sharedUses(dep); got != tc.uses {
				t.Errorf("A is shared by %q, want %q:\n%s", got, tc.uses, text.Strip(m.Render().Content))
			}
			var asks []string
			if slices.Contains(tc.marked, "One.csproj B") {
				asks = []string{"B 2.0.0"}
			}
			updateWithoutSDK(t, m, messages, 'u', asks...)
			if got, want := readFile(t, filepath.Join(root, tc.file)), strings.Replace(tc.files[tc.file], "1.0.0", "2.0.0", 1); got != want {
				t.Errorf("%s:\n%s", tc.file, got)
			}
			if named := strings.Contains(m.ctx.StatusLine, "B"); named != (len(asks) > 0) {
				t.Errorf("status %q names B: %v", m.ctx.StatusLine, named)
			}
			var marked []string
			for _, p := range m.eco.projects {
				for _, i := range m.eco.edited.indexes(p) {
					if name := fmt.Sprintf("%s %s", p.project.Name, p.project.Dependencies[i].Name); !slices.Contains(marked, name) {
						marked = append(marked, name)
					}
				}
			}
			if !slices.Equal(marked, tc.marked) {
				t.Errorf("edited %q, want %q", marked, tc.marked)
			}
		})
	}
}
