package nuget

import (
	"os"
	"path/filepath"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// TestLoadUsesTheCallersSourceConfiguration checks that Load takes the
// source configuration UseParsed hands it for the same projects, so the
// TUI's first load reads NuGet.Config once, and resolves it from disk when
// it loads a different set of projects.
func TestLoadUsesTheCallersSourceConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", t.TempDir())

	root := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("NuGet.Config", `<configuration><packageSources><clear /><add key="disk" value="https://disk.invalid/v3/index.json" /></packageSources></configuration>`)
	project := `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`
	app := write("App/App.csproj", project)
	lib := write("Lib/Lib.csproj", project)
	parse := msbuild.NewProjectParser()
	var parsed []*msbuild.ParsedProject
	for _, path := range []string{app, lib} {
		p, err := parse(path)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, p)
	}
	handed := &nugetconfig.Workspace{Sources: []nugetconfig.Source{{Name: "handed", URL: "https://handed.invalid/v3/index.json"}}}
	sourceNames := func(a *Adapter) []string {
		var names []string
		for _, s := range a.sources.Sources {
			names = append(names, s.Name)
		}
		return names
	}

	a := New(Options{})
	a.UseParsed(handed, parsed...)
	if _, warnings := a.Load(root, []string{app, lib}); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got := sourceNames(a); len(got) != 1 || got[0] != "handed" {
		t.Errorf("same projects: sources = %v, want the handed configuration", got)
	}

	a.UseParsed(handed, parsed...)
	if _, warnings := a.Load(root, []string{app}); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got := sourceNames(a); len(got) != 1 || got[0] != "disk" {
		t.Errorf("fewer projects: sources = %v, want NuGet.Config's", got)
	}

	a.UseParsed(handed, parsed...)
	if _, warnings := a.Load(root, []string{lib, app}); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got := sourceNames(a); len(got) != 1 || got[0] != "disk" {
		t.Errorf("other order: sources = %v, want NuGet.Config's", got)
	}
}
