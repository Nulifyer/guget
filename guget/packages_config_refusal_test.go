package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// madeUp is a package with one assembly for net48, that needs needs and has
// files besides.
func madeUp(id, version string, needs []string, files ...string) configPackage {
	p := configPackage{ID: id, Version: version, Files: files, Assemblies: []configAssembly{{Path: "lib/net48/" + id + ".dll", Version: version + ".0"}}}
	p.Groups = append(p.Groups, struct {
		Framework string   `json:"framework"`
		Needs     []string `json:"needs"`
	}{".NETFramework4.8", needs})
	return p
}

// withTexts gives the last of packages the files of texts.
func withTexts(packages []configPackage, texts map[string]string) []configPackage {
	packages[len(packages)-1].Texts = texts
	return packages
}

// madeUpProject writes App/App.csproj, which has the packages of ids at 1.0.0
// in a packages.config, and returns the two files.
func madeUpProject(t *testing.T, root string, ids ...string) (project, config string) {
	t.Helper()
	var references, entries strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&references, "    <Reference Include=\"%[1]s, Version=1.0.0.0, Culture=neutral, PublicKeyToken=null\">\n      <HintPath>..\\packages\\%[1]s.1.0.0\\lib\\net48\\%[1]s.dll</HintPath>\n    </Reference>\n", id)
		fmt.Fprintf(&entries, "  <package id=\"%s\" version=\"1.0.0\" targetFramework=\"net48\" />\n", id)
	}
	project = writeCLIProject(t, root, "App", `<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup>
  <ItemGroup>
`+references.String()+`    <None Include="packages.config" />
  </ItemGroup>
</Project>
`)
	config = filepath.Join(root, "App", "packages.config")
	mustWriteFile(t, config, "<packages>\n"+entries.String()+"</packages>\n")
	return project, config
}

func editText(t *testing.T, path, old, new string) {
	t.Helper()
	text := readText(t, path)
	if !strings.Contains(text, old) {
		t.Fatalf("%s lacks %q:\n%s", path, old, text)
	}
	mustWriteFile(t, path, strings.Replace(text, old, new, 1))
}

