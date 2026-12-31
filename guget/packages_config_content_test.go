package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// webProject gives the project file madeUpProject wrote the type of a web
// application, and items.
func webProject(t *testing.T, project, items string) {
	t.Helper()
	editText(t, project, "</TargetFrameworkVersion>", "</TargetFrameworkVersion><RootNamespace>My.App</RootNamespace><ProjectTypeGuids>{349C5851-65DF-11DA-9384-00065B846F21}</ProjectTypeGuids>")
	editText(t, project, `    <None Include="packages.config" />`, items+`    <None Include="packages.config" />`)
}

func contentVersions(old, new map[string]string) configPackages {
	packages := []configPackage{madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil)}
	packages[0].Texts, packages[1].Texts = old, new
	return configPackages{Packages: packages}
}

// A content file the user changed stays, with one warning that names it, and
// so does its item. Not compared with Visual Studio.
func TestPackagesConfigKeepsAChangedContentFile(t *testing.T) {
	packages := contentVersions(
		map[string]string{"content/both.txt": "1", "content/old.txt": "1", "content/clean.txt": "1", "content/eol.txt": "a\r\nb\r\n"},
		map[string]string{"content/both.txt": "2", "content/new.txt": "2"})
	root := nugetWorkspace(t, configFeed(t, packages))
	project, config := madeUpProject(t, root, "A.Lib")
	webProject(t, project, "    <Content Include=\"both.txt\" />\n    <Content Include=\"clean.txt\" />\n    <Content Include=\"eol.txt\" />\n    <Content Include=\"old.txt\" />\n")
	dir := filepath.Dir(project)
	for file, text := range map[string]string{"both.txt": "mine", "old.txt": "mine", "new.txt": "there before", "clean.txt": "1", "eol.txt": "a\nb\n"} {
		mustWriteFile(t, filepath.Join(dir, file), text)
	}
	code, stdout, stderr := runHermetic(t, "update", "A.Lib", "--project", root)
	if code != ExitSuccess || !strings.Contains(readText(t, config), `version="2.0.0"`) {
		t.Fatalf("code %d\n%s%s", code, stdout, stderr)
	}
	for _, file := range []string{"both.txt", "old.txt", "new.txt"} {
		if strings.Count(stderr, "A.Lib 2.0.0: "+file+" changed, kept") != 1 {
			t.Errorf("no one warning of %s:\n%s", file, stderr)
		}
	}
	files := folderFiles(t, dir)
	if files["both.txt"] != "mine" || files["old.txt"] != "mine" || files["new.txt"] != "there before" {
		t.Errorf("a changed file was written: %q", files)
	}
	for _, file := range []string{"clean.txt", "eol.txt"} {
		if _, there := files[file]; there || strings.Contains(files["App.csproj"], file) || !strings.Contains(stdout, "delete file") {
			t.Errorf("%s stays:\n%s%s", file, stdout, files["App.csproj"])
		}
	}
	if !strings.Contains(files["App.csproj"], `<Content Include="both.txt" />`) || !strings.Contains(files["App.csproj"], `<Content Include="old.txt" />`) {
		t.Errorf("the item of a kept file went:\n%s", files["App.csproj"])
	}
}

