package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

const repeatTestProject = `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`

func repeatTestVersions(t *testing.T, path string) map[string]string {
	t.Helper()
	project, err := msbuild.ParseCsproj(path)
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[string]string)
	for ref := range project.Packages {
		versions[ref.Name] = ref.Version.String()
	}
	return versions
}

// selectAllProjectsForTest selects the All Projects entry.
func selectAllProjectsForTest(t *testing.T, m *App) {
	t.Helper()
	for i, item := range m.projects.items {
		if item.isAll() {
			m.selectProjectIndex(i)
			return
		}
	}
	t.Fatal("no All Projects entry")
}

// A key the user keeps pressed is a stream of ordinary presses. Under the
// status sort each updated row moves down, the next outdated package takes
// its place under the cursor, and the next press updates that one.
func TestRepeatedUpdatePressesWorkDownTheStatusSortedList(t *testing.T) {
	m, messages, path := newActionTestApp(t, repeatTestProject)
	press := func() ui.Effect { return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', IsRepeat: true}))) }
	for _, name := range []string{"A", "B", "C"} {
		if m.packages.cursor != 0 || selectedActionPackage(m) != name {
			t.Fatalf("cursor=%d selected=%s, want %s at row 0", m.packages.cursor, selectedActionPackage(m), name)
		}
		save := press()
		if save == nil || !m.ctx.Saving {
			t.Fatalf("press did not start the update of %s: status=%q", name, m.ctx.StatusLine)
		}
		// Repeats that arrive during the save start nothing and leave the
		// status row showing the result before.
		before := m.ctx.StatusLine
		for range 3 {
			if press() != nil || m.ctx.StatusLine != before || m.ctx.StatusIsErr {
				t.Fatalf("a press during the save scheduled work or changed the status to %q", m.ctx.StatusLine)
			}
		}
		executeActionCmd(t, m, save)
		finishActionReload(t, m, messages)
		if want := "✓ Updated " + name + " to 2.0.0"; !strings.Contains(m.ctx.StatusLine, want) {
			t.Fatalf("status=%q, want %q", m.ctx.StatusLine, want)
		}
	}
	if versions := repeatTestVersions(t, path); versions["A"] != "2.0.0" || versions["B"] != "2.0.0" || versions["C"] != "2.0.0" {
		t.Fatalf("versions=%v", versions)
	}
	// Nothing is left: further presses report it and write nothing.
	if press() != nil || m.ctx.Saving || m.packages.cursor != 0 || !strings.HasPrefix(m.ctx.StatusLine, "Nothing newer for A; v shows the versions this project can use") {
		t.Fatalf("cursor=%d status=%q", m.packages.cursor, m.ctx.StatusLine)
	}
}

// A's update waits for B's, and A is vulnerable, so by priority alone A
// would be first and stop the key. The status sort lists B just above A:
// repeated presses from the top update B, then A, then the rest.
func TestRepeatedUpdatePressesUpdateADependencyBeforeItsDependent(t *testing.T) {
	for _, view := range []string{"project", "all projects"} {
		t.Run(view, func(t *testing.T) {
			packages := actionTestPackages()
			packages[0].versions[0].vulnerable = 3
			packages[0].versions[1].deps = map[string]string{"B": "[2.0.0, )"}
			m, messages, path := newActionTestAppFeed(t, repeatTestProject, packages)
			if view == "all projects" {
				selectAllProjectsForTest(t, m)
			}
			m.rebuildPackageRows()
			m.packages.cursor = 0
			var order []string
			for _, row := range m.packages.rows {
				order = append(order, row.name)
			}
			if got := strings.Join(order, " "); got != "B A C" {
				t.Fatalf("order = %s, want B A C", got)
			}
			if a := m.packages.rows[1]; !a.eco.Vulnerable() || len(a.eco.Blockers) == 0 {
				t.Fatalf("A: vulnerable=%v blockers=%v", a.eco.Vulnerable(), a.eco.Blockers)
			}
			for _, name := range []string{"B", "A", "C"} {
				if m.packages.cursor != 0 || selectedActionPackage(m) != name {
					t.Fatalf("cursor=%d selected=%s, want %s at row 0", m.packages.cursor, selectedActionPackage(m), name)
				}
				save := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', IsRepeat: true})))
				if save == nil || !m.ctx.Saving {
					t.Fatalf("press did not start the update of %s: status=%q", name, m.ctx.StatusLine)
				}
				executeActionCmd(t, m, save)
				finishActionReload(t, m, messages)
				if want := "✓ Updated " + name + " to 2.0.0"; !strings.Contains(m.ctx.StatusLine, want) {
					t.Fatalf("status=%q, want %q", m.ctx.StatusLine, want)
				}
			}
			if versions := repeatTestVersions(t, path); versions["A"] != "2.0.0" || versions["B"] != "2.0.0" || versions["C"] != "2.0.0" {
				t.Fatalf("versions=%v", versions)
			}
		})
	}
}

// A press during a reload is dropped like one during a save: the footer
// shows "reloading..." in place of the status row.
func TestUpdatePressDuringReloadLeavesTheStatusRow(t *testing.T) {
	m, _, _ := newActionTestApp(t, repeatTestProject)
	m.ctx.Reloading = true
	m.ctx.StatusLine = "last result"
	if afterQuestion(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))) != nil || m.ctx.Saving || m.ctx.StatusLine != "last result" {
		t.Fatalf("saving=%v status=%q", m.ctx.Saving, m.ctx.StatusLine)
	}
	if footer := m.renderFooter(); !strings.Contains(footer, "reloading...") {
		t.Fatalf("footer does not explain the dropped press:\n%s", footer)
	}
}

