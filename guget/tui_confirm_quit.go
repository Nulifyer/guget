package main

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// confirmQuit asks before q quits while lockfile moves wait for a restore
// (tui_lockfile_pending.go): nothing else keeps them, and the manifests do
// not hold them, so quitting drops them. Cancel has the focus, so enter
// alone keeps guget open; y, or moving to Quit and enter, quits. Ctrl+C
// quits at once, as it does everywhere.
type confirmQuit struct {
	sectionBase
	// focus is the focused button: 0 Cancel, 1 Quit.
	focus int
}

// pressQuit is q: it quits, or asks first while moves wait for r.
func (m *App) pressQuit() ui.Effect {
	if len(m.eco.moves) == 0 {
		return ui.Quit
	}
	m.confirmQuit = confirmQuit{sectionBase: sectionBase{app: m, baseWidth: 60, minWidth: 44, maxMargin: 4, active: true, requestID: m.nextRequestID()}}
	m.ctx.StatusLine = ""
	return nil
}

func (s *confirmQuit) Draw(ui.Rect) string { return s.Render() }

func (s *confirmQuit) FooterKeys() []kv {
	return []kv{{"←→", "choose"}, {"enter", "press"}, {"y", "quit"}, {"esc", "cancel"}}
}

func (s *confirmQuit) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
	case "]":
		s.Resize(4)
	case "left", "right", "tab", "shift+tab", "h", "l":
		s.focus = 1 - s.focus
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter":
		if s.focus == 0 {
			s.closeOverlay()
			return nil
		}
		return s.quit()
	case "y":
		return s.quit()
	}
	return nil
}

// quit logs the moves it drops, for --log-file, and quits.
func (s *confirmQuit) quit() ui.Effect {
	s.closeOverlay()
	logging.Info("Quit with %s not made: %s", plural(len(s.app.eco.moves), "lockfile move"), s.app.pendingMovesText())
	return ui.Quit
}

func (s *confirmQuit) Render() string {
	m := s.app
	w := s.Width()
	innerW := w - 6
	n := len(m.eco.moves)
	title := "Quit with " + plural(n, "lockfile move") + " not made?"
	lines := []string{overlayTitleLine(title, innerW)}
	for i, move := range m.eco.moves {
		if i == 3 && n > 4 {
			lines = append(lines, styleSubtle.Render(truncate(fmt.Sprintf("and %d more", n-3), innerW)))
			break
		}
		lines = append(lines, styleText.Render(truncate(move.name+" "+move.version+"  "+m.relativePath(move.lockfile), innerW)))
	}
	for _, text := range wrapLines("Nothing ran yet: r or R makes them as part of the restore. Quitting drops them; the manifests stay as written.", innerW) {
		lines = append(lines, styleYellow.Render(text))
	}
	lines = append(lines, "")
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: "Quit", code: 'y'},
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey, buttons...)
	lines = append(lines, markFocusedButton(buttonLine, buttons, s.focus))
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlay.
		Width(w).
		Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}

// wrapLines is wordWrap's lines.
func wrapLines(text string, width int) []string {
	return strings.Split(wordWrap(text, width), "\n")
}
