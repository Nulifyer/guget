package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui/text"
)

// packagesConfigFeed has what the packages.config tests list: Core.Lib with a
// vulnerable version and a newest one that net48 cannot use, Held.Lib and
// Old.Lib, which need it, and Dev.Tool.
func packagesConfigFeed(t *testing.T) *goldenFeed {
	t.Helper()
	net45, modern := []string{".NETFramework4.5"}, []string{"net10.0"}
	return newGoldenFeed(t, []goldenFeedPackage{
		{id: "Core.Lib", description: "The base.", authors: "Fake", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net45, vulnerable: 3, assembly: true},
			{version: "1.5.0", frameworks: net45, assembly: true},
			{version: "2.0.0", frameworks: modern},
		}},
		{id: "Held.Lib", description: "Held back.", authors: "Fake", versions: []goldenFeedVersion{
			{version: "1.0.5", frameworks: net45, deps: map[string]string{"Core.Lib": "1.0.0", "Not.Listed": "1.0.0"}},
			{version: "1.1.0", frameworks: net45, deps: map[string]string{"Core.Lib": "1.0.0"}},
			{version: "2.0.0", frameworks: net45},
		}},
		{id: "Old.Lib", description: "Deprecated.", authors: "Fake", versions: []goldenFeedVersion{
			{version: "3.0.0", frameworks: net45, deprecation: "Use Core.Lib.", deps: map[string]string{"Held.Lib": "1.0.0"}},
		}},
		{id: "Dev.Tool", description: "A build tool.", authors: "Fake", versions: []goldenFeedVersion{
			{version: "4.0.0"}, {version: "4.1.0"},
		}},
	}, false)
}

const packagesConfigText = `<?xml version="1.0" encoding="utf-8"?>
<packages>
  <package id="Core.Lib" version="1.0.0" targetFramework="net45" />
  <package id="Dev.Tool" version="4.0.0" targetFramework="net48" developmentDependency="true" />
  <package id="Held.Lib" version="1.0.5" targetFramework="net48" allowedVersions="[1.0,2.0)" />
  <package id="Old.Lib" version="3.0.0" targetFramework="net48" />
</packages>
`

const oldStyleProject = `<?xml version="1.0" encoding="utf-8"?>
<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup>
  <ItemGroup>
    <Reference Include="Core.Lib"><HintPath>..\packages\Core.Lib.1.0.0\lib\net45\Core.Lib.dll</HintPath></Reference>
    <None Include="packages.config" />
  </ItemGroup>
</Project>
`

// packagesConfigWorkspace is Web.csproj with its packages in packages.config
// and its source in NuGet.Config.
func packagesConfigWorkspace(t *testing.T) (root, project string) {
	t.Helper()
	root = nugetWorkspace(t, packagesConfigFeed(t).indexURL())
	project = writeCLIProject(t, root, "Web", oldStyleProject)
	mustWriteFile(t, filepath.Join(root, "Web", "packages.config"), packagesConfigText)
	return root, project
}

