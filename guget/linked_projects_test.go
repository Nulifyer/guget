package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// linkedFeed has Db 2.0.0 for netstandard2.0, 3.0.0 for net6.0, and 4.0.0
// for net8.0, as Npgsql has in the review's c2 workspace.
func linkedFeed() []goldenFeedPackage {
	return []goldenFeedPackage{{id: "Db", versions: []goldenFeedVersion{
		{version: "1.0.0"},
		{version: "2.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "3.0.0", frameworks: []string{"net6.0"}},
		{version: "4.0.0", frameworks: []string{"net8.0"}},
	}}}
}

// linkedFiles is c2 with ProjectReference links: S6 and S8 build against
// the library M (netstandard2.0;net8.0); T8 stands alone.
func linkedFiles() map[string]string {
	return linkedFilesAt(map[string]string{})
}

// linkedFilesAt is linkedFiles with Db at the version at gives each
// project, 1.0.0 where it gives none.
func linkedFilesAt(at map[string]string) map[string]string {
	project := func(name, frameworks string, refs ...string) string {
		version := at[name]
		if version == "" {
			version = "1.0.0"
		}
		items := `<PackageReference Include="Db" Version="` + version + `" />`
		for _, ref := range refs {
			items += `<ProjectReference Include="` + ref + `" />`
		}
		return "<Project>\n  <PropertyGroup><TargetFrameworks>" + frameworks + "</TargetFrameworks></PropertyGroup>\n  <ItemGroup>" + items + "</ItemGroup>\n</Project>\n"
	}
	return map[string]string{
		"M/M.csproj":   project("M", "netstandard2.0;net8.0"),
		"S6/S6.csproj": project("S6", "net6.0", `..\M\M.csproj`),
		"S8/S8.csproj": project("S8", "net8.0", "../M/M.csproj"),
		"T8/T8.csproj": project("T8", "net8.0"),
	}
}

var dbVersion = regexp.MustCompile(`Include="Db" Version="([^"]+)"`)

func linkedVersionsOf(t *testing.T, root string) string {
	t.Helper()
	var out []string
	for _, name := range []string{"M", "S6", "S8", "T8"} {
		data, err := os.ReadFile(filepath.Join(root, name, name+".csproj"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, name+" "+dbVersion.FindStringSubmatch(string(data))[1])
	}
	return strings.Join(out, ", ")
}

// On All Projects, projects linked by ProjectReference share the newest
// version all of them can use, and a project with no link keeps its own:
// u, Ctrl+U, update PKG --all, and update --all write the same.
func TestLinkedProjectsShareOneVersion(t *testing.T) {
	const want = "M 2.0.0, S6 2.0.0, S8 2.0.0, T8 4.0.0"
	const status = "✓ Updated Db: linked projects share 2.0.0; the others get their own newest usable version"

	tui := func(t *testing.T, press func(m *App)) {
		m, messages, root := newActionTestAppFiles(t, linkedFiles(), linkedFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		press(m)
		finishActionReload(t, m, messages)
		if got := linkedVersionsOf(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q", got, want, m.ctx.StatusLine)
		}
	}
	t.Run("u", func(t *testing.T) {
		tui(t, func(m *App) {
			for i, row := range m.packages.rows {
				if row.eco != nil && row.name == "Db" {
					m.packages.cursor = i
				}
			}
			if row := selectedRow(m); row.eco.UpdateTo() != "4.0.0" || row.eco.RefUpdates == nil {
				t.Fatalf("row u %q, per project %v", row.eco.UpdateTo(), row.eco.RefUpdates)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			if !strings.HasPrefix(m.ctx.StatusLine, status) {
				t.Errorf("status %q, want %q", m.ctx.StatusLine, status)
			}
		})
	})
	t.Run("ctrl+u", func(t *testing.T) {
		tui(t, func(m *App) {
			afterSettle(m, m.HandleEvent(ctrl('u')))
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		})
	})
	for _, args := range [][]string{{"update", "Db", "--all"}, {"update", "--all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, linkedFeed(), false)
			root := t.TempDir()
			for name, content := range linkedFiles() {
				mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != want {
				t.Fatalf("versions %s, want %s\nstdout=%s", got, want, stdout)
			}
			if notes := decodePlan(t, stdout).Notes; len(notes) != 1 || notes[0] != "Db: linked projects share 2.0.0" {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// linkedCLIRoot is a workspace of files on a feed of packages, for the
// CLI.
func linkedCLIRoot(t *testing.T, files map[string]string, packages []goldenFeedPackage) string {
	t.Helper()
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, packages, false)
	root := t.TempDir()
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	return root
}

// The linked rule holds for every update, not only the first: a linked
// project that stays where it is still limits the others. Once linked
// projects share their newest common version, list --outdated lists none
// of them, the All Projects row offers nothing, and u, Ctrl+U, update PKG
// --all and update --all change nothing. A project of the group that is
// behind moves to the version the others are at, not to its own newest.
func TestLinkedProjectsStayLinkedOnTheNextUpdate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		at       map[string]string
		want     string
		outdated []string // list --outdated's Db rows
	}{
		{"shared", map[string]string{"M": "2.0.0", "S6": "2.0.0", "S8": "2.0.0", "T8": "4.0.0"}, "M 2.0.0, S6 2.0.0, S8 2.0.0, T8 4.0.0", nil},
		// S8 went past the others by hand: it stays, and S6 joins M.
		{"one behind", map[string]string{"M": "2.0.0", "S8": "4.0.0", "T8": "4.0.0"}, "M 2.0.0, S6 2.0.0, S8 4.0.0, T8 4.0.0", []string{"S6.csproj 2.0.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, args := range [][]string{{"update", "Db", "--all"}, {"update", "--all"}} {
				t.Run(strings.Join(args, " "), func(t *testing.T) {
					root := linkedCLIRoot(t, linkedFilesAt(tc.at), linkedFeed())
					code, stdout, stderr := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
					if code != ExitSuccess && code != ExitPartial { // partial: not restored
						t.Fatalf("list: code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
					}
					var rows []string
					for _, row := range decodeList(t, stdout).Packages {
						if row.Package == "Db" && row.UpdateTarget != nil {
							rows = append(rows, row.Project+" "+*row.UpdateTarget)
						}
					}
					if strings.Join(rows, "; ") != strings.Join(tc.outdated, "; ") {
						t.Fatalf("list --outdated %q, want %q", rows, tc.outdated)
					}
					code, stdout, stderr = runHermetic(t, append(args, "--project", root, "--format", "json")...)
					if code != ExitSuccess {
						t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
					}
					if got := linkedVersionsOf(t, root); got != tc.want {
						t.Fatalf("versions %s, want %s\nstdout=%s", got, tc.want, stdout)
					}
					// And again: nothing more to do.
					code, stdout, stderr = runHermetic(t, append(args, "--project", root, "--format", "json")...)
					if code != ExitSuccess || len(decodePlan(t, stdout).Changed) != 0 {
						t.Fatalf("second run: code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
					}
				})
			}
			for _, key := range []string{"u", "ctrl+u"} {
				t.Run(key, func(t *testing.T) {
					m, messages, root := newActionTestAppFiles(t, linkedFilesAt(tc.at), linkedFeed())
					m.selectProjectByKey("")
					m.rebuildPackageRows()
					m.focus = focusPackages
					for i, row := range m.packages.rows {
						if row.eco != nil && row.name == "Db" {
							m.packages.cursor = i
						}
					}
					row := selectedRow(m)
					offers := len(tc.outdated) > 0
					if (row.eco.UpdateTo() != "") != offers || (row.eco.Status() != model.StatusCurrent && !offers) {
						t.Fatalf("row u %q, status %v, per project %v", row.eco.UpdateTo(), row.eco.Status(), row.eco.RefUpdates)
					}
					for range 2 {
						if key == "u" {
							executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
						} else {
							afterSettle(m, m.HandleEvent(ctrl('u')))
							if m.confirmShown.active {
								executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
							}
						}
						finishActionReload(t, m, messages)
						if got := linkedVersionsOf(t, root); got != tc.want {
							t.Fatalf("versions %s, want %s; status %q", got, tc.want, m.ctx.StatusLine)
						}
					}
				})
			}
		})
	}
}

// A pin in a project that references another caps it: the referenced
// project does not move past the pinned version, since restore would
// refuse that (NU1605), and the result says so. S6 pins Db to [1.0.0] and
// references M, so M stays at 1.0.0 while S8, linked to M too, takes the
// version M could share. update Db asks whether the exact pin should move,
// and list gives M the version it takes when the pin does.
func TestPinCapsTheProjectsItReferences(t *testing.T) {
	for _, pin := range []string{"[1.0.0]", "[1.0.0,2.0.0)", "1.0.*"} {
		t.Run(pin, func(t *testing.T) { testPinCaps(t, pin) })
	}
}

func testPinCaps(t *testing.T, pin string) {
	want := "M 1.0.0, S6 " + pin + ", S8 2.0.0, T8 4.0.0"
	note := "Db: M.csproj stays at 1.0.0: S6.csproj pins Db to " + pin
	at := map[string]string{"S6": pin}
	for _, args := range [][]string{{"update", "Db", "--all"}, {"update", "--all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, linkedFilesAt(at), linkedFeed())
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if pin == "[1.0.0]" && len(args) == 3 {
				if also := decodePlan(t, stdout).AlsoUpdates; code != ExitRefused || len(also) != 1 || also[0].Path != filepath.Join(root, "S6", "S6.csproj") {
					t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
				}
				return
			}
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != want {
				t.Fatalf("versions %s, want %s\nstdout=%s", got, want, stdout)
			}
			if notes := decodePlan(t, stdout).Notes; !slices.Contains(notes, note) {
				t.Fatalf("notes %q, want %q", notes, note)
			}
			code, stdout, _ = runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
			for _, row := range decodeList(t, stdout).Packages {
				offered := ""
				if pin == "[1.0.0]" {
					offered = "2.0.0"
				}
				if row.Package == "Db" && row.Project == "M.csproj" && deref(row.UpdateTarget) != offered {
					t.Fatalf("list --outdated offers M %q, want %q (code %d)", deref(row.UpdateTarget), offered, code)
				}
			}
		})
	}
	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, linkedFilesAt(at), linkedFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		afterSettle(m, m.HandleEvent(ctrl('u')))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		if got := linkedVersionsOf(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q", got, want, m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.settleShown())
		if log := m.logPlainText(); !strings.Contains(log, note) {
			t.Fatalf("log lacks the cap (%d entries, status %q):\n%s", len(m.ctx.Log), m.ctx.StatusLine, log)
		}
	})
}

// A pin moved on purpose takes its linked projects' version, keeping its
// form: S6 pins Db to [1.0.0] and references M, so u on All Projects,
// once its question (which names the version) is confirmed, and update
// --all --include-pinned give S6 [2.0.0], the version M and S8 share,
// not S6's own newest (3.0.0). A second update changes nothing.
func TestMovedPinTakesTheLinkedVersion(t *testing.T) {
	const want = "M 2.0.0, S6 [2.0.0], S8 2.0.0, T8 4.0.0"
	at := map[string]string{"S6": "[1.0.0]"}
	t.Run("update --all --include-pinned", func(t *testing.T) {
		root := linkedCLIRoot(t, linkedFilesAt(at), linkedFeed())
		for run := 1; run <= 2; run++ {
			code, stdout, stderr := runHermetic(t, "update", "--all", "--include-pinned", "--project", root, "--format", "json")
			if code != ExitSuccess {
				t.Fatalf("run %d: code=%d\nstdout=%s\nstderr=%s", run, code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != want {
				t.Fatalf("run %d: versions %s, want %s\nstdout=%s", run, got, want, stdout)
			}
			if notes := decodePlan(t, stdout).Notes; run == 1 && !slices.Contains(notes, "Db: linked projects share 2.0.0") {
				t.Fatalf("notes %q", notes)
			}
		}
	})
	t.Run("u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, linkedFilesAt(at), linkedFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("Db")
		if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))); effect != nil || !m.confirmUpdate.active {
			t.Fatalf("u did not ask: %q", m.ctx.StatusLine)
		}
		if frame := text.Strip(m.confirmUpdate.Render()); !strings.Contains(frame, "Update to [2.0.0] anyway?") {
			t.Fatalf("question:\n%s", frame)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		if got := linkedVersionsOf(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q", got, want, m.ctx.StatusLine)
		}
		if !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated Db: linked projects share 2.0.0") {
			t.Fatalf("status %q", m.ctx.StatusLine)
		}
	})
}

// Linked projects "share" a version only when at least two of a group
// end on it: with S6's pin kept, M stays at 1.0.0 under it and only S8
// of the group takes 2.0.0, so update --all says why M stays and not that
// the group shares 2.0.0.
func TestShareNoteNeedsTwoLinkedProjects(t *testing.T) {
	root := linkedCLIRoot(t, linkedFilesAt(map[string]string{"S6": "[1.0.0]"}), linkedFeed())
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	notes := decodePlan(t, stdout).Notes
	if !slices.Contains(notes, "Db: M.csproj stays at 1.0.0: S6.csproj pins Db to [1.0.0]") || slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "share") }) {
		t.Fatalf("notes %q", notes)
	}
}

