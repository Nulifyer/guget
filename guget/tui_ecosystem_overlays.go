package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// ecoVersionPicker lists the versions a registry publishes for a package of
// an ecosystem other than NuGet, newest first, for v and for adding.
type ecoVersionPicker struct {
	sectionBase // baseWidth=50, minWidth=40, maxMargin=4
	info        ecosystem.PackageInfo
	versioning  ecosystem.Versioning
	cursor      int
	// row is the package v changes; addMode adds instead, to targets.
	row     packageRow
	addMode bool
	source  *ecoProject
	targets []*ecoProject
	// marking is set while the versions' advisories are looked up, which
	// askMarks starts for an add.
	marking  bool
	askMarks func() ui.Effect
	// back opens the step before this one of an add (esc).
	back func() ui.Effect
}

func newEcoVersionPicker(m *App, info ecosystem.PackageInfo, source *ecoProject) ecoVersionPicker {
	s := ecoVersionPicker{
		sectionBase: sectionBase{app: m, baseWidth: 50, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		info:        info,
		versioning:  source.adapter.Versioning(),
		source:      source,
	}
	s.cursor = s.defaultCursor()
	return s
}

// defaultCursor is the version u would write for the row, or its latest
// stable version when u has none, or for an add the version add writes. With
// none of them it is the newest stable version.
func (s *ecoVersionPicker) defaultCursor() int {
	want := []string{s.info.AddVersion}
	if e := s.row.eco; e != nil {
		// The offered candidate comes before the current version: an
		// installed version the project cannot use is not the default.
		want = []string{e.Update, e.Stable, e.Offer.Candidate, e.Current}
	}
	for _, version := range want {
		if version == "" {
			continue
		}
		for i, v := range s.info.Versions {
			if c, ok := s.versioning.Compare(v.Version, version); ok && c == 0 {
				return i
			}
		}
	}
	for _, usable := range []bool{true, false} {
		for i, v := range s.info.Versions {
			if s.info.Recommended != "" && ecosystem.Newer(s.versioning, v.Version, s.info.Recommended) {
				continue // a new install stops at the registry's latest
			}
			if !v.Prerelease && !v.Unlisted && v.Deprecated == "" && (!usable || !v.Compat.Disqualifies()) {
				return i
			}
		}
	}
	// No version to prefer: the newest one listed, or none.
	return slices.IndexFunc(s.info.Versions, func(v ecosystem.PublishedVersion) bool { return !v.Unlisted })
}

func (s *ecoVersionPicker) closeOverlay() {
	s.sectionBase.closeOverlay()
	s.targets, s.source, s.row = nil, nil, packageRow{}
}

// mark shows what MarkVersions found: the same versions in the same order.
func (s *ecoVersionPicker) mark(info ecosystem.PackageInfo) {
	s.info.Versions, s.info.AdvisoryErr, s.marking = info.Versions, info.AdvisoryErr, false
}

// unusableWords is why the project cannot use v, in a few words: "needs Go
// 1.25" of "v2.0.0 needs Go 1.25, but this project says go 1.21."
func unusableWords(v ecosystem.PublishedVersion) string {
	words, _, _ := strings.Cut(strings.TrimSuffix(v.Reason, "."), ", but ")
	return strings.TrimPrefix(words, v.Version+" ")
}

func (s *ecoVersionPicker) FooterKeys() []kv {
	if s.addMode {
		return []kv{{"↑↓", "nav"}, {"enter", "add"}, {"esc", "back"}}
	}
	return []kv{{"↑↓", "nav"}, {"enter", "select"}, {"u/U", "update/all"}, {"esc", "close"}}
}

// versionPickerPage is how far pgup and pgdn move in the version list.
const versionPickerPage = 10

func (s *ecoVersionPicker) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
	case "]":
		s.Resize(4)
	case "esc":
		return goBack(s.closeOverlay, s.back)
	case "q":
		s.closeOverlay()
	case "up", "k":
		if s.cursor > 0 {
			s.cursor--
		}
	case "down", "j":
		if s.cursor < len(s.info.Versions)-1 {
			s.cursor++
		}
	case "pgup":
		s.cursor = max(0, s.cursor-versionPickerPage)
	case "pgdown":
		s.cursor = max(0, min(len(s.info.Versions)-1, s.cursor+versionPickerPage))
	case "home", "g":
		s.cursor = 0
	case "end", "G":
		s.cursor = max(0, len(s.info.Versions)-1)
	case "enter", "u":
		return s.choose(scopeSelected)
	case "U":
		return s.choose(scopeAll)
	}
	return nil
}

