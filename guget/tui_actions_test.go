package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// namedRow is the package row of name in the selected project.
func namedRow(t *testing.T, m *App, name string) packageRow {
	t.Helper()
	return m.packages.rows[rowNamed(t, m, name)]
}

// addToSelected adds name at version to the selected project.
func addToSelected(m *App, name, version string) ui.Effect {
	return m.addEcoPackage(name, version, "", []*ecoProject{m.selectedEco()})
}

// removeNamed removes every declaration of name the selected view lists.
func removeNamed(t *testing.T, m *App, name string) ui.Effect {
	t.Helper()
	return m.removeEcoPackage(name, m.ecoRemoveRefs(namedRow(t, m, name).eco))
}

// applyNamed writes version for name in the selected project.
func applyNamed(t *testing.T, m *App, name, version string) ui.Effect {
	t.Helper()
	return afterSettle(m, m.applyEcoVersion(namedRow(t, m, name), version, scopeSelected))
}

// openPicker opens the version picker of the selected package once its
// versions arrive.
func openPicker(t *testing.T, m *App) {
	t.Helper()
	executeActionCmd(t, m, m.handleKey(ui.KeyPress(ui.Key{Code: 'v'})))
	if !m.ecoPicker.active {
		t.Fatalf("version picker did not open: %q", m.ctx.StatusLine)
	}
}

// declaredVersions reads each PackageReference's Version from path.
func declaredVersions(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	for _, match := range regexp.MustCompile(`PackageReference Include="([^"]+)"(?: Version="([^"]*)")?`).FindAllStringSubmatch(string(data), -1) {
		versions[match[1]] = match[2]
	}
	return versions
}

func TestRepeatedQuickUpdatesProcessEveryPackage(t *testing.T) {
	for _, key := range []rune{'u', 'U'} {
		t.Run(string(key), func(t *testing.T) {
			m, messages, path := newActionTestApp(t, "")
			for _, name := range []string{"A", "B"} {
				if selectedActionPackage(m) != name {
					t.Fatalf("selected=%s, want %s", selectedActionPackage(m), name)
				}
				cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key, IsRepeat: true})))
				if cmd == nil || !m.ctx.Saving {
					t.Fatal("update did not start")
				}
				if m.handleKey(ui.KeyPress(ui.Key{Code: key, IsRepeat: true})) != nil {
					t.Fatal("repeat scheduled an overlapping write")
				}
				executeActionCmd(t, m, cmd)
				finishActionReload(t, m, messages)
				if m.packages.cursor != 0 {
					t.Fatalf("cursor=%d, want row 0", m.packages.cursor)
				}
			}
			for name, version := range declaredVersions(t, path) {
				if version != "2.0.0" {
					t.Fatalf("%s=%s, want 2.0.0", name, version)
				}
			}
			if afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: key, IsRepeat: true}))) != nil || m.ctx.Saving || m.ctx.Reloading {
				t.Fatal("up-to-date package triggered work")
			}
		})
	}
}