// A hold moved on purpose joins its linked projects as a pin does, and
// keeps its form: S6 holds Db at 1.* and references M, so update --all
// --include-pinned gives S6 2.*, the version M and S8 share, and a second run
// changes nothing. Without --include-pinned the hold stays, and M stays below
// it. update Db --include-pinned writes the same. A bounded range
// cannot follow its group past its bound: it stays out, and M stays below
// it.
func TestMovedHoldTakesTheLinkedVersion(t *testing.T) {
	cases := []struct {
		hold, want string
		args       []string
	}{
		{"1.*", "M 2.0.0, S6 2.*, S8 2.0.0, T8 4.0.0", []string{"update", "--all", "--include-pinned"}},
		{"1.*", "M 2.0.0, S6 2.*, S8 2.0.0, T8 4.0.0", []string{"update", "Db", "--all", "--include-pinned"}},
		{"1.*", "M 1.0.0, S6 1.*, S8 2.0.0, T8 4.0.0", []string{"update", "--all"}},
		{"[1.0.0,2.0.0)", "M 1.0.0, S6 [1.0.0,2.0.0), S8 2.0.0, T8 4.0.0", []string{"update", "--all", "--include-pinned"}},
	}
	for _, tc := range cases {
		t.Run(tc.hold+" "+strings.Join(tc.args, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, linkedFilesAt(map[string]string{"S6": tc.hold}), linkedFeed())
			for run := 1; run <= 2; run++ {
				code, stdout, stderr := runHermetic(t, append(tc.args, "--project", root, "--format", "json")...)
				if code != ExitSuccess {
					t.Fatalf("run %d: code=%d\nstdout=%s\nstderr=%s", run, code, stdout, stderr)
				}
				if got := linkedVersionsOf(t, root); got != tc.want {
					t.Fatalf("run %d: versions %s, want %s\nstderr=%s", run, got, tc.want, stderr)
				}
				notes := decodePlan(t, stdout).Notes
				stays := "Db: M.csproj stays at 1.0.0: S6.csproj pins Db to " + tc.hold
				if run == 1 && strings.HasPrefix(tc.want, "M 1.0.0") != slices.Contains(notes, stays) {
					t.Fatalf("run %d: notes %q", run, notes)
				}
				if run == 2 && len(decodePlan(t, stdout).Changed) > 0 {
					t.Fatalf("second run changed %q", decodePlan(t, stdout).Changed)
				}
			}
		})
	}
}

