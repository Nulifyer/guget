package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

func centralPinFeed() []goldenFeedPackage {
	return []goldenFeedPackage{
		{id: "Design", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Relational": "[1.0.0, )"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Relational": "[2.0.0, )"}},
		}},
		{id: "Relational", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}},
		}},
	}
}

// centralPinFiles is App, which references Design and gets Relational
// transitively, with both versions in Directory.Packages.props. With
// other, a second project references Relational itself.
func centralPinFiles(pinning string, other bool) map[string]string {
	project := func(id string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="` + id + `"/></ItemGroup></Project>`
	}
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><CentralPackageTransitivePinningEnabled>` + pinning + `</CentralPackageTransitivePinningEnabled></PropertyGroup>
<ItemGroup><PackageVersion Include="Design" Version="1.0.0"/><PackageVersion Include="Relational" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj": project("Design"),
	}
	if other {
		files["Data/Data.csproj"] = project("Relational")
	}
	return files
}

func centralVersionsIn(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "Directory.Packages.props"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, id := range []string{"Design", "Relational"} {
		_, after, _ := strings.Cut(string(data), `Include="`+id+`" Version="`)
		version, _, _ := strings.Cut(after, `"`)
		out = append(out, id+" "+version)
	}
	return strings.Join(out, ", ")
}

