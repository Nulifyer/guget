package main

import (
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

// In a project that is no web application, the item types and the values of
// the tokens are those of the Visual Studio sample 04-content-library, and
// the types of a script and its map those of 02-jquery-library.
func TestPackagesConfigLibraryContent(t *testing.T) {
	packages := contentVersions(nil, map[string]string{"content/a.txt": "2", "content/a.js": "2", "content/a.min.map": "2", "content/B.cs.pp": "$ProjectName$ $filename$ $TargetFrameworkMoniker$"})
	root := nugetWorkspace(t, configFeed(t, packages))
	project, _ := madeUpProject(t, root, "A.Lib")
	code, stdout, stderr := runHermetic(t, "update", "A.Lib", "--project", root)
	files := folderFiles(t, filepath.Dir(project))
	if code != ExitSuccess || files["B.cs"] != "App App.csproj .NETFramework,Version=v4.8" {
		t.Errorf("code %d, B.cs %q\n%s%s", code, files["B.cs"], stdout, stderr)
	}
	for _, item := range []string{`<Content Include="a.txt" />`, `<Content Include="a.js" />`, `<None Include="a.min.map" />`, `<Compile Include="B.cs" />`} {
		if strings.Count(files["App.csproj"], item) != 1 {
			t.Errorf("no %s:\n%s", item, files["App.csproj"])
		}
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

// signed is madeUp with a strong name.
func signed(id, version string) configPackage {
	p := madeUp(id, version, nil)
	p.Assemblies[0].Token = "30ad4fe6b2a6aeed"
	return p
}

// The binding redirect a config file has for a strong-named assembly follows
// it. One warning for the project says when an assembly moved without one.
// Not compared with Visual Studio.
func TestPackagesConfigBindingRedirects(t *testing.T) {
	packages := packagesConfigCases(t)
	packages.Packages = []configPackage{signed("A.Lib", "1.0.0"), signed("A.Lib", "2.0.0"), signed("B.Lib", "1.0.0"), signed("B.Lib", "2.0.0"), madeUp("C.Lib", "1.0.0", nil), madeUp("C.Lib", "2.0.0", nil)}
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
	const warning = "binding redirects not checked in App.csproj"
	for _, c := range []struct {
		name, file string
		web        bool
		listed     []string
		moves      bool // the redirect
		warns      int
	}{
		{"web", "Web.config", true, []string{"A.Lib"}, true, 0},
		{"library", "App.config", false, []string{"A.Lib"}, true, 0},
		{"the other kind's file", "App.config", true, []string{"A.Lib"}, false, 1},
		{"one without", "Web.config", true, []string{"A.Lib", "B.Lib"}, true, 1},
		{"no file", "", false, []string{"A.Lib", "B.Lib"}, false, 1},
		{"no strong name", "", false, []string{"C.Lib"}, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			workspace := func() (root, config string) {
				root = nugetWorkspace(t, configFeed(t, packages))
				project, _ := madeUpProject(t, root, c.listed...)
				if c.web {
					webProject(t, project, "")
				}
				config = filepath.Join(filepath.Dir(project), c.file)
				if c.file != "" {
					mustWriteFile(t, config, redirect)
				}
				return root, config
			}
			check := func(config, said string) {
				t.Helper()
				if strings.Count(said, warning) != c.warns {
					t.Errorf("want %d warnings:\n%s", c.warns, said)
				}
				if c.file == "" {
					return
				}
				want := redirect
				if c.moves {
					want = strings.Replace(`<?xml version="1.0" encoding="utf-8"?>`+"\n"+redirect, `oldVersion="0.0.0.0-1.0.0.0" newVersion="1.0.0.0"`, `oldVersion="0.0.0.0-2.0.0.0" newVersion="2.0.0.0"`, 1)
				}
				if got := strings.TrimPrefix(readText(t, config), "\ufeff"); got != want {
					t.Errorf("%s\n%s\nwant\n%s", c.file, got, want)
				}
			}
			root, config := workspace()
			code, stdout, stderr := runHermetic(t, "update", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code %d\n%s%s", code, stdout, stderr)
			}
			check(config, stderr)
			root, config = workspace()
			g := newGoldenApp(t, root, 200, 40)
			g.selectProject("All Projects")
			g.press("ctrl+u", "y")
			check(config, g.m.ctx.StatusLine)
		})
	}
}
