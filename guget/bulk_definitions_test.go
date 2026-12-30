package main

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// definitionsFeed is cond's EF Core in small: Db 3.0.0 is the newest
// netstandard2.0 (net48) can use, 9.0.0 is for net8.0 and needs Cache
// 9.0.0 first.
func definitionsFeed() []goldenFeedPackage {
	return []goldenFeedPackage{
		{id: "Db", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"netstandard2.0"}},
			{version: "3.0.0", frameworks: []string{"netstandard2.0"}},
			{version: "8.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Cache": "8.0.0"}},
			{version: "9.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Cache": "9.0.0"}},
		}},
		{id: "Cache", versions: []goldenFeedVersion{
			{version: "8.0.0", frameworks: []string{"net8.0"}},
			{version: "9.0.0", frameworks: []string{"net8.0"}},
		}},
	}
}

// definitionsFiles: C defines Db once per framework, 1.0.0 for net48 and
// 8.0.0 for net8.0; E pins Cache to [8.0.0], so its Db stays at 8.0.0.
func definitionsFiles() map[string]string {
	return map[string]string{
		"C/C.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net48'">
    <PackageReference Include="Db" Version="1.0.0" />
  </ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'">
    <PackageReference Include="Db" Version="8.0.0" />
  </ItemGroup>
</Project>
`,
		"E/E.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Db" Version="8.0.0" />
    <PackageReference Include="Cache" Version="[8.0.0]" />
  </ItemGroup>
</Project>
`,
	}
}

var dbVersions = regexp.MustCompile(`Include="Db" Version="([^"]+)"`)

func dbVersionsIn(t *testing.T, path string) string {
	t.Helper()
	var out []string
	for _, m := range dbVersions.FindAllStringSubmatch(readFile(t, path), -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

// An update without PACKAGE gives each definition of a file that defines
// the package once per framework its own target, also when the package
// is held back in another project of the run, and never writes one
// version over all of them: the net8.0 definition is not moved down to
// net48's 3.0.0.
func TestUpdateWithoutPackageMovesEachDefinitionWhenNarrowed(t *testing.T) {
	for _, args := range [][]string{{"update", "--all"}, {"update", "--file", "C/C.csproj", "--file", "E/E.csproj"}, {"update", "--file", "C/C.csproj"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, definitionsFiles(), definitionsFeed())
			for i, arg := range args {
				if strings.HasSuffix(arg, ".csproj") {
					args[i] = filepath.Join(root, arg)
				}
			}
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
				t.Fatalf("C: Db %s, want 3.0.0 9.0.0\nstdout=%s\nstderr=%s", got, stdout, stderr)
			}
			if got := dbVersionsIn(t, filepath.Join(root, "E", "E.csproj")); got != "8.0.0" {
				t.Fatalf("E: Db %s, want 8.0.0", got)
			}
		})
	}
}

// Ctrl+U writes every definition of a package in a file, each its own
// target, as update --all does: Db's two in C.csproj, and the two
// definitions of the property Json takes its version from.
func TestCtrlUMovesEveryDefinitionInAFile(t *testing.T) {
	files := definitionsFiles()
	files["Directory.Build.props"] = `<Project>
  <PropertyGroup>
    <JsonVersion Condition="'$(TargetFramework)' == 'net48'">1.0.0</JsonVersion>
    <JsonVersion Condition="'$(TargetFramework)' != 'net48'">1.0.0</JsonVersion>
  </PropertyGroup>
</Project>
`
	files["C/C.csproj"] = strings.Replace(files["C/C.csproj"], "</Project>", `  <ItemGroup><PackageReference Include="Json" Version="$(JsonVersion)" /></ItemGroup>
</Project>`, 1)
	feed := append(definitionsFeed(), goldenFeedPackage{id: "Json", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "2.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "3.0.0", frameworks: []string{"net8.0"}},
	}})
	m, messages, root := newActionTestAppFiles(t, files, feed)
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	afterSettle(m, m.HandleEvent(ctrl('u')))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
	if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
		t.Fatalf("C: Db %s, want 3.0.0 9.0.0; status %q", got, m.ctx.StatusLine)
	}
	if got := dbVersionsIn(t, filepath.Join(root, "E", "E.csproj")); got != "8.0.0" {
		t.Fatalf("E: Db %s, want 8.0.0", got)
	}
	props := readFile(t, filepath.Join(root, "Directory.Build.props"))
	if !strings.Contains(props, `'net48'">2.0.0<`) || !strings.Contains(props, `'net48'">3.0.0<`) {
		t.Fatalf("Directory.Build.props:\n%s\nstatus %q", props, m.ctx.StatusLine)
	}
}

