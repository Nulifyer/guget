package main

import (
	"fmt"
	"strings"

	style "github.com/nulifyer/guget/internal/ui/style"

	ui "github.com/nulifyer/guget/internal/ui"
)

func newConfirmRemove(m *App, pkgName string) confirmRemove {
	return confirmRemove{
		sectionBase: sectionBase{app: m, baseWidth: 48, minWidth: 36, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		pkgName:     pkgName,
	}
}

func newConfirmUpdate(m *App, pkgName, newVersion string, pins []pinnedDecl, update func() ui.Effect) confirmUpdate {
	return confirmUpdate{
		sectionBase: sectionBase{app: m, baseWidth: 52, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		pkgName:     pkgName,
		newVersion:  newVersion,
		pins:        pins,
		update:      update,
	}
}

func (s *confirmRemove) FooterKeys() []kv {
	return []kv{{"enter/y", "confirm"}, {"esc", "cancel"}}
}

func (s *confirmRemove) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		return nil
	case "]":
		s.Resize(4)
		return nil
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter", "y":
		s.closeOverlay()
		refs := s.ecoRefs
		s.ecoRefs = nil
		return s.app.removeEcoPackage(s.pkgName, refs)
	}
	return nil
}

func (s *confirmUpdate) FooterKeys() []kv {
	return []kv{{"enter/y", "confirm"}, {"esc", "cancel"}}
}

func (s *confirmUpdate) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		return nil
	case "]":
		s.Resize(4)
		return nil
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter", "y":
		s.closeOverlay()
		update := s.update
		s.update = nil
		if update == nil || !s.app.canMutate() {
			return nil
		}
		return update()
	}
	return nil
}

func (s *confirmRemove) Render() string {
	w := s.Width()
	innerW := w - 6
	lines := []string{
		overlayTitleLine("Remove package?", innerW),
		styleSubtle.Render(truncate(s.pkgName, innerW)),
		"",
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey,
		overlayButton{label: "Cancel", code: ui.KeyEscape},
		overlayButton{label: "Remove", code: ui.KeyEnter},
	)
	lines = append(lines, buttonLine)
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlayDanger.
		Width(w).
		Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}

func (s *confirmUpdate) Render() string {
	w := s.Width()
	innerW := w - 6
	title, question := "Version is pinned", "Update to "+s.newVersion+" anyway?"
	if len(s.pins) > 1 {
		title, question = "Versions are pinned", fmt.Sprintf("Move these %d pins to %s?", len(s.pins), s.newVersion)
	}
	lines := []string{overlayTitleLine(title, innerW)}
	// Each pin as its project writes it: [2.0.123], ==3.1.2, =1.2.3.
	pinLine := func(lead string, pin pinnedDecl) string {
		spec := truncate(pin.spec, max(1, innerW/2-2))
		where := ""
		if pin.project != "" {
			where = " in " + pin.project
		}
		room := max(1, innerW-style.Width(spec)-2)
		return truncateStyled(styleSubtle.Render(truncate(lead, room))+"  "+styleYellow.Render(spec)+styleSubtle.Render(where), innerW)
	}
	short := s.app.overlayHeight() < 10
	if len(s.pins) == 1 {
		lines = append(lines, pinLine(s.pkgName, s.pins[0]))
	} else {
		lines = append(lines, styleSubtle.Render(truncate(s.pkgName, innerW)))
		shown := len(s.pins)
		if room := s.app.overlayHeight() - 9; shown > room {
			shown = max(1, room-1)
		}
		for _, pin := range s.pins[:shown] {
			lines = append(lines, pinLine(" ", pin))
		}
		if shown < len(s.pins) {
			lines = append(lines, styleSubtle.Render(fmt.Sprintf("  and %d more", len(s.pins)-shown)))
		}
	}
	if short {
		lines = append(lines, styleSubtle.Render(truncate(question, innerW)))
	} else {
		lines = append(lines, "", styleSubtle.Render(truncate(question, innerW)), "")
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey,
		overlayButton{label: "Cancel", code: ui.KeyEscape},
		overlayButton{label: "Update", code: ui.KeyEnter},
	)
	lines = append(lines, buttonLine)
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlay.
		Width(w).
		Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}
