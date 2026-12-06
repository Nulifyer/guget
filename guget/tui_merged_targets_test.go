package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// mixedFrameworkApp is a NuGet workspace whose two projects target
// different frameworks: Api (net9.0) has A 3.0.0 and Tests (net8.0) has A
// 1.0.0. The feed has 4.0.0 for net9.0, which Api can use, and 2.0.0 for
// net8.0, the newest Tests can use. No one version is an update for both.
// All Projects is selected.
func mixedFrameworkApp(t *testing.T) (*App, string) {
	t.Helper()
	project := func(tfm, version string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>` + tfm + `</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="` + version + `"/></ItemGroup></Project>`
	}
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"Api/Api.csproj":     project("net9.0", "3.0.0"),
		"Tests/Tests.csproj": project("net8.0", "1.0.0"),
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