// A hold that u stays inside keeps the projects it references from
// moving past it, as Ctrl+U does and as the row shows: S6 holds Db at
// 1.*, with nothing newer inside, and references M, so u on All Projects
// moves S8 and T8 and leaves M at 1.0.0, saying why. Moving M to 2.0.0
// would leave S6 below the version it gets through M (NU1605).
func TestUKeepsAHoldsReferencesBelowIt(t *testing.T) {
	m, messages, root := newActionTestAppFiles(t, linkedFilesAt(map[string]string{"S6": "1.*"}), linkedFeed())
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.selectPackageByName("Db")
	if got := selectedRow(m).eco.RefUpdates; !slices.Equal(got, []string{"", "", "2.0.0", "4.0.0"}) {
		t.Fatalf("row shows %q", got)
	}
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if m.confirmUpdate.active {
		t.Fatalf("u asked:\n%s", text.Strip(m.confirmUpdate.Render()))
	}
	executeActionCmd(t, m, effect)
	finishActionReload(t, m, messages)
	if got := linkedVersionsOf(t, root); got != "M 1.0.0, S6 1.*, S8 2.0.0, T8 4.0.0" {
		t.Fatalf("versions %s; status %q", got, m.ctx.StatusLine)
	}
	if all := m.ctx.StatusLine + "\n" + m.logPlainText(); !strings.Contains(all, "M.csproj stays at 1.0.0: S6.csproj pins") {
		t.Fatalf("status %q\nlog:\n%s", m.ctx.StatusLine, m.logPlainText())
	}
}