// With CentralPackageTransitivePinningEnabled, a PackageVersion also pins a
// package a project only gets transitively, and restore refuses a package
// that needs a newer one (NU1109). A bulk update moves the pin with the
// package. Where the pin stays, so does the package, and a warning names
// it; a package the user names moves, with a warning.
func TestUpdateMindsCentralTransitivePins(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pinning       string
		other         bool
		args          []string
		want, warning string
	}{
		{"bulk", "true", false, []string{"--all"}, "Design 2.0.0, Relational 2.0.0", ""},
		{"one project", "true", false, []string{"--file", "App/App.csproj"}, "Design 1.0.0, Relational 1.0.0", "Update Relational first: 1.0.0 -> >=2.0.0 (Directory.Packages.props)"},
		{"bulk with a reference", "true", true, []string{"--all"}, "Design 2.0.0, Relational 2.0.0", ""},
		{"pinning off", "false", false, []string{"--all"}, "Design 2.0.0, Relational 1.0.0", ""},
		{"named", "true", false, []string{"Design", "--all", "--version", "2.0.0"}, "Design 2.0.0, Relational 1.0.0", "Design 2.0.0: it needs Relational >=2.0.0, declared as 1.0.0 (Directory.Packages.props); restore may fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, centralPinFiles(tc.pinning, tc.other), centralPinFeed())
			// Opened through a symlink, as a macOS temp folder is.
			workspace := filepath.Join(t.TempDir(), "ws")
			if err := os.Symlink(root, workspace); err != nil {
				workspace = root
			}
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", workspace, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := centralVersionsIn(t, root); got != tc.want {
				t.Fatalf("versions %s, want %s\nstderr=%s", got, tc.want, stderr)
			}
			warnings := strings.Join(decodePlan(t, stdout).Warnings, "\n")
			if tc.warning == "" && strings.Contains(warnings, "Relational") || !strings.Contains(warnings, tc.warning) {
				t.Fatalf("warnings %q, want %q", warnings, tc.warning)
			}
		})
	}
	t.Run("u", func(t *testing.T) {
		m, _, root := newActionTestAppFiles(t, centralPinFiles("true", false), centralPinFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("Design")
		afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
		if got := centralVersionsIn(t, root); got != "Design 1.0.0, Relational 1.0.0" || askedNeeded(m) != "Relational 1.0.0 → 2.0.0" {
			t.Fatalf("versions %s, asks %q, status %q", got, askedNeeded(m), m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		if got := centralVersionsIn(t, root); got != "Design 2.0.0, Relational 2.0.0" {
			t.Fatalf("versions %s, status %q", got, m.ctx.StatusLine)
		}
	})
}

// A PackageVersion that pins a package no project references is a row of
// its central file: list shows it, and update moves it by name, asking for
// what the projects it is for need newer.
func TestCentralPinsAreListedAndUpdated(t *testing.T) {
	feed := append(centralPinFeed(), goldenFeedPackage{id: "Abstractions", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}},
	}})
	feed[1].versions[1].deps = map[string]string{"Abstractions": "[2.0.0, )"}
	files := func(pinning, pin string, app ...string) map[string]string {
		refs := ""
		for _, id := range app {
			refs += `<PackageReference Include="` + id + `"/>`
		}
		return map[string]string{
			"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><CentralPackageTransitivePinningEnabled>` + pinning + `</CentralPackageTransitivePinningEnabled></PropertyGroup>
<ItemGroup><PackageVersion Include="Design" Version="1.0.0"/><PackageVersion Include="Relational" Version="` + pin + `"/><PackageVersion Include="Abstractions" Version="1.0.0"/></ItemGroup></Project>`,
			"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>` + refs + `</ItemGroup></Project>`,
			// Outside central management: the pins are not for it.
			"Old/Old.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup></Project>`,
		}
	}
	const start = "Design 1.0.0, Relational 1.0.0; Abstractions 1.0.0"
	versions := func(root string) string {
		data, err := os.ReadFile(filepath.Join(root, "Directory.Packages.props"))
		if err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(string(data), `Include="Abstractions" Version="`)
		version, _, _ := strings.Cut(after, `"`)
		old, err := os.ReadFile(filepath.Join(root, "Old", "Old.csproj"))
		if err != nil || strings.Contains(string(old), "PackageReference") {
			t.Fatalf("Old.csproj changed: %s %v", old, err)
		}
		return centralVersionsIn(t, root) + "; Abstractions " + version
	}
	for _, tc := range []struct {
		name, pinning, pin string
		app                []string
		args               []string
		code               ExitCode
		want, said         string
	}{
		{"by name", "true", "1.0.0", []string{"Design"}, []string{"Abstractions", "--all"}, ExitSuccess, "Design 1.0.0, Relational 1.0.0; Abstractions 2.0.0", ""},
		{"needs another pin", "true", "1.0.0", []string{"Design"}, []string{"Relational", "--all"}, ExitRefused, start, "Abstractions 1.0.0 -> 2.0.0"},
		{"needs a reference", "true", "1.0.0", []string{"Design", "Abstractions"}, []string{"Relational", "--all"}, ExitRefused, start, "Abstractions 1.0.0 -> 2.0.0"},
		{"--include-needed", "true", "1.0.0", []string{"Design", "Abstractions"}, []string{"Relational", "--all", "--include-needed"}, ExitSuccess, "Design 1.0.0, Relational 2.0.0; Abstractions 2.0.0", ""},
		{"--version", "true", "1.0.0", []string{"Design"}, []string{"Relational", "--all", "--version", "2.0.0"}, ExitSuccess, "Design 1.0.0, Relational 2.0.0; Abstractions 1.0.0", ""},
		{"--file", "true", "1.0.0", []string{"Design"}, []string{"Abstractions", "--file", "Directory.Packages.props"}, ExitSuccess, "Design 1.0.0, Relational 1.0.0; Abstractions 2.0.0", ""},
		{"pinning off --version", "false", "1.0.0", []string{"Design"}, []string{"Relational", "--all", "--version", "2.0.0"}, ExitSuccess, "Design 1.0.0, Relational 2.0.0; Abstractions 1.0.0", ""},
		{"bulk", "true", "1.0.0", []string{"Design", "Abstractions"}, []string{"--all"}, ExitSuccess, "Design 2.0.0, Relational 2.0.0; Abstractions 2.0.0", ""},
		{"bulk leaves an exact pin", "true", "[1.0.0]", []string{"Design"}, []string{"--all"}, ExitSuccess, "Design 1.0.0, Relational [1.0.0]; Abstractions 2.0.0", "Update Relational first"},
		{"bulk --include-pinned", "true", "[1.0.0]", []string{"Design"}, []string{"--all", "--include-pinned"}, ExitSuccess, "Design 2.0.0, Relational [2.0.0]; Abstractions 2.0.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, files(tc.pinning, tc.pin, tc.app...), feed)
			code, _, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", root)...)
			if got := versions(root); code != tc.code || got != tc.want || !strings.Contains(stderr, tc.said) {
				t.Fatalf("exit %d, versions %s\nwant %d, %s, saying %q\nstderr=%s", code, got, tc.code, tc.want, tc.said, stderr)
			}
		})
	}
	// Named, an exact pin is refused where nobody can answer, and listed.
	t.Run("an exact pin by name", func(t *testing.T) {
		root := linkedCLIRoot(t, files("true", "[1.0.0]", "Design"), centralPinFeed())
		update := func(args ...string) (ExitCode, planDocument, string) {
			code, stdout, stderr := runHermetic(t, append([]string{"update", "Relational", "--project", root, "--format", "json"}, args...)...)
			return code, decodePlan(t, stdout), stderr
		}
		code, doc, stderr := update()
		if got := neededText(doc.AlsoUpdates); code != ExitRefused || got != "Relational 1.0.0 > 2.0.0 pinned" || !strings.Contains(stderr, "--include-pinned") {
			t.Errorf("exit %d, alsoUpdates %q\n%s", code, got, stderr)
		}
		if got := versions(root); got != "Design 1.0.0, Relational [1.0.0]; Abstractions 1.0.0" {
			t.Errorf("the refusal wrote %s", got)
		}
		if code, _, stderr := update("--include-pinned"); code != ExitSuccess || versions(root) != "Design 1.0.0, Relational [2.0.0]; Abstractions 1.0.0" {
			t.Errorf("--include-pinned: exit %d, %s\n%s", code, versions(root), stderr)
		}
	})
	t.Run("list", func(t *testing.T) {
		root := linkedCLIRoot(t, files("true", "1.0.0", "Design"), feed)
		listed := func(args ...string) string {
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess && code != ExitPartial {
				t.Fatalf("exit %d\n%s", code, stderr)
			}
			var out []string
			for _, row := range decodeList(t, stdout).Packages {
				out = append(out, row.Package+" in "+row.Project)
			}
			return strings.Join(out, ", ")
		}
		const want = "Abstractions in Directory.Packages.props, Design in App.csproj, Relational in Directory.Packages.props"
		if got := listed("list"); got != want {
			t.Errorf("list %s, want %s", got, want)
		}
		if got := listed("list", "--outdated"); got != want {
			t.Errorf("list --outdated %s, want %s", got, want)
		}
		// The files an update only checks are not changes.
		code, stdout, stderr := runHermetic(t, "update", "Abstractions", "--all", "--dry-run", "--project", root, "--format", "json")
		if changes := decodePlan(t, stdout).Changes; code != ExitSuccess || len(changes) != 1 || changes[0].Version != "2.0.0" {
			t.Errorf("exit %d, changes %v\n%s", code, changes, stderr)
		}
		if got := listed("show", "Relational"); got != "Relational in Directory.Packages.props" {
			t.Errorf("show %s", got)
		}
	})
	t.Run("TUI", func(t *testing.T) {
		m, _, root := newActionTestAppFiles(t, files("true", "1.0.0", "Design", "Abstractions"), feed)
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("Relational")
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
		if asked := askedNeeded(m); asked != "Abstractions 1.0.0 → 2.0.0" {
			t.Fatalf("asks %q, status %q", asked, m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		if got := versions(root); got != "Design 1.0.0, Relational 2.0.0; Abstractions 2.0.0" {
			t.Fatalf("versions %s, status %q", got, m.ctx.StatusLine)
		}
	})
}

// Ctrl+U in All Projects moves a pin with the packages that need it.
func TestUpdateShownMovesCentralPins(t *testing.T) {
	m, messages, root := newActionTestAppFiles(t, centralPinFiles("true", false), centralPinFeed())
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl})))
	if m.confirmShown.active {
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		finishActionReload(t, m, messages)
	}
	if got := centralVersionsIn(t, root); got != "Design 2.0.0, Relational 2.0.0" {
		t.Fatalf("versions %s, status %q", got, m.ctx.StatusLine)
	}
}