func TestMutationSelectionPolicies(t *testing.T) {
	t.Run("add selects new package", bubble(func(t *testing.T) {
		m, messages, _ := newActionTestApp(t, "")
		executeActionCmd(t, m, addToSelected(m, "C", "1.0.0"))
		finishActionReload(t, m, messages)
		if selectedActionPackage(m) != "C" {
			t.Fatalf("selected=%s", selectedActionPackage(m))
		}
	}))
	t.Run("remove keeps neighboring row", bubble(func(t *testing.T) {
		m, messages, _ := newActionTestApp(t, `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`)
		executeActionCmd(t, m, removeNamed(t, m, "A"))
		finishActionReload(t, m, messages)
		if selectedActionPackage(m) != "B" || m.packages.cursor != 0 {
			t.Fatalf("selected=%s cursor=%d", selectedActionPackage(m), m.packages.cursor)
		}
	}))
	t.Run("remove last package", bubble(func(t *testing.T) {
		m, messages, _ := newActionTestApp(t, `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`)
		executeActionCmd(t, m, removeNamed(t, m, "A"))
		finishActionReload(t, m, messages)
		if len(m.packages.rows) != 0 || m.packages.cursor != 0 {
			t.Fatalf("rows=%v cursor=%d", m.packages.rows, m.packages.cursor)
		}
	}))
	t.Run("version picker preserves identity", bubble(func(t *testing.T) {
		m, messages, _ := newActionTestApp(t, "")
		openPicker(t, m)
		m.ecoPicker.cursor = 1
		executeActionCmd(t, m, m.ecoPicker.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
		finishActionReload(t, m, messages)
		if selectedActionPackage(m) != "A" || m.packages.cursor != 1 {
			t.Fatalf("selected=%s cursor=%d", selectedActionPackage(m), m.packages.cursor)
		}
	}))
	t.Run("navigation during save wins", bubble(func(t *testing.T) {
		m, messages, _ := newActionTestApp(t, "")
		cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
		m.movePackageCursor(1)
		executeActionCmd(t, m, cmd)
		finishActionReload(t, m, messages)
		if selectedActionPackage(m) != "B" {
			t.Fatalf("selected=%s", selectedActionPackage(m))
		}
	}))
	t.Run("ordinary reload preserves identity", bubble(func(t *testing.T) {
		m, messages, path := newActionTestApp(t, "")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, path, strings.Replace(string(data), `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`, 1))
		// The user has chosen A; the list no longer follows its top row.
		m.movePackageCursor(1)
		m.movePackageCursor(-1)
		m.requestReload(reloadRequestedMsg{reason: "manual reload"})
		finishActionReload(t, m, messages)
		if selectedActionPackage(m) != "A" || m.packages.cursor != 1 {
			t.Fatalf("selected=%s cursor=%d", selectedActionPackage(m), m.packages.cursor)
		}
	}))
}

func TestFailedOrNoOpWritesReleaseSavingState(t *testing.T) {
	m, _, path := newActionTestApp(t, "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	executeActionCmd(t, m, applyNamed(t, m, "A", "$(Unsupported)"))
	if m.ctx.Saving || m.ctx.Reloading || selectedActionPackage(m) != "A" || !m.ctx.StatusIsErr {
		t.Fatalf("state=%+v", m.ctx)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("failed write changed project")
	}
	executeActionCmd(t, m, applyNamed(t, m, "A", "1.0.0"))
	if m.ctx.Saving || m.ctx.Reloading {
		t.Fatal("no-op write did not release saving state")
	}
	// A failed completion must also release a queued watcher reload.
	m.ctx.Saving = true
	m.HandleEvent(writeResultMsg{err: errors.New("injected save failure")})
	if m.ctx.Saving || !strings.Contains(m.ctx.StatusLine, "injected save failure") {
		t.Fatal("failure state not reported")
	}
}

func TestWatcherReloadWaitsForMutation(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	generation := m.workspaceGeneration
	cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{"App.csproj"}})
	if m.ctx.Reloading || !m.hasPendingReload || m.workspaceGeneration != generation {
		t.Fatal("watcher reloaded during a write")
	}
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	if selectedActionPackage(m) != "B" || m.hasPendingReload || m.ctx.Saving {
		t.Fatalf("selected=%s state=%+v", selectedActionPackage(m), m.ctx)
	}
}

func TestQuickUpdatePinnedVersionRequiresConfirmation(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd != nil || !m.confirmUpdate.active || m.ctx.Saving {
		t.Fatal("pinned update did not require confirmation")
	}
	// A repeated u cannot accept the pin confirmation.
	cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', IsRepeat: true})))
	executeActionCmd(t, m, cmd)
	if !m.confirmUpdate.active || m.ctx.Saving {
		t.Fatal("repeat accepted confirmation")
	}
	// Cancel has the focus: enter alone closes the question and leaves
	// the pin.
	if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})); cmd != nil || m.confirmUpdate.active || m.ctx.Saving {
		t.Fatal("enter on the pin question did not cancel")
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `Version="[1.0.0]"`) {
		t.Fatalf("enter moved the pin: %s", data)
	}
	// Moving to Update and pressing enter confirms.
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd != nil || !m.confirmUpdate.active {
		t.Fatal("the second u did not ask")
	}
	if !strings.Contains(text.Strip(m.confirmUpdate.Render()), "▸ Cancel ◂") {
		t.Fatalf("the question does not mark Cancel as focused:\n%s", text.Strip(m.confirmUpdate.Render()))
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	cmd = m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `Version="[2.0.0]"`) || selectedActionPackage(m) != "B" {
		t.Fatalf("selected=%s project=%s", selectedActionPackage(m), data)
	}
}

