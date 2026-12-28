package main

import (
	"path/filepath"
	"strings"
	"testing"
)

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
