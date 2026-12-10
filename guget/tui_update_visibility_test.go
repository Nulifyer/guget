package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// visibilityApp is newActionTestAppFeed with A's versions given as
// feedPackage specs, under policy, with A selected.
func visibilityApp(t *testing.T, policy UpdateTarget, specs ...string) *App {
	t.Helper()
	m, _, _ := newActionTestAppFeed(t, netProject("A", "1.0.0"), []goldenFeedPackage{testFeedPackage("A", specs...)})
	setRowPolicy(m, policy)
	m.selectPackageByName("A")
	return m
}

// A newer version that a framework cannot use keeps the ✓ icon, so the detail
// panel has to say that it exists and how to take it.
func TestDetailExplainsANewerVersionTheUpdateTargetSkips(t *testing.T) {
	m := visibilityApp(t, UpdateTargetCompatibleStable, "1.0.0", "2.0.0@net9.0")
	row := selectedRow(m)
	detail := text.Strip(m.renderEcoDetail(row))
	if row.statusIcon() != "✓" || !strings.Contains(detail, "Newer version not offered") || !strings.Contains(detail, "2.0.0 is not usable") {
		t.Fatalf("icon %s detail:\n%s", row.statusIcon(), detail)
	}

	// An update with a newer stable version beyond it (⇑) gets the same note.
	m = visibilityApp(t, UpdateTargetCompatibleStable, "1.0.0", "2.0.0@net8.0", "3.0.0@net9.0")
	if row := selectedRow(m); row.statusIcon() != "⇑" || !strings.Contains(text.Strip(m.renderEcoDetail(row)), "3.0.0 is not usable") {
		t.Fatalf("icon %s detail:\n%s", row.statusIcon(), text.Strip(m.renderEcoDetail(row)))
	}

	// Nothing is skipped when the newest version is usable, or under the
	// stable policy.
	m = visibilityApp(t, UpdateTargetCompatibleStable, "1.0.0", "2.0.0@net8.0")
	if row := selectedRow(m); row.eco.Offer.Skipped != "" || strings.Contains(text.Strip(m.renderEcoDetail(row)), "not offered") {
		t.Fatal("a usable newest version is reported as skipped")
	}
	m = visibilityApp(t, UpdateTargetStable, "1.0.0", "2.0.0@net9.0")
	if row := selectedRow(m); row.eco.Offer.Skipped != "" || row.statusIcon() != "↑" {
		t.Fatalf("stable policy: icon %s skipped %q", row.statusIcon(), row.eco.Offer.Skipped)
	}
}

func TestHelpNamesTheActiveUpdateTargetAndTheListConventions(t *testing.T) {
	for policy, summary := range map[UpdateTarget]string{
		UpdateTargetCompatibleStable: "newest stable version that every target framework can use",
		UpdateTargetCompatible:       "prereleases included",
		UpdateTargetStable:           "whatever the frameworks",
	} {
		m, _, _ := newActionTestApp(t, "")
		m.updateTarget = policy
		m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'}))
		if !m.help.active {
			t.Fatal("help did not open")
		}
		help := strings.Join(strings.Fields(text.Strip(m.help.vp.GetContent())), " ")
		for _, want := range []string{
			"update-target " + string(policy) + ":", summary,
			"guget config", "GUGET_<KEY>",
			"Package list", "the update target (u), then the latest stable version (a)",
			"update to the update target",
			"latest stable, whatever the frameworks",
		} {
			if !strings.Contains(help, want) {
				t.Fatalf("%s help lacks %q:\n%s", policy, want, help)
			}
		}
		if strings.Contains(help, "latest compatible") {
			t.Fatalf("%s help still describes u as latest compatible", policy)
		}
	}
}

