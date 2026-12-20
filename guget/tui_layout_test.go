package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestCompactOverlaysKeepBordersAndMouseTargetsVisible(t *testing.T) {
	initTheme("auto-dark", false)
	const name = "Microsoft.Extensions.DependencyInjection.Abstractions"
	const version = "12.0.0-preview.7.12345"
	for _, height := range []int{12, 13, 16, 30} {
		for _, kind := range []string{"remove", "pinned", "pinned-long", "projects", "locations", "versions", "notes", "dependencies", "help"} {
			t.Run(fmt.Sprintf("%s/%d", kind, height), func(t *testing.T) {
				m, _, _ := newActionTestApp(t, "")
				m.ctx.Width, m.ctx.Height = 80, height
				m.relayout()
				var overlay interface{ MouseRegions() []mouseRegion }
				switch kind {
				case "remove":
					m.confirmRemove = newConfirmRemove(m, name)
					overlay = &m.confirmRemove
				case "pinned", "pinned-long":
					pinned := "[1.0.0]"
					if kind == "pinned-long" {
						pinned = "[1.0.0-preview." + strings.Repeat("1", 70) + "]"
					}
					m.confirmUpdate = newConfirmUpdate(m, name, version, []pinnedDecl{{spec: pinned}}, func() ui.Effect { return nil })
					overlay = &m.confirmUpdate
				case "projects":
					items := []ecoChoiceItem{{label: "Company.Application.Integration.Tests.csproj", note: "11.0.0-preview.5.12345"}, {label: "App.csproj"}}
					m.ecoChoice = newEcoChooser(m, "Add to projects", name+" "+version, items, true, func([]int) ui.Effect { return nil })
					overlay = &m.ecoChoice
				case "locations":
					items := []ecoChoiceItem{{label: "PackageReference", note: "default"}, {label: "Company.Shared.Dependency.Configuration.props", note: "Shared by multiple projects"}}
					m.ecoChoice = newEcoChooser(m, "Add as", name+" "+version, items, false, func([]int) ui.Effect { return nil })
					overlay = &m.ecoChoice
				case "versions":
					info := ecosystem.PackageInfo{Name: name, Deprecated: "Use " + name + " instead"}
					for _, v := range []string{version, "11.0.0", "1.0.0"} {
						info.Versions = append(info.Versions, ecosystem.PublishedVersion{Version: v})
					}
					m.ecoPicker = newEcoVersionPicker(m, info, m.selectedEco())
					m.ecoPicker.row = m.packages.rows[0]
					overlay = &m.ecoPicker
				case "notes":
					m.releaseNotes = newReleaseNotesOverlay(m, name+" Release Notes")
					m.releaseNotes.activeTab = tabNuSpec
					m.releaseNotes.nsVersions = []string{version, "11.0.0"}
					m.releaseNotes.nsNotes = "Visible release notes"
					m.releaseNotes.updateViewportContent()
					overlay = &m.releaseNotes
				case "dependencies":
					m.depTree = newDepTreeOverlay(m, name, false)
					m.depTree.vp.SetContent("Visible dependency")
					overlay = &m.depTree
				case "help":
					m.help.active = true
					m.help.refreshView()
					overlay = &m.help
				}
				view := m.Render().Content
				if style.Width(view) > m.ctx.Width || style.Height(view) > height || !strings.Contains(view, "╰") {
					t.Fatalf("overlay exceeds terminal or loses its bottom border:\n%s", text.Strip(view))
				}
				lines := strings.Split(text.Strip(view), "\n")
				for _, region := range overlay.MouseRegions() {
					if region.click == nil {
						continue
					}
					r := region.rect
					if r.x < 0 || r.y < 0 || r.x+r.w > m.ctx.Width || r.y+r.h > m.overlayHeight() {
						t.Fatalf("click target outside visible overlay: %+v", r)
					}
					if kind != "notes" && kind != "dependencies" && kind != "help" && r.h == 1 && r.w != 3 && r.w < 15 {
						label := text.Strip(text.Cut(lines[r.y], r.x, r.x+r.w))
						if (!strings.HasPrefix(label, "[ ") || !strings.HasSuffix(label, " ]")) && (!strings.HasPrefix(label, "▸ ") || !strings.HasSuffix(label, " ◂")) {
							t.Fatalf("button target misses rendered label: %+v, text=%q", r, label)
						}
					}
				}
				if kind == "notes" && !strings.Contains(view, "Visible release notes") {
					t.Fatal("short notes panel hides body behind duplicate headings")
				}
				if kind == "dependencies" && !strings.Contains(view, "Visible dependency") {
					t.Fatal("short dependency viewport hides content")
				}
				if kind == "help" && !strings.Contains(view, "focus next panel") {
					t.Fatal("short help viewport only shows headings")
				}
			})
		}
	}
}

