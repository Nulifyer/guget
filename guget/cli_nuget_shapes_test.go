package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nugetShape is a workspace add or remove works on: the files it changes,
// what they hold or lose, and what the command says.
type nugetShape struct {
	name  string
	files map[string]string
	args  []string
	code  ExitCode
	// after are texts a file has afterwards, "file: text", or has not,
	// "file: !text".
	after []string
	// rows are the plan rows (planRows), and says texts of stderr.
	rows string
	says []string
}

func sdkProject(items string) string {
	return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup>\n    <TargetFramework>net8.0</TargetFramework>\n  </PropertyGroup>\n  <ItemGroup>\n    " + items + "\n  </ItemGroup>\n</Project>\n"
}

func centralFile(items string) string {
	return "<Project>\n  <PropertyGroup>\n    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>\n  </PropertyGroup>\n  <ItemGroup>\n    " + items + "\n  </ItemGroup>\n</Project>\n"
}

// run runs verb PACKAGE in the shape's workspace, as a dry run and then for
// real: a refusal and a dry run leave every file as it was.
func (s nugetShape) run(t *testing.T, root, verb, pkg string) {
	t.Helper()
	for name, content := range s.files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	args := append([]string{verb, pkg, "--project", root, "--format", "json"}, s.args...)
	code, stdout, stderr := runHermetic(t, append(args, "--dry-run")...)
	if code != s.code {
		t.Errorf("dry run: code %d, want %d: %s", code, s.code, stderr)
	}
	checkWorkspace(t, root, s.files, nil)
	if got := planRows(root, decodePlan(t, stdout).Changes); got != s.rows {
		t.Errorf("rows\n%s\nwant\n%s", got, s.rows)
	}
	code, _, stderr = runHermetic(t, args...)
	if code != s.code {
		t.Errorf("code %d, want %d: %s", code, s.code, stderr)
	}
	for _, text := range s.says {
		if !strings.Contains(filepath.ToSlash(stderr), text) {
			t.Errorf("stderr does not say %q: %s", text, stderr)
		}
	}
	changed := map[string]bool{}
	for _, check := range s.after {
		name, text, _ := strings.Cut(check, ": ")
		changed[name] = true
		text, not := strings.CutPrefix(text, "!")
		if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); strings.Contains(got, text) == not {
			t.Errorf("%s: want %s\n%s", name, check, got)
		}
	}
	for name, content := range s.files {
		if !changed[name] && readFile(t, filepath.Join(root, filepath.FromSlash(name))) != content {
			t.Errorf("%s changed", name)
		}
	}
}

