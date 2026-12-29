package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// indirectFeed is a chain no project declares all of: Top 2.0.0 needs Mid,
// which needs Low, which needs Base 2.0.0. Base 2.0.0 needs Extra 2.0.0
// through Deep. Same is what every Top needs alike, and cannot be read.
func indirectFeed() []goldenFeedPackage {
	v := func(version string, deps ...string) goldenFeedVersion {
		out := goldenFeedVersion{version: version, frameworks: []string{"net8.0"}, deps: map[string]string{}}
		for _, dep := range deps {
			id, at, _ := strings.Cut(dep, " ")
			out.deps[id] = "[" + at + ", )"
		}
		return out
	}
	return []goldenFeedPackage{
		{id: "Top", versions: []goldenFeedVersion{v("1.0.0", "Mid 1.0.0", "Same 1.0.0"), v("2.0.0", "Mid 2.0.0", "Same 1.0.0")}},
		{id: "Mid", versions: []goldenFeedVersion{v("1.0.0", "Low 1.0.0"), v("2.0.0", "Low 2.0.0")}},
		{id: "Low", versions: []goldenFeedVersion{v("1.0.0", "Base 1.0.0"), v("2.0.0", "Base 2.0.0")}},
		{id: "Base", versions: []goldenFeedVersion{v("1.0.0"), v("2.0.0", "Deep 2.0.0")}},
		{id: "Deep", versions: []goldenFeedVersion{v("2.0.0", "Extra 2.0.0")}},
		{id: "Extra", versions: []goldenFeedVersion{v("1.0.0"), v("2.0.0")}},
		{id: "Same", versions: []goldenFeedVersion{v("1.0.0")}, fail: "broken"},
	}
}

func indirectProject(refs ...string) map[string]string {
	text := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`
	for _, ref := range refs {
		id, version, _ := strings.Cut(ref, " ")
		text += `<PackageReference Include="` + id + `" Version="` + version + `"/>`
	}
	return map[string]string{"App/App.csproj": text + `</ItemGroup></Project>`}
}

var referenceIn = regexp.MustCompile(`(?:PackageReference|PackageVersion) Include="([^"]+)" Version="([^"]+)"`)

func versionsIn(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range referenceIn.FindAllStringSubmatch(string(data), -1) {
		out = append(out, m[1]+" "+m[2])
	}
	return strings.Join(out, ", ")
}

// A package the project declares may be needed only through packages it
// does not: the one question names it too, and what it needs in turn.
func TestUpdateAsksForPackagesNeededIndirectly(t *testing.T) {
	const before, after = "Top 1.0.0, Base 1.0.0, Extra 1.0.0", "Top 2.0.0, Base 2.0.0, Extra 2.0.0"
	files := indirectProject("Top 1.0.0", "Base 1.0.0", "Extra 1.0.0")

	t.Run("u", func(t *testing.T) {
		m, _, root := newActionTestAppFiles(t, files, indirectFeed())
		path := filepath.Join(root, "App", "App.csproj")
		m.selectPackageByName("Top")
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
		if got, asked := versionsIn(t, path), askedNeeded(m); got != before || asked != "Base 1.0.0 → 2.0.0, Extra 1.0.0 → 2.0.0" {
			t.Fatalf("versions %s, asks %q, status %q", got, asked, m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		if got := versionsIn(t, path); got != after {
			t.Fatalf("versions %s, status %q", got, m.ctx.StatusLine)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
		code ExitCode
		want string
	}{
		{"refused", nil, ExitRefused, before},
		{"flag", []string{"--include-needed"}, ExitSuccess, after},
		{"dry run", []string{"--dry-run"}, ExitSuccess, before},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, files, indirectFeed())
			code, stdout, stderr := runHermetic(t, append([]string{"update", "Top", "--all", "--project", root, "--format", "json"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if got := versionsIn(t, filepath.Join(root, "App", "App.csproj")); got != tc.want {
				t.Errorf("versions %s, want %s", got, tc.want)
			}
			var doc neededDoc
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatal(err)
			}
			if got := neededText(doc.AlsoUpdates); got != "Base 1.0.0 > 2.0.0, Extra 1.0.0 > 2.0.0" {
				t.Errorf("alsoUpdates %q", got)
			}
		})
	}
	t.Run("a version named moves alone", func(t *testing.T) {
		root := linkedCLIRoot(t, files, indirectFeed())
		code, _, stderr := runHermetic(t, "update", "Top", "--all", "--version", "2.0.0", "--project", root)
		if got := versionsIn(t, filepath.Join(root, "App", "App.csproj")); code != ExitSuccess || got != "Top 2.0.0, Base 1.0.0, Extra 1.0.0" {
			t.Errorf("code %d, versions %s\n%s", code, got, stderr)
		}
	})
}

// A central pin of a package the project only gets transitively counts at
// any depth (NU1109).
func TestUpdateMindsCentralPinsNeededIndirectly(t *testing.T) {
	files := indirectProject("Top")
	files["App/App.csproj"] = strings.ReplaceAll(files["App/App.csproj"], ` Version=""`, "")
	files["Directory.Packages.props"] = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled></PropertyGroup>
<ItemGroup><PackageVersion Include="Top" Version="1.0.0"/><PackageVersion Include="Base" Version="1.0.0"/></ItemGroup></Project>`
	root := linkedCLIRoot(t, files, indirectFeed())
	code, _, stderr := runHermetic(t, "update", "Top", "--all", "--include-needed", "--project", root)
	if got := versionsIn(t, filepath.Join(root, "Directory.Packages.props")); code != ExitSuccess || got != "Top 2.0.0, Base 2.0.0" {
		t.Errorf("code %d, versions %s\n%s", code, got, stderr)
	}
}

// An update of everything leaves out a package that needs a pinned one
// newer, however far down.
func TestBulkUpdateMindsPackagesNeededIndirectly(t *testing.T) {
	files := indirectProject("Top 1.0.0", "Base [1.0.0]", "Extra 1.0.0")
	const want = "Top 1.0.0, Base [1.0.0], Extra 2.0.0"
	t.Run("cli", func(t *testing.T) {
		root := linkedCLIRoot(t, files, indirectFeed())
		code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
		if got := versionsIn(t, filepath.Join(root, "App", "App.csproj")); code != ExitSuccess || got != want {
			t.Errorf("code %d, versions %s\n%s", code, got, stderr)
		}
		if !strings.Contains(stderr, "Top (nuget) left unchanged in App.csproj") {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
	t.Run("Ctrl+U", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, indirectFeed())
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl})))
		if !m.confirmShown.active {
			t.Fatalf("no question, status %q", m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		finishActionReload(t, m, messages)
		if got := versionsIn(t, filepath.Join(root, "App", "App.csproj")); got != want {
			t.Errorf("versions %s, status %q", got, m.ctx.StatusLine)
		}
	})
}

