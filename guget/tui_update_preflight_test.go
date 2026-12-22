package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// preflightTestApp is newActionTestApp where every version of A after
// 1.0.0 asks for B 2.0.0 or newer, and App references A and B 1.0.0. A is
// selected.
func preflightTestApp(t *testing.T) (*App, chan ui.Event, string) {
	t.Helper()
	packages := actionTestPackages()
	for i := range packages[0].versions[1:] {
		packages[0].versions[i+1].deps = map[string]string{"B": "[2.0.0, )"}
	}
	m, messages, path := newActionTestAppFeed(t, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`, packages)
	m.selectPackageByName("A")
	return m, messages, path
}

func TestCompatibleQuickUpdatePreflightsDirectDependency(t *testing.T) {
	m, messages, path := preflightTestApp(t)
	row := selectedRow(m)
	if !strings.Contains(availableVersionText(row), "2.0.0 [deps]") {
		t.Fatalf("candidate has no dependency warning before an update is attempted: %q", availableVersionText(row))
	}
	detail := text.Strip(m.renderEcoDetail(row))
	for _, want := range []string{"! also updates", "B  1.0.0 → 2.0.0"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing requirement %q: %s", want, detail)
		}
	}
	before := readFile(t, path)
	if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})); cmd != nil || m.ctx.Saving {
		t.Fatal("known direct downgrade started a write")
	}
	if got := askedNeeded(m); !m.confirmUpdate.active || got != "B 1.0.0 → 2.0.0" {
		t.Fatalf("u asks %q; status %q", got, m.ctx.StatusLine)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	if m.confirmUpdate.active || readFile(t, path) != before {
		t.Fatal("cancelling changed the project")
	}
	// Updating the dependency first allows the original quick update.
	m.selectPackageByName("B")
	executeActionCmd(t, m, m.applyEcoVersion(selectedRow(m), "2.0.0", scopeSelected))
	finishActionReload(t, m, messages)
	m.selectPackageByName("A")
	row = selectedRow(m)
	if strings.Contains(availableVersionText(row), "[deps]") || strings.Contains(text.Strip(m.renderEcoDetail(row)), "also updates") {
		t.Fatal("resolved requirement remained visible")
	}
	cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if cmd == nil || !m.ctx.Saving {
		t.Fatalf("compatible update still refused: %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	for _, reference := range []string{`Include="A" Version="2.0.0"`, `Include="B" Version="2.0.0"`} {
		if !strings.Contains(readFile(t, path), reference) {
			t.Fatalf("missing updated reference %q in %s", reference, readFile(t, path))
		}
	}
}

// a and v choose the version themselves; the dependency check does not
// stop them.
func TestExplicitUpdatesBypassCompatiblePreflight(t *testing.T) {
	for _, key := range []string{"a", "v"} {
		t.Run(key, func(t *testing.T) {
			m, messages, path := preflightTestApp(t)
			var cmd ui.Effect
			want := "3.0.0"
			if key == "v" {
				want = "2.0.0"
				cmd = m.applyEcoVersion(selectedRow(m), want, scopeSelected)
			} else {
				cmd = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'a', Text: "a"}))
			}
			if cmd == nil || !m.ctx.Saving {
				t.Fatalf("explicit update was refused: %q", m.ctx.StatusLine)
			}
			executeActionCmd(t, m, cmd)
			finishActionReload(t, m, messages)
			if !strings.Contains(readFile(t, path), `Include="A" Version="`+want+`"`) {
				t.Fatalf("explicit version not written: %s", readFile(t, path))
			}
		})
	}
}

func TestAllProjectsQuickUpdateMovesTheDependencyToo(t *testing.T) {
	m, messages, path := preflightTestApp(t)
	if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'U', Text: "U"})); cmd != nil || m.ctx.Saving || askedNeeded(m) != "B 1.0.0 → 2.0.0" {
		t.Fatalf("U asks %q; status %q", askedNeeded(m), m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	finishActionReload(t, m, messages)
	for _, reference := range []string{`Include="A" Version="2.0.0"`, `Include="B" Version="2.0.0"`} {
		if !strings.Contains(readFile(t, path), reference) {
			t.Fatalf("missing updated reference %q in %s", reference, readFile(t, path))
		}
	}
}

// The [deps] tag and the requirements section fit the terminal at every
// width, in both themes, in a project and in All Projects.
func TestUpdateIndicatorFrames(t *testing.T) {
	for _, theme := range []string{"auto-dark", "auto-light"} {
		for _, width := range []int{180, 120, 80} {
			for _, state := range []string{"selected", "all"} {
				t.Run(fmt.Sprintf("%s-%s-%d", theme, state, width), func(t *testing.T) {
					initTheme(theme, false)
					m, _, _ := preflightTestApp(t)
					if state == "all" {
						m.projects.cursor = 0
					}
					m.HandleEvent(ui.ResizeEvent{Width: width, Height: 30})
					m.rebuildPackageRows()
					m.selectPackageByName("A")
					m.refreshDetail()
					frame := m.Render().Content
					lines := strings.Split(frame, "\n")
					if len(lines) > 30 {
						t.Fatal("indicator frame exceeds terminal height")
					}
					for _, line := range lines {
						if text.StringWidth(line) > width {
							t.Fatal("indicator frame wraps beyond terminal width")
						}
					}
					if dir := os.Getenv("GUGET_VISUAL_DIR"); dir != "" {
						if err := os.MkdirAll(dir, 0o755); err != nil {
							t.Fatal(err)
						}
						name := fmt.Sprintf("%s-%s-%dx30.ansi", theme, state, width)
						if err := os.WriteFile(filepath.Join(dir, name), []byte(frame), 0o644); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// Pressed while something runs, u asks its one question at once and the
// queued update asks nothing more; in All Projects the question names a
// package needed in several projects once.
func TestQueuedUpdateAsksOnceForThePackagesItNeeds(t *testing.T) {
	m, messages, path := preflightTestApp(t)
	other := filepath.Join(filepath.Dir(path), "Other.csproj")
	mustWriteFile(t, other, readFile(t, path))
	reloadActionApp(t, m, messages)
	selectAllProjectsForTest(t, m)
	m.selectPackageByName("A")
	m.ctx.Saving = true
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if got := askedNeeded(m); got != "B 1.0.0 → 2.0.0, B 1.0.0 → 2.0.0" {
		t.Fatalf("u while busy asks %q; status %q", got, m.ctx.StatusLine)
	}
	if frame := text.Strip(m.confirmUpdate.Render()); !strings.Contains(frame, "Update 1 more package?") || !strings.Contains(frame, "A 2.0.0 in 2 projects needs") || strings.Count(frame, "1.0.0 → 2.0.0") != 1 {
		t.Fatalf("question:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	m.ctx.Saving = false
	executeActionCmd(t, m, m.runQueuedActions())
	if m.confirmUpdate.active {
		t.Fatal("the queued update asked again")
	}
	finishActionReload(t, m, messages)
	for _, file := range []string{path, other} {
		if got := readFile(t, file); strings.Count(got, `Version="2.0.0"`) != 2 {
			t.Fatalf("%s: %s", filepath.Base(file), got)
		}
	}
}
