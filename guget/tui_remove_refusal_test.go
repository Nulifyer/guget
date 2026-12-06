package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// d on a row of a shared props file that holds no reference says why it
// cannot remove it before asking, and writes nothing; a reference the file
// does hold is removed.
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
	m.selectPackageByName("Polly")
	m.packages.HandleKey(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
	if m.confirmRemove.active {
		t.Fatal("the version-only row asked to confirm a removal it refuses")
	}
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

// From All Projects, d removes a package from every project without
// reporting as refused the declarations the same removal takes care of:
// the projects' references inherited from the Directory.Build.props whose
// declaration is removed, and the Directory.Packages.props row that only
// sets the version of the references removed (it stays, as dotnet remove
// package leaves it).
func TestRemoveFromAllProjectsSkipsWhatTheSharedFileCovers(t *testing.T) {
	for name, test := range map[string]struct {
		files map[string]string
		want  string
		check func(t *testing.T, root string)
	}{
		"Directory.Build.props reference": {
			files: map[string]string{
				"Directory.Build.props": `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
				"App/App.csproj":        `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`,
				"Lib/Lib.csproj":        `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
			},
			want: "✓ Removed A (1 file)",
			check: func(t *testing.T, root string) {
				if strings.Contains(readFile(t, filepath.Join(root, "Directory.Build.props")), `"A"`) {
					t.Error("Directory.Build.props still references A")
				}
			},
		},
		"Directory.Packages.props version": {
			files: map[string]string{
				"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`,
				"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/><PackageReference Include="B"/></ItemGroup></Project>`,
				"Lib/Lib.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
			},
			want: "✓ Removed A (2 files)",
			check: func(t *testing.T, root string) {
				for _, project := range []string{"App/App.csproj", "Lib/Lib.csproj"} {
					if strings.Contains(readFile(t, filepath.Join(root, project)), `"A"`) {
						t.Errorf("%s still references A", project)
					}
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, test.files, actionTestPackages())
			m.projects.cursor = 0 // All Projects
			m.rebuildPackageRows()
			m.selectPackageByName("A")
			m.packages.HandleKey(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
			if !m.confirmRemove.active {
				t.Fatalf("remove confirmation did not open: %q", m.ctx.StatusLine)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
			if !strings.HasPrefix(m.ctx.StatusLine, test.want) || strings.Contains(m.ctx.StatusLine, "not removed") {
				t.Fatalf("status = %q, want %q without refusals", m.ctx.StatusLine, test.want)
			}
			finishActionReload(t, m, messages)
			test.check(t, root)
		})
	}
}