// An update guget cannot write whole is refused with its reason, and leaves
// every file as it was.
func TestPackagesConfigUpdateRefusals(t *testing.T) {
	const reference = `    <Reference Include="A.Lib, Version=1.0.0.0, Culture=neutral, PublicKeyToken=null">`
	plain := []configPackage{madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil)}
	with := func(old, new []string, needs ...string) []configPackage {
		return []configPackage{madeUp("A.Lib", "1.0.0", nil, old...), madeUp("A.Lib", "2.0.0", needs, new...)}
	}
	for _, c := range []struct {
		name     string
		packages []configPackage
		listed   []string
		change   func(t *testing.T, project, config string)
		args     []string
		want     string
		code     ExitCode // ExitRefused when 0
	}{
		{name: "content files", packages: with(nil, []string{"content/readme.txt"}), want: "A.Lib 2.0.0: guget cannot tell the item type of readme.txt in a project that is no web application"},
		{name: "new package", packages: append(with(nil, nil, "New.Lib 1.0.0"), madeUp("New.Lib", "1.0.0", nil, "content/a.txt")), want: "New.Lib 1.0.0: guget cannot tell the item type of a.txt"},
		{name: "transform", packages: withTexts(with(nil, nil), map[string]string{"content/app.config.install.xdt": `<configuration xmlns:xdt="http://schemas.microsoft.com/XML-Document-Transform"><a xdt:Transform="Replace" /></configuration>`}),
			want: "App.config: app.config.install.xdt: ", change: func(t *testing.T, project, config string) {
				mustWriteFile(t, filepath.Join(filepath.Dir(project), "App.config"), "<configuration><a /></configuration>")
			}},
		{name: "a property the project computes", packages: withTexts(with(nil, nil), map[string]string{"content/A.cs.pp": "namespace $rootnamespace$ {}"}), want: "A.cs: A.cs.pp: the project gives $rootnamespace$ no plain value"},
		{name: "path outside the project", packages: withTexts(with(nil, nil), map[string]string{"content/CON:/a.cs": "a"}), want: `the package has the path "CON:/a.cs"`},
		{name: "need of a listed package", packages: append(with(nil, nil, "B.Lib 2.0.0"), madeUp("B.Lib", "1.0.0", nil), madeUp("B.Lib", "2.0.0", nil)), listed: []string{"B.Lib"},
			want: "needs 1 more update: B.Lib 1.0.0 -> 2.0.0; pass --include-needed"},
		{name: "needed package's kind", packages: append(with(nil, nil, "B.Lib 2.0.0"), madeUp("B.Lib", "1.0.0", nil), madeUp("B.Lib", "2.0.0", nil, "content/b.txt")), listed: []string{"B.Lib"},
			args: []string{"--include-needed"}, want: "B.Lib 2.0.0: guget cannot tell the item type of b.txt"},
		{name: "need of a missing package", packages: with(nil, nil, "New.Lib 3.0.0"), want: "no source supplied New.Lib, which A.Lib 2.0.0 needs", code: ExitSource},
		{name: "shared packages.config", packages: plain, want: "Other.csproj uses packages.config too", change: func(t *testing.T, project, config string) {
			mustWriteFile(t, filepath.Join(filepath.Dir(project), "Other.csproj"), readText(t, project))
		}},
		{name: "lock file", packages: plain, want: "guget does not write the packages.lock.json of a packages.config", change: func(t *testing.T, project, config string) {
			mustWriteFile(t, filepath.Join(filepath.Dir(project), "packages.lock.json"), "{}")
		}},
		{name: "conditional Reference", packages: plain, want: "the Reference of A.Lib in App.csproj has a condition", change: func(t *testing.T, project, config string) {
			editText(t, project, `PublicKeyToken=null">`, `PublicKeyToken=null" Condition="'$(X)' == ''">`)
		}},
		{name: "Reference in a list", packages: plain, want: "App.csproj has the Reference of A.Lib in a list", change: func(t *testing.T, project, config string) {
			editText(t, project, `Include="A.Lib, Version=1.0.0.0, Culture=neutral, PublicKeyToken=null"`, `Include="A.Lib;Another"`)
		}},
		{name: "two References", packages: plain, want: "App.csproj has more than one Reference of A.Lib", change: func(t *testing.T, project, config string) {
			editText(t, project, reference, reference+"</Reference>\n"+reference)
		}},
		{name: "no HintPath", packages: plain, want: "no HintPath, repositoryPath or solution shows the packages folder of App.csproj", change: func(t *testing.T, project, config string) {
			editText(t, project, `<HintPath>..\packages\A.Lib.1.0.0\lib\net48\A.Lib.dll</HintPath>`, "")
		}},
		{name: "allowedVersions", packages: plain, args: []string{"--version", "2.0.0"}, want: "[1.0,2.0)", change: func(t *testing.T, project, config string) {
			editText(t, config, `targetFramework="net48"`, `targetFramework="net48" allowedVersions="[1.0,2.0)"`)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, configFeed(t, configPackages{Packages: c.packages}))
			project, config := madeUpProject(t, root, append([]string{"A.Lib"}, c.listed...)...)
			if c.change != nil {
				c.change(t, project, config)
			}
			unchanged := nothingWritten(t, root)
			code, stdout, stderr := runHermetic(t, append([]string{"update", "A.Lib", "--file", "App/App.csproj", "--project", root}, c.args...)...)
			if code != cmp.Or(c.code, ExitRefused) || !strings.Contains(stderr, c.want) {
				t.Errorf("code %d lacks %q:\n%s%s", code, c.want, stdout, stderr)
			}
			unchanged()
		})
	}
}

// Add and update refuse a package that has nothing for the project's framework,
// and only that. Each case was compared with an install by nuget.exe 8.0.1.
func TestPackagesConfigNothingForTheFramework(t *testing.T) {
	const net8 = "content/net8.0/a.txt"
	for _, c := range []struct {
		name   string
		files  []string
		needs  bool // it needs C.Lib
		names  bool // it names a framework assembly
		refuse bool
	}{
		{name: "nothing", refuse: true},
		{name: "content", files: []string{net8}, refuse: true},
		{name: "build", files: []string{"build/net8.0/B.Lib.targets"}, refuse: true},
		{name: "build of another name", files: []string{"build/x.targets"}, refuse: true},
		{name: "ref", files: []string{"ref/net8.0/a.dll"}, refuse: true},
		{name: "analyzers", files: []string{"analyzers/dotnet/cs/a.dll"}, refuse: true},
		{name: "tools of another framework", files: []string{"tools/net8.0/a.exe"}, refuse: true},
		{name: "content and tools", files: []string{net8, "tools/a.exe"}, refuse: true},
		{name: "content and a need", files: []string{net8}, needs: true, refuse: true},
		{name: "tools", files: []string{"tools/a.exe"}},
		{name: "a need", needs: true},
		{name: "empty content", files: []string{net8, "content/net45/_._"}},
		{name: "empty lib", files: []string{"lib/net8.0/a.dll", "lib/net45/_._"}},
		{name: "content and any build", files: []string{net8, "build/B.Lib.targets"}},
		{name: "content and a framework assembly", files: []string{net8}, names: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := configPackage{ID: "B.Lib", Version: "2.0.0", Files: c.files}
			if c.needs {
				b.Groups = madeUp("", "", []string{"C.Lib 1.0.0"}).Groups
			}
			if c.names {
				b.Framework = []string{"System.Net.Http"}
			}
			feed := configFeed(t, configPackages{Packages: []configPackage{madeUp("B.Lib", "1.0.0", nil), b, madeUp("C.Lib", "1.0.0", nil)}})
			for verb, listed := range map[string][]string{"add": {"C.Lib"}, "update": {"B.Lib", "C.Lib"}} {
				root := nugetWorkspace(t, feed)
				_, config := madeUpProject(t, root, listed...)
				unchanged := nothingWritten(t, root)
				code, _, stderr := runHermetic(t, verb, "B.Lib", "--version", "2.0.0", "--project", root)
				if c.refuse {
					if code != ExitRefused || !strings.Contains(stderr, "B.Lib 2.0.0: the package has nothing for net48") {
						t.Errorf("%s: code %d\n%s", verb, code, stderr)
					}
					unchanged()
				} else if code != ExitSuccess || configEntries(t, readText(t, config))["B.Lib"] == "" {
					t.Errorf("%s: code %d\n%s", verb, code, stderr)
				}
			}
		})
	}
}