// list --outdated goes by the declared version, as update does: M, S6, and
// S8 declare Db 1.0.0, and update writes 2.0.0 there although restore
// already recorded it. M has a row for each of its frameworks.
func TestListOutdatedGoesByTheDeclaredVersion(t *testing.T) {
	root := linkedCLIRoot(t, linkedFiles(), linkedFeed())
	frameworks := map[string][]string{"M": {"netstandard2.0", "net8.0"}, "S6": {"net6.0"}, "S8": {"net8.0"}}
	for name, list := range frameworks {
		var targets []assetsTarget
		for _, framework := range list {
			targets = append(targets, assetsTarget{framework: framework, refs: map[string]string{"Db": "1.0.0"}, libraries: map[string]map[string]string{"Db/2.0.0": nil}})
		}
		writeAssetsFile(t, filepath.Join(root, name, name+".csproj"), targets...)
	}
	code, stdout, stderr := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
	if code != ExitSuccess && code != ExitPartial {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	var outdated []string
	for _, row := range decodeList(t, stdout).Packages {
		outdated = append(outdated, row.Project+" "+*row.UpdateTarget)
	}
	if got := strings.Join(outdated, ", "); got != "M.csproj 2.0.0, M.csproj 2.0.0, S6.csproj 2.0.0, S8.csproj 2.0.0, T8.csproj 4.0.0" {
		t.Fatalf("outdated: %s\nstdout=%s", got, stdout)
	}
}

// prereqFiles: S6 references M; both have Db 1.0.0, and S6 pins X, which
// Db 2.0.0 needs at 2.0.0 or newer. T has Db alone.
func prereqFiles() map[string]string {
	project := func(items string) string {
		return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n  <ItemGroup>" + items + "</ItemGroup>\n</Project>\n"
	}
	return map[string]string{
		"M/M.csproj":   project(`<PackageReference Include="Db" Version="1.0.0" />`),
		"S6/S6.csproj": project(`<PackageReference Include="Db" Version="1.0.0" /><PackageReference Include="X" Version="[1.0.0]" /><ProjectReference Include="../M/M.csproj" />`),
		"T/T.csproj":   project(`<PackageReference Include="Db" Version="1.0.0" />`),
	}
}

func prereqFeed() []goldenFeedPackage {
	return []goldenFeedPackage{
		{id: "Db", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"X": "2.0.0"}},
		}},
		{id: "X", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
	}
}