// The items of the files an update brings: that of the file each takes the
// place of, Compile for a source file, and Content for the rest of a web
// application. Not compared with Visual Studio.
func TestPackagesConfigContentItems(t *testing.T) {
	packages := contentVersions(
		map[string]string{"content/Scripts/a-1.0.0.js": "1", "content/note.txt": "1"},
		map[string]string{"content/Scripts/a-2.0.0.js": "2", "content/Scripts/a-2.0.0.min.js": "2", "content/App_Start/Start.cs.pp": "namespace $rootnamespace$; // $$5", "content/globbed.html": "2", "content/note.txt": "2", "content/app.config": "not for a web project"})
	root := nugetWorkspace(t, configFeed(t, packages))
	project, _ := madeUpProject(t, root, "A.Lib")
	webProject(t, project, "    <Content Include=\"*.html\" />\n    <EmbeddedResource Include=\"scripts\\A-1.0.0.js\" />\n    <None Include=\"note.txt\" />\n")
	dir := filepath.Dir(project)
	mustWriteFile(t, filepath.Join(dir, "Scripts", "a-1.0.0.js"), "1")
	mustWriteFile(t, filepath.Join(dir, "note.txt"), "1")
	code, stdout, stderr := runHermetic(t, "update", "A.Lib", "--project", root)
	files := folderFiles(t, dir)
	if code != ExitSuccess || files["App_Start/Start.cs"] != "namespace My.App; // $5" || files["note.txt"] != "2" || files["app.config"] != "" || strings.Count(stdout, "create file") != 4 {
		t.Errorf("code %d\n%s%s\n%q", code, stdout, stderr, files)
	}
	text := files["App.csproj"]
	for _, item := range []string{`<Compile Include="App_Start\Start.cs" />`, `<EmbeddedResource Include="Scripts\a-2.0.0.js" />`, `<Content Include="Scripts\a-2.0.0.min.js" />`, `<None Include="note.txt" />`, `<Content Include="*.html" />`} {
		if strings.Count(text, item) != 1 {
			t.Errorf("no %s:\n%s", item, text)
		}
	}
	if strings.Contains(text, "globbed") || strings.Contains(strings.ToLower(text), "a-1.0.0") {
		t.Errorf("items:\n%s", text)
	}
}

// The items of new files are those of the Visual Studio samples
// 19-content-types, and None for a kind they have not. A web application's
// None files turn to Content where they are, each before the last. The values
// of the tokens are those of 04-content-library.
func TestPackagesConfigContentTypes(t *testing.T) {
	packages := contentVersions(nil, map[string]string{
		"content/a.CSS": "2", "content/a.map": "2", "content/a.xsd": "2", "content/a.cs": "2", "content/a.resx": "2", "content/a.ts": "2",
		"content/a.unknown": "2", "content/LICENSE": "2", "content/B.cs.pp": "$ProjectName$ $filename$ $TargetFrameworkMoniker$",
	})
	const (
		compiled = "    <Compile Include=\"a.cs\">\n      <DependentUpon>a.xsd</DependentUpon>\n    </Compile>\n    <Compile Include=\"B.cs\" />\n"
		schema   = "    <None Include=\"a.xsd\">\n      <SubType>Designer</SubType>\n    </None>\n"
		style    = "    <Content Include=\"a.CSS\" />\n"
		rest     = "  <ItemGroup>\n    <TypeScriptCompile Include=\"a.ts\" />\n  </ItemGroup>\n"
	)
	for _, c := range []struct {
		name  string
		web   bool
		items []string
	}{
		{"library", false, []string{compiled, style, rest, `<EmbeddedResource Include="a.resx" />`,
			"    <None Include=\"a.map\" />\n    <None Include=\"a.unknown\" />\n" + schema + "    <None Include=\"LICENSE\" />\n"}},
		{"web", true, []string{compiled, style, rest, `<EmbeddedResource Include="a.resx" />`,
			"    <Content Include=\"LICENSE\" />\n    <Content Include=\"a.unknown\" />\n    <Content Include=\"a.map\" />\n" + schema}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, packages))
			project, _ := madeUpProject(t, root, "A.Lib")
			if c.web {
				webProject(t, project, "")
			}
			before := readText(t, project)
			code, stdout, stderr := runHermetic(t, "update", "A.Lib", "--project", root)
			files := folderFiles(t, filepath.Dir(project))
			if code != ExitSuccess || files["B.cs"] != "App App.csproj .NETFramework,Version=v4.8" {
				t.Errorf("code %d, B.cs %q\n%s%s", code, files["B.cs"], stdout, stderr)
			}
			for _, items := range c.items {
				if strings.Count(files["App.csproj"], items) != 1 {
					t.Errorf("no\n%s\nin\n%s", items, files["App.csproj"])
				}
			}
			code, _, stderr = runHermetic(t, "remove", "A.Lib", "--project", root)
			files = folderFiles(t, filepath.Dir(project))
			if code != ExitSuccess || len(files) != 1 || strings.Contains(files["App.csproj"], "Content") || len(files["App.csproj"]) >= len(before) {
				t.Errorf("remove: code %d %s\n%q", code, stderr, files)
			}
		})
	}
}

