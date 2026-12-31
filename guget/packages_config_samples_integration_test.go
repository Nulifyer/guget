//go:build integration

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const visualStudioSamples = "testdata/packages-config/visual-studio"

// visualStudioDiffers are the files guget does not end as Visual Studio does,
// by sample, stage and file: the lines of Visual Studio (-) and guget (+), ""
// for a file only one of them has. All come from code of the package or of
// Visual Studio that guget does not run.
var visualStudioDiffers = func() map[string]string {
	out := map[string]string{
		// The build target of 4.1.0 writes the compilers to Web.config when
		// the project is built, which Visual Studio does as it loads it.
		"06-codedom-web after Web.config": codeDomCompilers,
		// install.ps1 and uninstall.ps1 add and remove the Analyzer items.
		"12-analyzer-library after1 App.csproj": strings.ReplaceAll(analyzerItems, "- ", "+ "),
		"12-analyzer-library after2 App.csproj": analyzerItems,
		// The TypeScript support of Visual Studio adds this for a .ts file.
		"19-content-types-web after1 App.csproj": `- "    <Service Include=\"{4A0DDDB5-7A95-4FBF-97CC-616D07737A77}\" />\r\n"` + "\n" +
			`- "  </ItemGroup>\r\n"` + "\n" + `- "  <ItemGroup>\r\n"` + "\n",
	}
	// jQuery's install.ps1 swaps the -vsdoc.js file for the .intellisense.js
	// file in its tools folder, and uninstall.ps1 removes that.
	const (
		vsdoc  = `<Content Include=\"Scripts\\jquery-3.7.1-vsdoc.js\" />\r\n"` + "\n"
		config = `"    <None Include=\"packages.config\" />\r\n"` + "\n"
		kept   = `"    <Content Include=\"Scripts\\jquery-3.3.1.js\" />\r\n"` + "\n"
	)
	sense := func(kind, version string) string {
		return `"    <` + kind + ` Include=\"Scripts\\jquery-` + version + `.intellisense.js\" />\r\n"` + "\n"
	}
	for sample, diff := range map[string]string{
		"01-jquery-web":     `+ "    ` + vsdoc + "- " + sense("None", "3.7.1") + "+ " + sense("None", "3.3.1"),
		"02-jquery-library": "- " + sense("Content", "3.7.1") + "+ " + sense("Content", "3.3.1") + `+ "    ` + vsdoc,
		// Visual Studio also takes the item of packages.config out and in
		// again, and guget leaves it in its place.
		"03-conflict-ignore":    "- " + kept + "- " + config + "- " + sense("None", "3.7.1") + `+ "    ` + vsdoc + "+ " + config + "+ " + sense("None", "3.3.1") + "+ " + kept,
		"03-conflict-overwrite": "- " + kept + "- " + config + "- " + sense("None", "3.7.1") + `+ "    ` + vsdoc + "+ " + config + "+ " + sense("None", "3.3.1") + "+ " + kept,
	} {
		out[sample+" after App.csproj"] = diff
		for _, file := range []string{"3.3.1.intellisense", "3.7.1.intellisense", "3.7.1-vsdoc"} {
			out[sample+" after Scripts/jquery-"+file+".js"] = ""
		}
	}
	return out
}()

const codeDomCompilers = `- "  <system.codedom>\r\n"
- "    <compilers>\r\n"
- "      <compiler language=\"c#;cs;csharp\" extension=\".cs\" warningLevel=\"4\" compilerOptions=\"/langversion:default /nowarn:1659;1699;1701;612;618\" type=\"Microsoft.CodeDom.Providers.DotNetCompilerPlatform.CSharpCodeProvider, Microsoft.CodeDom.Providers.DotNetCompilerPlatform, Version=4.1.0.0, Culture=neutral, PublicKeyToken=31bf3856ad364e35\" />\r\n"
- "      <compiler language=\"vb;vbs;visualbasic;vbscript\" extension=\".vb\" warningLevel=\"4\" compilerOptions=\"/langversion:default /nowarn:41008,40000,40008 /define:_MYTYPE=\\&quot;Web\\&quot; /optionInfer+\" type=\"Microsoft.CodeDom.Providers.DotNetCompilerPlatform.VBCodeProvider, Microsoft.CodeDom.Providers.DotNetCompilerPlatform, Version=4.1.0.0, Culture=neutral, PublicKeyToken=31bf3856ad364e35\" />\r\n"
- "    </compilers>\r\n"
- "  </system.codedom>\r\n"
`

