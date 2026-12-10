package main

import (
	"fmt"
	"path/filepath"
	"slices"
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
	return []kv{{"←→", "choose"}, {"enter", "press"}, {"y", "remove"}, {"esc", "cancel"}}
}

func (s *confirmRemove) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		return nil
	case "]":
		s.Resize(4)
		return nil
	case "left", "right", "tab", "shift+tab", "h", "l":
		s.focus = 1 - s.focus
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter":
		if s.focus == 0 {
			s.closeOverlay()
			return nil
		}
		return s.confirm()
	case "y":
		return s.confirm()
	}
	return nil
}

func (s *confirmRemove) confirm() ui.Effect {
	s.closeOverlay()
	refs := s.ecoRefs
	s.ecoRefs = nil
	return s.app.removeEcoPackage(s.pkgName, refs)
}

func (s *confirmUpdate) FooterKeys() []kv {
	verb := "update"
	if s.button != "" {
		verb = strings.ToLower(s.button)
	}
	return []kv{{"←→", "choose"}, {"enter", "press"}, {"y", verb}, {"esc", "cancel"}}
}

func (s *confirmUpdate) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		return nil
	case "]":
		s.Resize(4)
		return nil
	case "left", "right", "tab", "shift+tab", "h", "l":
		s.focus = 1 - s.focus
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter":
		if s.focus == 0 {
			s.closeOverlay()
			return nil
		}
		return s.confirm()
	case "y":
		return s.confirm()
	}
	return nil
}

func (s *confirmUpdate) confirm() ui.Effect {
	s.closeOverlay()
	update := s.update
	s.update = nil
	if update == nil || (!s.queues && !s.app.canMutate()) {
		return nil
	}
	return update()
}

func (s *confirmRemove) Render() string {
	w := s.Width()
	innerW := w - 6
	lines := []string{
		overlayTitleLine("Remove package?", innerW),
		styleSubtle.Render(truncate(s.pkgName, innerW)),
	}
	if from := s.fromText(innerW); from != "" {
		lines = append(lines, styleSubtle.Render(from))
	}
	lines = append(lines, "")
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: "Remove", code: 'y'},
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey, buttons...)
	lines = append(lines, markFocusedButton(buttonLine, buttons, s.focus))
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
	if s.question != "" {
		return s.renderQuestion(w, innerW)
	}
	to := s.pinsTo()
	title, question := "Version is pinned", "Update to "+to+" anyway?"
	if len(s.pins) > 1 {
		title, question = "Versions are pinned", fmt.Sprintf("Move these %d pins to %s?", len(s.pins), to)
		if to == "" {
			question = fmt.Sprintf("Move these %d pins?", len(s.pins))
		}
	}
	lines := []string{overlayTitleLine(title, innerW)}
	// Each pin as its project writes it: [2.0.123], ==3.1.2, =1.2.3.
	pinLine := func(lead string, pin pinnedDecl) string {
		spec := pin.spec
		if to == "" && pin.to != "" {
			// The pins move to versions of their own: each says where.
			spec += " → " + pin.to
		}
		spec = truncate(spec, max(1, innerW/2-2))
		where := ""
		if pin.project != "" {
			where = " in " + pin.project
		}
		room := max(1, innerW-style.Width(spec)-2)
		return truncateStyled(styleSubtle.Render(truncate(lead, room))+"  "+styleYellow.Render(spec)+styleSubtle.Render(where), innerW)
	}
	short := s.app.overlayHeight() < 10
	if len(s.pins) == 1 {
		pin := s.pins[0]
		whole := s.pkgName + "  " + pin.spec
		if pin.project != "" {
			whole += " in " + pin.project
		}
		if style.Width(whole) <= innerW || pin.project == "" {
			lines = append(lines, pinLine(s.pkgName, pin))
		} else {
			// The project goes on its own line rather than being cut:
			// "Swashbuckle.AspNetCore  [6.5.0]" then "in Bookshelf.Api.csproj".
			alone := pin
			alone.project = ""
			lines = append(lines, pinLine(s.pkgName, alone), styleSubtle.Render(truncate("in "+pin.project, innerW)))
		}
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
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: "Update", code: 'y'},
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

// pinsTo is the version the question names: the one every pin moves to,
// as the pins write it ("[8.0.9]"), else the update's own words when
// no pin says, or "" when the pins move to versions of their own.
func (s *confirmUpdate) pinsTo() string {
	to := ""
	for _, pin := range s.pins {
		switch {
		case pin.to == "":
			return s.newVersion
		case to == "":
			to = pin.to
		case to != pin.to:
			return ""
		}
	}
	if to == "" {
		return s.newVersion
	}
	return to
}

// fromText names the projects that lose the package, within width: "from
// Shop.Api.csproj, Shop.Api.Tests.csproj", or "from 5 projects" when the
// names do not fit. Empty for the selected project's own declaration,
// which needs no name.
func (s *confirmRemove) fromText(width int) string {
	var names []string
	for _, ref := range s.ecoRefs {
		name := filepath.Base(ref.project.project.Manifest)
		if ref.project.project.Manifest == "" {
			name = ecoProjectName(ref.project)
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 || (len(names) == 1 && s.app.selectedEco() != nil) {
		return ""
	}
	if text := "from " + strings.Join(names, ", "); style.Width(text) <= width {
		return text
	}
	if len(names) == 1 {
		return truncate("from "+names[0], width)
	}
	return truncate(fmt.Sprintf("from %d projects", len(names)), width)
}

// renderQuestion draws a question set by the caller (confirmUpdate.question)
// with Cancel focused first.
func (s *confirmUpdate) renderQuestion(w, innerW int) string {
	lines := []string{overlayTitleLine(s.title, innerW)}
	for _, line := range strings.Split(wordWrap(s.question, innerW), "\n") {
		lines = append(lines, styleSubtle.Render(line))
	}
	lines = append(lines, "")
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: s.button, code: 'y'},
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey, buttons...)
	lines = append(lines, markFocusedButton(buttonLine, buttons, s.focus))
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlay.Width(w).Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}
