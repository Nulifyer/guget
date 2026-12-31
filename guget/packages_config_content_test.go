package main

import (
	"path/filepath"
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
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "2 warnings, l for logs") {
		t.Errorf("two warnings: status %q", status)
	}
}
