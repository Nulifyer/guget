package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
	viewport "github.com/nulifyer/guget/internal/ui/viewport"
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
// chooses, for the help overlay. others is set in a workspace with
// projects outside NuGet, where frameworks are one platform limit of
// several.
func updateTargetSummary(policy UpdateTarget, others bool) string {
	if others {
		switch policy {
		case UpdateTargetCompatible:
			return "newest version, prereleases included, that the project's platform can use"
		case UpdateTargetStable:
			return "newest stable version, whatever the platform"
		default:
			return "newest stable version that the project's platform can use"
		}
	}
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
	beyond := "one a target framework cannot use, or one past a pinned range"
	if others {
		beyond = "one the project's platform cannot use (a target framework, engines.node, rust-version, requires-python, the go line, the Java release), one past a pinned range, or for Go a newer major"
	}
	packageList := []keyHelpRow{
		{key: "↑", text: "update available; u applies it"},
		{key: glyph("⇑"), text: "newer stable version (a) beyond the update target (u)", detail: []string{beyond}},
		{key: "✓", text: "up to date under the update target"},
		{key: "▲  ~", text: "an installed version is vulnerable / deprecated"},
		{key: "!", text: "an installed version is not usable", detail: []string{"it does not support a target framework of its project"}},
		{key: "?", text: "nothing says whether it is current", detail: []string{"no source lists the version in use, or a source did not answer"}},
		{key: ".  ✗", text: "metadata is loading / lookup failed", detail: []string{"✗ also when no version is on every project's sources"}},
		{key: "1.2.0 (2.0.0)", text: "the Available column", detail: []string{"the update target (u), then the latest stable version (a) when it differs"}},
		{key: "[deps]", text: "update needs other packages changed too", detail: []string{"u lists them in one question and updates them all"}},
		{key: "pin", text: "pinned by its range (1.2.*, [1.0,2.0), ~1.2.3)", detail: []string{"u stays inside it, and going past it asks first"}},
	}
	if len(s.app.eco.projects) > 0 {
		packageList = append(packageList, keyHelpRow{key: lockBehindTag, text: "the lockfile is behind the requested version", detail: []string{
			"the row describes the requested version",
			"r restores, which updates the lockfile",
		}})
	}
	sections = append(sections, keyHelpSection{
		title: "Mouse", rows: []keyHelpRow{
			{key: "left click", text: "select rows, tabs, links, and buttons"},
			{key: "wheel", text: "navigate or scroll under the pointer"},
			{key: "Shift + mouse", text: "native terminal selection", detail: []string{"where the terminal supports it"}},
		},
	})
	sections = append(sections, []keyHelpSection{
		{
			title: "Version picker  (v)",
			rows: []keyHelpRow{
				{key: "↑ / ↓ / j / k", text: "move the cursor"},
				{key: "pgup / pgdn", text: "move a page"},
				{key: "home / end", text: "move to the first or last version", detail: []string{"g and G too"}},
				{key: "u / enter", text: "write the selected version", detail: []string{rowScope}},
				{key: "U", text: "write it in every project that declares the package"},
				{key: "esc / q", text: "close the picker"},
			},
		},
		{
			title: "Declared dependencies  (t)",
			rows: []keyHelpRow{
				{key: "↑ / ↓ / j / k", text: "scroll"},
				{key: "esc / q", text: "close"},
			},
		},
		{
			title: "Package graph  (T)",
			rows: []keyHelpRow{
				{key: "↑↓←→ / hjkl", text: "move to the next package"},
				{key: "shift+↑↓←→ / HJKL", text: "pan", detail: []string{"or drag with the mouse, and the wheel"}},
				{key: "pgup / pgdn", text: "pan a screen", detail: []string{"home and end pan to the sides"}},
				{key: "c", text: "center on the package"},
				{key: "/", text: "find a package"},
				{key: "n / N", text: "next or previous vulnerable package"},
				{key: "esc / q", text: "close the graph"},
			},
		},
		{
			title: "Release notes  (n)",
			rows: []keyHelpRow{
				{key: "tab", text: "switch focus between releases and notes"},
				{key: "↑ / ↓ / j / k", text: "navigate releases (left) or scroll notes (right)"},
				{key: "esc", text: "close the notes"},
			},
		},
		{
			title: "Package list",
			rows:  packageList,
		},
		{
			title: "Settings",
			rows: []keyHelpRow{
				{key: "update-target", text: string(updateTargetOrDefault(string(s.app.updateTarget))) + ": what u, U, and Available choose", detail: []string{"the " + updateTargetSummary(s.app.updateTarget, others)}},
				{key: "guget config", text: "show, set, or unset saved settings", detail: []string{"theme, sort, mouse, update-target, and more"}},
				{key: "GUGET_<KEY>", text: "environment variable that overrides the saved setting"},
			},
		},
	}...)

	content := strings.Join(helpLines(sections, innerW), "\n")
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

// helpLines lays the sections out for scanning. A heading starts at the
// left edge after a blank line. Its entries sit two columns in: the key,
// then the one-line answer in the text color, then the notes, dimmer and
// two columns further in, each on its own line with its wrapped lines
// hanging two columns more. Position alone tells the three apart, so the
// layout reads the same without color.
func helpLines(sections []keyHelpSection, width int) []string {
	const indent, gap, noteIndent = 2, 2, 2
	keyW := 0
	for _, sec := range sections {
		for _, row := range sec.rows {
			keyW = max(keyW, style.Width(row.key))
		}
	}
	textAt := indent + keyW + gap
	var lines []string
	// wrapped adds s at column at; the lines it wraps onto hang a
	// further hang columns in.
	wrapped := func(s string, at, hang int, st style.Style) {
		wrap := text.Wrap(s, max(1, width-at))
		lines = append(lines, strings.Repeat(" ", at)+st.Render(wrap[0]))
		if len(wrap) == 1 {
			return
		}
		for _, line := range text.Wrap(strings.Join(wrap[1:], " "), max(1, width-at-hang)) {
			lines = append(lines, strings.Repeat(" ", at+hang)+st.Render(line))
		}
	}
	for _, sec := range sections {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, styleTextBold.Render(sec.title))
		for _, row := range sec.rows {
			first := len(lines)
			wrapped(row.text, textAt, 0, styleText)
			lines[first] = strings.Repeat(" ", indent) + styleAccentBold.Render(padRight(row.key, keyW)) + lines[first][indent+keyW:]
			for _, note := range row.detail {
				wrapped(note, textAt+noteIndent, noteIndent, styleSubtle)
			}
		}
	}
	return lines
}

// helpPositionLine says which lines of the help show and the key for the
// rest, right-aligned under the help.
func helpPositionLine(vp viewport.Model, width int) string {
	total := vp.TotalLineCount()
	first := vp.YOffset() + 1
	last := min(vp.YOffset()+vp.Height(), total)
	hint := "pgdn for more"
	if vp.AtBottom() {
		hint = "home for the top"
	}
	line := truncate(fmt.Sprintf("lines %d–%d of %d, %s", first, last, total, hint), width)
	return strings.Repeat(" ", max(0, width-style.Width(line))) + styleSubtle.Render(line)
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
	h := max(1, s.app.overlayHeight()-6)
	// Help longer than the box gives its last row to where the view is,
	// so the keys below the first screen are not missed.
	position := s.vp.TotalLineCount() > h && h >= 3
	if position {
		h--
	}
	s.vp.SetHeight(h)

	parts := []string{
		overlayTitleLine("Keybindings", innerW),
		styleBorder.Render(strings.Repeat("─", innerW)),
		s.vp.View(),
	}
	if position {
		parts = append(parts, helpPositionLine(s.vp, innerW))
	}
	content := strings.Join(parts, "\n")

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