const analyzerItems = `- "  <ItemGroup>\r\n"
- "    <Analyzer Include=\"..\\packages\\StyleCop.Analyzers.1.1.118\\analyzers\\dotnet\\cs\\StyleCop.Analyzers.CodeFixes.dll\" />\r\n"
- "    <Analyzer Include=\"..\\packages\\StyleCop.Analyzers.1.1.118\\analyzers\\dotnet\\cs\\StyleCop.Analyzers.dll\" />\r\n"
- "  </ItemGroup>\r\n"
`

// TestPackagesConfigVisualStudio compares guget's edits with those Visual
// Studio 2022 made of the same project (visualStudioSamples), byte for byte:
// each sample has the project before an action and after it, and files.txt with
// the hash of every file. A sample runs with the packages in the packages
// folder and without. Set GUGET_NUPKG_DIR to a folder with the packages the
// samples name, from nuget.org.
func TestPackagesConfigVisualStudio(t *testing.T) {
	packages := os.Getenv("GUGET_NUPKG_DIR")
	if packages == "" {
		t.Skip("set GUGET_NUPKG_DIR to compare with Visual Studio")
	}
	samples, err := filepath.Glob(visualStudioSamples + "/*/action.txt")
	if err != nil || len(samples) == 0 {
		t.Fatalf("no samples: %v", err)
	}
	for _, sample := range samples {
		dir := filepath.Dir(sample)
		for _, restored := range []bool{true, false} {
			name := filepath.Base(dir)
			if !restored {
				name += "/not-restored"
			}
			t.Run(name, func(t *testing.T) {
				before := "before"
				actions := strings.Split(strings.TrimSpace(readText(t, sample)), "\n")
				for i, action := range actions {
					after := "after"
					if len(actions) > 1 {
						after = fmt.Sprintf("after%d", i+1)
					}
					compareWithVisualStudio(t, dir, before, after, strings.TrimSpace(action), packages, restored)
					before = after
				}
			})
		}
	}
}