func nugetWorkspace(t *testing.T, feedIndex string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, ".nuget"))
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", filepath.Join(home, "machine"))
	t.Setenv("ProgramFiles(x86)", filepath.Join(home, "machine"))
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="fake" value="`+feedIndex+`"/></packageSources></configuration>`)
	return root
}

// nothingWritten fails when a file of the workspace is not as it was.
func nothingWritten(t *testing.T, root string) func() {
	t.Helper()
	read := func() map[string]string {
		files := map[string]string{}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files[path] = readText(t, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := read()
	return func() {
		t.Helper()
		if after := read(); !maps.Equal(before, after) {
			t.Fatalf("the workspace changed:\n%v", after)
		}
	}
}

func listsRows(t *testing.T, want ExitCode, args ...string) (listDocument, string) {
	t.Helper()
	code, stdout, stderr := runHermetic(t, append(args, "--format", "json")...)
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || code != want {
		t.Fatalf("%v: code %d, want %d, %v\n%s\n%s", args, code, want, err, stdout, stderr)
	}
	return doc, stderr
}

func TestListShowsPackagesConfig(t *testing.T) {
	root, project := packagesConfigWorkspace(t)
	doc, stderr := listsRows(t, ExitSuccess, "list", "--metadata", "--project", root)
	if stderr != "" || len(doc.Warnings) != 0 {
		t.Errorf("warnings %q, stderr %q", doc.Warnings, stderr)
	}
	config := filepath.Join(root, "Web", "packages.config")
	want := map[string]string{
		// requested, resolved, update target, latest stable, held, role, vulnerable, deprecated
		"Core.Lib": "1.0.0 1.0.0 1.5.0 2.0.0 false - true false",
		"Dev.Tool": "4.0.0 4.0.0 4.1.0 4.1.0 false dev false false",
		"Held.Lib": "1.0.5 1.0.5 1.1.0 2.0.0 true - false false",
		"Old.Lib":  "3.0.0 3.0.0 - 3.0.0 false - false true",
	}
	if len(doc.Packages) != len(want) {
		t.Fatalf("packages = %+v", doc.Packages)
	}
	for _, row := range doc.Packages {
		or := func(s *string) string { return cmp.Or(deref(s), "-") }
		got := fmt.Sprint(or(row.RequestedExpression), " ", or(row.ResolvedVersion), " ", or(row.UpdateTarget), " ", or(row.LatestStable), " ",
			row.Held, " ", or(row.Role), " ", *row.Vulnerable, " ", *row.Deprecated)
		if got != want[row.Package] {
			t.Errorf("%s: %s, want %s", row.Package, got, want[row.Package])
		}
		if !row.Direct || !row.EditSupported || deref(row.EditReason) != "" || deref(row.Kind) != "packages.config" ||
			row.ProjectPath != project || deref(row.VersionOwner) != config || deref(row.TargetFramework) != "net48" {
			t.Errorf("%s: %+v", row.Package, row)
		}
	}
	doc, _ = listsRows(t, ExitSuccess, "show", "Held.Lib", "--project", root)
	if len(doc.Packages) != 1 || doc.Packages[0].Package != "Held.Lib" {
		t.Errorf("show = %+v", doc.Packages)
	}
}

func TestWhyAndGraphReadPackagesConfig(t *testing.T) {
	root, _ := packagesConfigWorkspace(t)
	code, stdout, stderr := runHermetic(t, "why", "Core.Lib", "--project", root)
	for _, path := range []string{"\tCore.Lib 1.0.0\n", "\tHeld.Lib 1.0.5 > Core.Lib 1.0.0\n", "\tOld.Lib 3.0.0 > Held.Lib 1.0.5 > Core.Lib 1.0.0\n"} {
		if code != ExitSuccess || !strings.Contains(stdout, path) {
			t.Errorf("why: code %d lacks %q:\n%s%s", code, path, stdout, stderr)
		}
	}
	code, stdout, stderr = runHermetic(t, "graph", "--project", root)
	if code != ExitSuccess || strings.Count(stdout, "\tdirect\t") != 4 || strings.Contains(stdout, "Not.Listed") {
		t.Errorf("graph: code %d\n%s%s", code, stdout, stderr)
	}
}

func TestPackagesConfigRestoreIsRefused(t *testing.T) {
	root, _ := packagesConfigWorkspace(t)
	unchanged := nothingWritten(t, root)
	for _, args := range [][]string{
		{"restore"},
		{"restore", "--file", "Web/Web.csproj"},
	} {
		code, stdout, stderr := runHermetic(t, append(args, "--project", root)...)
		if code != ExitRefused || !strings.Contains(stderr, "packages.config") {
			t.Errorf("%v: code %d\n%s%s", args, code, stdout, stderr)
		}
	}
	unchanged()
}

// NuGet ignores a packages.config beside a project with PackageReference
// items, so guget lists nothing from it, even when it is not valid, and says
// so once.
func TestPackagesConfigBesidePackageReferences(t *testing.T) {
	root, _ := packagesConfigWorkspace(t)
	mixed := writeCLIProject(t, root, "Mixed", `<Project><PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup><ItemGroup><PackageReference Include="Core.Lib" Version="1.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "Mixed", "packages.Mixed.config"), `<packages><package id="Core.Lib" version="x" /><package id="Dev.Tool" version="4.0.0" /></packages>`)
	writeAssetsFile(t, mixed, assetsTarget{framework: "net48", refs: map[string]string{"Core.Lib": "1.0.0"}, libraries: map[string]map[string]string{"Core.Lib/1.0.0": nil}})
	doc, _ := listsRows(t, ExitSuccess, "list", "--project", root)
	var got []string
	for _, row := range doc.Packages {
		if row.ProjectPath == mixed {
			got = append(got, fmt.Sprint(row.Package, " ", filepath.Base(deref(row.VersionOwner)), " ", row.EditSupported))
		}
	}
	if want := []string{"Core.Lib Mixed.csproj true"}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q", got)
	}
	if len(doc.Warnings) != 1 || !strings.HasSuffix(filepath.ToSlash(doc.Warnings[0]), "/Mixed/packages.Mixed.config: not read because Mixed.csproj uses PackageReference") {
		t.Errorf("warnings = %q", doc.Warnings)
	}
	code, stdout, stderr := runHermetic(t, "graph", "--file", "Mixed/Mixed.csproj", "--project", root)
	if code != ExitSuccess || !strings.Contains(stdout, "Core.Lib") || strings.Contains(stdout, "Dev.Tool") {
		t.Errorf("graph: code %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runHermetic(t, "why", "Dev.Tool", "--project", root)
	if !strings.Contains(stdout, "Web.csproj") || strings.Contains(stdout, "Mixed.csproj") {
		t.Errorf("why: code %d\n%s%s", code, stdout, stderr)
	}
	code, _, stderr = runHermetic(t, "add", "Dev.Tool", "--file", "Mixed/Mixed.csproj", "--project", root)
	if text := readText(t, mixed); code != ExitSuccess || !strings.Contains(text, `Include="Dev.Tool" Version="4.1.0"`) {
		t.Fatalf("add: code %d %s\n%s", code, stderr, text)
	}
	code, _, stderr = runHermetic(t, "update", "Core.Lib", "--project", root)
	if text := readText(t, mixed); code != ExitSuccess || !strings.Contains(text, `Include="Core.Lib" Version="1.5.0"`) || !strings.Contains(readText(t, filepath.Join(root, "Web", "packages.config")), `id="Core.Lib" version="1.5.0"`) {
		t.Fatalf("update: code %d %s\n%s", code, stderr, text)
	}
	// restore leaves Web.csproj to other tools and says so.
	_, stdout, stderr = runHermetic(t, "restore", "--project", root)
	if strings.Contains(stdout, "Web.csproj") || !strings.Contains(stdout, "Mixed.csproj") || !strings.Contains(stderr, "Web.csproj: dotnet restore does not restore packages.config") {
		t.Fatalf("restore:\n%s%s", stdout, stderr)
	}
}

// A packages.config NuGet ignores does not hold back the projects its own
// project references.
func TestIgnoredPackagesConfigDoesNotHoldLinkedProjects(t *testing.T) {
	root := nugetWorkspace(t, packagesConfigFeed(t).indexURL())
	mixed := writeCLIProject(t, root, "Mixed", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Dev.Tool" Version="4.0.0" /><ProjectReference Include="..\Lib\Lib.csproj" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "Mixed", "packages.config"), packagesConfigText)
	lib := writeCLIProject(t, root, "Lib", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Core.Lib" Version="1.0.0" /></ItemGroup></Project>`)
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if text := readText(t, lib); code != ExitSuccess || !strings.Contains(text, `Version="1.5.0"`) || strings.Contains(stderr, "stays at") || strings.Contains(stderr, "read-only") {
		t.Fatalf("code %d %s\n%s", code, stderr, text)
	}
	if text := readText(t, mixed); !strings.Contains(text, `Include="Dev.Tool" Version="4.1.0"`) {
		t.Fatalf("Mixed.csproj:\n%s", text)
	}
}

func TestPackagesConfigWarnings(t *testing.T) {
	root, _ := packagesConfigWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "tools", "packages.config"), `<packages />`)
	doc, _ := listsRows(t, ExitSuccess, "list", "--project", root)
	if len(doc.Warnings) != 1 || !strings.HasSuffix(filepath.ToSlash(doc.Warnings[0]), "/tools/packages.config: no project here uses it; not read") {
		t.Errorf("warnings = %q", doc.Warnings)
	}
	mustWriteFile(t, filepath.Join(root, "Web", "packages.config"), `<packages><package id="Core.Lib" version="x" /><package id="Dev.Tool" version="4.0.0" /></packages>`)
	doc, _ = listsRows(t, ExitPartial, "list", "--project", root)
	if len(doc.Packages) != 1 || !strings.Contains(strings.Join(doc.Warnings, "\n"), `not all read: Core.Lib has no valid version: "x"`) {
		t.Errorf("packages %+v, warnings %q", doc.Packages, doc.Warnings)
	}
}

func TestPackagesConfigFramesGolden(t *testing.T) {
	for _, f := range []struct {
		name string
		keys []string
		pkg  string
	}{
		{"packages-config-vulnerable-140x40", nil, "Core.Lib"},
		{"packages-config-held-140x40", nil, "Held.Lib"},
		{"packages-config-update-140x40", []string{"u"}, "Dev.Tool"},
		{"packages-config-graph-140x40", []string{"T"}, "Core.Lib"},
		{"packages-config-search-140x40", []string{"/", "text:Lib"}, "Core.Lib"},
	} {
		t.Run(f.name, func(t *testing.T) {
			root, _ := packagesConfigWorkspace(t)
			g := newGoldenApp(t, root, 140, 40)
			g.selectProject("Web.csproj")
			g.selectPackage(f.pkg)
			g.press(f.keys...)
			assertGolden(t, "nuget-state-frames/"+f.name+".ans", g.frame(), stripFrame)
		})
	}
}

func TestPackagesConfigKeys(t *testing.T) {
	root, project := packagesConfigWorkspace(t)
	config := filepath.Join(root, "Web", "packages.config")
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("Web.csproj")
	g.selectPackage("Core.Lib")
	for _, step := range []struct{ key, want string }{
		{"d", "Not removed: Held.Lib 1.0.5 needs Core.Lib >=1.0.0"},
		{"r", "Not restored: Web.csproj: dotnet restore does not restore packages.config"},
		{"R", "Not restored: Web.csproj: dotnet restore does not restore packages.config"},
		{"u", "✓ Updated Core.Lib to 1.5.0"},
	} {
		g.press(step.key)
		if status := filepath.ToSlash(g.m.ctx.StatusLine); g.m.activeOverlay() != nil || !strings.Contains(status, step.want) {
			t.Errorf("%s: status %q lacks %q", step.key, status, step.want)
		}
	}
	if text := readText(t, project); !strings.Contains(text, `Include="Core.Lib, Version=1.5.0.0, Culture=neutral`) || !strings.Contains(text, `<HintPath>..\packages\Core.Lib.1.5.0\lib\net45\Core.Lib.dll</HintPath>`) {
		t.Errorf("u wrote:\n%s", text)
	}
	g.press("ctrl+u", "y")
	if text := readText(t, config); !strings.Contains(text, `"Dev.Tool" version="4.1.0"`) || !strings.Contains(text, `"Held.Lib" version="1.1.0"`) || strings.Count(statusRow(g.m), "restore with nuget.exe or Visual Studio") != 1 {
		t.Errorf("ctrl+u: status %q\n%s", g.m.ctx.StatusLine, text)
	}
}

// The footer offers r/R only where guget restores a project: not in a
// workspace of packages.config projects alone.
func TestPackagesConfigFooterLeavesRestoreOut(t *testing.T) {
	offers := func(m *App) bool {
		return slices.ContainsFunc(m.panelFooterKeys(focusPackages), func(pair kv) bool { return pair.k == "r/R" })
	}
	root, _ := packagesConfigWorkspace(t)
	if g := newGoldenApp(t, root, 140, 40); offers(g.m) {
		t.Error("the footer offers r/R where every project uses packages.config")
	}
	writeCLIProject(t, root, "Sdk", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	if g := newGoldenApp(t, root, 140, 40); !offers(g.m) {
		t.Error("the footer lacks r/R beside a project guget restores")
	}
}

// A packages.config project whose packages folder lacks a listed package is
// named on the status row without a key, and in the CLI's warning, until a load
// finds the folder. Its files, its content files too, are not what r restores.
func TestPackagesConfigRestoreNote(t *testing.T) {
	content := contentVersions(map[string]string{"content/old.txt": "1"}, map[string]string{"content/new.txt": "2", "content/more.css": "2"})
	restore := func(t *testing.T, root string, folders ...string) {
		for _, folder := range folders {
			mustWriteFile(t, filepath.Join(root, "packages", folder, "x.nupkg"), "x")
		}
	}
	workspace := func(t *testing.T, sdk bool, folders ...string) string {
		root := nugetWorkspace(t, configFeed(t, content))
		project, _ := madeUpProject(t, root, "A.Lib")
		webProject(t, project, "    <Content Include=\"old.txt\" />\n")
		mustWriteFile(t, filepath.Join(filepath.Dir(project), "old.txt"), "1")
		if sdk {
			writeCLIProject(t, root, "Sdk", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A.Lib" Version="1.0.0" /></ItemGroup></Project>`)
		}
		restore(t, root, folders...)
		return root
	}
	app := func(t *testing.T, root string) *goldenApp {
		g := newGoldenApp(t, root, 200, 40)
		g.selectProject("All Projects")
		g.selectPackage("A.Lib")
		return g
	}
	const elsewhere = "App.csproj: restore with nuget.exe or Visual Studio"
	note := func(t *testing.T, g *goldenApp, want string) {
		t.Helper()
		if got := text.Strip(g.m.pendingRestoreNote()); got != want {
			t.Errorf("the note is %q, want %q", got, want)
		}
	}
	for _, c := range []struct {
		name          string
		folders       []string
		args, keys    []string
		before, after string
	}{
		{"update", []string{"A.Lib.1.0.0"}, []string{"update", "A.Lib"}, []string{"u"}, "", elsewhere},
		{"bulk", []string{"A.Lib.1.0.0"}, []string{"update"}, []string{"ctrl+u", "y"}, "", elsewhere},
		{"on disk", []string{"A.Lib.1.0.0", "a.lib.2.0.0"}, []string{"update", "A.Lib"}, []string{"u"}, "", ""},
		{"bulk, on disk", []string{"A.Lib.1.0.0", "A.Lib.2.0.0"}, []string{"update"}, []string{"ctrl+u", "y"}, "", ""},
		{"never restored", nil, []string{"update", "A.Lib"}, []string{"u"}, elsewhere, elsewhere},
		{"same version", []string{"a.LIB.1.0", "A.Lib.2.0.0.0"}, []string{"update", "A.Lib"}, []string{"u"}, "", ""},
		{"remove", nil, []string{"remove", "A.Lib"}, []string{"d", "y"}, elsewhere, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, more := range [][]string{{"--dry-run"}, nil} {
				root := workspace(t, false, c.folders...)
				code, stdout, stderr := runHermetic(t, append(append(slices.Clone(c.args), "--project", root), more...)...)
				if got := strings.Count(stderr, "warning: "+elsewhere); code != ExitSuccess || got != strings.Count(c.after, elsewhere) {
					t.Errorf("%v: code %d, %d warnings\n%s%s", more, code, got, stdout, stderr)
				}
			}
			root := workspace(t, false, c.folders...)
			g := app(t, root)
			note(t, g, c.before)
			g.press(c.keys...)
			note(t, g, c.after)
			if row := statusRow(g.m); strings.Count(row, "restore") != strings.Count(c.after, elsewhere) {
				t.Errorf("status row %q", row)
			}
			if logged := strings.Contains(g.logged(), "restore with"); logged && c.after == "" {
				t.Errorf("the log says to restore:\n%s", g.logged())
			}
			if c.after == "" {
				return
			}
			// The row says it once at any width, on the left when the note has
			// no room.
			for _, width := range []int{80, 100, 200} {
				g.m.ctx.Width = width
				row := statusRow(g.m)
				if strings.Count(row, "restore with nuget.exe or Visual Studio") != 1 || strings.Contains(row, "App.csproj") != (width > 80) || !strings.HasPrefix(row, "  ✓ Updated") {
					t.Errorf("width %d: %q", width, row)
				}
			}
			for _, key := range []string{"r", "R"} {
				g.press(key)
				if status := g.m.ctx.StatusLine; strings.Count(status, "does not restore packages.config") != 1 || g.m.ctx.Restoring {
					t.Errorf("%s: status %q", key, status)
				}
			}
			restore(t, root, "A.Lib.2.0.0")
			g.press("ctrl+r")
			note(t, g, "")
		})
	}
	t.Run("mixed", func(t *testing.T) {
		root := workspace(t, true)
		g := app(t, root)
		g.press("u")
		note(t, g, "1 edited file not restored · r · "+elsewhere)
		// r ran, with no dotnet: its result alone.
		g.handle(restoreResultMsg{projects: 1, only: "Sdk.csproj", covered: g.m.pendingRestoreChanges, doneManifests: []string{filepath.Join(root, "Sdk", "Sdk.csproj")}})
		note(t, g, elsewhere)
	})
}

// --include-pinned is named only for a hold it moves.
func TestPackagesConfigIncludePinnedHintIsTrue(t *testing.T) {
	packages := configPackages{Packages: []configPackage{madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil)}}
	const byHand = "Guget cannot rewrite the range of A.Lib; edit by hand to go past it"
	for _, c := range []struct {
		name, allowed string
		reference     bool
		want          string
	}{
		{"allowedVersions", "[1.0,2.0)", false, byHand},
		{"exact allowedVersions", "[1.0.0]", false, byHand},
		{"floating allowedVersions", "1.*", false, byHand},
		{"PackageReference range", "[1.0,2.0)", true, byHand},
		{"PackageReference pin", "[1.0.0]", true, "pass --include-pinned to update them"},
		{"PackageReference float", "1.*", true, "pass --include-pinned to update them"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, packages))
			if c.reference {
				writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A.Lib" Version="`+c.allowed+`" /></ItemGroup></Project>`)
			} else {
				_, config := madeUpProject(t, root, "A.Lib")
				editText(t, config, `targetFramework="net48"`, `targetFramework="net48" allowedVersions="`+c.allowed+`"`)
			}
			unchanged := nothingWritten(t, root)
			_, _, stderr := runHermetic(t, "update", "--project", root)
			if strings.Count(stderr, c.want) != 1 || strings.Contains(stderr, "--include-pinned") != (c.want != byHand) {
				t.Errorf("want %q:\n%s", c.want, stderr)
			}
			unchanged()
			for _, args := range [][]string{{}, {"--include-pinned"}} {
				_, _, stderr = runHermetic(t, append([]string{"update", "A.Lib", "--dry-run", "--project", root}, args...)...)
				if strings.Contains(stderr, "pass --include-pinned") != (c.want != byHand && len(args) == 0) {
					t.Errorf("update A.Lib %v:\n%s", args, stderr)
				}
			}
		})
	}
}