func TestKeyReleasesDoNotNavigateOrMutate(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	for _, key := range []ui.Key{{Code: ui.KeyDown}, {Code: 'u'}, {Code: 'o'}, {Code: ui.KeyTab}, {Code: 'd'}} {
		selection := m.packageSelection()
		focus := m.focus
		cmd := m.HandleEvent(ui.KeyRelease(key))
		if cmd != nil || m.packageSelection() != selection || m.focus != focus || m.ctx.Saving || m.confirmRemove.active {
			t.Fatalf("release caused action: %+v", key)
		}
	}
	openPicker(t, m)
	m.ecoPicker.cursor = 1
	cmd := m.HandleEvent(ui.KeyRelease(ui.Key{Code: ui.KeyEnter}))
	if cmd != nil || !m.ecoPicker.active || m.ctx.Saving {
		t.Fatal("release applied version picker")
	}
}

func TestGlobalInterruptAndModalEscape(t *testing.T) {
	for _, overlay := range []string{"help", "picker", "search", "confirm"} {
		t.Run(overlay, func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			switch overlay {
			case "help":
				m.help.active = true
			case "picker":
				openPicker(t, m)
			case "search":
				m.search.active = true
			case "confirm":
				m.confirmRemove = newConfirmRemove(m, "A")
			}
			cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'c', Mod: ui.ModCtrl}))
			if cmd == nil {
				t.Fatal("ctrl+c swallowed by overlay")
			}
			if _, ok := cmd().(ui.QuitEvent); !ok {
				t.Fatal("ctrl+c did not quit")
			}
			cmd = m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
			if cmd != nil || m.anyOverlayActive() {
				t.Fatal("escape did not close modal")
			}
		})
	}
}

func TestSortAndNavigationAliases(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.handleKey(ui.KeyPress(ui.Key{Code: 'j'}))
	if selectedActionPackage(m) != "B" {
		t.Fatal("j did not navigate")
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: 'o'}))
	if m.packages.sortMode != sortByName || m.packages.cursor != 0 {
		t.Fatal("o did not reset name sort")
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: 'O'}))
	if m.packages.sortDir || selectedActionPackage(m) != "B" {
		t.Fatal("O did not reverse name sort")
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: 'j'}))
	m.handleKey(ui.KeyPress(ui.Key{Code: 'k'}))
	if selectedActionPackage(m) != "B" {
		t.Fatal("k did not navigate")
	}
	m.help.refreshView()
	if !strings.Contains(m.help.vp.GetContent(), "the cursor stays on the row") {
		t.Fatal("quick-update help omits cursor behavior")
	}
}

func TestMetadataRepliesPreserveSelectedPackage(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.movePackageCursor(1)
	row := namedRow(t, m, "A")
	key := ecoPackageKey(row.eco.project(), row.eco.Dep.Source, "A")
	cursor := m.packages.cursor
	executeActionCmd(t, m, m.HandleEvent(ecoPackageMsg{key: key, info: ecosystem.PackageInfo{Name: "A", Versions: []ecosystem.PublishedVersion{{Version: "1.0.0"}}}}))
	if selectedActionPackage(m) != "B" || m.packages.cursor != cursor {
		t.Fatalf("selected=%s cursor=%d", selectedActionPackage(m), m.packages.cursor)
	}
}

