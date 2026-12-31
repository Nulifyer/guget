package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// editPackages are packages that need each other: B.Lib needs A.Lib, and
// C.Lib needs D.Lib, or at 2.0.0 a newer A.Lib.
func editPackages() configPackages {
	packages := []configPackage{
		madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil),
		madeUp("B.Lib", "1.0.0", []string{"A.Lib 1.0.0"}), madeUp("B.Lib", "2.0.0", []string{"A.Lib 1.0.0"}),
		madeUp("C.Lib", "1.0.0", []string{"D.Lib 1.0.0"}), madeUp("C.Lib", "2.0.0", []string{"A.Lib 2.0.0"}),
		madeUp("D.Lib", "1.0.0", nil),
		madeUp("Old.Net", "1.0.0", nil),
	}
	packages[len(packages)-1].Assemblies[0].Path = "lib/net8.0/Old.Net.dll"
	return configPackages{Packages: packages}
}

// solutionAt writes a solution in dir that lists project.
func solutionAt(t *testing.T, dir, project string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(dir, "S.sln"), strings.Replace(packagesConfigSolution, `DIR\App.csproj`, project, 1))
}

const barePackagesConfigProject = `<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup>
  <ItemGroup>
    <Reference Include="System" />
  </ItemGroup>
</Project>
`

// The first package of a .NET Framework project that is not SDK-style goes in
// a packages.config, as in Visual Studio, unless --kind or NuGet.Config says
// otherwise. The None item is not compared with Visual Studio.
func TestPackagesConfigFirstPackage(t *testing.T) {
	const reference = `<HintPath>%s\A.Lib.2.0.0\lib\net48\A.Lib.dll</HintPath>`
	for _, c := range []struct {
		name  string
		args  []string
		setup func(t *testing.T, root string)
		hint  string // the packages folder, "" for a PackageReference
		fails string
	}{
		{name: "solution", hint: `..\packages`, setup: func(t *testing.T, root string) { solutionAt(t, root, `App\App.csproj`) }},
		{name: "repositoryPath", hint: `..\ext\libs`, setup: func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "NuGet.Config"), "</configuration>", `<config><add key="repositoryPath" value="ext/libs" /></config></configuration>`)
		}},
		{name: "no folder", setup: func(*testing.T, string) {}, fails: "no HintPath, repositoryPath or solution shows the packages folder of App.csproj"},
		{name: "two solutions", setup: func(t *testing.T, root string) {
			solutionAt(t, root, `App\App.csproj`)
			solutionAt(t, filepath.Join(root, "App"), `App.csproj`)
		}, fails: "solutions with different packages folders list App.csproj"},
		{name: "kind", args: []string{"--kind", "PackageReference"}, setup: func(*testing.T, string) {}},
		{name: "format", setup: func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "NuGet.Config"), "</configuration>", `<packageManagement><add key="format" value="1" /></packageManagement></configuration>`)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, editPackages()))
			project := writeCLIProject(t, root, "App", barePackagesConfigProject)
			config := filepath.Join(root, "App", "packages.config")
			c.setup(t, root)
			unchanged := nothingWritten(t, root)
			code, stdout, stderr := runHermetic(t, append([]string{"add", "A.Lib", "--project", root}, c.args...)...)
			if c.fails != "" {
				unchanged()
				if code != ExitRefused || !strings.Contains(stderr, c.fails) {
					t.Fatalf("code %d\n%s%s", code, stdout, stderr)
				}
				return
			}
			text := readText(t, project)
			_, err := os.Stat(config)
			if code != ExitSuccess || (err == nil) != (c.hint != "") {
				t.Fatalf("code %d, packages.config %v\n%s%s", code, err, stdout, stderr)
			}
			if c.hint == "" {
				if !strings.Contains(text, `<PackageReference Include="A.Lib"`) {
					t.Errorf("App.csproj\n%s", text)
				}
				return
			}
			if !strings.Contains(text, fmt.Sprintf(reference, c.hint)) || !strings.Contains(text, `<None Include="packages.config" />`) || !strings.Contains(stderr, "App.csproj: restore with nuget.exe or Visual Studio") {
				t.Errorf("App.csproj\n%s\n%s", text, stderr)
			}
			// The last package takes the file and its item with it.
			code, stdout, stderr = runHermetic(t, "remove", "A.Lib", "--project", root)
			if _, err := os.Stat(config); code != ExitSuccess || err == nil || strings.Contains(readText(t, project), "packages.config") {
				t.Errorf("remove: code %d\n%s%s\n%s", code, stdout, stderr, readText(t, project))
			}
		})
	}
}

