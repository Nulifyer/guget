package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
)

func TestProjectFrameworkLabelsStayStableAcrossRedraws(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{
		"SQLLinger.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>netstandard2.1;netstandard2.0</TargetFrameworks></PropertyGroup></Project>`,
	}, actionTestPackages())
	const want = "netstandard2.0, netstandard2.1 · 0 packages"
	var firstPanel string
	for redraw := range 256 {
		if got := m.projects.items[1].Description(60); got != want {
			t.Fatalf("redraw %d: framework label=%q, want %q", redraw, got, want)
		}
		// Narrow panels show only the first framework. This is where a change
		// in map iteration order looks like a framework version changing.
		got := m.projects.Draw(ui.Rect{W: 30, H: m.bodyOuterHeight()})
		if redraw == 0 {
			firstPanel = got
			if !strings.Contains(got, "netstandard2.0") {
				t.Fatal("narrow panel hides the first target framework")
			}
		}
		if got != firstPanel {
			t.Fatalf("redraw %d: unchanged project produced a different panel", redraw)
		}
	}
}

// Projects are grouped by directory, the workspace root's first; inside a
// directory they keep the order the adapter listed them in.
func TestProjectListsGroupByParentAndPreserveExistingOrder(t *testing.T) {
	project := func(dir, name string) *ecoProject {
		return &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: filepath.Join("workspace", dir, name)}}
	}
	apiZ := project("src/api", "Zeta.csproj")
	apiA := project("src/api", "Alpha.fsproj")
	workerZ := project("src/worker", "Zeta.csproj")
	workerA := project("src/worker", "Alpha.vbproj")
	testAPI := project("tests/api", "Api.Tests.csproj")
	apiProps := project("src/api", "Directory.Build.props")
	workerProps := project("src/worker", "Dependencies.props")
	rootProps := project("", "Directory.Packages.props")
	loaded := []*ecoProject{workerZ, apiZ, testAPI, apiA, workerA, apiProps, rootProps, workerProps}
	original := slices.Clone(loaded)
	want := []*ecoProject{rootProps, apiZ, apiA, apiProps, workerZ, workerA, workerProps, testAPI}
	got := arrangeEcoProjects(loaded)
	if !slices.Equal(got, want) {
		var names []string
		for _, p := range got {
			names = append(names, p.project.Manifest)
		}
		t.Fatalf("order = %v", names)
	}
	if !slices.Equal(loaded, original) {
		t.Fatal("display ordering mutated the loaded projects")
	}
}

func TestEmptyProjectListKeepsAllProjectsEntry(t *testing.T) {
	m := NewApp(".", &workspaceSnapshot{}, nil, BuiltFlags{})
	if items := m.projectItems(); len(items) != 1 || !items[0].isAll() {
		t.Fatal("empty workspace lost All Projects entry")
	}
}

// A .NET project shows its frameworks and how many packages it has, as
// projects of other ecosystems show their tool and count; a narrow panel
// keeps the frameworks.
func TestNuGetProjectShowsItsPackageCount(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup>` +
			`<PackageReference Include="Acme.Core" Version="1.0.0"/>` +
			`<PackageReference Include="Acme.Json" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'"/>` +
			`<PackageReference Include="Acme.Json" Version="2.0.0" Condition="'$(TargetFramework)' == 'net9.0'"/>` +
			`</ItemGroup></Project>`,
	}, actionTestPackages())
	for width, want := range map[int]string{
		40: "net8.0, net9.0 · 2 packages",
		20: "net8.0, net9.0 · 2",
		16: "net8.0, net9.0",
	} {
		if got := m.projects.items[1].Description(width); got != want {
			t.Errorf("in %d cells: %q, want %q", width, got, want)
		}
	}
}