// The footer reads the same in All Projects as with a project selected,
// under every update target.
func TestPackagesFooterIsTheSameInAllProjects(t *testing.T) {
	for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable} {
		m, _, _ := newActionTestApp(t, "")
		m.updateTarget = policy
		m.focus = focusPackages
		m.projects.cursor = 1
		single := m.footerKeys()
		m.projects.cursor = 0
		all := m.footerKeys()
		if !slices.Equal(single, all) {
			t.Fatalf("%s: All Projects footer %v differs from a project's %v", policy, all, single)
		}
		for _, want := range []kv{{"u/U", "update/all projects"}, {"a/A", "stable/all projects"}, {"r/R", "restore/all"}} {
			if !slices.Contains(all, want) {
				t.Fatalf("%s footer lacks %v: %v", policy, want, all)
			}
		}
	}
}

// With nothing newer the project can use, Available offers only what a
// would write, and u points to v instead of naming a version no framework
// of the project can use.
func TestQuickUpdateNamesWhatThePolicyLookedFor(t *testing.T) {
	for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible} {
		m := visibilityApp(t, policy, "1.0.0", "2.0.0@net9.0", "3.0.0@net9.0")
		if row := selectedRow(m); availableVersionText(row) != "(3.0.0)" || row.statusIcon() != "✓" {
			t.Fatalf("%s: icon %s available %q", policy, row.statusIcon(), availableVersionText(row))
		}
		m.updatePackage(false, scopeSelected)
		if !strings.HasPrefix(m.ctx.StatusLine, "Nothing newer for A; v shows the versions this project can use") {
			t.Fatalf("%s status %q", policy, m.ctx.StatusLine)
		}
	}
}

// The notes and markers must not push any frame past the terminal.
func TestUpdateVisibilityFrames(t *testing.T) {
	a := testFeedPackage("A", "1.0.0", "2.0.0@net8.0", "2.1.0-dev-02453@net8.0", "3.0.0@net9.0")
	a.versions[0].deprecation, a.versions[0].alternate = "1.0.0 is legacy", "A2"
	packages := []goldenFeedPackage{a, testFeedPackage("B", "9.0.0-preview.1.24080.9", "10.0.0", "11.0.0-preview.7.26381.103")}
	for _, theme := range []string{"auto-dark", "auto-light"} {
		for _, size := range [][2]int{{160, 42}, {120, 30}, {80, 24}, {80, 12}, {60, 10}} {
			for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable} {
				for _, state := range []string{"main", "all", "help", "versions", "logs"} {
					t.Run(fmt.Sprintf("%s-%s-%s-%dx%d", theme, policy, state, size[0], size[1]), func(t *testing.T) {
						initTheme(theme, false)
						m, _, _ := newActionTestAppFeed(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0" PrivateAssets="all"/><PackageReference Include="B" Version="9.0.0-preview.1.24080.9"/></ItemGroup></Project>`, packages)
						setRowPolicy(m, policy)
						m.ctx.Log = logLines("[WARN] Save failed: " + strings.Repeat("a long refusal with a path ", 12))
						m.HandleEvent(ui.ResizeEvent{Width: size[0], Height: size[1]})
						if state == "all" {
							m.projects.cursor = 0
						}
						m.rebuildPackageRows()
						m.selectPackageByName("A")
						m.refreshDetail()
						switch state {
						case "help":
							m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'}))
						case "versions":
							info := ecosystem.PackageInfo{Name: "A"}
							for _, v := range a.versions {
								info.Versions = append(info.Versions, ecosystem.PublishedVersion{Version: v.version, Deprecated: v.deprecation})
							}
							m.ecoPicker = newEcoVersionPicker(m, info, m.selectedEco())
						case "logs":
							m.HandleEvent(ui.KeyPress(ui.Key{Code: 'l'}))
						}
						m.relayout()
						lines := strings.Split(m.Render().Content, "\n")
						if len(lines) > size[1] {
							t.Fatalf("frame has %d rows, terminal %d", len(lines), size[1])
						}
						for i, line := range lines {
							if w := text.StringWidth(line); w > size[0] {
								t.Fatalf("row %d has %d cells, terminal %d", i, w, size[0])
							}
						}
						m.Disconnect()
					})
				}
			}
		}
	}
}