// add brings what the package needs, and moves no listed package. remove
// refuses a package another one needs, and leaves what only the removed one
// needed, as Visual Studio does.
func TestPackagesConfigAddAndRemove(t *testing.T) {
	for _, c := range []struct {
		name     string
		listed   []string
		args     []string
		says     string
		fails    bool
		lists    []string // ids after it
		excludes string
	}{
		{name: "add with a dependency", listed: []string{"A.Lib"}, args: []string{"add", "C.Lib"}, says: "C.Lib stops at 1.0.0, not 2.0.0: it needs A.Lib >=2.0.0, declared as 1.0.0", lists: []string{"A.Lib", "C.Lib", "D.Lib"}},
		{name: "add what needs a move", listed: []string{"A.Lib"}, args: []string{"add", "C.Lib", "--version", "2.0.0"}, says: "C.Lib 2.0.0 needs A.Lib >=2.0.0, not 1.0.0", fails: true},
		{name: "add a listed one", listed: []string{"A.Lib"}, args: []string{"add", "A.Lib", "--version", "2.0.0"}, says: "packages.config already lists A.Lib", fails: true},
		{name: "add a range", listed: []string{"A.Lib"}, args: []string{"add", "D.Lib", "--version", "[1.0.0,2.0.0)"}, says: "packages.config takes one version, not [1.0.0,2.0.0)", fails: true},
		{name: "add for another framework", listed: []string{"A.Lib"}, args: []string{"add", "Old.Net", "--version", "1.0.0"}, says: "the package has no assemblies for net48", fails: true},
		{name: "add as a PackageReference", listed: []string{"A.Lib"}, args: []string{"add", "D.Lib", "--kind", "PackageReference"}, says: "choose packages.config", fails: true},
		{name: "remove", listed: []string{"A.Lib", "B.Lib"}, args: []string{"remove", "B.Lib"}, lists: []string{"A.Lib"}},
		{name: "remove a needed one", listed: []string{"A.Lib", "B.Lib"}, args: []string{"remove", "A.Lib"}, says: "B.Lib 1.0.0 needs A.Lib >=1.0.0", fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, editPackages()))
			project, config := madeUpProject(t, root, c.listed...)
			unchanged := nothingWritten(t, root)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root)...)
			if (code != ExitSuccess) != c.fails || !strings.Contains(stderr, c.says) || strings.Contains(stderr, "adds it anyway") {
				t.Fatalf("code %d\n%s%s", code, stdout, stderr)
			}
			if c.fails {
				unchanged()
				return
			}
			entries, references := configEntries(t, readText(t, config)), projectReferences(t, readText(t, project))
			for _, id := range c.lists {
				if entries[id] == "" || references[id] == nil {
					t.Errorf("%s is not in both files", id)
				}
			}
			if len(entries) != len(c.lists) || len(references) != len(c.lists) {
				t.Errorf("entries %v\nReferences %v", entries, references)
			}
		})
	}
}

