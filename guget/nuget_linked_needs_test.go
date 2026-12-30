package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// linkedNeedsFeed: Top 2.0.0 needs Base 2.0.0 through Mid, and Base 2.0.0
// needs Extra 2.0.0.
func linkedNeedsFeed() []goldenFeedPackage {
	v := func(version string, deps ...string) goldenFeedVersion {
		out := goldenFeedVersion{version: version, frameworks: []string{"net8.0"}, deps: map[string]string{}}
		for _, dep := range deps {
			id, at, _ := strings.Cut(dep, " ")
			out.deps[id] = "[" + at + ", )"
		}
		return out
	}
	return []goldenFeedPackage{
		{id: "Top", versions: []goldenFeedVersion{v("1.0.0", "Mid 1.0.0"), v("2.0.0", "Mid 2.0.0")}},
		{id: "Mid", versions: []goldenFeedVersion{v("1.0.0", "Base 1.0.0"), v("2.0.0", "Base 2.0.0")}},
		{id: "Base", versions: []goldenFeedVersion{v("1.0.0"), v("2.0.0", "Extra 2.0.0")}},
		{id: "Extra", versions: []goldenFeedVersion{v("1.0.0"), v("2.0.0")}},
	}
}

func linkedNeedsProject(references []string, refs ...string) string {
	text := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`
	for _, name := range references {
		text += `<ProjectReference Include="../` + name + `/` + name + `.csproj"/>`
	}
	for _, ref := range refs {
		id, version, _ := strings.Cut(ref, " ")
		version, private := strings.CutSuffix(version, " private")
		text += `<PackageReference Include="` + id + `" Version="` + version + `"`
		if private {
			text += ` PrivateAssets="all"`
		}
		text += `/>`
	}
	return text + `</ItemGroup></Project>`
}

// A project that builds against the updated one restores its packages too,
// so what it declares itself counts: restore refuses one older than the
// update needs (NU1605), or one it allows no newer (NU1608). In All
// Projects, and with --all, the one question names those as well. An update
// of one project, by any key or command, leaves the others alone and says what
// they need.
func TestUpdateAsksForPackagesLinkedProjectsDeclare(t *testing.T) {
	// App builds against Lib through Mid; Far builds against neither.
	files := map[string]string{
		"Lib/Lib.csproj":   linkedNeedsProject(nil, "Top 1.0.0"),
		"Core/Core.csproj": linkedNeedsProject([]string{"Lib"}),
		"App/App.csproj":   linkedNeedsProject([]string{"Core"}, "Base 1.0.0"),
		"Web/Web.csproj":   linkedNeedsProject([]string{"App"}, "Extra 1.0.0"),
		"Far/Far.csproj":   linkedNeedsProject(nil, "Base 1.0.0"),
	}
	versions := func(root string) string {
		var out []string
		for _, name := range []string{"Lib", "App", "Web", "Far"} {
			out = append(out, name+": "+versionsIn(t, filepath.Join(root, name, name+".csproj")))
		}
		return strings.Join(out, "; ")
	}
	const (
		before = "Lib: Top 1.0.0; App: Base 1.0.0; Web: Extra 1.0.0; Far: Base 1.0.0"
		alone  = "Lib: Top 2.0.0; App: Base 1.0.0; Web: Extra 1.0.0; Far: Base 1.0.0"
		all    = "Lib: Top 2.0.0; App: Base 2.0.0; Web: Extra 2.0.0; Far: Base 1.0.0"

		appNeeds, webNeeds = "Base 1.0.0 in App.csproj needs >=2.0.0", "Extra 1.0.0 in Web.csproj needs >=2.0.0"
		// A version picked warns as add does, in every scope.
		appPicked, webPicked = "Top 2.0.0: it needs Base >=2.0.0, declared as 1.0.0 (App.csproj); restore may fail", "Top 2.0.0: it needs Extra >=2.0.0, declared as 1.0.0 (Web.csproj); restore may fail"
	)
	for _, tc := range []struct {
		name, project, asked, want string
		press                      func(m *App) ui.Effect
	}{
		{"All Projects", "", "Base 1.0.0 → 2.0.0, Extra 1.0.0 → 2.0.0", all, keyU},
		{"one project", "Lib.csproj", "", alone, keyU},
		{"v on one project", "Lib.csproj", "", alone, pickTwo},
		{"v on All Projects", "", "", alone, pickTwo},
		{"Ctrl+U on one project", "Lib.csproj", "", alone, keyCtrlU},
		{"Ctrl+U on All Projects", "", "", strings.Replace(all, "Far: Base 1", "Far: Base 2", 1), keyCtrlU},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, files, linkedNeedsFeed())
			m.ctx.Width = 300 // the status has every warning
			m.selectProjectByKey("")
			if tc.project != "" {
				selectProjectFile(t, m, filepath.Join(root, "Lib", tc.project))
			}
			m.rebuildPackageRows()
			m.selectPackageByName("Top")
			executeActionCmd(t, m, tc.press(m))
			if m.confirmShown.active {
				executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
				finishActionReload(t, m, messages)
			}
			if asked := askedNeeded(m); asked != tc.asked {
				t.Fatalf("asks %q, want %q, status %q", asked, tc.asked, m.ctx.StatusLine)
			}
			if tc.asked != "" {
				if got := versions(root); got != before {
					t.Fatalf("wrote before the answer: %s", got)
				}
				executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
			}
			if got := versions(root); got != tc.want {
				t.Fatalf("versions %s, want %s, status %q", got, tc.want, m.ctx.StatusLine)
			}
			// An update of one project says what the ones built against it need.
			said := m.ctx.StatusLine
			notes, picked := []string{appNeeds, webNeeds}, strings.HasPrefix(tc.name, "v ")
			if picked {
				notes = []string{appPicked, webPicked}
			}
			if strings.HasPrefix(tc.name, "Ctrl+U") {
				said = m.logPlainText()
			}
			for _, note := range notes {
				if got := strings.Count(said, note); got != map[bool]int{true: 1}[tc.project != "" || picked] {
					t.Errorf("said %q %d times, status %q\n%s", note, got, m.ctx.StatusLine, said)
				}
			}
		}))
	}
	for _, tc := range []struct {
		name, want string
		args       []string
		code       ExitCode
	}{
		{"cli refuses", before, []string{"update", "Top", "--all"}, ExitRefused},
		{"cli alone covers every project", before, []string{"update", "Top"}, ExitRefused},
		{"cli --include-needed", all, []string{"update", "Top", "--all", "--include-needed"}, ExitSuccess},
		{"cli --file", alone, []string{"update", "Top", "--file", "Lib/Lib.csproj"}, ExitSuccess},
		{"cli bulk --file", alone, []string{"update", "--file", "Lib/Lib.csproj"}, ExitSuccess},
		{"cli --version --file", alone, []string{"update", "Top", "--version", "2.0.0", "--file", "Lib/Lib.csproj"}, ExitSuccess},
		{"cli --version", alone, []string{"update", "Top", "--version", "2.0.0", "--all"}, ExitSuccess},
		{"cli bulk", strings.Replace(all, "Far: Base 1", "Far: Base 2", 1), []string{"update", "--all"}, ExitSuccess},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			root := linkedCLIRoot(t, files, linkedNeedsFeed())
			code, _, stderr := runHermetic(t, append(tc.args, "--project", root)...)
			if got := versions(root); code != tc.code || got != tc.want {
				t.Fatalf("exit %d, versions %s\nwant %d, %s\n%s", code, got, tc.code, tc.want, stderr)
			}
			// --file names what a linked project now needs too.
			warned := strings.Contains(stderr, "Top: "+appNeeds) && strings.Contains(stderr, "Top: "+webNeeds)
			want := strings.HasSuffix(tc.name, "--file")
			if slices.Contains(tc.args, "--version") {
				warned, want = strings.Contains(stderr, appPicked) && strings.Contains(stderr, webPicked), true
			}
			if warned != want {
				t.Errorf("warned %v, want %v:\n%s", warned, want, stderr)
			}
		}))
	}
}

func keyU(m *App) ui.Effect {
	return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
}

func keyCtrlU(m *App) ui.Effect {
	return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl})))
}

// pickTwo is v and version 2.0.0.
func pickTwo(m *App) ui.Effect {
	return afterSettle(m, m.applyEcoVersion(selectedRow(m), "2.0.0", scopeSelected))
}

// A picked version that needs another package of its own project newer, here
// through one it does not declare, is written with a warning.
func TestAPickedVersionSaysWhatItsOwnProjectNeeds(t *testing.T) {
	const want = "Top 2.0.0: it needs Base >=2.0.0, declared as 1.0.0 (Lib.csproj); restore may fail"
	files := map[string]string{"Lib/Lib.csproj": linkedNeedsProject(nil, "Top 1.0.0", "Base 1.0.0")}
	m, _, root := newActionTestAppFiles(t, files, linkedNeedsFeed())
	selectProjectFile(t, m, filepath.Join(root, "Lib", "Lib.csproj"))
	m.rebuildPackageRows()
	m.selectPackageByName("Top")
	executeActionCmd(t, m, pickTwo(m))
	if got := versionsIn(t, filepath.Join(root, "Lib", "Lib.csproj")); got != "Top 2.0.0, Base 1.0.0" || strings.Count(m.ctx.StatusLine, want) != 1 {
		t.Errorf("v: %s, status %q", got, m.ctx.StatusLine)
	}
	root = linkedCLIRoot(t, files, linkedNeedsFeed())
	code, _, stderr := runHermetic(t, "update", "Top", "--version", "2.0.0", "--file", "Lib/Lib.csproj", "--project", root)
	if code != ExitSuccess || strings.Count(stderr, want) != 1 {
		t.Errorf("--version: exit %d: %s", code, stderr)
	}
}

// The package that needs a linked project's one newer may name it itself, and
// the JSON has the warning too.
func TestUpdateFileWarnsInJSONOfALinkedProjectsNeed(t *testing.T) {
	packages := []goldenFeedPackage{
		{id: "Top", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Base": "[2.0.0, )"}}}},
		{id: "Base", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
	}
	for _, tc := range []struct {
		base string
		want []string
	}{
		{"Base 1.0.0", []string{"Top: Base 1.0.0 in App.csproj needs >=2.0.0"}},
		{"Base 2.0.0", nil},
	} {
		root := linkedCLIRoot(t, map[string]string{
			"Lib/Lib.csproj": linkedNeedsProject(nil, "Top 1.0.0"),
			"App/App.csproj": linkedNeedsProject([]string{"Lib"}, tc.base),
		}, packages)
		code, stdout, stderr := runHermetic(t, "update", "Top", "--file", "Lib/Lib.csproj", "--project", root, "--format", "json")
		if got := versionsIn(t, filepath.Join(root, "Lib", "Lib.csproj")); code != ExitSuccess || got != "Top 2.0.0" {
			t.Fatalf("exit %d, Lib has %s: %s", code, got, stderr)
		}
		var got []string
		for _, w := range decodePlan(t, stdout).Warnings {
			if strings.HasPrefix(w, "Top: ") {
				got = append(got, w)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: warnings %q, want %q", tc.base, got, tc.want)
		}
	}
}

// A run that leaves a pin where it is also leaves the packages that need it
// newer in the projects that restore with it, whichever builds against the
// other.
func TestBulkUpdateMindsPinsOfLinkedProjects(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lib, app []string
		want     string
	}{
		{"the project above pins", []string{"Top 1.0.0"}, []string{"Base [1.0.0]"}, "Top 1.0.0; Base [1.0.0]"},
		{"the project below pins", []string{"Base [1.0.0]"}, []string{"Top 1.0.0"}, "Base [1.0.0]; Top 1.0.0"},
		{"the project below bounds", []string{"Base [1.0.0,2.0.0)"}, []string{"Top 1.0.0"}, "Base [1.0.0,2.0.0); Top 1.0.0"},
		{"the pin is private", []string{"Base [1.0.0] private"}, []string{"Top 1.0.0"}, "Base [1.0.0]; Top 2.0.0"},
		{"the package is private", []string{"Top 1.0.0 private"}, []string{"Base [1.0.0]"}, "Top 2.0.0; Base [1.0.0]"},
	} {
		files := map[string]string{
			"Lib/Lib.csproj": linkedNeedsProject(nil, tc.lib...),
			"App/App.csproj": linkedNeedsProject([]string{"Lib"}, tc.app...),
		}
		versions := func(root string) string {
			return versionsIn(t, filepath.Join(root, "Lib", "Lib.csproj")) + "; " + versionsIn(t, filepath.Join(root, "App", "App.csproj"))
		}
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, files, linkedNeedsFeed())
			code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
			if got := versions(root); code != ExitSuccess || got != tc.want {
				t.Errorf("exit %d, versions %s, want %s\n%s", code, got, tc.want, stderr)
			}
			m, messages, root := newActionTestAppFiles(t, files, linkedNeedsFeed())
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl})))
			if m.confirmShown.active {
				executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
				finishActionReload(t, m, messages)
			}
			if got := versions(root); got != tc.want {
				t.Errorf("Ctrl+U: versions %s, want %s, status %q", got, tc.want, m.ctx.StatusLine)
			}
		})
	}
}