func TestResizeKeepsSelectedRowsVisibleAndReflowsDetails(t *testing.T) {
	initTheme("auto-dark", false)
	var refs strings.Builder
	var packages []goldenFeedPackage
	for i := range 30 {
		id := fmt.Sprintf("Package-%d", i)
		fmt.Fprintf(&refs, `<PackageReference Include="%s" Version="1.0.0"/>`, id)
		packages = append(packages, goldenFeedPackage{id: id, versions: []goldenFeedVersion{{version: "1.0.0"}}})
	}
	m, _, _ := newActionTestAppFeed(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+refs.String()+`</ItemGroup></Project>`, packages)
	project := m.projects.items[m.projects.cursor]
	for i := range 30 {
		m.projects.items = append(m.projects.items, projectItem{name: fmt.Sprintf("P%d", i), eco: project.eco, ecosystem: project.ecosystem})
	}
	m.packages.cursor = len(m.packages.rows) - 1
	m.projects.cursor = len(m.projects.items) - 1
	last := m.packages.rows[m.packages.cursor].name
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 16})
	if !strings.Contains(m.Render().Content, last) || !strings.Contains(m.Render().Content, "P29") {
		t.Fatal("resizing hid a selected row")
	}
	m.packages.cursor = 0
	m.packages.rows[0].err = errors.New("This error should reflow after the package detail viewport expands to a wider terminal.")
	m.refreshDetail()
	before := m.detail.vp.TotalLineCount()
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	m.HandleEvent(resizeDebounceMsg{id: m.resizeDebounceID})
	if m.detail.vp.TotalLineCount() >= before {
		t.Fatal("detail content kept its narrow wrapping after resize")
	}
}

func TestLogsFollowLatestEntryWithoutClippingLastRow(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 80, 12
	m.ctx.ShowLogs = true
	m.focus = focusLog
	m.relayout()
	m.ctx.Log = logLines("[INFO] First entry", "[ERROR] Latest entry")
	m.updateLogView()
	view := m.Render().Content
	if !strings.Contains(view, "Latest entry") || strings.Count(view, "╰") != 1 {
		t.Fatalf("log entry or panel border clipped:\n%s", text.Strip(view))
	}
	layout := m.mainMouseLayout(10, 40, 30)
	if layout.log.h != m.logOuterHeight() {
		t.Fatal("log mouse bounds differ from rendered height")
	}
}

func TestTypicalTerminalKeepsAvailableVersionsVisible(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width = 120
	_, mid, _ := m.panelWidths()
	if !m.packageColumns(mid).showAvail {
		t.Fatal("available versions hidden at 120 columns")
	}
}

func TestDependencyConstraintsSurviveLongNamesAndResize(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	deps := []ecosystem.DeclaredDependency{{Name: "Microsoft.Extensions.DependencyInjection.Abstractions", Spec: ">= 8.0.0", Kind: "net8.0"}}
	m.ctx.Width, m.ctx.Height = 80, 20
	m.relayout()
	m.depTree = newDepTreeOverlay(m, "A", true)
	m.HandleEvent(ecoTreeReadyMsg{requestID: m.depTree.requestID, render: func(width int) string { return m.renderEcoDeps(deps, width) }})
	narrow := m.depTree.vp.GetContent()
	if !strings.Contains(narrow, ">= 8.0.0") || style.Width(narrow) > m.depTree.vp.Width() {
		t.Fatalf("constraint hidden: %s", text.Strip(narrow))
	}
	for range 4 {
		m.depTree.HandleKey(ui.KeyPress(ui.Key{Code: '['}))
	}
	if m.depTree.vp.Width() != m.depTree.Width()-6 || !strings.Contains(m.depTree.vp.GetContent(), ">= 8.0.0") {
		t.Fatal("overlay width shortcut leaves stale dependency columns")
	}

	m.HandleEvent(ui.ResizeEvent{Width: 160, Height: 40})
	m.HandleEvent(resizeDebounceMsg{id: m.resizeDebounceID})
	if !strings.Contains(m.depTree.vp.GetContent(), "Microsoft.Extensions.DependencyInjection.Abstractions") {
		t.Fatal("expanded dependency view retains truncated names")
	}
}

