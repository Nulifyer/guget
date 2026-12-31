package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A packages.config project runs with the packages of the SDK-style projects
// it references, so they go no further than what its file lists, by the rules
// for projects that restore together. Top 2.0.0 needs A.Lib 2.0.0 through Mid.
func TestPackagesConfigHoldsLinkedProjects(t *testing.T) {
	listed := regexp.MustCompile(`id="A.Lib" version="([^"]*)"`)
	packages := func(files ...string) configPackages {
		return configPackages{Packages: []configPackage{
			madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil, files...),
			madeUp("Mid", "1.0.0", []string{"A.Lib 1.0.0"}), madeUp("Mid", "2.0.0", []string{"A.Lib 2.0.0"}),
			madeUp("Top", "1.0.0", []string{"Mid 1.0.0"}), madeUp("Top", "2.0.0", []string{"Mid 2.0.0"}),
		}}
	}
	const (
		unwritten = "content/a.css" // guget does not know its item type
		allowed   = ` allowedVersions="[1.0,2.0)"`
		needs     = "A.Lib 1.0.0 in App.csproj needs >=2.0.0"
		moved     = "App 2.0.0, Lib 2.0.0"
		same      = "App 1.0.0, Lib 1.0.0"
		alone     = "App 1.0.0, Lib 2.0.0"
	)
	for _, c := range []struct {
		name, lib, entry string
		files            []string
		args             []string
		keys             []string // the same in the TUI, on All Projects
		code             ExitCode
		want, says       string
	}{
		{name: "same package", lib: "A.Lib", args: []string{"A.Lib"}, keys: []string{"u"}, want: moved},
		{name: "same package, bulk", lib: "A.Lib", keys: []string{"ctrl+u", "y"}, want: moved},
		{name: "allowedVersions", lib: "A.Lib", entry: allowed, keys: []string{"ctrl+u"}, want: same, says: "App.csproj pins A.Lib to [1.0,2.0)"},
		{name: "not written", lib: "A.Lib", files: []string{unwritten}, args: []string{"A.Lib"}, keys: []string{"u"}, code: ExitRefused, want: same, says: "guget cannot tell the item type of a.css"},
		{name: "not written, bulk", lib: "A.Lib", files: []string{unwritten}, keys: []string{"ctrl+u", "y"}, code: ExitRefused, want: same, says: "guget cannot tell the item type of a.css"},
		{name: "library alone", lib: "A.Lib", args: []string{"A.Lib", "--file", "Lib/Lib.csproj"}, want: alone, says: "App.csproj is linked and stays at 1.0.0"},
		{name: "need", lib: "Top", args: []string{"Top"}, code: ExitRefused, want: same, says: "A.Lib"},
		{name: "need, agreed", lib: "Top", args: []string{"Top", "--include-needed"}, keys: []string{"u", "y"}, want: moved},
		{name: "need, bulk", lib: "Top", keys: []string{"ctrl+u", "y"}, want: moved},
		{name: "need, allowedVersions", lib: "Top", entry: allowed, keys: []string{"ctrl+u"}, want: same, says: "A.Lib"},
		{name: "need, not written", lib: "Top", files: []string{unwritten}, keys: []string{"ctrl+u", "y"}, code: ExitRefused, want: same, says: needs},
		{name: "need, library alone", lib: "Top", args: []string{"Top", "--file", "Lib/Lib.csproj"}, want: alone, says: "Top: " + needs},
	} {
		workspace := func(t *testing.T) (root string, at func() string) {
			root = nugetWorkspace(t, configFeed(t, packages(c.files...)))
			project, config := madeUpProject(t, root, "A.Lib")
			editText(t, project, "    <None", `    <ProjectReference Include="..\Lib\Lib.csproj" />`+"\n    <None")
			editText(t, config, ` />`, c.entry+` />`)
			lib := writeCLIProject(t, root, "Lib", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="`+c.lib+`" Version="1.0.0" /></ItemGroup></Project>`)
			return root, func() string {
				return "App " + listed.FindStringSubmatch(readText(t, config))[1] + ", Lib " + strings.TrimPrefix(versionsIn(t, lib), c.lib+" ")
			}
		}
		t.Run(c.name, func(t *testing.T) {
			root, at := workspace(t)
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, c.args...), "--project", root)...)
			if got := at(); got != c.want || code != c.code || !strings.Contains(stderr, c.says) {
				t.Errorf("%s, want %s; code %d, want %d\n%s%s", got, c.want, code, c.code, stdout, stderr)
			}
			if c.keys == nil {
				return
			}
			root, at = workspace(t)
			g := newGoldenApp(t, root, 300, 40)
			g.selectProject("All Projects")
			g.selectPackage(c.lib)
			g.press(c.keys...)
			if got := at(); got != c.want {
				t.Errorf("TUI: %s, want %s; status %q\n%s", got, c.want, g.m.ctx.StatusLine, g.logged())
			}
		})
	}
}

// A project that nothing holds takes a version guget does not write in a
// packages.config, and the library of that packages.config stays. Another
// packages.config project it references goes its own way, as in Visual Studio.
func TestPackagesConfigHoldsOnlyItsLibraries(t *testing.T) {
	root := nugetWorkspace(t, configFeed(t, configPackages{Packages: []configPackage{madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil, "content/a.css")}}))
	project, config := madeUpProject(t, root, "A.Lib")
	const sdk = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A.Lib" Version="1.0.0" /></ItemGroup></Project>`
	lib, far := writeCLIProject(t, root, "Lib", sdk), writeCLIProject(t, root, "Far", sdk)
	editText(t, project, "    <None", `    <ProjectReference Include="..\Lib\Lib.csproj" />`+"\n    <None")
	code, stdout, stderr := runHermetic(t, "update", "A.Lib", "--project", root)
	if got := versionsIn(t, lib) + ", " + versionsIn(t, far); code != ExitSuccess || got != "A.Lib 1.0.0, A.Lib 2.0.0" || !strings.Contains(stderr, "A.Lib stays at 1.0.0 in Lib.csproj: App.csproj stays at 1.0.0") || !strings.Contains(stderr, "A.Lib stays at 1.0.0 in App.csproj: ") {
		t.Errorf("code %d, %s\n%s%s", code, got, stdout, stderr)
	}

	root = nugetWorkspace(t, configFeed(t, editPackages()))
	project, config = madeUpProject(t, root, "A.Lib")
	editText(t, config, ` />`, ` allowedVersions="[1.0,2.0)" />`)
	editText(t, project, "    <None", `    <ProjectReference Include="..\Other\Other.csproj" />`+"\n    <None")
	other := strings.Replace(readText(t, project), `..\Other\Other.csproj`, `..\None\None.csproj`, 1)
	writeCLIProject(t, root, "Other", other)
	second := filepath.Join(root, "Other", "packages.config")
	mustWriteFile(t, second, `<packages><package id="A.Lib" version="1.0.0" targetFramework="net48" /></packages>`)
	if code, stdout, stderr = runHermetic(t, "update", "--project", root); code != ExitSuccess || !strings.Contains(readText(t, second), `version="2.0.0"`) {
		t.Errorf("code %d\n%s%s\n%s", code, stdout, stderr, readText(t, second))
	}
}

// add gives such a library the newest version its packages.config project can
// run with.
func TestPackagesConfigLimitsAddToItsLibrary(t *testing.T) {
	root := nugetWorkspace(t, configFeed(t, editPackages()))
	project, _ := madeUpProject(t, root, "A.Lib")
	editText(t, project, "    <None", `    <ProjectReference Include="..\Lib\Lib.csproj" />`+"\n    <None")
	lib := writeCLIProject(t, root, "Lib", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup></Project>`)
	code, stdout, stderr := runHermetic(t, "add", "C.Lib", "--file", "Lib/Lib.csproj", "--project", root)
	if got := versionsIn(t, lib); code != ExitSuccess || got != "C.Lib 1.0.0" || !strings.Contains(stderr, "it needs A.Lib >=2.0.0, declared as 1.0.0") {
		t.Errorf("code %d, %s\n%s%s", code, got, stdout, stderr)
	}
}
