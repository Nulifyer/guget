package nuget

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// assetsFixture is a workspace on disk with NuGet's user and machine
// folders of its own.
type assetsFixture struct {
	t    *testing.T
	root string
}

func newAssetsFixture(t *testing.T) *assetsFixture {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", t.TempDir())
	t.Setenv("ProgramFiles(x86)", t.TempDir())
	return &assetsFixture{t: t, root: t.TempDir()}
}

func (f *assetsFixture) write(name, content string) string {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// assets writes the project.assets.json of the project at path name from what each target
// framework resolved ("Name/Version" → its dependencies; "project:" marks
// a ProjectReference) and what the project referenced (name → range).
func (f *assetsFixture) assets(name string, targets map[string]map[string]map[string]string, refs map[string]string) {
	f.t.Helper()
	doc := map[string]any{"version": 3}
	all, groups, frameworks := map[string]any{}, map[string][]string{}, map[string]any{}
	for framework, libraries := range targets {
		entries := map[string]any{}
		var group []string
		for id, deps := range libraries {
			kind := "package"
			if rest, ok := strings.CutPrefix(id, "project:"); ok {
				kind, id = "project", rest
				group = append(group, strings.Replace(id, "/", " >= ", 1))
			}
			entries[id] = map[string]any{"type": kind, "dependencies": deps}
		}
		dependencies := map[string]any{}
		for ref, version := range refs {
			group = append(group, ref+" >= "+version)
			dependencies[ref] = map[string]any{"target": "Package", "version": "[" + version + ", )"}
		}
		all[framework], groups[framework] = entries, group
		frameworks[framework] = map[string]any{"targetAlias": framework, "dependencies": dependencies}
	}
	doc["targets"], doc["projectFileDependencyGroups"] = all, groups
	doc["project"] = map[string]any{"frameworks": frameworks}
	data, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	rel, err := filepath.Rel(f.root, filepath.Join(filepath.Dir(name), "obj", "project.assets.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(rel, string(data))
}

// load loads every project of the fixture and returns the one named.
func (f *assetsFixture) load(a *Adapter, name string) ecosystem.Project {
	f.t.Helper()
	var files []string
	_ = filepath.WalkDir(f.root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".csproj") {
			files = append(files, path)
		}
		return nil
	})
	projects, warnings := a.Load(f.root, files)
	if len(warnings) > 0 {
		f.t.Fatalf("Load warnings: %q", warnings)
	}
	for _, p := range projects {
		if p.Name == name {
			return p
		}
	}
	f.t.Fatalf("no project %s in %+v", name, projects)
	return ecosystem.Project{}
}

func node(g ecosystem.Graph, name, version string) (int, ecosystem.GraphNode) {
	for i, n := range g.Nodes {
		if n.Name == name && n.Version == version {
			return i, n
		}
	}
	return -1, ecosystem.GraphNode{}
}

func edgesOf(g ecosystem.Graph, from int) []string {
	var out []string
	for _, e := range g.Nodes[from].Requires {
		out = append(out, g.Nodes[e.Node].Name+" "+g.Nodes[e.Node].Version+" ("+e.Spec+")")
	}
	return out
}

// Graph reads project.assets.json: packages and project references with
// their edges, the direct ones marked, each package labelled with the
// only source package source mapping lets the project use for it, so a
// privately mapped package never carries the public source, and a
// ProjectReference a Local node no service hears of.
func TestGraphReadsTheAssetsFile(t *testing.T) {
	f := newAssetsFixture(t)
	f.write("NuGet.Config", `<configuration><packageSources><clear/>
<add key="nuget.org" value="https://api.nuget.org/v3/index.json"/>
<add key="private" value="https://private.example.test/v3/index.json"/>
</packageSources><packageSourceMapping>
<packageSource key="private"><package pattern="Contoso.*"/></packageSource>
<packageSource key="nuget.org"><package pattern="*"/></packageSource>
</packageSourceMapping></configuration>`)
	app := f.write("App/App.csproj", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>
<PackageReference Include="Top" Version="1.0.0" /><PackageReference Include="Contoso.Secret" Version="1.0.0" />
<ProjectReference Include="../Lib/Lib.csproj" /></ItemGroup></Project>`)
	f.write("Lib/Lib.csproj", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	f.assets(app, map[string]map[string]map[string]string{"net8.0": {
		"Top/1.0.0":            {"Leaf": "[1.0.0, 2.0.0)"},
		"Contoso.Secret/1.0.0": {"Contoso.Inner": "1.0.0"},
		"Contoso.Inner/1.0.0":  nil,
		"Leaf/1.2.0":           nil,
		"project:Lib/1.0.0":    {"Contoso.Inner": "1.0.0"},
	}}, map[string]string{"Top": "1.0.0", "Contoso.Secret": "1.0.0"})
	a := New(Options{})
	g, err := a.Graph(context.Background(), f.load(a, "App.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	if g.From != "project.assets.json" || len(g.Nodes) != 5 || len(g.Frameworks()) != 0 {
		t.Fatalf("graph = %+v", g)
	}
	public, private := "https://api.nuget.org/v3/index.json", "https://private.example.test/v3/index.json"
	for _, want := range []struct {
		name, version, source string
		direct, local         bool
		requires              []string
	}{
		{"Top", "1.0.0", public, true, false, []string{"Leaf 1.2.0 ([1.0.0, 2.0.0))"}},
		{"Contoso.Secret", "1.0.0", private, true, false, []string{"Contoso.Inner 1.0.0 (1.0.0)"}},
		{"Contoso.Inner", "1.0.0", private, false, false, nil},
		{"Leaf", "1.2.0", public, false, false, nil},
		{"Lib", "1.0.0", "", true, true, []string{"Contoso.Inner 1.0.0 (1.0.0)"}},
	} {
		i, n := node(g, want.name, want.version)
		if i < 0 || n.Source != want.source || n.Direct != want.direct || n.Local != want.local || !slices.Equal(edgesOf(g, i), want.requires) {
			t.Errorf("%s %s = %+v, requires %q; want %+v", want.name, want.version, n, edgesOf(g, i), want)
		}
	}
	// The transitive packages are assessed; the project reference is not.
	tp, _ := ecosystem.TransitiveProject(f.load(a, "App.csproj"), g)
	var names []string
	for _, d := range tp.Dependencies {
		names = append(names, d.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Contoso.Inner", "Leaf"}) {
		t.Errorf("transitive packages = %q", names)
	}
}

// A project with two target frameworks that resolve differently names the
// frameworks on its nodes and on an edge only one of them has, so each
// framework's own graph can be read back.
func TestGraphKeepsEachFrameworksResolution(t *testing.T) {
	f := newAssetsFixture(t)
	f.write("NuGet.Config", `<configuration><packageSources><clear/><add key="feed" value="https://feed.example.test/v3/index.json"/></packageSources></configuration>`)
	app := f.write("App/App.csproj", `<Project><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /></ItemGroup></Project>`)
	f.assets(app, map[string]map[string]map[string]string{
		"net8.0": {"Top/1.0.0": {"Mid": "1.0.0"}, "Mid/1.0.0": {"Leaf": "1.0.0"}, "Leaf/1.0.0": nil},
		"net9.0": {"Top/1.0.0": {"Mid": "1.0.0", "Leaf": "2.0.0"}, "Mid/1.0.0": {"Leaf": "1.0.0"}, "Leaf/2.0.0": nil},
	}, map[string]string{"Top": "1.0.0"})
	a := New(Options{})
	g, err := a.Graph(context.Background(), f.load(a, "App.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.Frameworks(), []string{"net8.0", "net9.0"}) {
		t.Fatalf("frameworks = %q", g.Frameworks())
	}
	_, top := node(g, "Top", "1.0.0")
	_, leaf1 := node(g, "Leaf", "1.0.0")
	_, leaf2 := node(g, "Leaf", "2.0.0")
	if !slices.Equal(top.Frameworks, []string{"net8.0", "net9.0"}) || !slices.Equal(leaf1.Frameworks, []string{"net8.0"}) || !slices.Equal(leaf2.Frameworks, []string{"net9.0"}) {
		t.Fatalf("Top in %q, Leaf 1.0.0 in %q, Leaf 2.0.0 in %q", top.Frameworks, leaf1.Frameworks, leaf2.Frameworks)
	}
	chains := func(framework string) []string {
		view := g.ForFramework(framework)
		var out []string
		for i, n := range view.Nodes {
			for _, r := range edgesOf(view, i) {
				out = append(out, n.Name+" > "+r)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := chains("net8.0"); !slices.Equal(got, []string{"Mid > Leaf 1.0.0 (1.0.0)", "Top > Mid 1.0.0 (1.0.0)"}) {
		t.Errorf("net8.0 edges = %q", got)
	}
	// In net9.0 Mid's requirement resolves to the Leaf 2.0.0 Top asks for.
	if got := chains("net9.0"); !slices.Equal(got, []string{"Mid > Leaf 2.0.0 (1.0.0)", "Top > Leaf 2.0.0 (2.0.0)", "Top > Mid 1.0.0 (1.0.0)"}) {
		t.Errorf("net9.0 edges = %q", got)
	}
}

// Under central package management the versions come from
// Directory.Packages.props; a central version restore has not seen yet
// makes the assets file out of date. Graph shows the old graph, saying so,
// where guget cannot resolve the new one: this is no SDK-style project.
func TestRestoredGraphRefusesAnOutOfDateRestore(t *testing.T) {
	f := newAssetsFixture(t)
	f.write("NuGet.Config", `<configuration><packageSources><clear/><add key="feed" value="https://feed.example.test/v3/index.json"/></packageSources></configuration>`)
	central := `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Top" Version="1.0.0" /></ItemGroup></Project>`
	f.write("Directory.Packages.props", central)
	app := f.write("App/App.csproj", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" /></ItemGroup></Project>`)
	f.assets(app, map[string]map[string]map[string]string{"net8.0": {"Top/1.0.0": nil}}, map[string]string{"Top": "1.0.0"})
	a := New(Options{})
	if _, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj")); err != nil {
		t.Fatalf("a current restore: %v", err)
	}
	f.write("Directory.Packages.props", strings.Replace(central, `Version="1.0.0"`, `Version="2.0.0"`, 1))
	a = New(Options{})
	_, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj"))
	var notRestored *NotRestoredError
	if !errors.As(err, &notRestored) || err.Error() != "the restore of App.csproj is out of date: App.csproj references Top 2.0.0, but its last restore used [1.0.0, )" {
		t.Fatalf("err = %v", err)
	}
	old, err := a.Graph(context.Background(), f.load(a, "App.csproj"))
	if err != nil || len(old.Nodes) != 1 || old.Nodes[0].Version != "1.0.0" || old.Outdated != notRestored.Problems+"; guget cannot resolve it: App.csproj is not an SDK-style project" {
		t.Errorf("Graph: %+v, %v", old, err)
	}
	// A reference the last restore did not see at all.
	f.write("App/App.csproj", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" /><PackageReference Include="New" /></ItemGroup></Project>`)
	f.write("Directory.Packages.props", strings.Replace(central, `<PackageVersion Include="Top"`, `<PackageVersion Include="New" Version="1.0.0" /><PackageVersion Include="Top"`, 1))
	a = New(Options{})
	if _, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj")); err == nil || !strings.Contains(err.Error(), "references New, which its last restore did not") {
		t.Fatalf("err = %v", err)
	}
}

// Without an assets file, and without dotnet to ask, the project is not
// restored, and RestoredGraph says where it looked.
func TestRestoredGraphOfAnUnrestoredProject(t *testing.T) {
	f := newAssetsFixture(t)
	f.write("NuGet.Config", `<configuration><packageSources><clear/><add key="feed" value="https://feed.example.test/v3/index.json"/></packageSources></configuration>`)
	f.write("Directory.Build.props", `<Project><PropertyGroup><BaseIntermediateOutputPath>$(MSBuildThisFileDirectory)build/obj/$(MSBuildProjectName)/</BaseIntermediateOutputPath></PropertyGroup></Project>`)
	f.write("App/App.csproj", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	a := New(Options{})
	_, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj"))
	var notRestored *NotRestoredError
	want := "App.csproj is not restored: " + filepath.Join(f.root, "build", "obj", "App", "project.assets.json") + " does not exist"
	if !errors.As(err, &notRestored) || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}