// Following dependencies asks sources for packages nobody declared, so it
// happens only where the answer can matter: a need can be of a version newer
// than any published, or of a package no source has, so also for packages at
// their newest, and where nothing else is declared.
func TestUpdateReadsNoPackageThatCannotMatter(t *testing.T) {
	for _, tc := range []struct {
		name string
		refs []string
		want bool
	}{
		{"nothing else is declared", []string{"Top 1.0.0"}, true},
		{"the others are at their newest", []string{"Top 1.0.0", "Base 2.0.0"}, true},
		{"another is behind", []string{"Top 1.0.0", "Base 1.0.0"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, indirectFeed(), false)
			root := t.TempDir()
			for name, content := range indirectProject(tc.refs...) {
				mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			code, _, stderr := runHermetic(t, "update", "Top", "--all", "--dry-run", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if mid := feed.registrationReadsOf("Mid") > 0; mid != tc.want || feed.registrationReadsOf("Same") != 0 {
				t.Errorf("read Mid: %v, want %v; read Same %d times", mid, tc.want, feed.registrationReadsOf("Same"))
			}
		})
	}
}

// A project that builds for several frameworks asks as one that builds for
// one does, wherever the version every framework reads is written.
func TestUpdateAsksForNeededPackagesOfSeveralFrameworks(t *testing.T) {
	both := []string{"net8.0", "net10.0"}
	feed := []goldenFeedPackage{
		{id: "A", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: both}, {version: "2.0.0", frameworks: both}}},
		{id: "C", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: both}, {version: "2.0.0", frameworks: both, deps: map[string]string{"A": "[2.0.0, )"}}}},
	}
	const before, after = "A 1.0.0, C 1.0.0", "A 2.0.0, C 2.0.0"
	several := func(files map[string]string) map[string]string {
		files["App/App.csproj"] = strings.Replace(files["App/App.csproj"], "<TargetFramework>net8.0</TargetFramework>", "<TargetFrameworks>net8.0;net10.0</TargetFrameworks>", 1)
		return files
	}
	central := indirectProject("A", "C")
	central["App/App.csproj"] = strings.ReplaceAll(central["App/App.csproj"], ` Version=""`, "")
	central["Directory.Packages.props"] = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
<ItemGroup><PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="C" Version="1.0.0"/></ItemGroup></Project>`
	// Only net8.0 declares C.
	conditional := several(indirectProject("A 1.0.0", "C 1.0.0"))
	conditional["App/App.csproj"] = strings.Replace(conditional["App/App.csproj"], `Include="C" Version="1.0.0"`, `Include="C" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'"`, 1)
	for _, layout := range []struct {
		name, owner string
		files       map[string]string
	}{
		{"central", "Directory.Packages.props", several(central)},
		{"project", "App/App.csproj", several(indirectProject("A 1.0.0", "C 1.0.0"))},
		{"one framework's reference", "App/App.csproj", conditional},
	} {
		for _, tc := range []struct {
			name string
			args []string
			code ExitCode
			want string
		}{
			{"refused", nil, ExitRefused, before},
			{"flag", []string{"--include-needed"}, ExitSuccess, after},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				root := linkedCLIRoot(t, layout.files, feed)
				code, stdout, stderr := runHermetic(t, append([]string{"update", "C", "--all", "--project", root, "--format", "json"}, tc.args...)...)
				if got := versionsIn(t, filepath.Join(root, filepath.FromSlash(layout.owner))); code != tc.code || got != tc.want {
					t.Fatalf("code %d, versions %s, want %d, %s\n%s", code, got, tc.code, tc.want, stderr)
				}
				var doc neededDoc
				if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
					t.Fatal(err)
				}
				if got := neededText(doc.AlsoUpdates); got != "A 1.0.0 > 2.0.0" {
					t.Errorf("alsoUpdates %q", got)
				}
				if strings.Contains(stderr, "restore fails") {
					t.Errorf("warns about a package it asks for:\n%s", stderr)
				}
			})
		}
	}
}