// What only Visual Studio does is said once, on the status row after u, and
// in the bulk update's log.
func TestPackagesConfigWarningInTheTUI(t *testing.T) {
	packages := configPackages{Packages: []configPackage{madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil, "tools/install.ps1")}}
	const warning = "A.Lib 2.0.0: install.ps1 not run"
	for _, keys := range [][]string{{"u"}, {"ctrl+u", "y"}} {
		root := nugetWorkspace(t, configFeed(t, packages))
		_, config := madeUpProject(t, root, "A.Lib")
		g := newGoldenApp(t, root, 200, 40)
		g.selectProject("All Projects")
		g.selectPackage("A.Lib")
		g.press(keys...)
		if status := g.m.ctx.StatusLine; !strings.Contains(status, warning) || !strings.HasPrefix(status, "▲ ") {
			t.Errorf("%v: status %q", keys, status)
		}
		if !strings.Contains(readText(t, config), `version="2.0.0"`) {
			t.Errorf("%v wrote nothing", keys)
		}
	}
	packages.Packages = append(packages.Packages, madeUp("B.Lib", "1.0.0", nil), madeUp("B.Lib", "2.0.0", nil, "tools/install.ps1"))
	root := nugetWorkspace(t, configFeed(t, packages))
	madeUpProject(t, root, "A.Lib", "B.Lib")
	g := newGoldenApp(t, root, 200, 40)
	g.selectProject("All Projects")
	g.press("ctrl+u", "y")
	for _, note := range []string{warning, "B.Lib 2.0.0: install.ps1 not run"} {
		if !strings.Contains(g.logged(), note) {
			t.Errorf("the log lacks %q:\n%s", note, g.logged())
		}
	}
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "2 warnings, l for logs") {
		t.Errorf("two warnings: status %q", status)
	}
}

// A package's content files are one line and one row for each operation when
// there are more than three; JSON lists each.
func TestPackagesConfigFoldsContentFiles(t *testing.T) {
	old, now := map[string]string{"content/one.txt": "1"}, map[string]string{"content/web.config.transform": "<configuration><a /></configuration>"}
	for i := range 5 {
		old[fmt.Sprintf("content/old%d.txt", i)], old[fmt.Sprintf("content/both%d.txt", i)] = "1", "1"
		now[fmt.Sprintf("content/new%d.txt", i)], now[fmt.Sprintf("content/both%d.txt", i)] = "2", "2"
		now[fmt.Sprintf("content/more%d.txt", i)] = "2"
	}
	few := configPackages{Packages: []configPackage{madeUp("B.Lib", "1.0.0", nil), madeUp("B.Lib", "2.0.0", nil)}}
	few.Packages[1].Texts = map[string]string{"content/b.txt": "2"}
	packages := contentVersions(old, now)
	packages.Packages = append(packages.Packages, few.Packages...)
	workspace := func(t *testing.T) string {
		root := nugetWorkspace(t, configFeed(t, packages))
		project, _ := madeUpProject(t, root, "A.Lib", "B.Lib")
		webProject(t, project, "")
		for file, text := range old {
			mustWriteFile(t, filepath.Join(filepath.Dir(project), filepath.Base(file)), text)
		}
		return root
	}
	const folded = "A.Lib 2.0.0: 10 files created, 6 deleted, 5 changed in App"
	for _, args := range [][]string{{"A.Lib"}, {}} {
		root := workspace(t)
		update := append(append([]string{"update"}, args...), "--project", root)
		code, stdout, _ := runHermetic(t, append(update, "--dry-run", "--format", "json")...)
		operations := map[string]int{}
		for _, row := range decodePlan(t, stdout).Changes {
			if row.Package == "A.Lib" {
				operations[row.Operation]++
			}
		}
		if code != ExitSuccess || operations["create file"] != 11 || operations["delete file"] != 6 || operations["change file"] != 5 || operations["update version"] != 2 {
			t.Errorf("%v: JSON rows %v", args, operations)
		}
		code, stdout, stderr := runHermetic(t, append(update, "--format", "table")...)
		if code != ExitSuccess || strings.Count(stderr, "update: "+folded+"\n") != 1 || strings.Contains(stderr, "both1.txt") {
			t.Errorf("%v: code %d\n%s", args, code, stderr)
		}
		app := filepath.Join(root, "App")
		for _, line := range []string{"created " + filepath.Join(app, "web.config"), "changed " + filepath.Join(app, "App.csproj"), "changed " + filepath.Join(app, "packages.config")} {
			if strings.Count(stderr, "update: "+line+"\n") != 1 {
				t.Errorf("%v: no one line %q:\n%s", args, line, stderr)
			}
		}
		if len(args) == 0 && !strings.Contains(stderr, "update: created "+filepath.Join(app, "b.txt")) {
			t.Errorf("no line of the one file of B.Lib:\n%s", stderr)
		}
		var rows []string
		for _, line := range strings.Split(stdout, "\n") {
			if fields := strings.Fields(line); strings.Contains(line, " files in App") {
				rows = append(rows, strings.Join(fields, " "))
			}
		}
		slices.Sort(rows)
		if want := []string{"change file A.Lib 2.0.0 5 files in App", "create file A.Lib 2.0.0 10 files in App", "delete file A.Lib 2.0.0 6 files in App"}; !slices.Equal(rows, want) {
			t.Errorf("%v: rows %q, want %q\n%s", args, rows, want, stdout)
		}
	}
	g := newGoldenApp(t, workspace(t), 200, 40)
	g.selectProject("All Projects")
	g.press("ctrl+u", "y")
	if log := g.logged(); strings.Count(log, folded) != 1 || strings.Contains(log, "both1.txt") || !strings.Contains(log, "created App/web.config") || !strings.Contains(log, "Saved App/packages.config, App/App.csproj: ") {
		t.Errorf("log:\n%s", log)
	}
}