func compareWithVisualStudio(t *testing.T, dir, before, after, action, packages string, restored bool) {
	name := filepath.Base(dir)
	listed := map[string]string{} // "id version" to the .nupkg
	var installed []string
	for _, stage := range []string{before, after} {
		data, _ := os.ReadFile(filepath.Join(dir, stage, "packages.config"))
		for _, match := range configEntry.FindAllStringSubmatch(string(data), -1) {
			id := match[1] + " " + match[2]
			version := match[2]
			if strings.Count(version, ".") == 3 {
				version = strings.TrimSuffix(version, ".0")
			}
			listed[id] = filepath.Join(packages, strings.ToLower(match[1])+"."+version+".nupkg")
			if stage == before {
				installed = append(installed, id)
			}
		}
	}
	feed := t.TempDir()
	for id, file := range listed {
		data, err := os.ReadFile(file)
		if name, _, _ := strings.Cut(id, " "); strings.HasPrefix(name, "Sample.") {
			data, err = samplePackage(name), nil
		}
		if err != nil {
			t.Fatal(err)
		}
		listed[id] = filepath.Join(feed, filepath.Base(file))
		mustWriteFile(t, listed[id], string(data))
	}

	root := nugetWorkspace(t, nupkgFolderFeed(t, feed))
	app := filepath.Join(root, "App")
	solutionAt(t, root, `App\App.csproj`)
	repository := "packages"
	if settings, err := os.ReadFile(filepath.Join(dir, before, "solution", "NuGet.Config")); err == nil {
		value := repositoryPath.FindStringSubmatch(string(settings))
		repository = strings.ReplaceAll(value[1], `\`, "/")
		editText(t, filepath.Join(root, "NuGet.Config"), "</configuration>", `<config><add key="repositoryPath" value="`+value[1]+`" /></config></configuration>`)
	}
	content := map[string][]byte{} // by hash, the files of the packages
	for _, id := range slices.Sorted(maps.Keys(listed)) {
		archive, err := zip.OpenReader(listed[id])
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range archive.File {
			if strings.HasSuffix(f.Name, "/") {
				continue
			}
			data := zipText(t, f)
			content[fmt.Sprintf("%X", sha256.Sum256(data))] = data
			if restored && slices.Contains(installed, id) {
				mustWriteFile(t, filepath.Join(root, repository, strings.Replace(id, " ", ".", 1), f.Name), string(data))
			}
		}
		archive.Close()
	}
	was, want := sampleFiles(t, dir, before), sampleFiles(t, dir, after)
	start := map[string]string{}
	for path, hash := range was {
		data, err := os.ReadFile(filepath.Join(dir, before, path))
		if err != nil {
			if data = content[hash]; data == nil {
				data = []byte("// not in the sample: " + path + "\n")
			}
		}
		start[path] = string(data)
		mustWriteFile(t, filepath.Join(app, path), string(data))
	}

	words := strings.Fields(action)
	verb := map[string]string{"Update-Package": "update", "Install-Package": "add", "Uninstall-Package": "remove"}[words[0]]
	args := []string{verb, words[1], "--project", root}
	if verb != "remove" {
		for id := range listed {
			if version, ok := strings.CutPrefix(id, words[1]+" "); ok && !slices.Contains(installed, id) {
				args = append(args, "--version", version)
			}
		}
	}
	code, stdout, stderr := runHermetic(t, args...)
	var known []string
	differs := func(file, text, diff string) {
		t.Helper()
		key := name + " " + after + " " + file
		if want, ok := visualStudioDiffers[key]; !ok || want != diff {
			t.Errorf("%s: %s\n%s", after, text, diff)
		}
		known = append(known, key)
	}
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "warning") && !strings.Contains(line, "App.csproj: restore") {
			t.Log(line)
		}
	}
	refused := fmt.Sprint(was) == fmt.Sprint(want)
	if (code == ExitRefused) != refused || code != ExitRefused && code != ExitSuccess {
		t.Errorf("%s: code %d\n%s%s", after, code, stdout, stderr)
		return
	}
	got := folderFiles(t, app)
	for path := range got {
		if _, ok := want[path]; !ok {
			differs(path, path+" is not in Visual Studio's", "")
		}
	}
	for path, hash := range want {
		mine, ok := got[path]
		if !ok {
			differs(path, path+" is not in guget's", "")
			continue
		}
		if data, err := os.ReadFile(filepath.Join(dir, after, path)); err == nil {
			if mine != string(data) {
				differs(path, path, lineDiff(string(data), mine))
			}
		} else if was[path] == hash {
			if mine != start[path] {
				t.Errorf("%s: %s changed", after, path)
			}
		} else if fmt.Sprintf("%X", sha256.Sum256([]byte(mine))) != hash {
			t.Errorf("%s: %s has other bytes", after, path)
		}
	}
	for key := range visualStudioDiffers {
		if strings.HasPrefix(key, name+" "+after+" ") && !slices.Contains(known, key) {
			t.Errorf("%s no longer differs", key)
		}
	}
}

var (
	configEntry    = regexp.MustCompile(`<package id="([^"]+)" version="([^"]+)"`)
	repositoryPath = regexp.MustCompile(`key="repositoryPath" value="([^"]+)"`)
)