// goBack closes an overlay and opens the step of an add before it, if any.
func goBack(closeOverlay func(), back func() ui.Effect) ui.Effect {
	closeOverlay()
	if back == nil {
		return nil
	}
	return back()
}

// stepCloseRegion is overlayCloseRegion for a step of an add: [×] ends the
// add, as q does, where esc goes back a step.
func stepCloseRegion(outerW int, handle func(ui.KeyEvent) ui.Effect) mouseRegion {
	region := overlayCloseRegion(outerW, handle)
	region.click = keyMouseHandler(handle, 'q')
	return region
}

func (s *ecoVersionPicker) choose(scope actionScope) ui.Effect {
	m := s.app
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	if s.cursor < 0 || s.cursor >= len(s.info.Versions) {
		return nil
	}
	version := s.info.Versions[s.cursor].Version
	was := *s
	s.closeOverlay()
	if !was.addMode {
		return m.applyEcoVersion(was.row, version, scope)
	}
	return m.chooseEcoKind(was.info.Name, version, was.targets, func() ui.Effect {
		m.ecoPicker = was
		if was.marking {
			return was.askMarks() // their answer may have come meanwhile
		}
		return nil
	})
}

// rows are the lines of the list: an index into info.Versions, or ^i for
// info.Unserved[i], which stands where it sorts but which the cursor passes
// over, since it cannot be installed.
func (s *ecoVersionPicker) rows() []int {
	var rows []int
	next := 0
	for i, v := range s.info.Versions {
		for next < len(s.info.Unserved) && ecosystem.Newer(s.versioning, s.info.Unserved[next].Version, v.Version) {
			rows = append(rows, ^next)
			next++
		}
		rows = append(rows, i)
	}
	for ; next < len(s.info.Unserved); next++ {
		rows = append(rows, ^next)
	}
	return rows
}

// legend explains the marks of the list in lines of width. Registries that say
// which versions the project can use (NuGet's target frameworks) or list
// advisories per version get the marks for them.
func (s *ecoVersionPicker) legend(width int) []string {
	parts := []string{styleGreen.Render("■") + " stable", styleYellow.Render("■") + " pre"}
	compat := slices.ContainsFunc(s.info.Versions, func(v ecosystem.PublishedVersion) bool { return v.Compat != ecosystem.CompatUnknown })
	if compat {
		parts = []string{styleGreen.Render("■") + " compat", styleYellow.Render("■") + " pre", styleRed.Render("■") + " incompat"}
	}
	checked := s.info.AdvisoryErr == "" && !s.marking
	if compat && checked || slices.ContainsFunc(s.info.Versions, func(v ecosystem.PublishedVersion) bool { return len(v.Advisories) > 0 }) {
		parts = append(parts, styleRed.Render("▲")+" vuln")
	}
	if words := s.tildeWords(); len(words) > 0 {
		parts = append(parts, styleYellow.Render("~")+" "+strings.Join(words, "/"))
	}
	lines := parts[:1]
	for _, part := range parts[1:] {
		if last := &lines[len(lines)-1]; style.Width(*last)+2+style.Width(part) <= width {
			*last += "  " + part
		} else {
			lines = append(lines, part)
		}
	}
	for i := range lines {
		lines[i] = styleMuted.Render(lines[i])
	}
	return lines
}

// tildeWords are what ~ marks in the list, in the words of its ecosystem.
func (s *ecoVersionPicker) tildeWords() []string {
	id := s.source.project.Ecosystem
	deprecated := cmp.Or(withdrawn(id, ecosystem.PublishedVersion{Deprecated: "x"}), "depr")
	// go get passes over +incompatible versions of a module with others.
	unlisted := cmp.Or(withdrawn(id, ecosystem.PublishedVersion{Unlisted: true}), "+incompat")
	var words []string
	if slices.ContainsFunc(s.info.Versions, func(v ecosystem.PublishedVersion) bool { return v.Deprecated != "" }) {
		words = append(words, deprecated)
	}
	if slices.ContainsFunc(s.info.Versions, func(v ecosystem.PublishedVersion) bool { return v.Unlisted && v.Deprecated == "" }) {
		words = append(words, unlisted)
	}
	return words
}

// maxAddLeft is how many of the projects an add's version is not for the
// picker names.
const maxAddLeft = 2

