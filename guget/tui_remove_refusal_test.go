package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// d on a row of a shared props file that holds no reference says why it
// cannot remove it, and writes nothing; a reference the file does hold is
// removed.
func TestRemoveOnSharedPropsRowExplainsWhatItCannotRemove(t *testing.T) {
	const props = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><GlobalPackageReference Include="G" Version="1.0.0"/><PackageVersion Include="Polly" Version="8.4.0"/></ItemGroup></Project>`
	m, messages, root := newActionTestAppFiles(t, map[string]string{
		"Directory.Packages.props": props,
		"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Polly"/></ItemGroup></Project>`,
	}, actionTestPackages())
	central := filepath.Join(root, "Directory.Packages.props")
	remove := func(name string) {
		t.Helper()
		m.selectPackageByName(name)
		m.packages.HandleKey(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
		if !m.confirmRemove.active {
			t.Fatalf("%s: remove confirmation did not open: %q", name, m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	}
	selectProjectFile(t, m, central)
	remove("Polly")
	if !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "Not removed") || !strings.Contains(m.ctx.StatusLine, "Directory.Packages.props only sets Polly's version; remove its reference from a project") {
		t.Fatalf("version-only row: status=%q", m.ctx.StatusLine)
	}
	if readFile(t, central) != props {
		t.Fatal("a refused remove wrote the central file")
	}

	// The project's own reference is removed.
	selectProjectFile(t, m, filepath.Join(root, "App", "App.csproj"))
	remove("Polly")
	if m.ctx.StatusIsErr || strings.Contains(readFile(t, filepath.Join(root, "App", "App.csproj")), `Include="Polly"`) {
		t.Fatalf("project reference was not removed: %q", m.ctx.StatusLine)
	}
	finishActionReload(t, m, messages)
}

func TestRemoveOnSharedPropsRowWithAReferenceStillConfirms(t *testing.T) {
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"Directory.Build.props": `<Project><ItemGroup><PackageReference Include="S" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj":        `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
	}, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "Directory.Build.props"))
	m.selectPackageByName("S")
	m.packages.HandleKey(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
	if !m.confirmRemove.active {
		t.Fatalf("a reference the props file holds was refused: %q", m.ctx.StatusLine)
	}
}
