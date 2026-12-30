package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// listedAdapter answers Assess from a list of versions by package name.
type listedAdapter struct {
	ecosystem.Adapter
	versions map[string][]string // newest first
}

func (a *listedAdapter) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	for i, project := range projects {
		for j, d := range project.Dependencies {
			var published []ecosystem.PublishedVersion
			for _, v := range a.versions[d.Name] {
				published = append(published, ecosystem.PublishedVersion{Version: v})
			}
			emit(i, j, ecosystem.Assessment{Versions: published})
		}
	}
}

// sharedVersionCase is a workspace where the packages com.example:a and
// com.example:b (or A and B) take their version from one definition. a has
// 1.0.0, 1.1.0 and 1.2.0, b has 1.0.0, 1.1.0 and 1.3.0.
type sharedVersionCase struct {
	name, owner string // owner is the file with the definition
	files       map[string]string
	nuget       bool
}

const sharedPOM = "<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>\n<properties><shared.version>1.0.0</shared.version></properties>\n<dependencies>\n" +
	"  <dependency><groupId>com.example</groupId><artifactId>a</artifactId><version>${shared.version}</version></dependency>\n" +
	"  <dependency><groupId>com.example</groupId><artifactId>b</artifactId><version>${shared.version}</version></dependency>\n</dependencies></project>\n"