func prereqVersionsIn(t *testing.T, root string) string {
	t.Helper()
	var out []string
	for _, name := range []string{"M", "S6", "T"} {
		out = append(out, name+" "+dbVersion.FindStringSubmatch(readFile(t, filepath.Join(root, name, name+".csproj")))[1])
	}
	return strings.Join(out, ", ")
}

// A move the settle step holds back keeps the projects it references
// below it, as a pin does: Db 2.0.0 needs X 2.0.0, which S6 pins at
// 1.0.0, so Db stays in S6; M, which S6 references, stays at 1.0.0 too,
// since restore would refuse S6 below the Db it gets through M (NU1605).
// T moves. update --all and Ctrl+U say why M stays.
func TestAHeldMoveKeepsItsReferencesBelowIt(t *testing.T) {
	const want = "M 1.0.0, S6 1.0.0, T 2.0.0"
	t.Run("update --all", func(t *testing.T) {
		root := linkedCLIRoot(t, prereqFiles(), prereqFeed())
		code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
		if code != ExitSuccess && code != ExitPartial {
			t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
		}
		if got := prereqVersionsIn(t, root); got != want {
			t.Fatalf("versions %s, want %s\nstderr=%s", got, want, stderr)
		}
		if note := "Db (nuget) left unchanged in M.csproj: S6.csproj references it and stays at Db 1.0.0"; !strings.Contains(stderr, note) {
			t.Fatalf("want %q\nstderr=%s", note, stderr)
		}
	})
	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, prereqFiles(), prereqFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		afterSettle(m, m.HandleEvent(ctrl('u')))
		if m.confirmShown.active {
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
		}
		if got := prereqVersionsIn(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q\nlog:\n%s", got, want, m.ctx.StatusLine, m.logPlainText())
		}
		all := m.ctx.StatusLine + "\n" + m.logPlainText()
		if !strings.Contains(all, "Db stays in M.csproj: S6.csproj references it and stays at Db 1.0.0") {
			t.Fatalf("status %q\nlog:\n%s", m.ctx.StatusLine, m.logPlainText())
		}
	})
}