func (s *ecoVersionPicker) Render() string {
	w := s.Width()
	innerW := w - 6
	regions := []mouseRegion{stepCloseRegion(w, s.HandleKey)}
	versions := s.info.Versions
	name := s.info.Name
	if name == "" && s.row.eco != nil {
		name = s.row.name
	}
	if s.addMode && s.app.eco.addFrom != "" {
		name += " · from " + s.app.eco.addFrom
	}
	if s.marking {
		name += " · checking vulnerabilities…"
	}
	lines := []string{
		overlayTitleLine("Select version", innerW),
		styleSubtle.Render(truncate(name, innerW)),
	}
	if s.info.Deprecated != "" {
		lines = append(lines, truncateStyled(styleYellow.Render("~ deprecated")+styleMuted.Render("  "+s.info.Deprecated), innerW))
	}
	if s.info.AddLimit != "" {
		limit := s.info.AddLimit
		if s.info.AddVersion == "" {
			limit = "no version fits; " + limit
		}
		lines = append(lines, detailMarked(styleYellow.Render("!"), styleYellow.Render(limit), innerW)...)
	}
	for _, left := range s.info.AddLeft[:min(maxAddLeft, len(s.info.AddLeft))] {
		lines = append(lines, detailMarked(styleYellow.Render("!"), styleYellow.Render(left), innerW)...)
	}
	if more := len(s.info.AddLeft) - maxAddLeft; more > 0 {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("  and %s", plural(more, "other project"))))
	}
	if len(s.info.Unanswered) > 0 {
		lines = append(lines, truncateStyled(styleYellow.Render("? "+unansweredHead(s.info.Unanswered))+styleMuted.Render("  versions may be missing"), innerW))
	}
	if s.info.AdvisoryErr != "" {
		st, why := uncheckedAdvisories(name, s.info.AdvisoryErr)
		lines = append(lines, truncateStyled(st.Render("? vulnerabilities not checked")+styleMuted.Render("  "+why), innerW))
	}
	if s.app.overlayHeight() >= len(lines)+7 {
		lines = append(lines, styleBorder.Render(strings.Repeat("─", innerW)))
	}
	rowStart := len(lines)
	compact := s.app.overlayHeight() < 14
	legend := s.legend(innerW)
	trailingLines := 3 + len(legend)
	if compact {
		trailingLines = 1
	}
	maxVisible := max(1, min(16, s.app.overlayHeight()-rowStart-trailingLines-4))
	rows := s.rows()
	start := max(0, slices.Index(rows, s.cursor)-maxVisible+1)
	end := min(len(rows), start+maxVisible)
	current := ""
	if e := s.row.eco; e != nil {
		current = e.Current
	}
	knowsCompat := slices.ContainsFunc(versions, func(v ecosystem.PublishedVersion) bool { return v.Compat != ecosystem.CompatUnknown })
	withAgo := func(line string, published time.Time) string {
		if ago := timeAgo(published); ago != "" {
			agoRendered := styleSubtle.Render(ago)
			if gap := innerW - style.Width(line) - style.Width(agoRendered); gap > 0 {
				line += strings.Repeat(" ", gap) + agoRendered
			}
		}
		return truncateStyled(line, innerW)
	}
	for at := start; at < end; at++ {
		i := rows[at]
		if i < 0 {
			u := s.info.Unserved[^i]
			lines = append(lines, withAgo(styleMuted.Render("  "+u.Version+"  "+u.Registry+" only"), u.Published))
			continue
		}
		v := versions[i]
		selected := i == s.cursor
		usable := v.Compat != ecosystem.Incompatible
		// Where the registry says which versions fit, green means declared
		// support; a version that declares nothing is not marked as one.
		declared := v.Compat == ecosystem.Compatible || v.Compat == ecosystem.Fallback
		rowStyle, prefix := styleGreen, "  "
		switch {
		case selected:
			rowStyle, prefix = styleAccentBold, glyph("▶")+" "
		case len(v.Advisories) > 0:
			rowStyle = advisoryStyle(v.Advisories)
		case !usable:
			rowStyle = styleRed
		case v.Compat == ecosystem.Dropped:
			rowStyle = styleText
		case v.Deprecated != "" || v.Unlisted:
			rowStyle = styleMuted
		case v.Prerelease:
			rowStyle = styleYellow
		case knowsCompat && !declared:
			rowStyle = styleText
		}
		extras := ""
		if len(v.Advisories) > 0 {
			extras += styleRed.Render(" ▲")
		}
		if v.Deprecated != "" || v.Unlisted {
			extras += styleYellow.Render(" ~")
		}
		if v.Prerelease {
			extras += styleMuted.Render(" pre")
		}
		if current != "" {
			if c, ok := s.versioning.Compare(v.Version, current); ok && c == 0 {
				extras += styleSubtle.Render(" current")
			}
		}
		if selected && knowsCompat {
			switch {
			case !usable:
				mark := styleRed.Render(" ✗")
				if v.WarnOnly {
					mark = styleYellow.Render(" !")
				}
				if extras += mark; v.Reason != "" {
					extras += styleSubtle.Render(" " + unusableWords(v))
				}
			case v.Compat == ecosystem.Dropped:
				extras += styleSubtle.Render(" " + v.Reason)
			case declared:
				extras += styleGreen.Render(" ✓")
			default:
				extras += styleMuted.Render(" ?")
			}
		}
		lines = append(lines, withAgo(rowStyle.Render(prefix+v.Version)+extras, v.Published))
		index := i
		regions = append(regions, mouseRegion{
			rect:  mouseRect{x: overlayContentX, y: overlayContentY + rowStart + at - start, w: innerW, h: 1},
			click: func(ui.MouseEvent) ui.Effect { s.cursor = index; return nil },
		})
	}
	if !compact {
		lines = append(append(append(lines, ""), legend...), "")
	}
	action, cancel := "Apply", "Cancel"
	if s.addMode {
		action = "Add"
	}
	if s.back != nil {
		cancel = "Back"
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey,
		overlayButton{label: cancel, code: ui.KeyEscape},
		overlayButton{label: action, code: ui.KeyEnter},
	)
	lines = append(lines, buttonLine)
	regions = append(regions, buttonRegions...)
	box := styleOverlay.Width(w).Render(strings.Join(lines, "\n"))
	regions = append(regions, mouseRegion{
		rect:  mouseRect{x: 1, y: 1, w: w - 2, h: style.Height(box) - 2},
		wheel: verticalWheelHandler(s.HandleKey),
	})
	return s.centerOverlayInteractive(box, regions)
}

