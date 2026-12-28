package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The definitions an imported file has of one package for different target
// frameworks can each be updated from the file's own rows, as from a project
// that reads them, and U writes them all.
func TestUpdateFromAnImportedFileWritesFrameworkDefinitions(t *testing.T) {
	const shared = `<Project>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	const project = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><Import Project="Shared.props"/></Project>`
	for _, tc := range []struct {
		from string
		key  rune
		asks []string
		want *strings.Replacer
	}{
		{"One.csproj", 'u', []string{"A 2.0.0 Two.csproj"}, strings.NewReplacer("1.0.0", "2.0.0")},
		{"Shared.props", 'u', []string{"A 2.0.0 One.csproj", "A 2.0.0 Two.csproj"}, strings.NewReplacer("1.0.0", "2.0.0")},
		{"One.csproj", 'U', nil, strings.NewReplacer("1.0.0", "2.0.0", "1.1.0", "3.0.0")},
		{"Shared.props", 'U', nil, strings.NewReplacer("1.0.0", "2.0.0", "1.1.0", "3.0.0")},
	} {
		t.Run(tc.from+"/"+string(tc.key), func(t *testing.T) {
			files := map[string]string{"Shared.props": shared, "One.csproj": project, "Two.csproj": project}
			m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
			selectProjectFile(t, m, filepath.Join(root, tc.from))
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, tc.key, tc.asks...)
			if got := readFile(t, filepath.Join(root, "Shared.props")); got != tc.want.Replace(shared) {
				t.Errorf("status %q; Shared.props:\n%s", m.ctx.StatusLine, got)
			}
		})
	}
}