func TestTUIBulkAddUsesOneCentralTransaction(t *testing.T) {
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup></Project>`,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"Second.csproj":            `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	central := filepath.Join(root, "Directory.Packages.props")
	var targets []*ecoProject
	for _, item := range m.projects.items {
		if !item.isAll() && item.eco != nil {
			targets = append(targets, item.eco)
		}
	}
	if len(targets) != 2 {
		t.Fatalf("projects=%d", len(targets))
	}
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	cmd := m.addEcoPackage("C", "2.0.0", "", targets)
	if cmd == nil || !m.ctx.Saving {
		t.Fatal("bulk add did not start")
	}
	msg := cmd()
	result := actionWriteResult(t, msg)
	if result.err != nil || result.problem != "" || result.written != 3 {
		t.Fatalf("bulk result=%+v", result)
	}
	executeActionCmd(t, m, m.HandleEvent(msg))
	finishActionReload(t, m, messages)
	data, _ := os.ReadFile(central)
	if strings.Count(string(data), "PackageVersion Include=") != 1 {
		t.Fatalf("central=%s", data)
	}
	for _, name := range []string{"App.csproj", "Second.csproj"} {
		if version, ok := declaredVersions(t, filepath.Join(root, name))["C"]; !ok || version != "" {
			t.Fatalf("%s: C declared %v with version %q", name, ok, version)
		}
	}
	if selectedActionPackage(m) != "C" {
		t.Fatalf("selected=%s", selectedActionPackage(m))
	}
}

// U moves a pinned project's version too, after asking, and names that
// project; the pin keeps its brackets.
func TestUpdateAcrossProjectsAsksBeforeMovingAPin(t *testing.T) {
	files := map[string]string{
		"App.csproj":    `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"Locked.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	m.projects.cursor = 0
	m.rebuildPackageRows()
	m.selectPackageByName("A")
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'U'}))); cmd != nil || !m.confirmUpdate.active {
		t.Fatalf("U did not ask before moving the pin: %q", m.ctx.StatusLine)
	}
	if pins := m.confirmUpdate.pins; len(pins) != 1 || !samePin(pins[0], pinnedDecl{project: "Locked.csproj", spec: "[1.0.0]"}) {
		t.Fatalf("the question names %+v", pins)
	}
	cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if cmd == nil {
		t.Fatalf("confirming did nothing: %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	for _, detail := range []string{"Updated A to 2.0.0", "2 files"} {
		if !strings.Contains(m.ctx.StatusLine, detail) {
			t.Fatalf("result omits %q: %q", detail, m.ctx.StatusLine)
		}
	}
	if declaredVersions(t, filepath.Join(root, "Locked.csproj"))["A"] != "[2.0.0]" {
		t.Fatal("the confirmed pin did not move to [2.0.0]")
	}
	if declaredVersions(t, filepath.Join(root, "App.csproj"))["A"] != "2.0.0" {
		t.Fatal("unpinned project was not updated")
	}
}

func TestQuickUpdateScopesAndAllLockedWarning(t *testing.T) {
	t.Run("selected versus all projects", func(t *testing.T) {
		files := map[string]string{
			"App.csproj":   `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`,
			"Other.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		}
		m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
		other := filepath.Join(root, "Other.csproj")
		selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
		m.selectPackageByName("A")
		executeActionCmd(t, m, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))))
		finishActionReload(t, m, messages)
		data, _ := os.ReadFile(other)
		if !strings.Contains(string(data), `Version="1.0.0"`) {
			t.Fatal("lowercase u changed another project")
		}
		// A is up to date here now; U still reaches the other project.
		m.selectPackageByName("A")
		executeActionCmd(t, m, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'U'}))))
		finishActionReload(t, m, messages)
		data, _ = os.ReadFile(other)
		if !strings.Contains(string(data), `Version="2.0.0"`) {
			t.Fatal("uppercase U did not update another project")
		}
	})
	t.Run("all locked", func(t *testing.T) {
		m, _, _ := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
		if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'U'}))); cmd != nil || m.ctx.Saving || !m.confirmUpdate.active {
			t.Fatalf("status=%q saving=%v asking=%v", m.ctx.StatusLine, m.ctx.Saving, m.confirmUpdate.active)
		}
	})
}

func TestSortingDuringSavePreservesLaterSelection(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
	m.handleKey(ui.KeyPress(ui.Key{Code: 'o'}))
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	if m.packages.sortMode != sortByName || selectedActionPackage(m) != "A" {
		t.Fatalf("sort=%v selected=%s", m.packages.sortMode, selectedActionPackage(m))
	}
}

func TestFailedWriteReloadPreservesSelectionAndError(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	// The user has chosen A; the list no longer follows its top row.
	m.movePackageCursor(1)
	m.movePackageCursor(-1)
	selection := m.rowReloadSelection()
	// A failed rollback can leave a changed file. Reload disk state without
	// treating the failed action as a successful quick update.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, strings.Replace(string(data), `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`, 1))
	m.ctx.Saving = true
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{path}})
	m.HandleEvent(writeResultMsg{err: errors.New("injected rollback failure"), written: 1, reload: true, selection: selection})
	finishActionReload(t, m, messages)
	if selectedActionPackage(m) != "A" || !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "rollback failure") {
		t.Fatalf("selected=%s error=%v status=%q", selectedActionPackage(m), m.ctx.StatusIsErr, m.ctx.StatusLine)
	}
}

func actionWriteResult(t *testing.T, msg ui.Event) writeResultMsg {
	t.Helper()
	result, ok := msg.(writeResultMsg)
	if !ok {
		t.Fatalf("unexpected write completion %T", msg)
	}
	return result
}

func TestTUIActionsIgnoreUnrelatedEvaluationTargets(t *testing.T) {
	for _, verb := range []string{"update", "remove"} {
		t.Run(verb, func(t *testing.T) {
			// Unrelated.csproj does not declare A, so it takes no part in
			// All Projects' action on A.
			files := map[string]string{
				"App.csproj":       `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
				"Unrelated.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`,
			}
			m, _, root := newActionTestAppFiles(t, files, actionTestPackages())
			path := filepath.Join(root, "App.csproj")
			m.projects.cursor = 0
			m.rebuildPackageRows()
			var cmd ui.Effect
			if verb == "update" {
				cmd = applyNamed(t, m, "A", "2.0.0")
			} else {
				cmd = removeNamed(t, m, "A")
			}
			if cmd == nil {
				t.Fatal("action did not start")
			}
			result := actionWriteResult(t, cmd())
			if result.err != nil || result.problem != "" || result.written != 1 {
				t.Fatalf("result=%+v", result)
			}
			versions := declaredVersions(t, path)
			if verb == "update" && versions["A"] != "2.0.0" {
				t.Fatalf("update not written: %v", versions)
			}
			if _, ok := versions["A"]; verb == "remove" && ok {
				t.Fatalf("reference not removed: %v", versions)
			}
		})
	}
}