// A pin caps the projects it references at its version, and they move up
// to it rather than staying where they are: S6 pins Db to [1.5.0] and
// references M at 1.0.0, so update --all and Ctrl+U take M to 1.5.0, not
// to its own 2.0.0, and say why.
func TestPinCapMovesUpToThePin(t *testing.T) {
	project := func(version, ref string) string {
		items := `<PackageReference Include="Db" Version="` + version + `" />`
		if ref != "" {
			items += `<ProjectReference Include="` + ref + `" />`
		}
		return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n  <ItemGroup>" + items + "</ItemGroup>\n</Project>\n"
	}
	files := map[string]string{
		"M/M.csproj":   project("1.0.0", ""),
		"S6/S6.csproj": project("[1.5.0]", "../M/M.csproj"),
	}
	feed := []goldenFeedPackage{{id: "Db", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}},
		{version: "1.5.0", frameworks: []string{"net8.0"}},
		{version: "2.0.0", frameworks: []string{"net8.0"}},
	}}}
	versions := func(t *testing.T, root string) string {
		var out []string
		for _, name := range []string{"M", "S6"} {
			out = append(out, name+" "+dbVersion.FindStringSubmatch(readFile(t, filepath.Join(root, name, name+".csproj")))[1])
		}
		return strings.Join(out, ", ")
	}
	const want = "M 1.5.0, S6 [1.5.0]"
	const note = "M.csproj stops at 1.5.0: S6.csproj pins Db to [1.5.0]"
	t.Run("update --all", func(t *testing.T) {
		root := linkedCLIRoot(t, files, feed)
		code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
		}
		if got := versions(t, root); got != want {
			t.Fatalf("versions %s, want %s\nstderr=%s", got, want, stderr)
		}
		if notes := decodePlan(t, stdout).Notes; !slices.Contains(notes, "Db: "+note) {
			t.Fatalf("notes %q", notes)
		}
	})
	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, feed)
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		afterSettle(m, m.HandleEvent(ctrl('u')))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		if got := versions(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q", got, want, m.ctx.StatusLine)
		}
		if all := m.ctx.StatusLine + "\n" + m.logPlainText(); !strings.Contains(all, note) {
			t.Fatalf("status %q\nlog:\n%s", m.ctx.StatusLine, m.logPlainText())
		}
	})
}