// A package an edit adds goes to the newest version that fits, together with
// what brought it, what it brings, and the listed packages.
func TestPackagesConfigNewDependencies(t *testing.T) {
	// The shape of Microsoft.AspNet.WebApi, WebHost, Core and Client.
	chain := []configPackage{
		madeUp("Json", "12.0.0", nil), madeUp("Json", "13.0.0", nil),
		madeUp("Client", "5.0.0", []string{"Json 6.0.0"}), madeUp("Client", "6.0.0", []string{"Json 13.0.0"}),
		madeUp("Core", "5.2.0", []string{"Client 5.0.0"}), madeUp("Core", "5.3.0", []string{"Client 6.0.0"}),
		madeUp("Host", "5.2.0", []string{"Core [5.2.0,5.3.0)"}), madeUp("Host", "5.3.0", []string{"Core 5.3.0"}),
		madeUp("Api", "5.2.0", []string{"Host [5.2.0,5.3.0)"}), madeUp("Api", "5.3.0", []string{"Host 5.3.0"}),
	}
	// The newest Mid fits only with the newest Client.
	back := append(slices.Clone(chain[:4]),
		madeUp("Mid", "1.0.0", []string{"Client 5.0.0"}), madeUp("Mid", "2.0.0", []string{"Client 6.0.0"}),
		madeUp("Top", "1.0.0", nil), madeUp("Top", "2.0.0", []string{"Mid 1.0.0"}),
	)
	// The newest Mid rules out the only Low, which Top needs too.
	apart := []configPackage{
		madeUp("Json", "12.0.0", nil), madeUp("Low", "1.0.0", nil), madeUp("Low", "2.0.0", nil), madeUp("Other", "1.0.0", nil),
		madeUp("Mid", "1.0.0", nil), madeUp("Mid", "2.0.0", []string{"Low 2.0.0"}),
		madeUp("Top", "1.0.0", nil), madeUp("Top", "2.0.0", []string{"Mid 1.0.0", "Other 1.0.0", "Low [1.0.0]"}),
	}
	// Json cannot get to what the newest Mid asks for.
	held := []configPackage{
		madeUp("Json", "12.0.0", nil), madeUp("Mid", "1.0.0", []string{"Json 12.0.0"}), madeUp("Mid", "2.0.0", []string{"Json 14.0.0"}),
		madeUp("Over", "1.0.0", []string{"Mid 1.0.0"}), madeUp("Over", "2.0.0", []string{"Mid 2.0.0"}),
		madeUp("Top", "1.0.0", nil), madeUp("Top", "2.0.0", []string{"Over 1.0.0"}),
	}
	none := append(slices.Clone(held[:3]), madeUp("Top", "1.0.0", nil), madeUp("Top", "2.0.0", []string{"Over 2.0.0"}), held[4])
	const stops = "Api stops at 5.2.0, not 5.3.0: it needs Json >=13.0.0, declared as 12.0.0"
	for _, c := range []struct {
		name     string
		packages []configPackage
		listed   string // what the file has at start
		args     []string
		want     string // or the refusal, when the first is ""
		says     string
	}{
		{"add", chain, "Json 12.0.0", []string{"add", "Api"}, "Api 5.2.0, Client 5.0.0, Core 5.2.0, Host 5.2.0, Json 12.0.0", stops},
		{"add a version", chain, "Json 12.0.0", []string{"add", "Api", "--version", "5.2.0"}, "Api 5.2.0, Client 5.0.0, Core 5.2.0, Host 5.2.0, Json 12.0.0", ""},
		{"add a version that does not fit", chain, "Json 12.0.0", []string{"add", "Api", "--version", "5.3.0"}, "", "Api 5.3.0: Core 5.3.0 needs Client >=6.0.0, and no version of it fits"},
		{"add with a newer listed one", chain, "Json 13.0.0", []string{"add", "Api"}, "Api 5.3.0, Client 6.0.0, Core 5.3.0, Host 5.3.0, Json 13.0.0", ""},
		{"add, a dependency goes back", back, "Json 12.0.0", []string{"add", "Top"}, "Client 5.0.0, Json 12.0.0, Mid 1.0.0, Top 2.0.0", ""},
		{"add, dependencies rule each other out", apart, "Json 12.0.0", []string{"add", "Top"}, "Json 12.0.0, Low 1.0.0, Mid 1.0.0, Other 1.0.0, Top 2.0.0", ""},
		{"update, a dependency goes back", held, "Json 12.0.0, Top 1.0.0", []string{"update", "Top"}, "Json 12.0.0, Mid 1.0.0, Over 1.0.0, Top 2.0.0", ""},
		{"update, dependencies rule each other out", apart, "Json 12.0.0, Top 1.0.0", []string{"update", "Top"}, "Json 12.0.0, Low 1.0.0, Mid 1.0.0, Other 1.0.0, Top 2.0.0", ""},
		{"update, none fits", none, "Json 12.0.0, Top 1.0.0", []string{"update", "Top", "--version", "2.0.0"}, "", "Mid >=2.0.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, configPackages{Packages: c.packages}))
			var ids []string
			for _, entry := range strings.Split(c.listed, ", ") {
				id, _, _ := strings.Cut(entry, " ")
				ids = append(ids, id)
			}
			project, config := madeUpProject(t, root, ids...)
			for _, entry := range strings.Split(c.listed, ", ") {
				id, version, _ := strings.Cut(entry, " ")
				editText(t, config, `"`+id+`" version="1.0.0"`, `"`+id+`" version="`+version+`"`)
				editText(t, project, id+", Version=1.0.0.0", id+", Version="+version+".0")
				editText(t, project, id+".1.0.0", id+"."+version)
			}
			unchanged := nothingWritten(t, root)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root)...)
			if c.want == "" {
				if code != ExitRefused || !strings.Contains(stderr, c.says) {
					t.Errorf("code %d\n%s%s", code, stdout, stderr)
				}
				unchanged()
				return
			}
			var got []string
			for id, entry := range configEntries(t, readText(t, config)) {
				_, version, _ := strings.Cut(entry, "version:")
				got = append(got, id+" "+strings.TrimSuffix(version, "]"))
			}
			slices.Sort(got)
			if code != ExitSuccess || strings.Join(got, ", ") != c.want || strings.Count(stderr, "stops at") != strings.Count(c.says, "stops at") || !strings.Contains(stderr, c.says) {
				t.Errorf("code %d: %s\n%s%s", code, strings.Join(got, ", "), stdout, stderr)
			}
		})
	}
}