// remove takes a reference out of the shapes a .NET project declares it in,
// through the planner of the TUI and the other ecosystems.
func TestRemoveNuGetShapes(t *testing.T) {
	const a, b = `<PackageReference Include="Acme.A" Version="1.0.0" />`, `<PackageReference Include="B" Version="1.0.0" />`
	central := centralFile(`<PackageVersion Include="Acme.A" Version="1.0.0" />`)
	feed := newLockFeed(t)
	for _, shape := range []nugetShape{
		{name: "a project's own", files: map[string]string{"App/App.csproj": sdkProject(a + b)}, args: []string{"--file", "App/App.csproj"},
			after: []string{"App/App.csproj: !Acme.A", "App/App.csproj: " + b}, rows: "App/App.csproj remove reference Acme.A -",
			says: []string{"restore App.csproj with --restore, or later with guget restore --file App/App.csproj"}},
		{name: "a project without it is left alone", files: map[string]string{"App/App.csproj": sdkProject(b), "Web/Web.csproj": sdkProject(a)}, args: []string{"--file", "App", "--file", "Web"},
			after: []string{"Web/Web.csproj: !Acme.A"}, rows: "Web/Web.csproj remove reference Acme.A -"},
		{name: "a central version", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" />`)}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A -"},
		{name: "a VersionOverride", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" VersionOverride="1.5.0" />`)}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A -"},
		{name: "a GlobalPackageReference", files: map[string]string{"Directory.Packages.props": centralFile(`<GlobalPackageReference Include="Acme.A" Version="1.0.0" />`), "App/App.csproj": sdkProject(b)}, args: []string{"--all"},
			after: []string{"Directory.Packages.props: !Acme.A"}, rows: "Directory.Packages.props remove reference Acme.A -"},
		{name: "a GlobalPackageReference of one project", files: map[string]string{"Directory.Packages.props": centralFile(`<GlobalPackageReference Include="Acme.A" Version="1.0.0" />`), "App/App.csproj": sdkProject(b)}, args: []string{"--file", "App/App.csproj"},
			code: ExitRefused, says: []string{"is a GlobalPackageReference in Directory.Packages.props; remove it from all projects"}},
		{name: "an imported reference", files: map[string]string{"Directory.Build.props": `<Project><ItemGroup>` + a + `</ItemGroup></Project>`, "App/App.csproj": sdkProject(b)}, args: []string{"--all"},
			after: []string{"Directory.Build.props: !Acme.A"}, rows: "Directory.Build.props remove reference Acme.A -"},
		{name: "an imported reference of one project", files: map[string]string{"Directory.Build.props": `<Project><ItemGroup>` + a + `</ItemGroup></Project>`, "App/App.csproj": sdkProject(b)}, args: []string{"--file", "App/App.csproj"},
			code: ExitRefused, says: []string{"is inherited by App.csproj from", "no project-owned reference can be removed safely"}},
		{name: "an imported reference beside a project's own", files: map[string]string{"src/Directory.Build.props": `<Project><ItemGroup>` + a + `</ItemGroup></Project>`, "src/App/App.csproj": sdkProject(b), "Web/Web.csproj": sdkProject(a)}, args: []string{"--all"},
			after: []string{"Web/Web.csproj: !Acme.A", "src/Directory.Build.props: !Acme.A"}, rows: "Web/Web.csproj remove reference Acme.A - | src/Directory.Build.props remove reference Acme.A -"},
		{name: "a conditional reference", files: map[string]string{"App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'" />`)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"edit refused: "}},
		{name: "a PackageDownload", files: map[string]string{"App/App.csproj": sdkProject(`<PackageDownload Include="Acme.A" Version="[1.0.0]" />`)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"Acme.A is a PackageDownload in App.csproj; guget does not edit it"}},
		{name: "a lock file", files: map[string]string{"App/App.csproj": sdkProject(a), "App/packages.lock.json": feed.lock(1, "[1.0.0, )", "1.0.0", "Direct")}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A", "App/packages.lock.json: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A - | App/packages.lock.json update lockfile Acme.A -"},
		{name: "a file projects import", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" />`)}, args: []string{"--file", "Directory.Packages.props"},
			code: ExitUsage, says: []string{"--file target is not a discovered project in this workspace: Directory.Packages.props"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			isolateNuGetUser(t)
			t.Setenv("NUGET_PACKAGES", t.TempDir())
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
			shape.run(t, root, "remove", "Acme.A")
		})
	}
}

