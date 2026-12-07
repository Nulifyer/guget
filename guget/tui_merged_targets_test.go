package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// mixedFrameworkApp is a NuGet workspace whose two projects target
// different frameworks: Api (net9.0) has A 3.0.0 and Tests (net8.0) has A
// 1.0.0. The feed has 4.0.0 for net9.0, which Api can use, and 2.0.0 for
// net8.0, the newest Tests can use. No one version is an update for both.
// All Projects is selected.
func mixedFrameworkApp(t *testing.T) (*App, string) {
	t.Helper()
	return mixedFrameworkAppAt(t, "3.0.0", "1.0.0")
}

// mixedFrameworkAppAt is mixedFrameworkApp with Api and Tests at the
// versions given.
func mixedFrameworkAppAt(t *testing.T, api, tests string) (*App, string) {
	t.Helper()
	project := func(tfm, version string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>` + tfm + `</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="` + version + `"/></ItemGroup></Project>`
	}
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"Api/Api.csproj":     project("net9.0", api),
		"Tests/Tests.csproj": project("net8.0", tests),
	}, []goldenFeedPackage{{id: "A", versions: []goldenFeedVersion{
		{version: "1.0.0"},
		{version: "2.0.0", frameworks: []string{"net8.0"}},
		{version: "3.0.0", frameworks: []string{"net9.0"}},
		{version: "4.0.0", frameworks: []string{"net9.0"}},
	}}})
	m.send = nil
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	for i, row := range m.packages.rows {
		if row.eco != nil && row.name == "A" {
			m.packages.cursor = i
			return m, root
		}
	}
	t.Fatal("no row for A on All Projects")
	return nil, ""
}

// On All Projects, u gives each project its own newest usable version, as
// U does: the row shows an update, and u writes 4.0.0 into Api and 2.0.0
// into Tests.
func TestAllProjectsUGivesEachProjectItsOwnTarget(t *testing.T) {
	m, root := mixedFrameworkApp(t)
	row := selectedRow(m)
	if s := row.eco.Status(); s == model.StatusCurrent || row.eco.UpdateTo(false) != "4.0.0" {
		t.Fatalf("row status %s, u %q; want an update to 4.0.0", s, row.eco.UpdateTo(false))
	}
	detail := text.Strip(m.renderEcoDetail(row))
	for _, want := range []string{"→ 4.0.0", "→ 2.0.0", "per project"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	api := readFile(t, filepath.Join(root, "Api/Api.csproj"))
	tests := readFile(t, filepath.Join(root, "Tests/Tests.csproj"))
	if !strings.Contains(api, `Version="4.0.0"`) || !strings.Contains(tests, `Version="2.0.0"`) {
		t.Fatalf("status %q\nApi:\n%s\nTests:\n%s", m.ctx.StatusLine, api, tests)
	}
	if status := m.ctx.StatusLine; !strings.Contains(status, "each project's newest usable version") {
		t.Errorf("status %q does not say each project got its own version", status)
	}
}

// Once each project is at its own newest usable version, the merged row
// is up to date and its Available column shows the newest of them, as it
// did before the update, not the lowest (Linux review N4).
func TestMergedRowAvailableShowsTheNewestTargetWhenCurrent(t *testing.T) {
	m, _ := mixedFrameworkAppAt(t, "4.0.0", "2.0.0")
	row := selectedRow(m)
	if s := row.eco.Status(); s != model.StatusCurrent {
		t.Fatalf("row status %s, want up to date", s)
	}
	if got := availableText(&row.eco.Row); got != "4.0.0" {
		t.Errorf("Available %q, want 4.0.0", got)
	}
	// a still moves the project behind to the latest.
	if got := row.eco.Stable; got != "4.0.0" {
		t.Errorf("a's version %q, want 4.0.0", got)
	}
}

// Ctrl+U on All Projects counts the package and updates it the same way.
func TestCtrlUCountsAPackageWhoseProjectsDiffer(t *testing.T) {
	m, root := mixedFrameworkApp(t)
	if effect := m.HandleEvent(ctrl('u')); effect != nil || !m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", m.ctx.StatusLine)
	}
	frame := text.Strip(m.confirmShown.Render())
	if !strings.Contains(frame, "Update 1 package?") || !strings.Contains(frame, "major") {
		t.Fatalf("question:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	api := readFile(t, filepath.Join(root, "Api/Api.csproj"))
	tests := readFile(t, filepath.Join(root, "Tests/Tests.csproj"))
	if !strings.Contains(api, `Version="4.0.0"`) || !strings.Contains(tests, `Version="2.0.0"`) {
		t.Fatalf("status %q\nApi:\n%s\nTests:\n%s", m.ctx.StatusLine, api, tests)
	}
}

// At any width, esc leaves a focused detail for the package list, and the
// change keys pressed in the detail act on the package it shows.
func TestDetailFocusEscGoesBackAndKeysAct(t *testing.T) {
	initTheme("auto-dark", true)
	m, _, path := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
	m.send = nil
	m.focus = focusPackages
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if m.focus != focusDetail {
		t.Fatalf("enter: focus %v", m.focus)
	}
	if footer := text.Strip(m.renderFooter()); !strings.Contains(footer, "esc back") {
		t.Errorf("detail footer lacks esc back:\n%s", footer)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	if m.focus != focusPackages {
		t.Fatalf("esc from the detail at 140 columns: focus %v", m.focus)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	name := selectedActionPackage(m)
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if got := readFile(t, path); !strings.Contains(got, `Include="`+name+`" Version="2.0.0"`) {
		t.Fatalf("u in the detail did not update %s: status %q\n%s", name, m.ctx.StatusLine, got)
	}
	if m.ctx.StatusLine == "" {
		t.Error("u in the detail left the status row empty")
	}
}

// u on a pinned package while other work runs asks its question at the
// press, not later over that work's result; the confirmed update waits its
// turn and then runs without asking again.
func TestPinQuestionIsAskedAtThePressWhileWorkRuns(t *testing.T) {
	m, _, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
	m.send = nil
	m.packages.cursor = rowNamed(t, m, "A")
	m.ctx.Saving = true // a change is being written
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if !m.confirmUpdate.active || len(m.actionQueue) != 0 {
		t.Fatalf("u while busy: question %v, queue %d", m.confirmUpdate.active, len(m.actionQueue))
	}
	if frame := text.Strip(m.confirmUpdate.Render()); !strings.Contains(frame, "[1.0.0]") {
		t.Fatalf("question:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	if m.confirmUpdate.active || len(m.actionQueue) != 1 {
		t.Fatalf("y: question %v, queue %d", m.confirmUpdate.active, len(m.actionQueue))
	}
	if got := readFile(t, path); !strings.Contains(got, `Version="[1.0.0]"`) {
		t.Fatalf("written before its turn:\n%s", got)
	}
	// The work ends: the update runs without a second question.
	m.ctx.Saving = false
	m.ctx.StatusLine = "✓ Saved"
	executeActionCmd(t, m, m.runQueuedActions())
	if m.confirmUpdate.active {
		t.Fatal("the question opened again over the result")
	}
	if got := readFile(t, path); !strings.Contains(got, `Version="[2.0.0]"`) {
		t.Fatalf("status %q, queue %d\n%s", m.ctx.StatusLine, len(m.actionQueue), got)
	}
}

// A pin question asked while work runs stays open across the reload that
// work ends with (Linux review N1): y then updates the pin, planned again
// against the reloaded workspace.
func TestQueuedPinQuestionSurvivesTheReload(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	m.packages.cursor = rowNamed(t, m, "A")
	m.ctx.Saving = true // a restore or a save runs
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if !m.confirmUpdate.active {
		t.Fatal("u while busy asked nothing")
	}
	// The work ends, and the workspace reloads under the question.
	m.ctx.Saving = false
	m.ctx.StatusLine = "✓ Restored 1 project in 2s"
	reloadActionApp(t, m, messages)
	if !m.confirmUpdate.active {
		t.Fatalf("the reload closed the question; status %q", m.ctx.StatusLine)
	}
	m.packages.cursor = rowNamed(t, m, "B") // the update finds A by name
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	if m.confirmUpdate.active {
		t.Fatal("y asked again")
	}
	if got := readFile(t, path); !strings.Contains(got, `Include="A" Version="[2.0.0]"`) {
		t.Fatalf("y after the reload did not update A: status %q, queue %d\n%s", m.ctx.StatusLine, len(m.actionQueue), got)
	}
}

// A confirmed pin question names the version it moves the pin to. When the
// workspace changes before the queued update runs, the pin moves only to
// the version the user agreed to, or the update asks again: never to a
// version nobody agreed to.
func TestQueuedPinUpdateMovesOnlyToTheAgreedVersion(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
	m.packages.cursor = rowNamed(t, m, "A")
	m.ctx.Saving = true // a restore or a save runs
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if !m.confirmUpdate.active || !strings.Contains(text.Strip(m.confirmUpdate.Render()), "2.0.0") {
		t.Fatalf("u while busy: question %v", m.confirmUpdate.active)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	if m.confirmUpdate.active || len(m.actionQueue) != 1 {
		t.Fatalf("y: question %v, queue %d", m.confirmUpdate.active, len(m.actionQueue))
	}
	// Before the update's turn the project moves to net9.0, where the
	// update target is 3.0.0, not the 2.0.0 the user agreed to.
	mustWriteFile(t, path, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net9.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
	m.ctx.Saving = false
	reloadActionApp(t, m, messages)
	executeActionCmd(t, m, m.runQueuedActions())
	got := readFile(t, path)
	switch {
	case strings.Contains(got, `Version="[2.0.0]"`):
		// The agreed version, written once the reload was in.
		if !strings.Contains(got, "net9.0") {
			t.Fatalf("the update wrote over the change on disk:\n%s", got)
		}
	case strings.Contains(got, `Version="[1.0.0]"`):
		// Not written yet: the update must be asking again, for 3.0.0.
		if !m.confirmUpdate.active || !strings.Contains(text.Strip(m.confirmUpdate.Render()), "3.0.0") {
			t.Fatalf("the pin stayed but nothing asks: question %v, status %q", m.confirmUpdate.active, m.ctx.StatusLine)
		}
	default:
		t.Fatalf("the pin moved to a version nobody agreed to:\n%s", got)
	}
}

// A pin question asked while nothing runs was planned against the
// projects a reload replaces: the reload closes it and says so, and how
// to ask again, rather than leave y doing nothing.
func TestReloadSaysItClosedAPinQuestion(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	m.packages.cursor = rowNamed(t, m, "A")
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if !m.confirmUpdate.active {
		t.Fatal("u on a pin asked nothing")
	}
	reloadActionApp(t, m, messages) // a change on disk
	if m.confirmUpdate.active {
		t.Fatal("the question outlived the projects it was planned for")
	}
	if got, want := m.ctx.StatusLine, "A: question closed by a reload; press u again"; got != want {
		t.Errorf("status %q, want %q", got, want)
	}
	if got := readFile(t, path); !strings.Contains(got, `Version="[1.0.0]"`) {
		t.Fatalf("the pin moved:\n%s", got)
	}
}

// During Ctrl+U the answer to a key outranks the names of the packages
// the run moves: at 80 and 140 columns the running line keeps the answer
// whole and drops the names first.
func TestCtrlURunningLineKeepsTheAnswerToAKey(t *testing.T) {
	initTheme("auto-dark", true)
	for _, width := range []int{80, 140} {
		m, _ := shownApp(t)
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 24})
		now := time.Now()
		m.clock = func() time.Time { return now }
		job, _, _ := m.startToolJob("ctrl+u", 5, "npm update axios vite @tanstack/react-query", "src/client/package.json")
		m.refreshJob = job
		m.eco.refreshing = 1
		names := []string{"axios", "vite", "@tanstack/react-query", "lodash", "react", "zod", "eslint", "typescript", "prettier", "vitest", "jsdom"}
		run := &shownUpdate{key: "ctrl+u", action: job.action, since: now}
		var items []int
		for i, name := range names {
			run.items = append(run.items, shownItem{name: name})
			items = append(items, i)
		}
		run.runs = []shownRun{{items: items}, {}, {}, {}, {}}
		m.shown = run
		now = now.Add(4 * time.Second)
		if line := text.Strip(m.toolJobStatus(m.layoutWidth() - 6)); !strings.Contains(line, "ctrl+u 1/5 · axios") {
			t.Errorf("%d columns: with no answer the run names its packages: %q", width, line)
		}
		m.HandleEvent(ctrl('u'))
		line := text.Strip(m.toolJobStatus(m.layoutWidth() - 6))
		if !strings.Contains(line, "ctrl+u is already running; esc stops it") || !strings.Contains(line, "1/5 npm update") {
			t.Errorf("%d columns: the answer is cut or missing: %q", width, line)
		}
	}
}

// The newest answer to a key wins the running line: u queued after R's
// refusal shows "queued: …" at 80 columns rather than the refusal cut
// (Linux review N2).
func TestQueuedReplyOutranksAnEarlierRefusal(t *testing.T) {
	initTheme("auto-dark", true)
	for _, width := range []int{80, 140} {
		m, _ := shownApp(t)
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 24})
		now := time.Now()
		m.clock = func() time.Time { return now }
		job, _, _ := m.startToolJob("ctrl+u", 5, "npm update axios vite @tanstack/react-query", "src/client/package.json")
		// A restore of the selected row's projects: u on it waits.
		job.manifests = map[string][]string{"src/client/package.json": m.rowManifests(selectedRow(m), scopeSelected)}
		m.refreshJob = job
		m.eco.refreshing, m.eco.restoring = 1, true
		m.HandleEvent(ui.KeyPress(ui.Key{Code: 'R', Text: "R"}))
		if text, _ := m.flashText(); !strings.Contains(text, "already running") {
			t.Fatalf("%d columns: R was not refused: %q", width, text)
		}
		now = now.Add(time.Second)
		row := selectedRow(m)
		m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
		if len(m.actionQueue) != 1 {
			t.Fatalf("%d columns: u was not queued: %q", width, m.ctx.StatusLine)
		}
		line := text.Strip(m.toolJobStatus(m.layoutWidth() - 6))
		if !strings.Contains(line, "queued: "+row.name) || strings.Count(line, "queued:") != 1 {
			t.Errorf("%d columns: the queued reply is hidden or doubled: %q", width, line)
		}
		// Once the reply has had its time, the queue keeps its place.
		now = now.Add(4 * time.Second)
		if line := text.Strip(m.toolJobStatus(m.layoutWidth() - 6)); width == 140 && !strings.Contains(line, "queued: "+row.name) {
			t.Errorf("%d columns: later the queue is gone: %q", width, line)
		}
	}
}

// A failed Ctrl+U says why when the row has room, and a stop is said once.
func TestCtrlUSummarySaysWhyItFailed(t *testing.T) {
	m, _ := shownApp(t)
	run := &shownUpdate{
		since:   m.timeNow().Add(-2 * time.Second),
		total:   23,
		updated: map[ecosystem.ID]int{ecosystem.NuGet: 6, ecosystem.Go: 4, ecosystem.Cargo: 3},
		pinned:  3,
		touched: m.eco.projects,
	}
	var failed []string
	for i := range 10 {
		failed = append(failed, fmt.Sprintf("package-%d", i))
	}
	run.failed = addProblem(nil, "npm is not installed or not on PATH", failed...)
	for _, width := range []int{140, 120} {
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 30})
		got, _, isErr := m.shownSummary(run)
		if !isErr || !strings.HasPrefix(got, "✗ ") || !strings.Contains(got, "10 failed: npm is not installed or not on PATH") {
			t.Errorf("%d columns: %q", width, got)
		}
	}
	run.failed = nil
	run.stopped = []string{"axios", "vite"}
	run.lockfilesStopped = []string{"src/client/package-lock.json"}
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 30})
	for _, width := range []int{140, 80} {
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 30})
		got, full, _ := m.shownSummary(run)
		if strings.Count(got, "stopped:") != 1 || strings.Count(full, "stopped:") != 1 {
			t.Errorf("%d columns: %q / %q says stopped more than once", width, got, full)
		}
	}
}

// At 71 columns, with two restore jobs running, r's answer outranks the
// other job's count and the command (Windows review polish 3), and R's
// summary keeps its time when its parts must be cut.
// At 70 columns a step count gives way to the answer rather than the
// answer losing its last word ("2/2 r: … esc stops…", Windows review).
func TestNarrowRowDropsTheStepCountBeforeTheAnswer(t *testing.T) {
	initTheme("auto-dark", true)
	m, _ := shownApp(t)
	m.HandleEvent(ui.ResizeEvent{Width: 70, Height: 36})
	now := time.Now()
	m.clock = func() time.Time { return now }
	job, _, _ := m.startToolJob("R", 2, "npm install", "web/package.json")
	job.step = 2
	m.refreshJob = job
	now = now.Add(3 * time.Second)
	m.setStatus("r: the restore is already running; esc stops it", false)
	w := m.layoutWidth() - 4
	room := w - m.scopeStripRoom(w) // as the footer gives it
	line := text.Strip(m.toolJobStatus(room))
	if !strings.Contains(line, "r: the restore is already running; esc stops it") || strings.Contains(line, "…") || text.StringWidth(line) > room {
		t.Errorf("%d cells: %q", room, line)
	}
}

// While package data loads after Ctrl+U, the loading line drops the
// summary's per-ecosystem counts before it cuts the summary's way forward
// ("…; r restor", Windows review).
func TestLoadingLineDropsTheCountsBeforeCuttingTheSummary(t *testing.T) {
	initTheme("auto-dark", true)
	m, _ := shownApp(t)
	m.HandleEvent(ui.ResizeEvent{Width: 138, Height: 36})
	m.ctx.LoadingDone, m.ctx.LoadingTotal = 9, 15
	m.eco.loadStarted = m.timeNow().Add(-time.Second)
	m.ctx.StatusLine = "✓ Updated 9 packages (NuGet 4 · Go 5) in 1s · skipped 1 pinned, 6 still loading; r restores"
	w := m.layoutWidth() - 4
	room := w - m.scopeStripRoom(w)
	line := text.Strip(m.loadingLine(room))
	if !strings.HasSuffix(line, "6 still loading; r restores") || strings.Contains(line, "…") || text.StringWidth(line) > room {
		t.Errorf("%d cells: %q", room, line)
	}
}

func TestNarrowRowKeepsTheAnswerAndTheTime(t *testing.T) {
	initTheme("auto-dark", true)
	m, _ := shownApp(t)
	m.HandleEvent(ui.ResizeEvent{Width: 71, Height: 36})
	now := time.Now()
	m.clock = func() time.Time { return now }
	first, _, _ := m.startToolJob("R", 1, "dotnet restore", "Api/Api.csproj")
	m.restoreJob = first
	second, _, _ := m.startToolJob("R", 1, "npm install", "web/package.json")
	m.refreshJob = second
	now = now.Add(3 * time.Second)
	m.setStatus("r: the restore is already running; esc stops it", false)
	if line := text.Strip(m.toolJobStatus(m.layoutWidth() - 6 - 16)); !strings.Contains(line, "r: the restore is already running; esc stops it") {
		t.Errorf("the answer is cut: %q", line)
	}
	b := &jobBatch{since: now.Add(-12 * time.Second), outcomes: []jobOutcome{
		restoreOutcome(restoreResultMsg{projects: 2, done: 2}),
		lockfileOutcome(lockfilesRefreshedMsg{runs: 3, planned: 3, done: 3}, "✓ Updated 3 lockfiles (package-lock.json, Cargo.lock, uv.lock)", false),
	}}
	if got, _ := b.summary(now, 44); !strings.HasSuffix(got, "… in 12s") || style.Width(got) > 44 {
		t.Errorf("summary %q", got)
	}
}

// When a failed Ctrl+U's summary does not fit, the counts per ecosystem
// go before the names that failed (Windows review polish 4).
func TestCtrlUSummaryKeepsFailedNamesOverEcosystemCounts(t *testing.T) {
	m, _ := shownApp(t)
	run := &shownUpdate{
		since:   m.timeNow().Add(-2 * time.Second),
		total:   11,
		updated: map[ecosystem.ID]int{ecosystem.NuGet: 4, ecosystem.Go: 5},
		pinned:  1,
		touched: m.eco.projects,
	}
	run.failed = addProblem(nil, "EPERM: operation not permitted, rename 'C:\\work\\fx1\\client\\node_modules\\.package-lock.json'", "express", "typescript")
	for _, width := range []int{140, 120} {
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 30})
		got, full, _ := m.shownSummary(run)
		if !strings.Contains(full, "(NuGet 4 · Go 5)") {
			t.Fatalf("full %q", full)
		}
		if !strings.Contains(got, "2 failed: express, typescript") || strings.Contains(got, "NuGet 4") {
			t.Errorf("%d columns: %q drops the names before the counts", width, got)
		}
	}
}

// The remove question on All Projects names the projects that lose the
// package; in a project it needs no name.
func TestRemoveQuestionNamesTheProjects(t *testing.T) {
	m, _ := mixedFrameworkApp(t)
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
	if !m.confirmRemove.active {
		t.Fatalf("d did not ask: %q", m.ctx.StatusLine)
	}
	if frame := text.Strip(m.confirmRemove.Render()); !strings.Contains(frame, "from Api.csproj, Tests.csproj") {
		t.Errorf("All Projects question:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	m.projects.cursor = 1
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "A")
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
	if frame := text.Strip(m.confirmRemove.Render()); !m.confirmRemove.active || strings.Contains(frame, "from ") {
		t.Errorf("project question:\n%s", frame)
	}
}

// R's installs stopped before the first ends are a restore's, not
// lockfile updates (report P2).
func TestStoppedRestoreIsCalledARestore(t *testing.T) {
	msg := lockfilesRefreshedMsg{planned: 3, allRestore: true, stopped: true, stoppedCommand: "npm install", stoppedTarget: "web/package.json"}
	o := lockfileOutcome(msg, "", false)
	if o.part != "0 of 3 projects restored" || o.note != "■ restore stopped" {
		t.Errorf("part %q note %q", o.part, o.note)
	}
}

// R adds up the projects its two halves restored, and names a project it
// has no restore for (report P1).
func TestRestoreAllSaysOneCount(t *testing.T) {
	parts := sumRestored([]string{"Restored 2 projects (2 affected by package edits)", "restored 3 projects"}, nil, 0, 0)
	if len(parts) != 1 || parts[0] != "restored 5 projects" {
		t.Errorf("parts = %q", parts)
	}
	if one := sumRestored([]string{"Restored 2 projects (1 lock file regenerated)", "updated 2 lockfiles"}, nil, 0, 0); one[0] != "Restored 2 projects (1 lock file regenerated)" {
		t.Errorf("a single count keeps its aside: %q", one)
	}
}

// A failed R says the failure, then one count of every project it did
// restore: the failed half's restored projects count too (Linux review
// P1/N5, where four were restored and the row said three, or two).
func TestFailedRestoreAllSaysOneCount(t *testing.T) {
	for _, c := range []struct {
		name     string
		outcomes []jobOutcome
		want     string
	}{
		{
			name: "the .NET half failed",
			outcomes: []jobOutcome{
				restoreOutcome(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"Shop.Api.Tests.csproj"}}),
				lockfileOutcome(lockfilesRefreshedMsg{runs: 3, restores: 3, planned: 3, done: 3}, "✓ Restored 3 projects", false),
			},
			want: "✗ Restore failed: Shop.Api.Tests.csproj · restored 4 projects · l for logs",
		},
		{
			name: "the other half failed",
			outcomes: []jobOutcome{
				restoreOutcome(restoreResultMsg{projects: 2, done: 2, affected: 2}),
				lockfileOutcome(lockfilesRefreshedMsg{runs: 3, restores: 3, planned: 3, done: 2, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"shop-client"}}, "", true),
			},
			want: "✗ 1 of 3 restores failed (shop-client) · restored 4 projects · l for logs",
		},
		{
			name: "no half restored all",
			outcomes: []jobOutcome{
				restoreOutcome(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"Api.Tests.csproj"}}),
				lockfileOutcome(lockfilesRefreshedMsg{runs: 3, planned: 3, done: 3}, "✓ Updated 3 lockfiles", false),
			},
			want: "✗ Restore failed: Api.Tests.csproj · restored 1 project · updated 3 lockfiles · l for logs",
		},
	} {
		b := &jobBatch{outcomes: c.outcomes}
		if got, _ := b.summary(time.Time{}, 200); got != c.want {
			t.Errorf("%s: summary %q, want %q", c.name, got, c.want)
		}
	}
	// Alone, a failed restore of other ecosystems' projects is called one.
	msg := lockfilesRefreshedMsg{runs: 3, restores: 3, planned: 3, done: 2, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"shop-client"}}
	if got, _ := lockfileRefreshSummary(msg); got != "✗ 1 of 3 restores failed (shop-client); l for logs" {
		t.Errorf("alone: %q", got)
	}
}

// R's summary names a project it has no restore for, when the row has
// room.
func TestRestoreAllNamesWhatHasNoRestore(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.send = nil
	m.noRestore = []string{"py/requirements.txt"}
	m.finishJob(jobOutcome{status: "✓ Restored 5 projects in 2s", part: "Restored 5 projects"})
	if got := m.ctx.StatusLine; got != "✓ Restored 5 projects in 2s · py/requirements.txt has no restore" || m.noRestore != nil {
		t.Errorf("status %q", got)
	}
}

// A missing tool is named once (report P3).
func TestMissingToolIsNamedOnce(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	err := errors.New("npm is not installed or not on PATH")
	msg := lockfilesRefreshedMsg{runs: 1, restores: 1, allRestore: true, failed: 1, only: "shop-client", err: err, reason: err.Error()}
	if got, _ := m.lockfileRefreshStatus(msg); got != "✗ Could not restore shop-client: npm is not installed or not on PATH" {
		t.Errorf("status %q", got)
	}
}

// One failed restore in R's summary leads with what failed, so the
// summary's capital never lands on the project's name.
func TestOneFailedRestoreKeepsTheProjectNameAsWritten(t *testing.T) {
	msg := lockfilesRefreshedMsg{runs: 1, restores: 1, failed: 1, failedNames: []string{"bookshelf-client"}}
	if got := lockfileOutcome(msg, "", true).part; got != "Restore failed: bookshelf-client" {
		t.Fatalf("part %q", got)
	}
}