// sampleFiles are the files of a project at a stage of a sample, with their
// SHA-256.
func sampleFiles(t *testing.T, dir, stage string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(strings.TrimPrefix(readText(t, filepath.Join(dir, stage, "files.txt")), "\ufeff")), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		out[strings.ReplaceAll(fields[0], `\`, "/")] = fields[2]
	}
	return out
}

// samplePackage is a package made by hand for the samples: Sample.Content for
// 04-content-library, the two of 19-content-types with a file of each kind,
// and Sample.ContentChars for 20-content-chars with the characters MSBuild
// escapes in an item.
func samplePackage(id string) []byte {
	files := [][2]string{
		{"a.txt", "text\r\n"},
		{"B.cs", "namespace Fixed\r\n{\r\n    public class B { }\r\n}\r\n"},
		{"C.cs.pp", "// root=$rootnamespace$ assembly=$assemblyname$ upper=$RootNamespace$ project=$ProjectName$ file=$FileName$ fx=$TargetFrameworkMoniker$ dollars=$$\r\nnamespace $rootnamespace$\r\n{\r\n    public class C { }\r\n}\r\n"},
	}
	if id == "Sample.ContentChars" {
		files = nil
		for i, name := range []string{
			"a (1).txt", "b@c.txt", "d$e.txt", "f%g.txt", "h;i.txt", "j'k.txt", "l%20m.txt", "n&o.txt",
			"p (1).cs", "q@r.cs", "sub (x)/s.txt", "t$(u).txt", "v@(w).txt", "x%(y).txt", "plain.txt", "z #1.txt",
		} {
			text := "text of content/" + name + "\r\n"
			if strings.HasSuffix(name, ".cs") {
				text = fmt.Sprintf("namespace App { class C%d { } }\r\n", i)
			}
			files = append(files, [2]string{name, text})
		}
	} else if id != "Sample.Content" {
		const (
			xml   = `<?xml version="1.0" encoding="utf-8"?>` + "\r\n"
			style = "a { color: red; }\r\n"
			forms = ", System.Windows.Forms, Version=4.0.0.0, Culture=neutral, PublicKeyToken=b77a5c561934e089</value></resheader>\r\n"
		)
		code, resources := "f.cs", "f.resx"
		if id == "Sample.ContentNames" {
			code, resources = "k.cs", "r.resx"
		}
		files = [][2]string{
			{"f.css", style}, {"f.less", style}, {"f.scss", style}, {"sub/g.css", style},
			{"f.html", "<!DOCTYPE html>\r\n<html></html>\r\n"}, {"f.htm", "<html></html>\r\n"}, {"f.cshtml", "<p>x</p>\r\n"},
			{"f.aspx", "<%@ Page Language=\"C#\" %>\r\n"}, {"f.ascx", "<%@ Control Language=\"C#\" %>\r\n"}, {"f.master", "<%@ Master Language=\"C#\" %>\r\n"},
			{"f.js", "var a = 1;\r\n"}, {"f.ts", "var b = 1;\r\n"}, {"f.tsx", "var c = 1;\r\n"}, {"f.jsx", "var d = 1;\r\n"},
			{"f.map", "{}\r\n"}, {"f.json", "{}\r\n"}, {"f.xml", xml + "<a />\r\n"}, {"f.sample.config", xml + "<configuration />\r\n"},
			{"f.xsd", xml + "<xs:schema xmlns:xs=\"http://www.w3.org/2001/XMLSchema\" />\r\n"},
			{"f.xslt", xml + "<xsl:stylesheet version=\"1.0\" xmlns:xsl=\"http://www.w3.org/1999/XSL/Transform\" />\r\n"},
			{"f.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\" />\r\n"}, {"f.sql", "select 1;\r\n"}, {"f.ps1", "# nothing\r\n"},
			{code, "namespace Fixed { public class F { } }\r\n"}, {"f.vb", "Public Class F\r\nEnd Class\r\n"},
			{resources, xml + "<root>\r\n  <resheader name=\"resmimetype\"><value>text/microsoft-resx</value></resheader>\r\n  <resheader name=\"version\"><value>2.0</value></resheader>\r\n" +
				"  <resheader name=\"reader\"><value>System.Resources.ResXResourceReader" + forms + "  <resheader name=\"writer\"><value>System.Resources.ResXResourceWriter" + forms + "</root>\r\n"},
			{"LICENSE", "placeholder\r\n"}, {"sub/g.png", "placeholder png\r\n"},
		}
		for _, extension := range strings.Fields("txt md png jpg gif ico bmp woff woff2 ttf eot pdf dll exe") {
			files = append(files, [2]string{"f." + extension, "placeholder " + extension + "\r\n"})
		}
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	add := func(name, text string) {
		w, _ := z.Create(name) // a buffer takes all
		_, _ = w.Write([]byte(text))
	}
	add(id+".nuspec", `<?xml version="1.0"?><package><metadata><id>`+id+`</id><version>1.0.0</version><authors>a</authors><description>d</description></metadata></package>`)
	for _, f := range files {
		// A package's entries are written as a URI's path.
		add("content/"+strings.ReplaceAll(url.PathEscape(f[0]), "%2F", "/"), f[1])
	}
	_ = z.Close()
	return out.Bytes()
}

// lineDiff are the lines that differ: "-" is want's, "+" got's.
func lineDiff(want, got string) string {
	a, b := strings.SplitAfter(want, "\n"), strings.SplitAfter(got, "\n")
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out strings.Builder
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			fmt.Fprintf(&out, "- %q\n", a[i])
			i++
		default:
			fmt.Fprintf(&out, "+ %q\n", b[j])
			j++
		}
	}
	return out.String()
}