func TestDetailWrapsLongErrorsAndUnicodeWithoutLosingText(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.detail.vp.SetWidth(18)
	message := "Cannot reach https://packages.example.test/very/long/path/index.json"
	row := m.packages.rows[0]
	row.err = errors.New(message)
	rendered := m.renderDetail(row)
	if style.Width(rendered) > 18 || !strings.Contains(strings.Join(strings.Fields(text.Strip(rendered)), ""), "packages.example.test") {
		t.Fatal("detail error loses its host")
	}
	rendered = wordWrap("漢字の長い説明とバージョン情報", 10)
	if style.Width(rendered) > 10 || strings.ReplaceAll(text.Strip(rendered), "\n", "") != "漢字の長い説明とバージョン情報" {
		t.Fatal("Unicode wrapping loses text or exceeds cell width")
	}
}

func TestLogTailSurvivesOpeningAndFocusChanges(t *testing.T) {
	initTheme("auto-dark", false)
	for _, height := range []int{12, 16, 20} {
		t.Run(fmt.Sprint(height), func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			m.ctx.Width, m.ctx.Height = 80, height
			m.packages.rows = m.packages.rows[:1]
			m.relayout()
			for i := range 20 {
				m.ctx.Log = append(m.ctx.Log, logEntry{line: fmt.Sprintf("[INFO] Entry%d", i)})
			}
			m.HandleEvent(ui.KeyPress(ui.Key{Code: 'l'}))
			for range 8 {
				view := m.Render().Content
				// Compact logs occupy the full body; taller layouts retain all panels.
				// Below 120 columns two panels show beside the log.
				borders := 3
				if m.compactLogs() {
					borders = 1
				} else if !strings.Contains(view, "1.0.0") {
					t.Fatal("package version hidden beside logs")
				}
				if !strings.Contains(view, "Entry19") || strings.Count(view, "╰") != borders {
					t.Fatalf("latest log or border hidden at focus %v:\n%s", m.focus, text.Strip(m.Render().Content))
				}
				if m.log.vp.Height() != m.logContentHeight() {
					t.Fatal("viewport height differs from visible log rows")
				}
				m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyTab}))
			}
		})
	}
}

func TestTinyTerminalQuitHintsWork(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 79, 11
	if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); cmd != nil {
		t.Fatal("esc quit a tiny terminal")
	}
	for _, code := range []rune{'q'} {
		m, _, _ := newActionTestApp(t, "")
		m.ctx.Width, m.ctx.Height = 79, 11
		cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: code}))
		if cmd == nil {
			t.Fatal("displayed quit shortcut does nothing")
		}
		if _, ok := cmd().(ui.QuitEvent); !ok {
			t.Fatal("displayed quit shortcut does not quit")
		}
	}
}

func TestTransitiveDependencyVersionsSurviveNarrowLayouts(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 80, 20
	m.relayout()
	m.depTree = newDepTreeOverlay(m, "Company.Application.Integration.Tests", true)
	graph := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Microsoft.Extensions.DependencyInjection.Abstractions", Version: "8.0.5", Direct: true, Requires: []ecosystem.Edge{{Node: 1}}},
		{Name: "Microsoft.Extensions.Configuration.Abstractions", Version: "9.0.1"},
	}}
	gv := newGraphView(projectGraphModel(graph, ecosystem.NuGet), -1, m.graphWidth())
	m.HandleEvent(ecoTreeReadyMsg{requestID: m.depTree.requestID, graph: gv})
	frame := text.Strip(m.depTree.Render())
	for _, version := range []string{"8.0.5", "9.0.1"} {
		if !strings.Contains(frame, version) {
			t.Fatalf("dependency graph hides version %s:\n%s", version, frame)
		}
	}
	for _, line := range strings.Split(frame, "\n") {
		if style.Width(line) > m.ctx.Width {
			t.Fatalf("dependency graph exceeds the screen:\n%s", frame)
		}
	}
	m.HandleEvent(ui.ResizeEvent{Width: 160, Height: 40})
	m.HandleEvent(resizeDebounceMsg{id: m.resizeDebounceID})
	if frame := text.Strip(m.depTree.Render()); !strings.Contains(frame, "Microsoft.Extensions.DependencyInjection.Abstractions") {
		t.Fatalf("expanded dependency graph retains truncated names:\n%s", frame)
	}
}