// A target that cannot be edited does not stop the others in any ecosystem:
// they are written, it is named with its reason, and the exit code is 7.
func TestRemoveWritesTheTargetsItCan(t *testing.T) {
	isolateEcosystemHome(t)
	root := writeWorkspace(t, map[string]string{
		"a/go.mod":  "module example.com/a\n\ngo 1.22\n\nrequire example.com/x v1.0.0\n",
		"a/main.go": "package main\n\nimport _ \"example.com/x\"\n\nfunc main() {}\n",
		"b/go.mod":  "module example.com/b\n\ngo 1.22\n\nrequire example.com/x v1.0.0\n",
		"b/main.go": "package main\n\nfunc main() {}\n",
	})
	code, stdout, stderr := runHermetic(t, "remove", "example.com/x", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitPartial || doc.Status != "changed" || len(doc.Changed) != 1 || !strings.Contains(strings.Join(doc.Warnings, "\n"), "example.com/x not removed from "+filepath.Join("a", "go.mod")+": ") {
		t.Errorf("code %d, %+v: %s", code, doc, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "b", "go.mod")); strings.Contains(string(got), "example.com/x") {
		t.Errorf("b/go.mod:\n%s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a", "go.mod")); !strings.Contains(string(got), "example.com/x") {
		t.Errorf("a/go.mod:\n%s", got)
	}
}

// add declares a package in the shapes a .NET project takes one in, through
// the planner of the TUI and the other ecosystems.
func TestAddNuGetShapes(t *testing.T) {
	const a, b = `<PackageReference Include="Acme.A" Version="1.0.0" />`, `<PackageReference Include="B" Version="1.0.0" />`
	const written = `<PackageReference Include="Acme.A" Version="1.5.0" />`
	at := func(version string, files ...string) []string {
		var args []string
		for _, file := range files {
			args = append(args, "--file", file)
		}
		if version != "" {
			args = append(args, "--version", version)
		}
		return args
	}
	feeds := newTestFeeds(t)
	feeds.add("public", "Acme.A", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.5.0"}, testLeaf{Version: "2.0.0"}, testLeaf{Version: "2.1.0-beta"}, testLeaf{Version: "3.0.0", Listed: listed(false)}, testLeaf{Version: "4.0.0", Frameworks: []string{"net10.0"}})
	feeds.add("private", "Acme.A", testLeaf{Version: "1.0.0"})
	feeds.failing["broken"] = true
	lock := newLockFeed(t)
	folder := func(config string) string {
		return strings.Replace(config, "<clear/>", `<clear/><add key="local" value="./packages"/>`, 1)
	}
	app := map[string]string{"App/App.csproj": sdkProject(b)}
	with := func(files map[string]string, extra ...string) map[string]string {
		out := map[string]string{}
		for name, content := range files {
			out[name] = content
		}
		for i := 0; i < len(extra); i += 2 {
			out[extra[i]] = extra[i+1]
		}
		return out
	}
	for _, shape := range []nugetShape{
		{name: "a version", files: app, args: at("1.5.0", "App/App.csproj"), after: []string{"App/App.csproj: " + written, "App/App.csproj: " + b}, rows: "App/App.csproj add reference Acme.A 1.5.0"},
		{name: "the newest version net8.0 can use", files: app, args: at("", "App/App.csproj"), after: []string{`App/App.csproj: "Acme.A" Version="2.0.0"`}, rows: "App/App.csproj add reference Acme.A 2.0.0"},
		{name: "a range", files: app, args: at("[1.0.0,2.0.0)", "App/App.csproj"), after: []string{`App/App.csproj: Version="[1.0.0,2.0.0)"`}, rows: "App/App.csproj add reference Acme.A [1.0.0,2.0.0)"},
		{name: "a floating version", files: app, args: at("1.*", "App/App.csproj"), after: []string{`App/App.csproj: Version="1.*"`}, rows: "App/App.csproj add reference Acme.A 1.*"},
		{name: "a range without a version", files: app, args: at("[9.0,)", "App/App.csproj"), code: ExitRefused, says: []string{"Acme.A [9.0,) is not published"}},
		{name: "an unknown version", files: app, args: at("9.9.9", "App/App.csproj"), code: ExitRefused, says: []string{"Acme.A 9.9.9 is not published in the registries App.csproj uses"}},
		{name: "an unlisted version", files: app, args: at("3.0.0", "App/App.csproj"), after: []string{`App/App.csproj: "Acme.A" Version="3.0.0"`}, rows: "App/App.csproj add reference Acme.A 3.0.0", says: []string{"warning: Acme.A 3.0.0 is unlisted"}},
		{name: "a range with only an unlisted version", files: app, args: at("[2.5,3.5]", "App/App.csproj"), after: []string{`App/App.csproj: Version="[2.5,3.5]"`}, rows: "App/App.csproj add reference Acme.A [2.5,3.5]", says: []string{"warning: Acme.A [2.5,3.5] is unlisted"}},
		{name: "an MSBuild expression", files: app, args: at("$(V)", "App/App.csproj"), code: ExitUsage, says: []string{"invalid --version"}},
		{name: "no item group", files: map[string]string{"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`}, args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written}, rows: "App/App.csproj add reference Acme.A 1.5.0"},
		{name: "a project not of the SDK", files: map[string]string{"App/App.csproj": `<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003"><PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup><ItemGroup><PackageReference Include="B"><Version>1.0.0</Version></PackageReference></ItemGroup></Project>`}, args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: Acme.A"}, rows: "App/App.csproj add reference Acme.A 1.5.0"},
		{name: "already there", files: map[string]string{"App/App.csproj": sdkProject(a)}, args: at("1.5.0", "App/App.csproj"), code: ExitRefused, says: []string{"edit refused: App.csproj already references Acme.A"}},
		{name: "already there in one target", files: map[string]string{"App/App.csproj": sdkProject(a), "Web/Web.csproj": sdkProject(b)}, args: at("1.5.0", "App/App.csproj", "Web/Web.csproj"),
			code: ExitPartial, after: []string{"Web/Web.csproj: " + written}, rows: "Web/Web.csproj add reference Acme.A 1.5.0", says: []string{"Acme.A not added to App/App.csproj: App.csproj already references Acme.A", "restore Web.csproj with --restore"}},
		{name: "an imported reference", files: with(app, "Directory.Build.props", `<Project><ItemGroup>`+a+`</ItemGroup></Project>`), args: at("1.5.0", "App/App.csproj"), code: ExitRefused, says: []string{"already references Acme.A"}},
		{name: "a GlobalPackageReference", files: map[string]string{"Directory.Packages.props": centralFile(`<GlobalPackageReference Include="Acme.A" Version="1.0.0" />`), "App/App.csproj": sdkProject("")}, args: at("1.5.0", "App/App.csproj"), code: ExitRefused, says: []string{"already references Acme.A"}},
		{name: "a new central version", files: map[string]string{"Directory.Packages.props": centralFile(""), "App/App.csproj": sdkProject(""), "Web/Web.csproj": sdkProject("")}, args: at("1.5.0", "App/App.csproj", "Web/Web.csproj"),
			after: []string{`Directory.Packages.props: <PackageVersion Include="Acme.A" Version="1.5.0" />`, `App/App.csproj: <PackageReference Include="Acme.A" />`, `Web/Web.csproj: <PackageReference Include="Acme.A" />`},
			rows:  "Directory.Packages.props add central version Acme.A 1.5.0 | App/App.csproj add reference Acme.A - | Web/Web.csproj add reference Acme.A -"},
		{name: "a central version it has", files: map[string]string{"Directory.Packages.props": centralFile(`<PackageVersion Include="Acme.A" Version="1.5.0" />`), "App/App.csproj": sdkProject("")}, args: at("1.5.0", "App/App.csproj"),
			after: []string{`App/App.csproj: <PackageReference Include="Acme.A" />`}, rows: "App/App.csproj add reference Acme.A -"},
		{name: "another central version", files: map[string]string{"Directory.Packages.props": centralFile(`<PackageVersion Include="Acme.A" Version="1.0.0" />`), "App/App.csproj": sdkProject("")}, args: at("1.5.0", "App/App.csproj"),
			code: ExitRefused, says: []string{`central version for "Acme.A" is 1.0.0`, "guget update Acme.A --version 1.5.0"}},
		{name: "a floating central version", files: map[string]string{"Directory.Packages.props": centralFile(""), "App/App.csproj": sdkProject("")}, args: at("1.*", "App/App.csproj"), code: ExitRefused, says: []string{"edit refused: "}},
		{name: "central versions turned off", files: map[string]string{"Directory.Packages.props": strings.Replace(centralFile(""), ">true<", ">false<", 1), "App/App.csproj": sdkProject("")}, args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written}, rows: "App/App.csproj add reference Acme.A 1.5.0"},
		{name: "an imported file by --kind", files: with(app, "Directory.Build.props", "<Project><ItemGroup /></Project>"), args: append(at("1.5.0", "App/App.csproj"), "--kind", "Directory.Build.props"),
			after: []string{"Directory.Build.props: " + written}, rows: "Directory.Build.props add reference Acme.A 1.5.0"},
		{name: "a file projects import as a target", files: map[string]string{"Directory.Packages.props": centralFile(""), "App/App.csproj": sdkProject("")}, args: at("1.5.0", "Directory.Packages.props"), code: ExitUsage, says: []string{"--file target is not a discovered project"}},
		{name: "source mapping that hides the version", files: with(app, "NuGet.Config", feeds.config([]string{"public", "private"}, map[string][]string{"public": {"*"}, "private": {"Acme.*"}})), args: at("1.5.0", "App/App.csproj"),
			code: ExitRefused, says: []string{"Acme.A 1.5.0 is not published"}},
		{name: "source mapping that allows it", files: with(app, "NuGet.Config", feeds.config([]string{"public", "private"}, map[string][]string{"private": {"*"}, "public": {"Acme.*"}})), args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written}, rows: "App/App.csproj add reference Acme.A 1.5.0"},
		{name: "only a folder source", files: with(app, "NuGet.Config", folder(feeds.config(nil, nil))), args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written}, rows: "App/App.csproj add reference Acme.A 1.5.0", says: []string{"Acme.A 1.5.0 was not found, and guget cannot look in local; restore may fail"}},
		{name: "a folder source that may have the version", files: with(app, "NuGet.Config", folder(feeds.config([]string{"private"}, nil))), args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written}, rows: "App/App.csproj add reference Acme.A 1.5.0", says: []string{"guget cannot look in local"}},
		{name: "a source that does not answer", files: with(app, "NuGet.Config", feeds.config([]string{"broken"}, nil)), args: at("1.5.0", "App/App.csproj"), code: ExitSource, says: []string{"no registry supplied metadata for Acme.A"}},
		{name: "a source that may have the version does not answer", files: with(app, "NuGet.Config", feeds.config([]string{"private", "broken"}, nil)), args: at("1.5.0", "App/App.csproj"), code: ExitSource, says: []string{"cannot check that Acme.A 1.5.0 is published"}},
		{name: "a lock file", files: map[string]string{"NuGet.Config": `<configuration><packageSources><clear/><add key="local" value="` + lock.URL + `/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`,
			"App/App.csproj": sdkProject(""), "App/packages.lock.json": `{"version": 1, "dependencies": {"net8.0": {}}}`}, args: at("1.5.0", "App/App.csproj"),
			after: []string{"App/App.csproj: " + written, `App/packages.lock.json: "resolved": "1.5.0"`}, rows: "App/App.csproj add reference Acme.A 1.5.0 | App/packages.lock.json update lockfile Acme.A 1.5.0"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			isolateNuGetUser(t)
			t.Setenv("NUGET_PACKAGES", t.TempDir())
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"public"}, nil))
			shape.run(t, root, "add", "Acme.A")
		})
	}
}