func sharedCsproj(properties string, packages ...string) string {
	s := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework>` + properties + `</PropertyGroup><ItemGroup>`
	for _, p := range packages {
		s += `<PackageReference Include="` + p + `" Version="$(SharedVersion)"/>`
	}
	return s + `</ItemGroup></Project>`
}

var sharedVersionCases = []sharedVersionCase{
	{name: "Maven property", owner: "pom.xml", files: map[string]string{"pom.xml": sharedPOM}},
	{name: "Gradle catalog", owner: "gradle/libs.versions.toml", files: map[string]string{
		"settings.gradle": "rootProject.name = 'app'\n",
		"build.gradle":    "plugins { id 'java' }\ndependencies {\n    implementation libs.a\n    implementation libs.b\n}\n",
		"gradle/libs.versions.toml": "[versions]\nshared = \"1.0.0\"\n\n[libraries]\n" +
			"a = { module = \"com.example:a\", version.ref = \"shared\" }\nb = { module = \"com.example:b\", version.ref = \"shared\" }\n",
	}},
	{name: "MSBuild property", owner: "App.csproj", nuget: true, files: map[string]string{
		"App.csproj": sharedCsproj("<SharedVersion>1.0.0</SharedVersion>", "A", "B"),
	}},
	{name: "MSBuild property of two projects", owner: "Directory.Build.props", nuget: true, files: map[string]string{
		"Directory.Build.props": "<Project><PropertyGroup><SharedVersion>1.0.0</SharedVersion></PropertyGroup></Project>",
		"One/One.csproj":        sharedCsproj("", "A"),
		"Two/Two.csproj":        sharedCsproj("", "B"),
	}},
	{name: "MSBuild property of central versions", owner: "Directory.Packages.props", nuget: true, files: map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><SharedVersion>1.0.0</SharedVersion></PropertyGroup><ItemGroup>` +
			`<PackageVersion Include="A" Version="$(SharedVersion)"/><PackageVersion Include="B" Version="$(SharedVersion)"/></ItemGroup></Project>`,
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/><PackageReference Include="B"/></ItemGroup></Project>`,
	}},
}

// write creates the case's workspace, with b's versions, and returns its
// folder.
func (tc sharedVersionCase) write(t *testing.T, b ...string) string {
	t.Helper()
	isolateNuGetUser(t)
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	t.Setenv("MAVEN_HOME", "")
	t.Setenv("M2_HOME", "")
	versions := map[string][]string{"a": {"1.2.0", "1.1.0", "1.0.0"}, "b": b}
	root := t.TempDir()
	if tc.nuget {
		var packages []goldenFeedPackage
		for _, name := range []string{"a", "b"} {
			p := goldenFeedPackage{id: strings.ToUpper(name)}
			for _, v := range slices.Backward(versions[name]) {
				p.versions = append(p.versions, goldenFeedVersion{version: v})
			}
			packages = append(packages, p)
		}
		feed := newGoldenFeed(t, packages, false)
		mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	} else {
		resetEcosystemsAfter(t)
		useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
			if a.ID() != ecosystem.Maven {
				return a
			}
			return &listedAdapter{Adapter: a, versions: map[string][]string{"com.example:a": versions["a"], "com.example:b": versions["b"]}}
		})
	}
	for name, content := range tc.files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	return root
}

// want is the definition's file at version.
func (tc sharedVersionCase) want(version string) string {
	return strings.Replace(tc.files[tc.owner], "1.0.0", version, 1)
}

// sharedVersionRuns are b's versions and the one the definition ends on.
var sharedVersionRuns = []struct {
	name, want string
	b          []string
}{
	{"common version", "1.1.0", []string{"1.3.0", "1.1.0", "1.0.0"}},
	{"versions equal but spelled differently", "1.1.0", []string{"1.3.0", "1.2", "1.1.0", "1.0.0"}},
	{"no common version", "1.0.0", []string{"1.3.0", "1.0.0"}},
	{"one package at its newest", "1.0.0", []string{"1.0.0"}},
}

func eachSharedVersion(t *testing.T, run func(t *testing.T, tc sharedVersionCase, root, want string)) {
	for _, tc := range sharedVersionCases {
		for _, v := range sharedVersionRuns {
			t.Run(tc.name+"/"+v.name, bubble(func(t *testing.T) {
				root := tc.write(t, v.b...)
				run(t, tc, root, v.want)
				if got := readFile(t, filepath.Join(root, filepath.FromSlash(tc.owner))); got != tc.want(v.want) {
					t.Errorf("%s:\n%s\nwant %s", tc.owner, got, v.want)
				}
			}))
		}
	}
}

// Packages that share one version definition move to the newest version
// all of them have, in one Ctrl+U; with none, they stay and the
// question or the run says why.
func TestCtrlUGivesPackagesSharingAVersionOneTheyAllHave(t *testing.T) {
	eachSharedVersion(t, func(t *testing.T, tc sharedVersionCase, root, want string) {
		g := newGoldenApp(t, root, 140, 40)
		captureAppLog(t, g)
		g.selectProject("All Projects")
		g.m.focus = focusPackages
		g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
		if want == "1.0.0" {
			if g.m.confirmShown.active || !strings.Contains(g.m.ctx.StatusLine, "sharing a version with no newer one in common") {
				t.Errorf("asked %v, status %q", g.m.confirmShown.active, g.m.ctx.StatusLine)
			}
			return
		}
		if !g.m.confirmShown.active {
			t.Fatalf("no question; status %q", g.m.ctx.StatusLine)
		}
		g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
		g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
		g.settle()
		if !strings.Contains(g.m.ctx.StatusLine, "Updated 2 packages") {
			t.Errorf("status %q", g.m.ctx.StatusLine)
		}
		if log := g.logged(); !strings.Contains(log, "not 1.2.0: it shares its version with") || !strings.Contains(log, "not 1.3.0: it shares its version with") {
			t.Errorf("the log does not say why they stop:\n%s", log)
		}
	})
}

// update without PACKAGE gives them the same version, also for --file and
// --update-target stable.
func TestCLIUpdateGivesPackagesSharingAVersionOneTheyAllHave(t *testing.T) {
	for name, args := range map[string][]string{"all": nil, "stable policy": {"--update-target", "stable"}, "one project": {"--file"}} {
		t.Run(name, func(t *testing.T) {
			eachSharedVersion(t, func(t *testing.T, tc sharedVersionCase, root, want string) {
				argv := append([]string{"update", "--project", root}, args...)
				if name == "one project" {
					file := "App.csproj"
					if !tc.nuget {
						file = map[string]string{"pom.xml": "pom.xml"}[tc.owner]
						if file == "" {
							file = "build.gradle"
						}
					} else if _, two := tc.files["One/One.csproj"]; two {
						file = "One/One.csproj"
					}
					argv = append(argv, filepath.Join(root, filepath.FromSlash(file)))
				}
				code, _, stderr := runHermetic(t, argv...)
				if code != ExitSuccess {
					t.Errorf("exit %d", code)
				}
				if !strings.Contains(stderr, "shares its version with") {
					t.Errorf("no warning says why:\n%s", stderr)
				}
			})
		})
	}
}

// When one of them is held back, here by a pinned package its new version
// needs, the other stays too: writing it would move both.
func TestPackagesSharingAVersionStayTogether(t *testing.T) {
	write := func(t *testing.T) (root, project string) {
		isolateNuGetUser(t)
		feed := newGoldenFeed(t, []goldenFeedPackage{
			{id: "A", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "1.1.0"}}},
			{id: "B", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "1.1.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Z": "2.0.0"}}}},
			{id: "Z", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "2.0.0"}}},
		}, false)
		root = t.TempDir()
		mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
		project = filepath.Join(root, "App.csproj")
		mustWriteFile(t, project, strings.Replace(sharedCsproj("<SharedVersion>1.0.0</SharedVersion>", "A", "B"), "</ItemGroup>", `<PackageReference Include="Z" Version="[1.0.0]"/></ItemGroup>`, 1))
		return root, project
	}
	t.Run("ctrl+u", func(t *testing.T) {
		root, project := write(t)
		before := readFile(t, project)
		g := newGoldenApp(t, root, 140, 40)
		g.selectProject("All Projects")
		g.m.focus = focusPackages
		g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
		if g.m.confirmShown.active || !strings.Contains(g.m.ctx.StatusLine, "2 need another package first") {
			t.Errorf("asked %v, status %q", g.m.confirmShown.active, g.m.ctx.StatusLine)
		}
		if got := readFile(t, project); got != before {
			t.Errorf("changed:\n%s", got)
		}
	})
	t.Run("update", func(t *testing.T) {
		root, project := write(t)
		before := readFile(t, project)
		_, _, stderr := runHermetic(t, "update", "--project", root)
		if !strings.Contains(stderr, "A (nuget) left unchanged in App.csproj") || !strings.Contains(stderr, "B (nuget) left unchanged in App.csproj") {
			t.Errorf("warnings:\n%s", stderr)
		}
		if got := readFile(t, project); got != before {
			t.Errorf("changed:\n%s", got)
		}
	})
}

// A property stays where it is when one of its packages needs a version
// that does not exist: C 2.0.0 needs A 3.0.0, and A's newest is 2.0.0. A
// project with its own version of A still moves.
func TestSharedVersionStaysWhenOnePackageCannotMove(t *testing.T) {
	net8 := []string{"net8.0"}
	feed := []goldenFeedPackage{
		{id: "A", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8}, {version: "2.0.0", frameworks: net8}}},
		{id: "C", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8}, {version: "1.1.0", frameworks: net8}, {version: "2.0.0", frameworks: net8, deps: map[string]string{"A": "[3.0.0, )"}}}},
	}
	files := map[string]string{
		"App/App.csproj": sharedCsproj("<SharedVersion>1.0.0</SharedVersion>", "A", "C"),
		"Old/Old.csproj": indirectProject("A 1.0.0", "C 1.1.0")["App/App.csproj"],
	}
	check := func(t *testing.T, root, output string) {
		t.Helper()
		if got := readFile(t, filepath.Join(root, "App", "App.csproj")); got != files["App/App.csproj"] {
			t.Errorf("App changed:\n%s", got)
		}
		if got := versionsIn(t, filepath.Join(root, "Old", "Old.csproj")); got != "A 2.0.0, C 1.1.0" {
			t.Errorf("Old: %s", got)
		}
		for _, why := range []string{"Update C first: 1.0.0 -> >=2.0.0 (App.csproj)", "Update A first: 1.0.0 -> >=3.0.0 (App.csproj)"} {
			if !strings.Contains(output, why) {
				t.Errorf("nothing says %q:\n%s", why, output)
			}
		}
	}
	t.Run("update", func(t *testing.T) {
		root := linkedCLIRoot(t, files, feed)
		code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
		if code != ExitSuccess {
			t.Fatalf("code %d", code)
		}
		check(t, root, stderr)
	})
	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, feed)
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		afterSettle(m, m.HandleEvent(ctrl('u')))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		executeActionCmd(t, m, m.settleShown())
		check(t, root, m.ctx.StatusLine+"\n"+m.logPlainText())
	})
	// C is in a project the run leaves out: writing the property would
	// move it all the same.
	t.Run("ctrl+u in one project", func(t *testing.T) {
		files := map[string]string{
			"Directory.Build.props": "<Project><PropertyGroup><SharedVersion>1.0.0</SharedVersion></PropertyGroup></Project>",
			"One/One.csproj":        sharedCsproj("", "A"),
			"Two/Two.csproj":        strings.Replace(sharedCsproj("", "C"), "</ItemGroup>", `<PackageReference Include="B" Version="1.0.0"/></ItemGroup>`, 1),
		}
		feed := []goldenFeedPackage{feed[0], feed[1], {id: "B", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8}}}}
		feed[1].versions = []goldenFeedVersion{{version: "1.0.0", frameworks: net8}, {version: "2.0.0", frameworks: net8, deps: map[string]string{"B": "[2.0.0, )"}}}
		m, _, root := newActionTestAppFiles(t, files, feed)
		selectProjectFile(t, m, filepath.Join(root, "One", "One.csproj"))
		m.rebuildPackageRows()
		afterSettle(m, m.HandleEvent(ctrl('u')))
		if m.confirmShown.active || !strings.Contains(m.ctx.StatusLine, "1 needs another package first") {
			t.Errorf("asked %v, status %q", m.confirmShown.active, m.ctx.StatusLine)
		}
	})
}