func TestResizeFramesStayWithinTerminalBeforeAndAfterDebounce(t *testing.T) {
	initTheme("auto-dark", false)
	for _, kind := range []string{"main", "logs", "help", "notes", "dependencies", "sources"} {
		t.Run(kind, func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			m.ctx.Width, m.ctx.Height = 180, 45
			m.relayout()
			m.refreshDetail()
			m.setStatus(strings.Repeat("Long operation status ", 8), false)
			switch kind {
			case "logs":
				m.ctx.ShowLogs = true
				m.ctx.Log = logLines("[INFO] Latest log")
				m.relayout()
				m.updateLogView()
			case "help":
				m.help.active = true
				m.help.refreshView()
			case "notes":
				m.releaseNotes = newReleaseNotesOverlay(m, "Package Release Notes")
				m.releaseNotes.activeTab = tabNuSpec
				m.releaseNotes.nsVersions = []string{"12.0.0"}
				m.releaseNotes.nsNotes = strings.Repeat("Long release notes ", 40)
				m.releaseNotes.updateViewportContent()
			case "dependencies":
				m.depTree = newDepTreeOverlay(m, "Package Dependencies", false)
				m.depTree.vp.SetContent(strings.Repeat("Long dependency ", 10))
			case "sources":
				m.sources.active = true
				m.sources.eco = []ecoRegistry{{Registry: ecosystem.Registry{Name: strings.Repeat("Long source ", 10), URL: "https://example.test/feed"}}}
			}
			m.Render()
			for _, size := range [][2]int{{120, 30}, {100, 20}, {80, 12}, {120, 18}, {80, 20}} {
				m.HandleEvent(ui.ResizeEvent{Width: size[0], Height: size[1]})
				for phase := range 2 {
					view := m.Render().Content
					if style.Width(view) > size[0] || style.Height(view) > size[1] || !strings.Contains(view, "╰") {
						t.Fatalf("%v, phase%d: wrapped frame or missing bottom border:\n%s", size, phase, text.Strip(view))
					}
					if style.Height(m.renderFooter()) != m.footerLines()+1 {
						t.Fatal("status wrapped into an unbudgeted footer row")
					}
					m.HandleEvent(resizeDebounceMsg{id: m.resizeDebounceID})
				}
			}
		})
	}
}

func TestNarrowPanelDoesNotWrapItsBorderOrHeading(t *testing.T) {
	initTheme("auto-dark", false)
	panel := renderToPanel(stylePanel, 10, 8, "Package Detail\n"+strings.Repeat("long content ", 20))
	if style.Width(panel) != 10 || style.Height(panel) != 8 {
		t.Fatalf("panel exceeded its frame: %dx%d", style.Width(panel), style.Height(panel))
	}
}

// The key hints take one row at every width and focus, and keep help and
// quit; the frame keeps the terminal's height.
func TestKeyHintsTakeOneRow(t *testing.T) {
	m, _ := shownApp(t)
	for _, size := range [][2]int{{70, 20}, {100, 30}, {137, 40}, {200, 50}} {
		m.HandleEvent(ui.ResizeEvent{Width: size[0], Height: size[1]})
		for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail, focusLog} {
			m.focus = focus
			m.relayout()
			hints := m.footerHints()
			if len(hints) != 1 || len(hints[0]) == 0 {
				t.Errorf("%v focus %v: %d hint rows", size, focus, len(hints))
				continue
			}
			var keys []string
			for _, pair := range hints[0] {
				keys = append(keys, pair.k)
			}
			if !slices.Contains(keys, "?") || !slices.Contains(keys, "q") {
				t.Errorf("%v focus %v: hints %v lack ? or q", size, focus, keys)
			}
			if m.footerLines() != 2 {
				t.Errorf("%v focus %v: footer has %d rows", size, focus, m.footerLines())
			}
			if lines := strings.Split(m.Render().Content, "\n"); len(lines) != size[1] {
				t.Errorf("%v focus %v: frame has %d rows", size, focus, len(lines))
			}
		}
	}
}

func TestProjectNamesKeepTheirLastPart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		want  string
	}{
		{"Shop.Api", 7, "Sho…Api"},
		{"Shop.Api.Tests", 7, "S…Tests"},
		{"Shop.Api.Tests", 11, "Shop.…Tests"},
		{"Contoso.Worker", 7, "Con…ker"},
		{"requirements", 7, "req…nts"},
		{"Shop.Api", 8, "Shop.Api"},
	} {
		if got := fitProjectName(tc.name, tc.width); got != tc.want || text.StringWidth(got) > tc.width {
			t.Errorf("fitProjectName(%q, %d) = %q, want %q", tc.name, tc.width, got, tc.want)
		}
	}
}
