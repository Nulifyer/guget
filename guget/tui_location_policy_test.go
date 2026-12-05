package main

import (
	"path/filepath"
	"strings"
	"testing"
)

const centralPackagesProps = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`

// Under central package management a new package's version goes to
// Directory.Packages.props; no other place is offered.
func TestCentralAddOffersOnlyValidLocation(t *testing.T) {
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"Directory.Packages.props": centralPackagesProps,
		"Directory.Build.props":    `<Project/>`,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
	}, actionTestPackages())
	p := ecoProjectFile(t, m, filepath.Join(root, "App.csproj"))
	pm, err := packageManagerOf(p.adapter)
	if err != nil {
		t.Fatal(err)
	}
	places := pm.AddPlaces(p.project)
	if len(places) != 1 || !samePath(places[0].File, filepath.Join(root, "Directory.Packages.props")) {
		t.Fatalf("central add places: %+v", places)
	}
}

// Adding from the central file's own entry is refused: a project must
// take the reference.
func TestCentralVersionsViewAsksForReferenceProject(t *testing.T) {
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"Directory.Packages.props": centralPackagesProps,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
	}, actionTestPackages())
	central := filepath.Join(root, "Directory.Packages.props")
	selectProjectFile(t, m, central)
	before := readFile(t, central)
	executeActionCmd(t, m, m.chooseEcoKind("C", "2.0.0", m.selectedEco(), []*ecoProject{m.selectedEco()}))
	if m.ctx.Saving || !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "Not added") {
		t.Fatalf("central view did not refuse the add: %q", m.ctx.StatusLine)
	}
	if readFile(t, central) != before {
		t.Fatal("central view wrote a project reference")
	}
}
