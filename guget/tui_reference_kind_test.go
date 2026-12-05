package main

import (
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestDetailNamesGlobalAndPrivateAssetReferences(t *testing.T) {
	m, _, _ := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0" PrivateAssets="all"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	m.selectPackageByName("A")
	if detail := text.Strip(m.renderEcoDetail(selectedRow(m))); !strings.Contains(detail, "Private assets\nall") {
		t.Fatalf("PrivateAssets is not shown:\n%s", detail)
	}
	m.selectPackageByName("B")
	if detail := text.Strip(m.renderEcoDetail(selectedRow(m))); strings.Contains(detail, "Private assets") || strings.Contains(detail, "Global reference") {
		t.Fatalf("plain reference gained a reference note:\n%s", detail)
	}

	// A GlobalPackageReference comes from a shared file and applies to every
	// project importing it.
	m, _, _ = newActionTestAppFiles(t, map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><GlobalPackageReference Include="A" Version="1.0.0" PrivateAssets="All"/><PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="B"/></ItemGroup></Project>`,
	}, actionTestPackages())
	for _, cursor := range []int{0, 1} {
		m.projects.cursor = cursor
		m.rebuildPackageRows()
		m.selectPackageByName("A")
		detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(selectedRow(m)))), " ")
		if !strings.Contains(detail, "Global reference Every project importing Directory.Packages.props gets it, with PrivateAssets=All.") || strings.Contains(detail, "Private assets") {
			t.Fatalf("project %d: global reference is not explained: %s", cursor, detail)
		}
		if versions := text.Strip(m.renderEcoDeclarations(selectedRow(m).eco)); !strings.Contains(versions, "1.0.0 global") {
			t.Fatalf("project %d: declarations hide the global reference: %s", cursor, versions)
		}
	}
}