const signedToken = "30ad4fe6b2a6aeed"

// signed is madeUp with a strong name, and an assembly that refers to refers,
// each "Name 1.0.0.0" and strong-named too.
func signed(id, version string, refers ...string) configPackage {
	p := madeUp(id, version, nil)
	p.Assemblies[0].Token = signedToken
	for _, r := range refers {
		p.Assemblies[0].Refers = append(p.Assemblies[0].Refers, r+" "+signedToken)
	}
	return p
}

// An edit gives the config file the binding redirects the project's assemblies
// need, in the CLI and the TUI. The samples 07 to 11 and 17 of visual-studio
// show the same of Visual Studio.
func TestPackagesConfigBindingRedirects(t *testing.T) {
	packages := packagesConfigCases(t)
	packages.Packages = []configPackage{
		signed("A.Lib", "1.0.0"), signed("A.Lib", "2.0.0"),
		madeUp("B.Lib", "1.0.0", nil), madeUp("B.Lib", "2.0.0", nil),
		signed("System.IO", "1.0.0"), signed("System.IO", "2.0.0"),
		// Those that refer to them, of which Both moves with A.Lib.
		signed("User", "1.0.0", "A.Lib 1.0.0.0", "System.IO 1.0.0.0"), signed("Both", "1.0.0", "A.Lib 1.0.0.0"), signed("Both", "2.0.0", "A.Lib 2.0.0.0"),
	}
	unsigned := madeUp("User.B", "1.0.0", nil)
	unsigned.Assemblies[0].Refers = []string{"B.Lib 1.0.0.0"}
	packages.Packages = append(packages.Packages, unsigned)
	const redirect = `<configuration>
  <runtime>
    <assemblyBinding xmlns="urn:schemas-microsoft-com:asm.v1">
      <dependentAssembly>
        <assemblyIdentity name="A.Lib" publicKeyToken="30ad4fe6b2a6aeed" culture="neutral" />
        <bindingRedirect oldVersion="0.0.0.0-1.0.0.0" newVersion="1.0.0.0" />
      </dependentAssembly>
    </assemblyBinding>
  </runtime>
</configuration>`
	moved := "\ufeff" + `<?xml version="1.0" encoding="utf-8"?>` + "\n" + strings.Replace(redirect, `0.0.0.0-1.0.0.0" newVersion="1.0.0.0"`, `0.0.0.0-2.0.0.0" newVersion="2.0.0.0"`, 1)
	reference := func(hint string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "App", "App.csproj"), "    <None", "    <Reference Include=\"Other\">"+hint+"</Reference>\n    <None")
		}
	}
	// other writes a second project with a Reference of User on disk.
	other := func(t *testing.T, root, references string) string {
		data, err := packages.nupkg(packages.Packages[6])
		if err != nil {
			t.Fatal(err)
		}
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range archive.File {
			mustWriteFile(t, filepath.Join(root, "packages", "User.1.0.0", f.Name), string(zipText(t, f)))
		}
		mustWriteFile(t, filepath.Join(root, "Other", "packages.config"), `<packages><package id="User" version="1.0.0" targetFramework="net48" /></packages>`)
		return writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup><ItemGroup><Reference Include="User"><HintPath>..\packages\User.1.0.0\lib\net48\User.dll</HintPath></Reference>`+references+`</ItemGroup></Project>`)
	}
	for _, c := range []struct {
		name   string
		listed []string
		web    bool
		has    string // the config file there is
		setup  func(t *testing.T, root string)
		ends   map[string]string // the config files after it
		item   string            // of a new one
		says   string            // the warning
	}{
		{name: "web", listed: []string{"A.Lib", "User"}, web: true, has: "Web.config", ends: map[string]string{"Web.config": moved}},
		{name: "library", listed: []string{"A.Lib", "User"}, has: "App.config", ends: map[string]string{"App.config": moved}},
		{name: "no file", listed: []string{"A.Lib", "User"}, ends: map[string]string{"app.config": moved}, item: `<None Include="app.config" />`},
		{name: "a folder with a longer version", listed: []string{"A.Lib", "User"}, setup: func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "App", "App.csproj"), `User.1.0.0\`, `User.1.0.0.0\`)
		}, ends: map[string]string{"app.config": moved}, item: `<None Include="app.config" />`},
		{name: "the other kind's file", listed: []string{"A.Lib", "User"}, web: true, has: "App.config", ends: map[string]string{"App.config": redirect, "web.config": moved}, item: `<Content Include="web.config" />`},
		{name: "not needed", listed: []string{"A.Lib"}, has: "App.config", ends: map[string]string{"App.config": redirect}},
		{name: "not needed, no file", listed: []string{"A.Lib"}},
		{name: "no strong name", listed: []string{"B.Lib", "User.B"}},
		{name: "the framework has a newer one", listed: []string{"System.IO", "User"}},
		{name: "both move", listed: []string{"A.Lib", "Both"}},
		{name: "an assembly not there", listed: []string{"A.Lib"}, has: "App.config", setup: reference(`<HintPath>..\lib\Other.dll</HintPath>`), ends: map[string]string{"App.config": moved}, says: "App.csproj: Other.dll"},
		{name: "an assembly without a file", listed: []string{"A.Lib"}, setup: reference(""), says: "App.csproj: Other"},
		{name: "an assembly not copied", listed: []string{"A.Lib"}, setup: reference(`<HintPath>..\lib\Other.dll</HintPath><Private>False</Private>`)},
		{name: "skipped", listed: []string{"A.Lib", "User"}, setup: func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "NuGet.Config"), "</configuration>", `<bindingRedirects><add key="skip" value="True" /></bindingRedirects></configuration>`)
		}},
		{name: "a linked config file", listed: []string{"A.Lib", "User"}, setup: func(t *testing.T, root string) {
			editText(t, filepath.Join(root, "App", "App.csproj"), "    <None", "    <None Include=\"..\\app.config\" />\n    <None")
		}, says: `App.csproj: ..\app.config`},
		{name: "a project it references", listed: []string{"A.Lib"}, setup: func(t *testing.T, root string) {
			other(t, root, "")
			editText(t, filepath.Join(root, "App", "App.csproj"), "    <None", "    <ProjectReference Include=\"..\\Other\\Other.csproj\" />\n    <None")
		}, ends: map[string]string{"app.config": moved}, item: `<None Include="app.config" />`},
		{name: "a project that references it", listed: []string{"A.Lib"}, setup: func(t *testing.T, root string) {
			other(t, root, `<ProjectReference Include="..\App\App.csproj" />`)
		}, says: "Other.csproj: it references App.csproj"},
	} {
		t.Run(c.name, func(t *testing.T) {
			workspace := func() (root, project string) {
				root = nugetWorkspace(t, configFeed(t, packages))
				project, _ = madeUpProject(t, root, c.listed...)
				if c.web {
					webProject(t, project, "")
				}
				if c.has != "" {
					mustWriteFile(t, filepath.Join(filepath.Dir(project), c.has), redirect)
				}
				if c.setup != nil {
					c.setup(t, root)
				}
				return root, project
			}
			check := func(project, said string) {
				t.Helper()
				const warning = "binding redirects not checked in "
				if count := strings.Count(said, warning); (c.says == "") != (count == 0) || count > 1 || !strings.Contains(said, c.says) {
					t.Errorf("want the warning %q:\n%s", c.says, said)
				}
				files := folderFiles(t, filepath.Dir(project))
				for name, text := range files {
					if ext := filepath.Ext(name); ext == ".config" && name != "packages.config" && c.ends[name] != text {
						t.Errorf("%s\n%s\nwant\n%s", name, text, c.ends[name])
					}
				}
				for name := range c.ends {
					if files[name] == "" {
						t.Errorf("no %s", name)
					}
				}
				if !strings.Contains(files["App.csproj"], c.item) || !strings.Contains(files["App.csproj"], "2.0.0.0") {
					t.Errorf("no %s:\n%s", c.item, files["App.csproj"])
				}
			}
			root, project := workspace()
			code, stdout, stderr := runHermetic(t, "update", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code %d\n%s%s", code, stdout, stderr)
			}
			check(project, stderr)
			root, project = workspace()
			g := newGoldenApp(t, root, 200, 40)
			g.selectProject("All Projects")
			g.press("ctrl+u", "y")
			check(project, g.m.ctx.StatusLine)
		})
	}
}

// A later step of a bulk update adds its redirect to the config file that an
// earlier one creates.
func TestPackagesConfigRedirectsOfTwoSteps(t *testing.T) {
	packages := packagesConfigCases(t)
	with := signed("Z.Lib", "2.0.0")
	with.Groups[0].Needs = []string{"New.Lib 1.0.0"}
	packages.Packages = []configPackage{
		signed("A.Lib", "1.0.0"), signed("A.Lib", "2.0.0"), signed("User", "1.0.0", "A.Lib 1.0.0.0"), signed("Old", "1.0.0"),
		signed("Z.Lib", "1.0.0"), with, signed("New.Lib", "1.0.0", "Old 0.9.0.0"),
	}
	check := func(project string) {
		t.Helper()
		files := folderFiles(t, filepath.Dir(project))
		if text := files["app.config"]; strings.Count(text, "<dependentAssembly>") != 2 || strings.Count(text, `newVersion="2.0.0.0"`) != 1 || strings.Count(files["App.csproj"], `<None Include="app.config" />`) != 1 || !strings.Contains(files["App.csproj"], "Z.Lib.2.0.0") {
			t.Errorf("app.config\n%s\n%s", text, files["App.csproj"])
		}
	}
	root := nugetWorkspace(t, configFeed(t, packages))
	project, _ := madeUpProject(t, root, "A.Lib", "Old", "User", "Z.Lib")
	code, stdout, stderr := runHermetic(t, "update", "--project", root)
	if code != ExitSuccess || strings.Count(stdout, "create file") != 1 {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
	check(project)
	root = nugetWorkspace(t, configFeed(t, packages))
	project, _ = madeUpProject(t, root, "A.Lib", "Old", "User", "Z.Lib")
	g := newGoldenApp(t, root, 200, 40)
	g.selectProject("All Projects")
	g.press("ctrl+u", "y")
	check(project)
}
