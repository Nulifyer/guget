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
	width := 52
	if slices.ContainsFunc(pins, func(p pinnedDecl) bool { return p.needed != "" }) {
		width = 64 // names and both versions, side by side
	}
	return confirmUpdate{
		sectionBase: sectionBase{app: m, baseWidth: width, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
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
	if slices.ContainsFunc(s.pins, func(p pinnedDecl) bool { return p.needed != "" }) {
		return s.renderTogether(w, innerW)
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

// renderTogether asks about an update that other packages must move with,
// all in one question: each with where it goes, and which are pins.
func (s *confirmUpdate) renderTogether(w, innerW int) string {
	type line struct {
		name, from, to string
		where          []string // the projects, when not the selected one
		pinned         bool
		selected       bool // moves in the selected project
	}
	var list []line
	var packages, projects []string
	shares := false
	for _, pin := range s.pins {
		l := line{name: pin.needed, from: pin.spec, to: pin.to, pinned: !pin.loose, selected: pin.project == ""}
		if pin.project != "" {
			l.where = []string{pin.project}
		}
		switch {
		case pin.needed == "":
			l.name = s.pkgName
		case pin.needed != s.pkgName:
			if !slices.Contains(packages, pin.needed) {
				packages = append(packages, pin.needed)
			}
		case !slices.Contains(projects, pin.project):
			projects = append(projects, pin.project)
		}
		shares = shares || pin.shares
		at := slices.IndexFunc(list, func(o line) bool {
			return o.name == l.name && o.from == l.from && o.to == l.to && o.pinned == l.pinned
		})
		if at >= 0 {
			// The same move in another project.
			list[at].selected = list[at].selected || l.selected
			for _, where := range l.where {
				if !slices.Contains(list[at].where, where) {
					list[at].where = append(list[at].where, where)
				}
			}
			continue
		}
		list = append(list, l)
	}
	more := plural(len(packages), "more package")
	if len(packages) == 0 {
		more = plural(len(projects), "more project")
	}
	short := s.app.overlayHeight() < len(list)+9
	lines := []string{overlayTitleLine("Update "+more+"?", innerW)}
	// One project for the whole list is said once.
	needs := " needs"
	if shares {
		needs = " also updates"
	}
	if where := list[0].where; !shares && len(where) > 0 && !slices.ContainsFunc(list, func(l line) bool { return l.selected || !slices.Equal(l.where, where) }) {
		if len(where) == 1 {
			needs = " in " + where[0] + " needs"
		} else {
			needs = fmt.Sprintf(" in %d projects needs", len(where))
		}
		for i := range list {
			list[i].where = nil
		}
	}
	head := s.pkgName + " " + s.newVersion + needs
	if strings.Contains(s.newVersion, " ") || style.Width(head) > innerW {
		head = truncateName(s.pkgName, max(1, innerW-style.Width(needs))) + needs
	}
	lines = append(lines, styleSubtle.Render(head))
	if !short {
		lines = append(lines, "")
	}
	shown := len(list)
	if room := s.app.overlayHeight() - 8; shown > room {
		shown = max(1, room-1)
	}
	pinnedTag := "  pinned"
	// The versions stay whole; a long name gives way to them.
	nameW, movesW := 0, 0
	for _, l := range list[:shown] {
		nameW = max(nameW, style.Width(l.name))
		tag := ""
		if l.pinned {
			tag = pinnedTag
		}
		movesW = max(movesW, style.Width(l.from+" → "+l.to+tag))
	}
	width := min(nameW, max(12, innerW-movesW-2))
	for _, l := range list[:shown] {
		from, tail := styleSubtle, ""
		if l.pinned {
			from, tail = styleYellow, pinnedTag
		}
		text := padRight(styleText.Render(truncateName(l.name, width)), width) + "  " +
			from.Render(l.from) + styleSubtle.Render(" → ") + styleText.Render(l.to) + styleYellow.Render(tail)
		switch {
		case len(l.where) > 2:
			text += styleSubtle.Render(fmt.Sprintf("  %d projects", len(l.where)))
		case len(l.where) > 0:
			text += styleSubtle.Render("  " + strings.Join(l.where, ", "))
		}
		lines = append(lines, truncateStyled(text, innerW))
	}
	if shown < len(list) {
		lines = append(lines, styleSubtle.Render(fmt.Sprintf("and %d more", len(list)-shown)))
	}
	if s.note != "" {
		for _, l := range strings.Split(wordWrap(s.note, innerW), "\n") {
			lines = append(lines, styleYellow.Render(l))
		}
	}
	if !short {
		lines = append(lines, "")
	}
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: "Update all", code: 'y'},
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey, buttons...)
	lines = append(lines, markFocusedButton(buttonLine, buttons, s.focus))
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlay.Width(w).Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}
