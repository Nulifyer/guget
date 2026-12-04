package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// newSelectWorkspace is the npm-workspaces scenario (a root and the members
// packages/cli and packages/core) beside two .NET projects, scanned the way
// the TUI scans it.
func newSelectWorkspace(t *testing.T) (string, *workspaceSnapshot) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join("internal", "ecosystem", "testdata", "scenarios", "npm-workspaces")
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mustWriteFile(t, filepath.Join(root, "web", rel), string(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Api", "Worker"} {
		mustWriteFile(t, filepath.Join(root, name, name+".csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="`+name+`.Lib" Version="1.0.0"/></ItemGroup></Project>`)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="./packages"/></packageSources></configuration>`)
	snapshot, err := scanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, snapshot
}

// loadedEcosystems is the ecosystemsLoadedMsg the background load would send
// for snapshot, without registry assessments.
func loadedEcosystems(t *testing.T, m *App, root string, snapshot *workspaceSnapshot) ecosystemsLoadedMsg {
	t.Helper()
	var projectFiles []string
	for _, p := range snapshot.ParsedProjects {
		projectFiles = append(projectFiles, p.FilePath)
	}
	load := loadEcosystemProjects(root, newEcosystemAdapters(), snapshot.EcosystemFiles, projectFiles, false)
	if len(load.warnings) > 0 {
		t.Fatalf("load warnings: %v", load.warnings)
	}
	var loaded []*ecoProject
	for i, adapter := range load.adapters {
		for _, project := range load.projects[i] {
			loaded = append(loaded, &ecoProject{adapter: adapter, project: project})
		}
	}
	offline(loaded)
	return ecosystemsLoadedMsg{generation: m.eco.generation, projects: arrangeEcoProjects(loaded)}
}

func TestSelectFlagSelectsProjectAfterEcosystemLoad(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		project  string // the selected item's name
		has      string // a package row the selection shows
		lacks    string // a package row of another project
	}{
		{"npm workspace member", filepath.Join("web", "packages", "core", "package.json"), "@nw/core", "semver", "commander"},
		{"NuGet project", filepath.Join("Worker", "Worker.csproj"), "Worker.csproj", "Worker.Lib", "Api.Lib"},
		{"directory of a member", filepath.Join("web", "packages", "cli"), "@nw/cli", "commander", "semver"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, snapshot := newSelectWorkspace(t)
			m := NewApp(root, snapshot, nil, BuiltFlags{NoUpdateCheck: true})
			m.ctx.Width, m.ctx.Height = 140, 40
			app := withStartupSelection(m, filepath.Join(root, tc.manifest))
			var _ ui.Component = app

			// Before the ecosystem load nothing is selected.
			if m.projects.cursor != 0 {
				t.Fatalf("cursor = %d before the load", m.projects.cursor)
			}
			app.HandleEvent(loadedEcosystems(t, m, root, snapshot))

			item := m.selectedItem()
			if item.name != tc.project {
				t.Fatalf("selected %q, want %q", item.name, tc.project)
			}
			names := rowNames(m)
			if !slices.Contains(names, tc.has) || slices.Contains(names, tc.lacks) {
				t.Fatalf("rows %v: want %s without %s", names, tc.has, tc.lacks)
			}
			if row := m.packages.rows[m.packages.cursor]; row.rule != nil {
				t.Fatalf("package cursor on a rule")
			}

			// A later load keeps the user's choice instead of selecting again.
			m.selectProjectIndex(0)
			app.HandleEvent(loadedEcosystems(t, m, root, snapshot))
			if m.projects.cursor != 0 {
				t.Fatalf("a second load moved the cursor to %d", m.projects.cursor)
			}
		})
	}
}

func TestSelectFlagUnknownManifestKeepsAllProjects(t *testing.T) {
	root, snapshot := newSelectWorkspace(t)
	m := NewApp(root, snapshot, nil, BuiltFlags{NoUpdateCheck: true})
	app := withStartupSelection(m, filepath.Join(root, "missing", "package.json"))
	app.HandleEvent(loadedEcosystems(t, m, root, snapshot))
	if m.projects.cursor != 0 {
		t.Fatalf("cursor = %d, want All Projects", m.projects.cursor)
	}
}

func TestSelectFlagIgnoresStaleLoad(t *testing.T) {
	root, snapshot := newSelectWorkspace(t)
	m := NewApp(root, snapshot, nil, BuiltFlags{NoUpdateCheck: true})
	app := withStartupSelection(m, filepath.Join(root, "Api", "Api.csproj"))
	msg := loadedEcosystems(t, m, root, snapshot)
	msg.generation = m.eco.generation - 1
	app.HandleEvent(msg)
	if app.done || m.projects.cursor != 0 {
		t.Fatalf("a stale load selected a project")
	}
	msg.generation = m.eco.generation
	app.HandleEvent(msg)
	if got := m.selectedItem().name; got != "Api.csproj" {
		t.Fatalf("selected %q, want Api.csproj", got)
	}
}

func TestSelectFlagParsesAndStartsTheTUI(t *testing.T) {
	flags, _ := parseRegisteredCLIForTest(t, "--select", "web/packages/core/package.json")
	if flags.Select != "web/packages/core/package.json" {
		t.Fatalf("Select = %q", flags.Select)
	}
	// A manifest path is the flag's value, not a verb.
	if routed, ok := routeCLIArgs([]string{"--select", "list"}); ok {
		t.Fatalf("--select list routed to the CLI as %v", routed)
	}
}