// Add and update write the framework's assemblies a package names once each,
// as Visual Studio does, but not those the project has or the package brings,
// nor mscorlib (the sample 17-framework-refs).
func TestPackagesConfigFrameworkReferences(t *testing.T) {
	packages := editPackages()
	for i := range packages.Packages {
		packages.Packages[i].Framework = []string{"System", "System.Net.Http", "mscorlib"}
	}
	const added, present = `<Reference Include="System.Net.Http" />`, `<Reference Include="System" />`
	for _, args := range [][]string{{"update", "A.Lib"}, {"add", "D.Lib"}} {
		root := nugetWorkspace(t, configFeed(t, packages))
		project, _ := madeUpProject(t, root, "A.Lib")
		editText(t, project, "    <None", "    "+present+"\n    <None")
		code, _, stderr := runHermetic(t, append(args, "--project", root)...)
		if text := readText(t, project); code != ExitSuccess || strings.Count(text, added) != 1 || strings.Count(text, present) != 1 || strings.Contains(text, "mscorlib") {
			t.Errorf("%s: code %d\n%s\n%s", args[0], code, stderr, text)
		}
	}

	brings := func(version string) configPackage {
		p := madeUp("System.Net.Http", version, nil)
		p.Framework = []string{"System.Net.Http"}
		return p
	}
	facade := brings("2.0.0")
	facade.Assemblies = nil
	facade.Files = []string{"lib/net48/_._"}
	for _, c := range []struct {
		name  string
		new   configPackage
		plain int // References without a file
	}{
		{"the new version has the file", brings("2.0.0"), 0},
		{"only the old version has the file", facade, 1},
	} {
		root := nugetWorkspace(t, configFeed(t, configPackages{Packages: []configPackage{brings("1.0.0"), c.new}}))
		project, _ := madeUpProject(t, root, "System.Net.Http")
		code, _, stderr := runHermetic(t, "update", "System.Net.Http", "--project", root)
		if text := readText(t, project); code != ExitSuccess || strings.Count(text, added) != c.plain || strings.Count(text, "<Reference ") != 1 || strings.Contains(text, "1.0.0") {
			t.Errorf("%s: code %d\n%s\n%s", c.name, code, stderr, text)
		}
	}
}

// A dry run says add and remove change the packages.config, and writes nothing.
func TestPackagesConfigAddAndRemovePlan(t *testing.T) {
	root := nugetWorkspace(t, configFeed(t, editPackages()))
	_, config := madeUpProject(t, root, "A.Lib", "B.Lib")
	unchanged := nothingWritten(t, root)
	for _, c := range []struct{ verb, id, operation string }{{"add", "D.Lib", "add reference"}, {"remove", "B.Lib", "remove reference"}} {
		code, stdout, stderr := runHermetic(t, c.verb, c.id, "--project", root, "--dry-run", "--format", "json")
		plan := decodePlan(t, stdout)
		if code != ExitSuccess || len(plan.Changes) == 0 || plan.Changes[0].Operation != c.operation || plan.Changes[0].Path != config {
			t.Errorf("%s: code %d\n%s%s", c.verb, code, stdout, stderr)
		}
	}
	unchanged()
}

// / and d edit a packages.config project as add and remove do.
func TestPackagesConfigAddAndRemoveKeys(t *testing.T) {
	packages := editPackages()
	for i := range packages.Packages {
		packages.Packages[i].Files = append(packages.Packages[i].Files, "tools/install.ps1", "tools/uninstall.ps1")
	}
	root := nugetWorkspace(t, configFeed(t, packages))
	_, config := madeUpProject(t, root, "A.Lib", "B.Lib")
	g := newGoldenApp(t, root, 200, 40)
	g.selectProject("App.csproj")
	g.selectPackage("A.Lib")
	g.press("d")
	if status := g.m.ctx.StatusLine; g.m.activeOverlay() != nil || !strings.Contains(status, "Not removed: B.Lib 1.0.0 needs A.Lib >=1.0.0") {
		t.Fatalf("d on a needed package: %q", status)
	}
	g.selectPackage("B.Lib")
	g.press("d", "y")
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "B.Lib 1.0.0: uninstall.ps1 not run") || strings.Contains(readText(t, config), "B.Lib") {
		t.Fatalf("d: %q\n%s", status, readText(t, config))
	}
	g.press("/", "text:D.Lib", "enter")
	if g.m.activeOverlay() == nil {
		t.Fatalf("/: %q", g.m.ctx.StatusLine)
	}
	g.press("enter")
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "D.Lib 1.0.0: install.ps1 not run") || !strings.Contains(statusRow(g.m), "App.csproj: restore with nuget.exe or Visual Studio") || !strings.Contains(readText(t, config), `id="D.Lib"`) {
		t.Fatalf("/: %q\n%s", status, readText(t, config))
	}
}
