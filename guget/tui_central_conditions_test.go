package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Projects that read different PackageVersion entries of one package, each
// under its own condition, have an entry each: U writes them all, and u only
// the selected project's.
func TestUpdateWritesEachConditionalCentralEntry(t *testing.T) {
	const frameworks = `<TargetFramework>%s</TargetFramework>`
	for _, shape := range []struct{ name, one, two, first, second, newest string }{
		{"framework", fmt.Sprintf(frameworks, "net8.0"), fmt.Sprintf(frameworks, "net9.0"),
			`'$(TargetFramework)' == 'net8.0'`, `'$(TargetFramework)' == 'net9.0'`, "3.0.0"},
		{"property", fmt.Sprintf(frameworks, "net8.0") + `<Legacy>true</Legacy>`, fmt.Sprintf(frameworks, "net8.0"),
			`'$(Legacy)' == 'true'`, `'$(Legacy)' != 'true'`, "2.0.0"},
	} {
		for _, key := range []rune{'u', 'U'} {
			t.Run(shape.name+"/"+string(key), func(t *testing.T) {
				project := func(properties string) string {
					return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup>` + properties + `</PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`
				}
				central := func(first, second string) string {
					return `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup>
  <PackageVersion Include="A" Version="` + first + `" Condition="` + shape.first + `"/>
  <PackageVersion Include="A" Version="` + second + `" Condition="` + shape.second + `"/>
</ItemGroup></Project>`
				}
				m, messages, root := newActionTestAppFiles(t, map[string]string{
					"One.csproj": project(shape.one), "Two.csproj": project(shape.two), "Directory.Packages.props": central("1.0.0", "1.0.0"),
				}, actionTestPackages())
				selectProjectFile(t, m, filepath.Join(root, "One.csproj"))
				m.selectPackageByName("A")
				updateWithoutSDK(t, m, messages, key)
				want := central("2.0.0", "1.0.0")
				if key == 'U' {
					want = central("2.0.0", shape.newest)
				}
				if got := readFile(t, filepath.Join(root, "Directory.Packages.props")); got != want {
					t.Errorf("status %q; Directory.Packages.props:\n%s", m.ctx.StatusLine, strings.TrimSpace(got))
				}
			})
		}
	}
}
