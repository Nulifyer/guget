package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/model"
)

// A reason names a project by its path in the workspace where another project
// has its name, also when that one does not use the package.
func TestReasonsNameSameNamedProjectsByPath(t *testing.T) {
	links := func(refs string, to string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>` + refs +
			`<ProjectReference Include="` + to + `"/></ItemGroup></Project>`
	}
	db := func(version string) string { return `<PackageReference Include="Db" Version="` + version + `"/>` }
	feed := []goldenFeedPackage{nugetPackage("Db", "1.0.0", "2.0.0")}
	for _, tc := range []struct {
		name  string
		files map[string]string
		args  []string
		want  string
	}{
		{"a linked project left lower", map[string]string{"lib/lib.csproj": netProject("Db", "1.0.0"),
			"a/App.csproj": links(db("1.0.0"), "../lib/lib.csproj"), "b/App.csproj": netProject()},
			[]string{"Db", "--file", "lib/lib.csproj"}, "a/App.csproj is linked and stays at 1.0.0"},
		{"a pin that keeps a linked project", map[string]string{"lib/lib.csproj": netProject("Db", "1.0.0"),
			"a/App.csproj": links(db("[1.0.0]"), "../lib/lib.csproj"), "b/App.csproj": netProject()},
			nil, "a/App.csproj pins Db to [1.0.0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := bulkCase{files: tc.files, feeds: oneFeed(feed...)}
			work.serve(t)
			_, _, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", work.write(t))...)
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr lacks %q:\n%s", tc.want, stderr)
			}
		})
	}
}

// The line about a limit, and a reason that starts with a project, name them
// the same way.
func TestLimitNamesSameNamedProjectsByPath(t *testing.T) {
	file := func(dir string) string { return filepath.Join("/w", filepath.FromSlash(dir), "package.json") }
	var projects []*ecoProject
	for dir, name := range map[string]string{"x/ui": "app", "y/ui": "app", "z": "web"} {
		p := &ecoProject{}
		p.project.Name, p.project.Manifest = name, file(dir)
		projects = append(projects, p)
	}
	row := func(by model.Blocker) []ecoListed {
		l := ecoListed{row: cliPackageRow{Ecosystem: "npm", Package: "host", Project: "app", ProjectPath: file("x/ui"), EditSupported: true}, model: &model.Row{Limits: []model.Blocker{by}}}
		l.model.Offer.Capped = "2.0.0"
		return []ecoListed{l}
	}
	for _, tc := range []struct {
		by   model.Blocker
		want string
	}{
		{model.Blocker{Name: "plugin", Requested: "^1.0.0", Limit: "host ^1.0.0", Project: file("y/ui")}, "plugin ^1.0.0 allows host ^1.0.0 only in y/ui/package.json"},
		{model.Blocker{Name: "plugin", Requested: "^1.0.0", Limit: "host ^1.0.0", Project: file("z")}, "plugin ^1.0.0 allows host ^1.0.0 only in web"},
		{model.Blocker{Name: "host", Requested: "^1.0.0", Limit: "host ^1.0.0", Project: file("y/ui")}, "y/ui/package.json pins host to ^1.0.0"},
	} {
		if got, want := ecoLimitNotes(projects, row(tc.by), nil, nil), "host (npm) left unchanged in x/ui/package.json: "+tc.want; !slices.Equal(got, []string{want}) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got, want := conflictIn(projects, model.Blocker{Name: "host", Requested: "1.0.0", Stays: true, Project: file("y/ui")}), "y/ui/package.json references it and stays at host 1.0.0"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