// A pin written for some frameworks only, or with an Update entry too, is
// not one guget can edit, so it gets no row and fails no bulk update.
func TestConditionalCentralPinsHaveNoRow(t *testing.T) {
	const pin = `<PackageVersion Include="Relational" Version="1.0.0"/>`
	for name, written := range map[string]string{
		"for one framework": strings.Replace(pin, "/>", ` Condition="'$(TargetFramework)' == 'net8.0'"/>`, 1),
		"with an Update":    pin + `<PackageVersion Update="Relational" Version="1.0.1"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			files := centralPinFiles("true", false)
			files["Directory.Packages.props"] = strings.Replace(files["Directory.Packages.props"], pin, written, 1)
			feed := centralPinFeed()
			feed[0].versions[1].deps = nil // Design 2.0.0 does not need Relational moved
			root := linkedCLIRoot(t, files, feed)
			_, stdout, _ := runHermetic(t, "list", "--project", root, "--format", "json")
			for _, row := range decodeList(t, stdout).Packages {
				if row.Package == "Relational" {
					t.Errorf("row %+v", row)
				}
			}
			for range 2 {
				code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
				if got := readFile(t, filepath.Join(root, "Directory.Packages.props")); code != ExitSuccess || !strings.Contains(got, written) || !strings.Contains(got, `Include="Design" Version="2.0.0"`) {
					t.Fatalf("exit %d:\n%s\n%s", code, got, stderr)
				}
			}
		})
	}
}

// With several sources a pin does not say which one it comes from. A bulk
// update moves it all the same.
func TestBulkUpdateMovesCentralPinsWithSeveralSources(t *testing.T) {
	root := linkedCLIRoot(t, centralPinFiles("true", false), centralPinFeed())
	first, second := newGoldenFeed(t, centralPinFeed(), false), newGoldenFeed(t, centralPinFeed(), false)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="one" value="`+first.indexURL()+`"/><add key="two" value="`+second.indexURL()+`"/></packageSources></configuration>`)
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
	if got := centralVersionsIn(t, root); code != ExitSuccess || got != "Design 2.0.0, Relational 2.0.0" {
		t.Fatalf("code %d, versions %s\n%s", code, got, stderr)
	}
}
