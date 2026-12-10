package main

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

func (s *helpOverlay) FooterKeys() []kv {
	return []kv{{"↑↓", "scroll"}, {"esc", "close"}}
}

func (s *helpOverlay) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		s.refreshView()
	case "]":
		s.Resize(4)
		s.refreshView()
	case "esc", "?", "q":
		s.closeOverlay()
	default:
		var cmd ui.Effect
		s.vp, cmd = s.vp.Update(msg)
		return cmd
	}
	return nil
}

// updateTargetSummary says in a few words what the update-target policy
// chooses, for the help overlay.
func updateTargetSummary(policy UpdateTarget) string {
	switch policy {
	case UpdateTargetCompatible:
		return "newest version, prereleases included, that every target framework can use"
	case UpdateTargetStable:
		return "newest stable version, whatever the frameworks"
	default:
		return "newest stable version that every target framework can use"
	}
}

func (s *helpOverlay) refreshView() {
	w := s.Width()
	innerW := w - 6
	// Any project outside NuGet, even in a workspace with no .NET.
	others := slices.ContainsFunc(s.app.eco.projects, func(p *ecoProject) bool { return p.project.Ecosystem != ecosystem.NuGet })
	sections := mainKeyHelpSections(others, s.app.updateTarget)
	if others {
		sections = append(sections, tagHelp())
	}
	// ⇑ is one status, a newer stable version (a) beyond the update
	// target (u); what puts it beyond differs by ecosystem.
	latest := "a newer stable version (a) is beyond the update target (u): one a target framework cannot use, or one past a pinned range"
	if others {
		latest = "a newer stable version (a) is beyond the update target (u): one the project's platform cannot use (a target framework, engines.node, rust-version, requires-python), one past a pinned range, or for Go a newer major"
	}
	packageList := [][2]string{
		{"↑", "update available; u applies it"},
		{glyph("⇑"), latest},
		{"✓", "up to date under the update target"},
		{"▲  ~", "an installed version is vulnerable / deprecated"},
		{"!", "an installed version does not support a target framework of its project"},
		{"?", "nothing says whether it is current: no source lists the version in use"},
		{".  ✗", "metadata is loading / lookup failed, or no version is on every project's sources"},
		{"1.2.0 (2.0.0)", "Available: the update target (u), then the latest stable version (a) when it differs"},
		{"[deps]  pin", "update needs a dependency changed first, or another package caps it / pinned by its range (1.2.*, [1.0,2.0), ~1.2.3): u stays inside it, and going past it asks first"},
	}
	if len(s.app.eco.projects) > 0 {
		packageList = append(packageList, [2]string{lockBehindTag, "the lockfile is behind the requested version, which the row describes; r restores, which updates the lockfile"})
	}
	sections = append(sections, keyHelpSection{
		title: "Mouse", rows: [][2]string{
			{"left click", "select rows, tabs, links, and buttons"},
			{"wheel", "navigate or scroll under the pointer"},
			{"Shift + mouse", "native terminal selection, where the terminal supports it"},
		},
	})
	sections = append(sections, []keyHelpSection{
		{
			title: "Version picker  (v)",
			rows: [][2]string{
				{"↑ / ↓  or  j / k", "move cursor"},
				{"pgup / pgdn", "move a page"},
				{"home / end", "move to the first or last version; g and G too"},
				{"u", "apply version (selected project, or every project in the row from All Projects)"},
				{"U", "apply version (all projects)"},
				{"enter", "apply version"},
				{"esc / q", "close picker"},
			},
		},
		{
			title: "Dependency tree  (t / T)",
			rows: [][2]string{
				{"↑ / ↓  or  j / k", "scroll content"},
				{"esc", "close panel"},
			},
		},
		{
			title: "Release notes  (n)",
			rows: [][2]string{
				{"tab", "switch focus between releases and notes"},
				{"↑ / ↓  or  j / k", "navigate releases (left) or scroll notes (right)"},
				{"esc", "close panel"},
			},
		},
		{
			title: "Package list",
			rows:  packageList,
		},
		{
			title: "Settings",
			rows: [][2]string{
				{"update-target", string(updateTargetOrDefault(string(s.app.updateTarget))) + ": u, U, and Available choose the " + updateTargetSummary(s.app.updateTarget)},
				{"guget config", "show, set, or unset saved settings: theme, sort, mouse, update-target, and more"},
				{"GUGET_<KEY>", "environment variable that overrides the saved setting"},
			},
		},
	}...)

	keyStyle := styleAccentBold
	titleStyle := styleAccentBold
	descStyle := styleSubtle
	dimStyle := styleBorder

	// Compute key column width across all sections.
	maxKeyW := 0
	for _, sec := range sections {
		for _, row := range sec.rows {
			if w := style.Width(row[0]); w > maxKeyW {
				maxKeyW = w
			}
		}
	}
	maxKeyW += 2

	var lines []string

	for _, sec := range sections {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, titleStyle.Render(sec.title))
		lines = append(lines, dimStyle.Render(strings.Repeat("─", innerW)))
		for _, row := range sec.rows {
			k := keyStyle.Render(padRight(row[0], maxKeyW))
			description := strings.Split(wordWrap(row[1], max(1, innerW-maxKeyW-2)), "\n")
			lines = append(lines, k+"  "+descStyle.Render(description[0]))
			for _, continuation := range description[1:] {
				lines = append(lines, strings.Repeat(" ", maxKeyW+2)+descStyle.Render(continuation))
			}
		}
	}

	if s.app.overlayHeight() < 12 && len(lines) > 0 {
		lines = lines[1:]
	}
	content := strings.Join(lines, "\n")
	// Available height for scrollable content inside the overlay box after the
	// fixed title and divider rows.
	maxH := s.app.overlayHeight() - s.boxStyle().GetVerticalFrameSize() - 2
	if maxH < 1 {
		maxH = 1
	}

	s.vp.SetWidth(innerW)
	s.vp.SetHeight(maxH)
	s.vp.SetContent(content)
}

func (s *helpOverlay) boxStyle() style.Style {
	if s.app.overlayHeight() < 12 {
		return styleOverlay.Padding(0, 2)
	}
	return styleOverlay
}

func (s *helpOverlay) Render() string {
	w := s.Width()
	innerW := w - 6
	s.vp.SetWidth(innerW)
	s.vp.SetHeight(max(1, s.app.overlayHeight()-6))

	content := strings.Join([]string{
		overlayTitleLine("Keybindings", innerW),
		styleBorder.Render(strings.Repeat("─", innerW)),
		s.vp.View(),
	}, "\n")

	box := s.boxStyle().
		Width(w).
		Render(content)
	close := overlayCloseRegion(w, s.HandleKey)
	if s.app.overlayHeight() < 12 {
		close.rect.y = 1
	}
	regions := []mouseRegion{
		close,
		{
			rect:  mouseRect{x: 1, y: 1, w: w - 2, h: style.Height(box) - 2},
			wheel: verticalWheelHandler(s.HandleKey),
		},
	}

	return s.centerOverlayInteractive(box, regions)
}