// Of a bulk update, a package guget does not write stays with a line, and so
// does one whose new version needs it; the others move.
func TestPackagesConfigBulkSkipsWhatItCannotWrite(t *testing.T) {
	packages := configPackages{Packages: []configPackage{
		madeUp("A.Needs", "1.0.0", nil), madeUp("A.Needs", "2.0.0", []string{"B.Build 2.0.0"}),
		madeUp("B.Build", "1.0.0", nil), madeUp("B.Build", "2.0.0", nil, "content/b.txt"),
		madeUp("C.Lib", "1.0.0", nil), madeUp("C.Lib", "2.0.0", nil),
	}}
	root := nugetWorkspace(t, configFeed(t, packages))
	_, config := madeUpProject(t, root, "A.Needs", "B.Build", "C.Lib")
	code, stdout, stderr := runHermetic(t, "update", "--project", root)
	text := readText(t, config)
	if code != ExitPartial || !strings.Contains(text, `"A.Needs" version="1.0.0"`) || !strings.Contains(text, `"B.Build" version="1.0.0"`) || !strings.Contains(text, `"C.Lib" version="2.0.0"`) {
		t.Errorf("code %d\n%s%s\n%s", code, stdout, stderr, text)
	}
	if strings.Count(stderr, "warning: B.Build stays at 1.0.0: B.Build 2.0.0: guget cannot tell") != 1 || strings.Count(stderr, "warning: A.Needs stays at 1.0.0: ") != 1 {
		t.Errorf("stderr:\n%s", stderr)
	}
	root = nugetWorkspace(t, configFeed(t, packages))
	madeUpProject(t, root, "A.Needs", "B.Build", "C.Lib")
	_, stdout, _ = runHermetic(t, "update", "--format", "json", "--project", root)
	if doc := decodePlan(t, stdout); !slices.ContainsFunc(doc.Warnings, func(w string) bool { return strings.HasPrefix(w, "B.Build stays at 1.0.0: ") }) {
		t.Errorf("JSON warnings %q", doc.Warnings)
	}
	root = nugetWorkspace(t, configFeed(t, packages))
	madeUpProject(t, root, "A.Needs", "B.Build", "C.Lib")
	g := newGoldenApp(t, root, 300, 40)
	g.selectProject("All Projects")
	g.press("ctrl+u", "y")
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "B.Build at 1.0.0 (B.Build 2.0.0: guget cannot tell") {
		t.Errorf("status %q", status)
	}
	if !strings.Contains(g.logged(), "B.Build stays at 1.0.0: B.Build 2.0.0: guget cannot tell") {
		t.Errorf("log:\n%s", g.logged())
	}
}