// A reference under a TargetFramework condition is judged against the
// frameworks that read it, as update --all writes it: compat's Multi
// (net48;net8.0) references Db for net8.0 only. The TUI row offers
// net8.0's target, not a version net48 can use, the detail says which
// frameworks declare it, Ctrl+U moves it, and list --outdated lists it.
func TestConditionalReferenceIsJudgedByItsOwnFrameworks(t *testing.T) {
	files := map[string]string{"Multi/Multi.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Db" Version="8.0.0" Condition="'$(TargetFramework)' == 'net8.0'" />
  </ItemGroup>
</Project>
`}
	feed := definitionsFeed()[:1]
	feed[0].versions = []goldenFeedVersion{
		{version: "3.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "8.0.0", frameworks: []string{"net8.0"}},
		{version: "9.0.0", frameworks: []string{"net8.0"}},
	}
	t.Run("list --outdated", func(t *testing.T) {
		root := linkedCLIRoot(t, files, feed)
		_, stdout, stderr := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
		var rows []string
		for _, row := range decodeList(t, stdout).Packages {
			if row.UpdateTarget != nil {
				rows = append(rows, row.Package+" "+*row.UpdateTarget)
			}
		}
		if strings.Join(rows, "; ") != "Db 9.0.0" {
			t.Fatalf("rows %q\nstdout=%s\nstderr=%s", rows, stdout, stderr)
		}
	})
	t.Run("tui", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, feed)
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		var row packageRow
		for _, r := range m.packages.rows {
			if r.eco != nil && r.name == "Db" {
				row = r
			}
		}
		if row.eco == nil || row.eco.UpdateTo() != "9.0.0" || len(row.eco.Unusable) != 0 {
			t.Fatalf("row %+v", row.eco)
		}
		dep := row.eco.refs[0].project.project.Dependencies[row.eco.refs[0].index]
		if !slices.ContainsFunc(dep.Notes, func(n ecosystem.Note) bool { return n.Label == "Condition" && n.Text == "net8.0 only" }) {
			t.Fatalf("notes %+v", dep.Notes)
		}
		afterSettle(m, m.HandleEvent(ctrl('u')))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		if got := dbVersionsIn(t, filepath.Join(root, "Multi", "Multi.csproj")); got != "9.0.0" {
			t.Fatalf("Db %s, want 9.0.0; status %q", got, m.ctx.StatusLine)
		}
	})
}

// A second Ctrl+U has nothing to update when what is left waits for a
// package the run does not move: E's Db needs Cache 9.0.0, which E pins
// to [8.0.0]. It says so instead of asking to update a package it would
// leave where it is.
func TestSecondCtrlUSkipsMovesThatWait(t *testing.T) {
	m, messages, root := newActionTestAppFiles(t, definitionsFiles(), definitionsFeed())
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	afterSettle(m, m.HandleEvent(ctrl('u')))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
	if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
		t.Fatalf("C: Db %s; status %q", got, m.ctx.StatusLine)
	}
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if m.confirmShown.active {
		t.Fatalf("asks %q", m.confirmShown.plan.question())
	}
	if !strings.Contains(m.ctx.StatusLine, "Nothing shown to update") || !strings.Contains(m.ctx.StatusLine, "1 needs another package first") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// u writes every definition its row covers, each its own target, as
// Ctrl+U does, rather than one per press: on All Projects, Db's row covers
// both definitions in C.csproj and E's, so one u takes C to 3.0.0 (net48)
// and 9.0.0 (net8.0) and E to 9.0.0, with nothing left for another press.
// U on C's net48 row does the same.
func TestUMovesEveryDefinitionItCovers(t *testing.T) {
	feed := definitionsFeed()
	for i := range feed[0].versions {
		feed[0].versions[i].deps = nil // no Cache first
	}
	for _, key := range []rune{'u', 'U'} {
		t.Run(string(key), func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, definitionsFiles(), feed)
			m.selectProjectByKey("")
			if key == 'U' {
				for _, p := range m.eco.projects {
					if filepath.Base(p.project.Manifest) == "C.csproj" {
						m.selectProjectByKey(ecoProjectKey(p))
					}
				}
			}
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("Db")
			effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Text: string(key)})))
			if m.confirmUpdate.active {
				effect = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
			}
			executeActionCmd(t, m, effect)
			finishActionReload(t, m, messages)
			if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
				t.Fatalf("C: Db %s, want 3.0.0 9.0.0; status %q", got, m.ctx.StatusLine)
			}
			if got := dbVersionsIn(t, filepath.Join(root, "E", "E.csproj")); got != "9.0.0" {
				t.Fatalf("E: Db %s, want 9.0.0; status %q", got, m.ctx.StatusLine)
			}
			if strings.Contains(m.ctx.StatusLine, "again") {
				t.Fatalf("status %q", m.ctx.StatusLine)
			}
		})
	}
}