func TestQuickUpdateExplainsUnavailableActions(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*App)
		want    string
		isErr   bool
	}{
		{"stale", func(m *App) { m.workspaceStale = true }, "Workspace is out of date", true},
		{"empty", func(m *App) { m.packages.rows = nil }, "Select a package", false},
		{"loading", func(m *App) { m.packages.rows[0].loading = true }, "A is still loading", false},
		{"error", func(m *App) { m.packages.rows[0].err = errors.New("feed unavailable") }, "feed unavailable", true},
	}
	onlyA := func(versions ...goldenFeedVersion) []goldenFeedPackage {
		packages := actionTestPackages()
		packages[0].versions = versions
		return packages
	}
	feeds := map[string][]goldenFeedPackage{
		"no compatible version": onlyA(goldenFeedVersion{version: "1.0.0"}, goldenFeedVersion{version: "9.0.0", frameworks: []string{"net9.0"}}),
		"already current":       onlyA(goldenFeedVersion{version: "1.0.0"}),
	}
	tests = append(tests,
		struct {
			name    string
			prepare func(*App)
			want    string
			isErr   bool
		}{"no compatible version", func(*App) {}, "Nothing newer for A; v shows the versions this project can use", false},
		struct {
			name    string
			prepare func(*App)
			want    string
			isErr   bool
		}{"already current", func(*App) {}, "A is up to date", false},
	)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			packages := feeds[tt.name]
			if packages == nil {
				packages = actionTestPackages()
			}
			m, _, path := newActionTestAppFeed(t, "", packages)
			m.selectPackageByName("A")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tt.prepare(m)
			if cmd := afterSettle(m, m.updatePackage(scopeSelected)); cmd != nil {
				t.Fatal("unavailable action scheduled work")
			}
			if !strings.Contains(m.ctx.StatusLine, tt.want) || m.ctx.StatusIsErr != tt.isErr {
				t.Fatalf("status=%q error=%v", m.ctx.StatusLine, m.ctx.StatusIsErr)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatal("unavailable action changed the project")
			}
		})
	}
}

