package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A version definition only one target framework reads is updated to the
// newest version that framework can use, from every project and from the
// file, whatever the other frameworks of the projects sharing it can use.
func TestUpdateGivesEachFrameworkDefinitionItsOwnNewest(t *testing.T) {
	const imported = `<Project>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	const central = `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageVersion Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageVersion Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	const only = `<Project>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	project := func(frameworks, items string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup>` + frameworks + `</PropertyGroup>` + items + `</Project>`
	}
	const (
		both     = `<TargetFrameworks>net8.0;net9.0</TargetFrameworks>`
		net8     = `<TargetFramework>net8.0</TargetFramework>`
		net9     = `<TargetFramework>net9.0</TargetFramework>`
		imports  = `<Import Project="Shared.props"/>`
		versionA = `<ItemGroup><PackageReference Include="A"/></ItemGroup>`
	)
	for _, tc := range []struct{ name, shared, file, one, two string }{
		{"imported", "Shared.props", imported, project(both, imports), project(both, imports)},
		{"imported, a project with one framework", "Shared.props", imported, project(both, imports), project(net8, imports)},
		{"imported, one definition", "Shared.props", only, project(both, imports), project(both, imports)},
		{"central", "Directory.Packages.props", central, project(both, versionA), project(both, versionA)},
		{"central, a project with one framework", "Directory.Packages.props", central, project(both, versionA), project(net8, versionA)},
		{"central, one framework each", "Directory.Packages.props", central, project(net8, versionA), project(net9, versionA)},
	} {
		for _, from := range []string{"One.csproj", tc.shared} {
			t.Run(tc.name+"/"+from, bubble(func(t *testing.T) {
				m, messages, root := newActionTestAppFiles(t, map[string]string{tc.shared: tc.file, "One.csproj": tc.one, "Two.csproj": tc.two}, actionTestPackages())
				selectProjectFile(t, m, filepath.Join(root, from))
				m.selectPackageByName("A")
				updateWithoutSDK(t, m, messages, 'U')
				want := strings.NewReplacer("1.0.0", "2.0.0", "1.1.0", "3.0.0").Replace(tc.file)
				if got := readFile(t, filepath.Join(root, tc.shared)); got != want {
					t.Errorf("status %q; %s:\n%s", m.ctx.StatusLine, tc.shared, got)
				}
			}))
		}
	}
}

// A multi-target project whose central versions are all under TargetFramework
// conditions restores, so its row can be updated.
func TestCentralVersionsUnderFrameworkConditionsAreEditable(t *testing.T) {
	const central = `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageVersion Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageVersion Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	const app = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`
	m, messages, root := newActionTestAppFiles(t, map[string]string{"Directory.Packages.props": central, "App.csproj": app}, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	m.selectPackageByName("A")
	if row := selectedRow(m); row.eco.readOnly() {
		t.Fatalf("read-only: %s", row.eco.Dep.Edit.Reason)
	}
	updateWithoutSDK(t, m, messages, 'u')
	want := strings.Replace(central, "1.0.0", "2.0.0", 1)
	if got := readFile(t, filepath.Join(root, "Directory.Packages.props")); got != want {
		t.Errorf("status %q; Directory.Packages.props:\n%s", m.ctx.StatusLine, got)
	}
}

// A package referenced under a condition on the only framework TargetFrameworks
// names is listed and can be updated.
func TestSingleTargetFrameworksListsItsConditionalPackage(t *testing.T) {
	const app = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0</TargetFrameworks></PropertyGroup><ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`
	m, messages, path := newActionTestApp(t, app)
	if deps := m.selectedEco().project.Dependencies; len(deps) != 1 || deps[0].Name != "A" {
		t.Fatalf("dependencies %+v, want A", deps)
	}
	m.selectPackageByName("A")
	updateWithoutSDK(t, m, messages, 'u')
	if got, want := readFile(t, path), strings.Replace(app, "1.0.0", "2.0.0", 1); got != want {
		t.Errorf("status %q; App.csproj:\n%s", m.ctx.StatusLine, got)
	}
}