// A package guget does not write in a packages.config still moves in the other
// projects that have it.
func TestPackagesConfigRefusalLeavesOtherProjects(t *testing.T) {
	packages := configPackages{Packages: []configPackage{
		madeUp("A.Lib", "1.0.0", nil), madeUp("A.Lib", "2.0.0", nil, "content/a.txt"),
		madeUp("C.Lib", "1.0.0", nil), madeUp("C.Lib", "2.0.0", nil),
	}}
	const note = "A.Lib stays at 1.0.0 in App.csproj: A.Lib 2.0.0: guget cannot tell the item type of a.txt"
	workspace := func(t *testing.T) (root, sdk, config string) {
		root = nugetWorkspace(t, configFeed(t, packages))
		_, config = madeUpProject(t, root, "A.Lib", "C.Lib")
		sdk = writeCLIProject(t, root, "Sdk", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A.Lib" Version="1.0.0" /></ItemGroup></Project>`)
		return root, sdk, config
	}
	check := func(t *testing.T, sdk, config, c string) {
		t.Helper()
		if text := readText(t, sdk); !strings.Contains(text, `Version="2.0.0"`) {
			t.Errorf("Sdk.csproj:\n%s", text)
		}
		if text := readText(t, config); !strings.Contains(text, `"A.Lib" version="1.0.0"`) || !strings.Contains(text, `"C.Lib" version="`+c+`"`) {
			t.Errorf("packages.config:\n%s", text)
		}
	}
	for _, c := range []struct {
		name string
		args []string
		c    string
	}{{"one", []string{"A.Lib"}, "1.0.0"}, {"bulk", nil, "2.0.0"}} {
		t.Run(c.name, func(t *testing.T) {
			root, sdk, config := workspace(t)
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, c.args...), "--project", root)...)
			if code != ExitSuccess || strings.Count(stderr, note) != 1 {
				t.Errorf("code %d\n%s%s", code, stdout, stderr)
			}
			check(t, sdk, config, c.c)
		})
	}
	t.Run("u", func(t *testing.T) {
		root, sdk, config := workspace(t)
		g := newGoldenApp(t, root, 200, 40)
		g.selectProject("All Projects")
		g.selectPackage("A.Lib")
		g.press("u")
		if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "▲ ") || !strings.Contains(status, note) {
			t.Errorf("status %q", status)
		}
		check(t, sdk, config, "1.0.0")
	})
	t.Run("ctrl+u", func(t *testing.T) {
		root, sdk, config := workspace(t)
		g := newGoldenApp(t, root, 200, 40)
		g.selectProject("All Projects")
		g.press("ctrl+u", "y")
		if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "▲ ") || !strings.Contains(status, "1 kept in some projects: A.Lib (A.Lib 2.0.0: guget cannot tell the item type of a.txt") {
			t.Errorf("status %q", status)
		}
		check(t, sdk, config, "2.0.0")
	})
}

// A package mapped to one source is asked of no other.
func TestPackagesConfigAsksOnlyTheMappedSource(t *testing.T) {
	packages := configPackages{Packages: []configPackage{
		madeUp("Mapped.Lib", "1.0.0", nil), madeUp("Mapped.Lib", "2.0.0", []string{"Mapped.New 1.0.0"}), madeUp("Mapped.New", "1.0.0", nil),
	}}
	var mu sync.Mutex
	var asked []string
	mapped := configFeed(t, packages)
	other := watchedConfigFeed(t, packages, func(path string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(path, "mapped") {
			asked = append(asked, path)
		}
	})
	root := nugetWorkspace(t, mapped)
	if err := os.Remove(filepath.Join(root, "NuGet.Config")); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="other" value="`+other+`" allowInsecureConnections="true"/><add key="mapped" value="`+mapped+`" allowInsecureConnections="true"/></packageSources>
<packageSourceMapping><packageSource key="other"><package pattern="*"/></packageSource><packageSource key="mapped"><package pattern="Mapped.*"/></packageSource></packageSourceMapping></configuration>`)
	_, config := madeUpProject(t, root, "Mapped.Lib")
	code, stdout, stderr := runHermetic(t, "update", "Mapped.Lib", "--project", root)
	if text := readText(t, config); code != ExitSuccess || !strings.Contains(text, `"Mapped.Lib" version="2.0.0"`) || !strings.Contains(text, `"Mapped.New" version="1.0.0"`) {
		t.Fatalf("code %d\n%s%s\n%s", code, stdout, stderr, text)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) > 0 {
		t.Errorf("the other source was asked for %q", asked)
	}
}

// Nothing guget runs restores a packages.config: --restore writes the update
// and names what does, and a dry run writes nothing.
func TestPackagesConfigUpdateWithRestore(t *testing.T) {
	packages := configPackages{Packages: []configPackage{madeUp("C.Lib", "1.0.0", nil), madeUp("C.Lib", "2.0.0", nil)}}
	for _, args := range [][]string{{"C.Lib"}, {}} {
		root := nugetWorkspace(t, configFeed(t, packages))
		_, config := madeUpProject(t, root, "C.Lib")
		args = append(append([]string{"update"}, args...), "--project", root)
		unchanged := nothingWritten(t, root)
		code, stdout, stderr := runHermetic(t, append(args, "--dry-run")...)
		if code != ExitSuccess || !strings.Contains(stdout, "2.0.0") {
			t.Errorf("%v --dry-run: code %d\n%s%s", args, code, stdout, stderr)
		}
		unchanged()
		code, stdout, stderr = runHermetic(t, append(args, "--restore")...)
		if text := readText(t, config); code != ExitSuccess || !strings.Contains(text, `"C.Lib" version="2.0.0"`) || strings.Count(stderr, "restore App.csproj with nuget.exe or Visual Studio") != 1 {
			t.Errorf("%v --restore: code %d\n%s%s\n%s", args, code, stdout, stderr, text)
		}
	}
}