// ecoChooser is a list to choose from while adding a package of another
// ecosystem: the section to add it to, or the projects to add it to.
type ecoChooser struct {
	sectionBase // baseWidth=64, minWidth=40, maxMargin=4
	title       string
	subtitle    string
	items       []ecoChoiceItem
	cursor      int
	// multi lets space and a choose several items, as the NuGet project
	// picker does; otherwise enter chooses the one under the cursor.
	multi  bool
	choose func(chosen []int) ui.Effect
	// back opens the step before this one (esc).
	back func() ui.Effect
	// waits keeps the list open, fetching, until what choose looks up for the
	// next step is there, or problem says why it is not.
	waits, fetching bool
	problem         string
}

type ecoChoiceItem struct {
	label, note string
	disabled    bool
	selected    bool
}

func newEcoChooser(m *App, title, subtitle string, items []ecoChoiceItem, multi bool, choose func([]int) ui.Effect) ecoChooser {
	c := ecoChooser{
		sectionBase: sectionBase{app: m, baseWidth: 64, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		title:       title, subtitle: subtitle, items: items, multi: multi, choose: choose,
	}
	for i, item := range items {
		if !item.disabled {
			c.cursor = i
			break
		}
	}
	return c
}

func (s *ecoChooser) FooterKeys() []kv {
	esc := kv{"esc", "cancel"}
	if s.back != nil {
		esc = kv{"esc", "back"}
	}
	if s.multi {
		return []kv{{"↑↓", "nav"}, {"space", "toggle"}, {"a", "all"}, {"enter", "confirm"}, esc}
	}
	return []kv{{"↑↓", "nav"}, {"enter", "select"}, esc}
}

func (s *ecoChooser) HandleKey(msg ui.KeyEvent) ui.Effect {
	if s.fetching && !slices.Contains([]string{"[", "]", "esc", "q"}, msg.String()) {
		return nil
	}
	switch msg.String() {
	case "[":
		s.Resize(-4)
	case "]":
		s.Resize(4)
	case "esc":
		if s.fetching {
			s.fetching, s.app.eco.awaiting = false, ecoAwait{}
			return nil
		}
		return goBack(s.closeOverlay, s.back)
	case "q":
		s.closeOverlay()
	case "up", "k":
		if s.cursor > 0 {
			s.cursor--
		}
	case "down", "j":
		if s.cursor < len(s.items)-1 {
			s.cursor++
		}
	case "space", " ":
		if s.multi && s.cursor < len(s.items) && !s.items[s.cursor].disabled {
			s.items[s.cursor].selected = !s.items[s.cursor].selected
		}
	case "a":
		if s.multi {
			all := slices.ContainsFunc(s.items, func(it ecoChoiceItem) bool { return !it.disabled && !it.selected })
			for i := range s.items {
				if !s.items[i].disabled {
					s.items[i].selected = all
				}
			}
		}
	case "enter":
		var chosen []int
		if s.multi {
			for i, it := range s.items {
				if it.selected && !it.disabled {
					chosen = append(chosen, i)
				}
			}
		}
		if len(chosen) == 0 && s.cursor < len(s.items) && !s.items[s.cursor].disabled {
			chosen = []int{s.cursor}
		}
		choose := s.choose
		if s.waits && len(chosen) > 0 {
			s.fetching, s.problem = true, ""
			return choose(chosen)
		}
		s.closeOverlay()
		if len(chosen) == 0 {
			return s.app.errorStatus("Nothing selected")
		}
		return choose(chosen)
	}
	return nil
}

func (s *ecoChooser) Render() string {
	w := s.Width()
	innerW := w - 6
	regions := []mouseRegion{stepCloseRegion(w, s.HandleKey)}
	lines := []string{
		overlayTitleLine(s.title, innerW),
		styleSubtle.Render(truncate(s.subtitle, innerW)),
	}
	// A short terminal drops the divider and the blank line above the
	// buttons, so the box and its buttons stay inside the overlay.
	compact := s.app.overlayHeight() < 14
	trailingLines := 2
	if compact {
		trailingLines = 1
	} else {
		lines = append(lines, styleBorder.Render(strings.Repeat("─", innerW)))
	}
	rowStart := len(lines)
	var below []string
	if s.problem != "" {
		below = detailMarked(styleRed.Render(glyph("✗")), styleRed.Render(s.problem), innerW)
		if len(below) > 3 {
			below = cutLines(below, 3, innerW)
		}
	}
	maxVisible := max(1, min(16, s.app.overlayHeight()-rowStart-trailingLines-len(below)-4))
	start := max(0, s.cursor-maxVisible+1)
	end := min(len(s.items), start+maxVisible)
	if s.fetching {
		end = start
		below = []string{s.app.ctx.Spinner.View() + " " + styleAccent.Render("Fetching package info...")}
	}
	for i := start; i < end; i++ {
		item := s.items[i]
		prefix := "  "
		labelStyle := styleText
		if i == s.cursor {
			prefix = styleAccent.Render(glyph("▶") + " ")
			labelStyle = styleAccentBold
		}
		if item.disabled {
			labelStyle = styleMuted
		}
		box := ""
		if s.multi {
			box = "[ ] "
			if item.selected {
				box = "[" + styleGreen.Render("x") + "] "
			}
		}
		line := prefix + box + labelStyle.Render(item.label)
		if item.note != "" {
			line += "  " + styleSubtle.Render(item.note)
		}
		lines = append(lines, truncateStyled(line, innerW))
		index := i
		regions = append(regions, mouseRegion{
			rect: mouseRect{x: overlayContentX, y: overlayContentY + rowStart + i - start, w: innerW, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				// In a multi-choice list a click toggles the row, as Space
				// does; otherwise it only moves the cursor.
				s.cursor = index
				if s.multi && !s.items[index].disabled {
					s.items[index].selected = !s.items[index].selected
				}
				return nil
			},
		})
	}
	lines = append(lines, below...)
	if !compact {
		lines = append(lines, "")
	}
	label, cancel := "Select", "Cancel"
	if s.multi && !s.waits {
		label = "Add"
	}
	if s.back != nil {
		cancel = "Back"
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey,
		overlayButton{label: cancel, code: ui.KeyEscape},
		overlayButton{label: label, code: ui.KeyEnter},
	)
	lines = append(lines, buttonLine)
	regions = append(regions, buttonRegions...)
	box := styleOverlay.Width(w).Render(strings.Join(lines, "\n"))
	regions = append(regions, mouseRegion{
		rect:  mouseRect{x: 1, y: 1, w: w - 2, h: style.Height(box) - 2},
		wheel: verticalWheelHandler(s.HandleKey),
	})
	return s.centerOverlayInteractive(box, regions)
}

// advisoryStyle colours a version by its worst advisory: red for high or
// critical, yellow otherwise.
func advisoryStyle(advisories []ecosystem.Advisory) style.Style {
	for _, a := range advisories {
		switch strings.ToLower(a.Severity) {
		case "high", "critical":
			return styleRed
		}
	}
	return styleYellow
}