// An add to a file several projects import needs the version in the sources
// of each of them, targeted or not, as an update there does.
func TestAddToAnImportedFileAsksEveryImportersSources(t *testing.T) {
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("private", "New.Lib", testLeaf{Version: "2.0.0"}, testLeaf{Version: "3.0.0", Listed: listed(false)})
	feeds.add("public", "New.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "3.0.0", Listed: listed(false)})
	root := writeWorkspace(t, map[string]string{
		"Directory.Build.props": "<Project><ItemGroup /></Project>",
		"a/nuget.config":        feeds.config([]string{"private"}, nil), "a/A.csproj": sdkProject(""),
		"b/nuget.config": feeds.config([]string{"public"}, nil), "b/B.csproj": sdkProject(""),
	})
	args := []string{"add", "New.Lib", "--version", "2.0.0", "--file", "a/A.csproj", "--project", root}
	code, _, stderr := runHermetic(t, append(args, "--kind", "Directory.Build.props")...)
	if code != ExitRefused || !strings.Contains(stderr, "New.Lib 2.0.0 is not available from the NuGet sources of B.csproj") || strings.Contains(readFile(t, filepath.Join(root, "Directory.Build.props")), "New.Lib") {
		t.Errorf("code %d: %s", code, stderr)
	}
	if code, _, stderr := runHermetic(t, "add", "New.Lib", "--version", "3.0.0", "--file", "a/A.csproj", "--kind", "Directory.Build.props", "--dry-run", "--project", root); code != ExitSuccess || !strings.Contains(stderr, "New.Lib 3.0.0 is unlisted") {
		t.Errorf("an unlisted version both have: code %d: %s", code, stderr)
	}
	if code, _, stderr := runHermetic(t, args...); code != ExitSuccess {
		t.Errorf("the project's own file: code %d: %s", code, stderr)
	}
}

// A target that has the package does not stop the others in any ecosystem.
func TestAddWritesTheTargetsItCan(t *testing.T) {
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := writeWorkspace(t, map[string]string{
		"a/package.json": `{"name": "a", "dependencies": {"is-odd": "1.0.0"}}`,
		"b/package.json": `{"name": "b", "dependencies": {"ms": "1.0.0"}}`,
	})
	code, stdout, stderr := runHermetic(t, "add", "is-odd", "--version", "3.0.1", "--file", "a/package.json", "--file", "b/package.json", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitPartial || len(doc.Changed) != 1 || !strings.Contains(strings.Join(doc.Warnings, "\n"), "is-odd not added to "+filepath.Join("a", "package.json")+": ") {
		t.Errorf("code %d, %+v: %s", code, doc, stderr)
	}
	if !strings.Contains(readFile(t, filepath.Join(root, "b", "package.json")), "is-odd") {
		t.Error("b/package.json was not written")
	}
}

// A target whose registries answer and do not have the package is left and
// named when another target's registry has it. With no registry that has it,
// or one that does not answer, nothing is written.
func TestAddNamesTheTargetWhoseRegistryLacksThePackage(t *testing.T) {
	isolateEcosystemHome(t)
	has, _ := npmRegistry(t, map[string]string{"is-odd": `{"name":"is-odd","dist-tags":{"latest":"3.0.1"},"versions":{"3.0.1":{}}}`})
	lacks, _ := npmRegistry(t, nil)
	down, _ := npmRegistry(t, map[string]string{"is-odd": ""})
	for _, tc := range []struct {
		name, a, b string
		code       ExitCode
		says       string
	}{
		{"one lacks it", has.URL, lacks.URL, ExitPartial, "is-odd not added to b/package.json: is-odd 3.0.1 is not published in the registries b uses"},
		{"both lack it", lacks.URL, lacks.URL, ExitSource, "no registry supplied metadata for is-odd: "},
		{"one does not answer", has.URL, down.URL, ExitSource, "no registry supplied metadata for is-odd: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeWorkspace(t, map[string]string{
				"a/package.json": `{"name": "a", "dependencies": {}}`, "a/.npmrc": "registry=" + tc.a + "/\n",
				"b/package.json": `{"name": "b", "dependencies": {}}`, "b/.npmrc": "registry=" + tc.b + "/\n",
			})
			code, _, stderr := runHermetic(t, "add", "is-odd", "--version", "3.0.1", "--file", "a/package.json", "--file", "b/package.json", "--project", root)
			if code != tc.code || !strings.Contains(filepath.ToSlash(stderr), tc.says) {
				t.Errorf("code %d, want %d: %s", code, tc.code, stderr)
			}
			if got := manifestsWith(t, root, "is-odd", "a", "b"); (got == "a") != (code == ExitPartial) || strings.Contains(got, "b") {
				t.Errorf("written to %q", got)
			}
		})
	}
}