// A row the key cannot update stops the progress there: repeated presses
// stay on it with its reason, and how many updates the list still has,
// and touch no other row. A's only newer
// version is for net9.0, so u has nothing to write and points to v, not
// to a.
func TestRepeatedUpdatePressesStayOnARowTheyCannotUpdate(t *testing.T) {
	packages := actionTestPackages()
	packages[0].versions = []goldenFeedVersion{{version: "9.0.0", frameworks: []string{"net9.0"}}}
	m, _, path := newActionTestAppFeed(t, repeatTestProject, packages)
	m.selectPackageByName("A")
	for range 5 {
		if afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', IsRepeat: true}))) != nil || m.ctx.Saving || selectedActionPackage(m) != "A" ||
			m.ctx.StatusLine != "Nothing newer for A; v shows the versions this project can use · 2 more updates above" {
			t.Fatalf("selected=%s status=%q", selectedActionPackage(m), m.ctx.StatusLine)
		}
	}
	if versions := repeatTestVersions(t, path); versions["A"] != "1.0.0" || versions["B"] != "1.0.0" || versions["C"] != "1.0.0" {
		t.Fatalf("versions=%v", versions)
	}
}

// A failed save leaves the cursor on its row, and the next press tries again.
func TestUpdatePressAfterAFailedSaveRetriesTheSameRow(t *testing.T) {
	m, _, _ := newActionTestApp(t, repeatTestProject)
	m.selectPackageByName("A")
	for range 2 {
		if afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))) == nil || !m.ctx.Saving {
			t.Fatalf("press did not start a save: %q", m.ctx.StatusLine)
		}
		m.HandleEvent(writeResultMsg{err: errors.New("boom")})
		if m.ctx.Saving || selectedActionPackage(m) != "A" || !strings.Contains(m.ctx.StatusLine, "Save failed: boom") || !m.ctx.StatusIsErr {
			t.Fatalf("selected=%s status=%q", selectedActionPackage(m), m.ctx.StatusLine)
		}
	}
}

// u on a pinned reference asks first. The repeats of the same key land on
// the dialog and must neither confirm it nor reach the list behind it.
func TestRepeatedUpdatePressesNeverConfirmAPin(t *testing.T) {
	m, _, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m.selectPackageByName("A")
	for range 10 {
		if afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', IsRepeat: true}))) != nil {
			t.Fatal("a press on the pinned row or its dialog scheduled work")
		}
		if !m.confirmUpdate.active || m.confirmUpdate.pkgName != "A" || m.ctx.Saving || selectedActionPackage(m) != "A" {
			t.Fatalf("confirm=%v saving=%v selected=%s", m.confirmUpdate.active, m.ctx.Saving, selectedActionPackage(m))
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("project changed without a confirmation: %s", after)
	}
}