func TestProjectFocusUpdateExplainsPackageFocus(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.focus = focusProjects
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd != nil || m.ctx.Saving {
		t.Fatal("project focus started a package mutation")
	}
	if !strings.Contains(m.ctx.StatusLine, "Press Enter to focus packages") {
		t.Fatalf("status=%q", m.ctx.StatusLine)
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd == nil || !m.ctx.Saving {
		t.Fatal("Enter then u did not start the selected package update")
	}
}

func TestActionResultsRemainVisibleDuringMetadataLoading(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	clock := &fakeClock{}
	m.clock = clock.now
	m.ctx.LoadingTotal = 10
	m.ctx.LoadingDone = 2
	m.eco.loadStarted = clock.now()
	for _, result := range []writeResultMsg{{err: errors.New("ownership evaluation failed")}, {written: 1}} {
		m.ctx.Saving = true
		m.HandleEvent(result)
		// A short load leaves the result alone; a longer one leads with
		// its spinner and keeps the result after it.
		if footer := text.Strip(m.renderFooter()); !strings.Contains(footer, m.ctx.StatusLine) || strings.Contains(footer, "loading package data") {
			t.Fatalf("a short load hid the result: %q", footer)
		}
		clock.advance(time.Second)
		footer := text.Strip(m.renderFooter())
		if !strings.Contains(footer, m.ctx.StatusLine) || !strings.Contains(footer, "loading package data 2/10") {
			t.Fatalf("action result or progress hidden: %q", footer)
		}
		m.eco.loadStarted = clock.now()
	}
}

func TestMutationFeedbackIdentifiesWrittenPackageAfterSelectionMoves(t *testing.T) {
	for _, verb := range []string{"update", "add", "remove", "unchanged"} {
		t.Run(verb, func(t *testing.T) {
			m, messages, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
			var cmd ui.Effect
			var want, selected string
			switch verb {
			case "update":
				cmd, want, selected = afterSettle(m, m.updatePackage(scopeSelected)), "Updated A to 2.0.0", "B"
			case "add":
				cmd, want, selected = addToSelected(m, "C", "1.0.0"), "Added C 1.0.0", "C"
			case "remove":
				cmd, want, selected = removeNamed(t, m, "A"), "Removed A", "B"
			case "unchanged":
				cmd, want, selected = applyNamed(t, m, "A", "1.0.0"), "A is already at 1.0.0", "A"
			}
			if cmd == nil && verb != "unchanged" {
				t.Fatal("mutation did not start")
			}
			executeActionCmd(t, m, cmd)
			finishActionReload(t, m, messages)
			if !strings.Contains(m.ctx.StatusLine, want) || selectedActionPackage(m) != selected {
				t.Fatalf("status=%q selected=%q", m.ctx.StatusLine, selectedActionPackage(m))
			}
			actual := declaredVersions(t, path)
			if actual["B"] != "1.0.0" || (verb == "update" && actual["A"] != "2.0.0") || (verb == "remove" && actual["A"] != "") || (verb == "add" && actual["C"] != "1.0.0") || (verb == "unchanged" && actual["A"] != "1.0.0") {
				t.Fatalf("feedback disagrees with disk: %v", actual)
			}
		})
	}
}

func TestRecentMutationFeedbackSurvivesWatcherReloads(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%v", queued), func(t *testing.T) {
			m, messages, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
			executeActionCmd(t, m, m.updatePackage(scopeSelected))
			notice := m.ctx.StatusLine
			if !strings.Contains(notice, "Updated A to 2.0.0") {
				t.Fatalf("missing actual completion: %q", notice)
			}
			m.requestReload(reloadRequestedMsg{reason: "external files changed", automatic: true, paths: []string{path}})
			if queued {
				// A second watcher notification arrives before the first reload's
				// completion is dispatched. It must not erase the recent action.
				m.requestReload(reloadRequestedMsg{reason: "external files changed", automatic: true, paths: []string{path}})
			}
			finishActionReload(t, m, messages)
			if m.ctx.StatusLine != notice || m.ctx.StatusIsErr {
				t.Fatalf("watcher erased completion %q: %q", notice, m.ctx.StatusLine)
			}
		})
	}
}