// Ctrl+A's question says what the list already knows of its targets: a
// move across a major version, and a target net8.0 cannot use.
func TestCtrlAQuestionSaysWhatWillNotRestore(t *testing.T) {
	m := visibilityApp(t, UpdateTargetCompatibleStable, "1.0.0", "1.5.0@net8.0", "3.0.0@net9.0")
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'a', Mod: ui.ModCtrl}))
	if !m.confirmShown.active {
		t.Fatalf("ctrl+a did not ask: %q", m.ctx.StatusLine)
	}
	if frame := text.Strip(m.confirmShown.Render()); !strings.Contains(frame, "1 of 1 is a major update · 1 does not support net8.0") {
		t.Fatalf("question:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	// Ctrl+U goes to 1.5.0, which net8.0 can use, within the major.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl}))
	if frame := text.Strip(m.confirmShown.Render()); strings.Contains(frame, "major") || strings.Contains(frame, "support") {
		t.Fatalf("ctrl+u question:\n%s", frame)
	}
}

// When a's version is one the project's frameworks cannot use, nothing
// steers to a: the status line, Newer version not offered, and Updating
// point to v. When a writes it all the same, the status says which
// framework cannot use it.
func TestUnusableStableVersionPointsToV(t *testing.T) {
	m, messages, path := newActionTestAppFeed(t, netProject("A", "1.0.0"), []goldenFeedPackage{testFeedPackage("A", "1.0.0", "2.0.0@net9.0")})
	m.selectPackageByName("A")
	detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(selectedRow(m)))), " ")
	for _, want := range []string{
		"2.0.0 is not usable by every target framework of the affected projects. v shows the versions this project can use.",
		"Updating v shows the versions this project can use. Only App.csproj changes.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "Press a") || strings.Contains(detail, "a to rewrite") {
		t.Errorf("detail names a:\n%s", detail)
	}
	if m.updatePackage(false, scopeSelected) != nil || m.ctx.StatusLine != "Nothing newer for A; v shows the versions this project can use" {
		t.Fatalf("u status %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.updatePackage(true, scopeSelected))
	finishActionReload(t, m, messages)
	if want := "▲ Updated A to 2.0.0 (1 file); net8.0 cannot use 2.0.0"; !strings.HasPrefix(m.ctx.StatusLine, want) {
		t.Fatalf("a status %q, want %q", m.ctx.StatusLine, want)
	}
	if !strings.Contains(readFile(t, path), `Version="2.0.0"`) {
		t.Fatalf("a did not write 2.0.0:\n%s", readFile(t, path))
	}
}

// Ctrl+A's risk line wraps instead of cutting the compatibility count.
func TestCtrlAQuestionWrapsItsRiskLine(t *testing.T) {
	m := visibilityApp(t, UpdateTargetCompatibleStable, "1.0.0", "1.5.0@net8.0", "3.0.0@net9.0")
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'a', Mod: ui.ModCtrl}))
	if !m.confirmShown.active {
		t.Fatalf("ctrl+a did not ask: %q", m.ctx.StatusLine)
	}
	// The reviewer's workspace: 18 majors, 7 targets their projects'
	// frameworks cannot use.
	m.confirmShown.plan.rows = make([]packageRow, 18)
	m.confirmShown.plan.majors, m.confirmShown.plan.unusable = 18, 7
	m.confirmShown.plan.platforms = []string{"net48", "net6.0", "net8.0"}
	frame := text.Strip(m.confirmShown.Render())
	words := strings.Join(strings.FieldsFunc(frame, func(r rune) bool { return r == ' ' || r == '\n' || r == '│' }), " ")
	if !strings.Contains(words, "18 of 18 are major updates 7 do not support what their projects declare") || strings.Contains(frame, "...") {
		t.Fatalf("question:\n%s", frame)
	}
	for _, line := range strings.Split(frame, "\n") {
		if w := style.Width(line); w > 80 {
			t.Fatalf("line of %d cells:\n%s", w, frame)
		}
	}
}