// The other projects are at the target and one project pins an older
// version: u and U ask to move that pin, naming its project, rather than
// call the package up to date.
func TestQuickUpdateAcrossProjectsAsksAboutAPinLeftBehind(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
	other := filepath.Join(filepath.Dir(path), "Other.csproj")
	mustWriteFile(t, other, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="2.0.0"/></ItemGroup></Project>`)
	reloadActionApp(t, m, messages)
	selectAllProjectsForTest(t, m)
	m.selectPackageByName("A")
	for _, key := range []rune{'u', 'U'} {
		if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: key}))); cmd != nil || m.ctx.Saving || !m.confirmUpdate.active {
			t.Fatalf("%c: status=%q saving=%v", key, m.ctx.StatusLine, m.ctx.Saving)
		}
		if pins := m.confirmUpdate.pins; len(pins) != 1 || !samePin(pins[0], pinnedDecl{project: "App.csproj", spec: "[1.0.0]"}) {
			t.Fatalf("%c: the question names %+v", key, pins)
		}
		m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	}
	// A pin already at the target is not reported as skipped: u has
	// nothing to write, and points to v.
	mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[2.0.0]"/></ItemGroup></Project>`)
	reloadActionApp(t, m, messages)
	selectAllProjectsForTest(t, m)
	m.selectPackageByName("A")
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd != nil || m.ctx.StatusLine != "Nothing newer for A; v shows the versions these projects can use" {
		t.Fatalf("status=%q", m.ctx.StatusLine)
	}
}

// A held u that reaches an up-to-date row says how many updates the list
// still has below it, past the end of a section too.
func TestUpdateOnAnUpToDateRowCountsTheUpdatesLeft(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{
		"web/package.json": `{"name":"web","dependencies":{"left-pad":"^1.3.0","react":"^18.0.0","vite":"^5.0.0"}}`,
	}, map[string][]string{"left-pad": {"1.3.0"}, "react": {"18.3.1", "18.0.0"}, "vite": {"5.4.0", "5.0.0"}})
	m.selectProjectByKey(ecoProjectKey(ecoProjectAt(t, m, root, "web/package.json")))
	// By name, left-pad first, then the other way round.
	m.packages.sortMode = sortByName
	for _, dir := range []bool{false, true} {
		m.packages.sortDir = dir
		m.rebuildPackageRows()
		if rowNamed(t, m, "left-pad") == 0 {
			break
		}
	}
	m.packages.cursor = rowNamed(t, m, "left-pad")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if want := "left-pad is up to date · 2 more updates below"; m.ctx.StatusLine != want {
		t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
	}
	m.packages.sortDir = !m.packages.sortDir
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "left-pad")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if !strings.HasPrefix(m.ctx.StatusLine, "left-pad is up to date · ") || !strings.HasSuffix(m.ctx.StatusLine, "above") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// At 80 columns a long name gives way, never the count of updates left.
func TestUpToDateNoteKeepsTheCountAt80Columns(t *testing.T) {
	const long = "@acme/an-unusually-long-package-name-for-the-status-row"
	m, _ := newEcoFilesApp(t, map[string]string{
		"web/package.json": `{"name":"web","dependencies":{"` + long + `":"^1.3.0","react":"^18.0.0"}}`,
	}, map[string][]string{long: {"1.3.0"}, "react": {"18.3.1", "18.0.0"}})
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, long)
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if !strings.HasSuffix(m.ctx.StatusLine, " is up to date · 1 more update below") && !strings.HasSuffix(m.ctx.StatusLine, " is up to date · 1 more update above") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if style.Width(m.ctx.StatusLine) > 80-20 {
		t.Fatalf("status %q is %d cells wide", m.ctx.StatusLine, style.Width(m.ctx.StatusLine))
	}
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "1 more update") {
		t.Fatalf("the count is not on screen:\n%s", frame)
	}
}