func TestMutationFeedbackSurvivesOwnFullReconciliation(t *testing.T) {
	m, messages, _ := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	cmd := afterSettle(m, m.updatePackage(scopeSelected))
	if cmd == nil {
		t.Fatal("mutation did not start")
	}
	// Use the actual write completion but request the full reconciliation path,
	// as occurs when a local delta cannot safely be published.
	result := actionWriteResult(t, cmd())
	if result.err != nil || result.written != 1 {
		t.Fatalf("result=%+v", result)
	}
	result.reload = true
	m.HandleEvent(result)
	notice := m.ctx.StatusLine
	finishActionReload(t, m, messages)
	if !strings.Contains(notice, "Updated A to 2.0.0") || m.ctx.StatusLine != notice || selectedActionPackage(m) != "B" {
		t.Fatalf("notice=%q final=%q selected=%q", notice, m.ctx.StatusLine, selectedActionPackage(m))
	}
}

func TestReloadDoesNotResurrectObsoleteMutationFeedback(t *testing.T) {
	for _, reason := range []string{"manual", "newer status", "expired"} {
		t.Run(reason, func(t *testing.T) {
			m, messages, path := newActionTestApp(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
			executeActionCmd(t, m, m.updatePackage(scopeSelected))
			notice := m.ctx.StatusLine
			req := reloadRequestedMsg{reason: "external files changed", automatic: true, paths: []string{path}}
			switch reason {
			case "manual":
				req = reloadRequestedMsg{reason: "manual reload"}
			case "newer status":
				m.setStatus("Newer action result", false)
			case "expired":
				m.lastWriteNoticeUntil = time.Now().Add(-time.Second)
			}
			m.requestReload(req)
			finishActionReload(t, m, messages)
			if m.ctx.StatusLine == notice || strings.Contains(m.ctx.StatusLine, "Updated A") {
				t.Fatalf("obsolete mutation notice returned after %s: %q", reason, m.ctx.StatusLine)
			}
		})
	}
}

func TestAutomaticReloadWithoutWriteNoticeShowsCompletion(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`)
	// Empty initial status must not be mistaken for a recent empty notice,
	// even if its deadline happens to be in the future.
	m.lastWriteNoticeUntil = time.Now().Add(time.Minute)
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{path}})
	finishActionReload(t, m, messages)
	if !strings.Contains(m.ctx.StatusLine, "reloaded") || m.ctx.StatusIsErr {
		t.Fatalf("reload completion was hidden: %q", m.ctx.StatusLine)
	}
}

func TestRestoreWaitsForPendingPackageWrite(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	// Without an SDK on PATH the restore fails at once instead of running.
	t.Setenv("PATH", t.TempDir())
	m.selectPackageByName("A")
	update := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if update == nil || !m.ctx.Saving {
		t.Fatal("update did not start")
	}
	if restore := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'})); restore != nil || m.ctx.Restoring || len(m.queuedRestore) != 1 {
		t.Fatal("restore ran before the package write")
	}
	if !samePath(m.queuedRestore[0].project.Manifest, path) {
		t.Fatal("restore did not retain requested project")
	}
	// Navigation must not widen the already requested restore to All Projects.
	m.projects.cursor = 0
	executeActionCmd(t, m, m.HandleEvent(update()))
	finishActionReload(t, m, messages)
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `Include="A" Version="2.0.0"`) || m.ctx.Saving || len(m.queuedRestore) != 0 {
		t.Fatal("restore did not follow the write")
	}
	if !strings.Contains(m.ctx.StatusLine, "Restore failed for App.csproj") {
		t.Fatalf("the queued restore of App.csproj did not run: %q", m.ctx.StatusLine)
	}
}
func TestShortSaveDoesNotShowSavingIndicator(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	now := time.Unix(1_700_000_000, 0)
	m.clock = func() time.Time { return now }
	m.ctx.StatusLine = "previous result"
	if afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))) == nil || !m.ctx.Saving {
		t.Fatal("update did not start")
	}
	if footer := m.renderFooter(); strings.Contains(footer, "saving...") || !strings.Contains(footer, "previous result") {
		t.Fatalf("footer announced a save that had just started:\n%s", footer)
	}
	now = now.Add(savingNoticeDelay)
	if footer := m.renderFooter(); !strings.Contains(footer, "saving...") {
		t.Fatalf("footer does not announce a long save:\n%s", footer)
	}
}

// Adding to several projects puts the package in each one's own place: the
// default place chosen for a project under central package management
// (its Directory.Packages.props) gives a project without it a
// PackageReference with a version, not a refusal.
func TestAddToSeveralProjectsUsesEachProjectsPlace(t *testing.T) {
	files := map[string]string{
		"Central/Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"Central/App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
		"Plain/Lib.csproj":                 `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	var central, plain *ecoProject
	for _, p := range m.eco.projects {
		switch filepath.Base(p.project.Manifest) {
		case "App.csproj":
			central = p
		case "Lib.csproj":
			plain = p
		}
	}
	if central == nil || plain == nil {
		t.Fatal("projects not loaded")
	}
	// The first target's places, as the kind chooser offers them.
	pm, _ := packageManagerOf(central.adapter)
	places := pm.AddPlaces(central.project)
	if len(places) != 1 || places[0].Kind != "Directory.Packages.props" {
		t.Fatalf("App.csproj places = %+v", places)
	}
	executeActionCmd(t, m, m.addInPlaces("C", "2.0.0", addPlace{kind: places[0].Kind, isDefault: true}, []*ecoProject{central, plain}))
	finishActionReload(t, m, messages)
	if strings.Contains(m.ctx.StatusLine, "not added") || m.ctx.StatusIsErr {
		t.Fatalf("status = %q", m.ctx.StatusLine)
	}
	props, _ := os.ReadFile(filepath.Join(root, "Central", "Directory.Packages.props"))
	if !strings.Contains(string(props), `<PackageVersion Include="C" Version="2.0.0"`) {
		t.Fatalf("Directory.Packages.props:\n%s", props)
	}
	if version, ok := declaredVersions(t, filepath.Join(root, "Central", "App.csproj"))["C"]; !ok || version != "" {
		t.Fatalf("App.csproj: C declared %v with version %q", ok, version)
	}
	if version := declaredVersions(t, filepath.Join(root, "Plain", "Lib.csproj"))["C"]; version != "2.0.0" {
		t.Fatalf("Lib.csproj: C at %q, want 2.0.0", version)
	}
}

// A place that is not the default goes to the targets that offer it; the
// others refuse it, each with the adapter's reason.
func TestAddKindsKeepAChosenPlace(t *testing.T) {
	npmPlaces := ecosystem.PlacesIn("/w/package.json", "dependencies", "devDependencies")
	cpm := []ecosystem.AddPlace{{Kind: "Directory.Packages.props"}}
	plain := []ecosystem.AddPlace{{Kind: "PackageReference"}, {Kind: "Directory.Build.props"}}
	for _, test := range []struct {
		chosen addPlace
		places [][]ecosystem.AddPlace
		want   []string
	}{
		{addPlace{kind: "devDependencies"}, [][]ecosystem.AddPlace{npmPlaces, npmPlaces}, []string{"devDependencies", "devDependencies"}},
		{addPlace{kind: "Directory.Packages.props", isDefault: true}, [][]ecosystem.AddPlace{cpm, plain}, []string{"Directory.Packages.props", "PackageReference"}},
		{addPlace{kind: "PackageReference", isDefault: true}, [][]ecosystem.AddPlace{plain, cpm}, []string{"PackageReference", "Directory.Packages.props"}},
		{addPlace{kind: "directory.build.props"}, [][]ecosystem.AddPlace{plain, cpm}, []string{"Directory.Build.props", "directory.build.props"}},
	} {
		if got := addKinds(test.chosen, test.places); !slices.Equal(got, test.want) {
			t.Errorf("addKinds(%+v) = %q, want %q", test.chosen, got, test.want)
		}
	}
}
