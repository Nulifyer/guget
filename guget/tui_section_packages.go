package main

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// currentVersionText is the Requested column's plain text, tag included.
func currentVersionText(row packageRow) string {
	text, tag := requestedText(row.model())
	if tag != "" {
		return text + " " + tag
	}
	return text
}

// availableVersionText returns the plain text for the merged available column.
func availableVersionText(row packageRow) string {
	return availableText(row.model())
}

// availableVersionParts returns the styled update target and, when the stable
// policy chooses differently, that choice in parentheses (empty otherwise).
func availableVersionParts(row packageRow) (target, stable string) {
	return availableParts(row.model())
}

// renderAvailableVersion returns the styled string for the merged available column.
func renderAvailableVersion(row packageRow) string {
	target, stable := availableVersionParts(row)
	if stable != "" {
		return target + " " + stable
	}
	return target
}

// renderAvailableCell fits the Available value into a column of width cells,
// keeping the one-cell gutter the Requested column has. When the pair does
// not fit, the stable choice collapses to "(...)" before the update target
// itself is cut, so a narrow column never shows half a version as a whole one.
func renderAvailableCell(row packageRow, width int) string {
	limit := max(1, width-1)
	target, stable := availableVersionParts(row)
	if stable == "" {
		if style.Width(target) <= limit {
			return target
		}
	} else if style.Width(target)+1+style.Width(stable) <= limit {
		return target + " " + stable
	} else if style.Width(target)+len(" (...)") <= limit {
		return target + " " + styleMuted.Render("(...)")
	}
	if limit <= 3 {
		return truncateStyled(target, limit)
	}
	return truncateStyled(target, limit-3) + styleMuted.Render("...")
}

func renderCurrentVersion(row packageRow, width int) string {
	return renderRequestedCell(row.model(), width)
}

// renderRequestedCell draws the Requested column of r in width cells. A row
// whose projects are at different versions shows the oldest and, in
// yellow, the newest.
func renderRequestedCell(r *model.Row, width int) string {
	text, tag := requestedText(r)
	tagStyle := styleMuted
	if tag == "cat" {
		tagStyle = styleCyan
	}
	if r.Diverged && r.Current != "" && r.Newest != "" {
		cell := styleSubtle.Render(shortVersion(r.Current)) + styleMuted.Render("–") + styleYellow.Render(shortVersion(r.Newest))
		if tag == "" {
			return padRight(truncate(cell, max(1, width-1)), width)
		}
		return padRight(truncate(cell, max(1, width-2-len(tag)))+" "+tagStyle.Render(tag), width)
	}
	room := max(1, width-1)
	if tag != "" {
		room = max(1, width-2-len(tag))
	}
	text = fitRequested(text, room)
	if tag == "" {
		return padRight(styleSubtle.Render(text), width)
	}
	return padRight(styleSubtle.Render(text)+" "+tagStyle.Render(tag), width)
}

// fitRequested cuts a Requested cell to room cells. A cell that shows the
// installed version after an arrow keeps that version whole and cuts what
// was requested: "1.0.1… → 1.0.229", then "→ 1.0.229"; the arrow is there
// to show the installed version, and the detail has the request in full.
func fitRequested(text string, room int) string {
	if style.Width(text) <= room {
		return text
	}
	if spec, installed, ok := strings.Cut(text, " → "); ok {
		arrow := " → " + installed
		if specRoom := room - style.Width(arrow); specRoom >= 4 {
			return clipText(spec, specRoom) + arrow
		}
		if short := "→ " + installed; style.Width(short) <= room {
			return short
		}
	}
	return truncate(text, room)
}

type packageColumnLayout struct {
	innerW     int
	nameW      int
	currentW   int
	availableW int
	sourceW    int
	showAvail  bool
	showSource bool
	// hideCurrent drops Requested: the panel has room for the name and
	// Available only, and Available, what the package can move to, stays.
	hideCurrent bool
}

// packageColumnMemory is the last layout of one view of the list: a
// project, an ecosystem filter, and a panel width. While rows of that view
// load, its version columns only grow and the Source column stays as it
// was, so the columns do not move with every answer from a registry.
type packageColumnMemory struct {
	view       string
	currentW   int
	availableW int
	showSource bool
}

// ecoVersionColumnCap is the widest a version column grows, for every
// ecosystem but NuGet.
const ecoVersionColumnCap = 22

func (m *App) packageColumns(w int) packageColumnLayout {
	const (
		colPrefix     = 4
		versionColPad = 3
		sourceColPad  = 2
	)
	header, _ := packageSortHeader(m.packages.sortMode, m.packages.sortDir)
	minNameW := max(20, style.Width(header))
	innerW := w - 4
	currentW := len("Requested")
	availableW := len("Available")
	sourceW := len(sourceHeader)
	loading := false
	for _, row := range m.packages.rows {
		if row.rule != nil {
			continue
		}
		loading = loading || row.loading
		widest := innerW
		current, available := style.Width(currentVersionText(row)), style.Width(availableVersionText(row))
		if row.eco != nil && row.eco.Ecosystem != ecosystem.NuGet {
			// One long range or Maven qualifier must not starve every
			// name; the cell shows an ellipsis and the detail the rest.
			// NuGet's columns have always grown to the longest version.
			widest = ecoVersionColumnCap
			current, available = min(current, widest), min(available, widest)
		}
		if row.eco != nil {
			available = max(available, min(row.eco.ownWidth, widest))
		}
		currentW = max(currentW, current)
		availableW = max(availableW, available)
		if n := style.Width(row.source); n > sourceW {
			sourceW = n
		}
	}
	view := fmt.Sprintf("%s\x00%s\x00%d", m.selectedItemKey(), m.eco.filter, w)
	if len(m.packages.rows) == 0 {
		view += "\x00empty" // nothing to remember before the rows exist
	}
	memory := &m.packages.columns
	remembered := memory.view == view
	if !remembered {
		*memory = packageColumnMemory{}
	}
	if loading && remembered {
		currentW, availableW = max(currentW, memory.currentW), max(availableW, memory.availableW)
	}
	memory.view, memory.currentW, memory.availableW = view, currentW, availableW
	currentW += versionColPad
	availableW += versionColPad
	// A long range or prerelease request must not push the Available column
	// off the panel for every row. When both columns can have at least their
	// header's width, Requested gives way first and its cells show an
	// ellipsis; the detail panel has the request in full.
	requestedFloor := len("Requested") + versionColPad
	if innerW-colPrefix-minNameW-(len("Available")+versionColPad) >= requestedFloor {
		if room := innerW - colPrefix - minNameW - availableW; currentW > room {
			currentW = max(room, min(currentW, requestedFloor))
		}
	}
	// Reserve the package column before expanding requested versions. A long
	// range or preview version must show an ellipsis, never disappear at the
	// right panel edge after the entire row is clipped.
	currentW = min(currentW, max(1, innerW-colPrefix-minNameW))
	sourceW += sourceColPad

	budget := innerW - colPrefix - currentW
	hideCurrent := false
	showSource := budget >= minNameW+availableW+sourceW
	if loading {
		// Sources and version widths are still arriving. Keep what the
		// view showed before this load, and nothing on a first load, then
		// decide once when the last row has loaded.
		showSource = showSource && memory.showSource
	} else {
		memory.showSource = showSource
	}
	if showSource {
		budget -= sourceW
	}
	// A long prerelease or a "target (stable)" pair must not hide the column
	// for every row: narrow it to what the package column can spare, down to
	// the header's width, and let the cells show an ellipsis.
	if spare := budget - minNameW; spare < availableW && spare >= len("Available")+versionColPad {
		availableW = spare
	}
	showAvail := budget >= minNameW+availableW
	if showAvail {
		budget -= availableW
	} else if !showSource {
		// Available is the last version column to go: Requested gives
		// way first, down to a few cells with an ellipsis, so a narrow
		// list still says what each package can move to.
		const requestedMin = 8
		availFloor := len("Available") + versionColPad
		avail := min(availableW, max(availFloor, innerW-colPrefix-minNameW-requestedMin))
		if cur := innerW - colPrefix - minNameW - avail; cur >= requestedMin {
			currentW = min(currentW, cur)
			availableW = avail
			budget = innerW - colPrefix - currentW - availableW
			showAvail = true
		} else if room := innerW - colPrefix - minNameW; room >= availFloor {
			// No room for both: Requested goes, and the detail has it.
			hideCurrent = true
			currentW = 0
			availableW = min(availableW, room)
			budget = innerW - colPrefix - availableW
			showAvail = true
		}
	}
	nameW := budget
	if nameW < minNameW {
		nameW = minNameW
	}
	return packageColumnLayout{
		innerW: innerW, nameW: nameW, currentW: currentW,
		availableW: availableW, sourceW: sourceW,
		showAvail: showAvail, showSource: showSource, hideCurrent: hideCurrent,
	}
}

func (m *App) setPackageSort(mode packageSortMode) {
	if m.packages.sortMode == mode {
		m.packages.sortDir = !m.packages.sortDir
	} else {
		m.packages.sortMode = mode
		m.packages.sortDir = mode.defaultDir()
	}
	m.refreshPackageSort()
}

func (m *App) cyclePackageSort() {
	m.packages.sortMode = m.packages.sortMode.next()
	m.packages.sortDir = m.packages.sortMode.defaultDir()
	m.refreshPackageSort()
}

func (m *App) reversePackageSort() {
	m.packages.sortDir = !m.packages.sortDir
	m.refreshPackageSort()
}

func (m *App) refreshPackageSort() {
	m.packages.cursor = 0 // rebuildPackageRows moves it off a rule
	m.packages.atTop = true
	m.packages.scroll = 0
	m.rebuildPackageRows()
	m.refreshDetail()
}

func packageSortHeader(mode packageSortMode, ascending bool) (text string, directionOffset int) {
	arrow := "▼"
	if ascending {
		arrow = "▲"
	}
	prefix := "Package [" + mode.label() + "] "
	return prefix + arrow, style.Width(prefix)
}

func (p *packagePanel) Draw(r ui.Rect) string {
	m := p.app
	w := r.W
	focused := m.focus == focusPackages

	visibleH := m.packageListHeight()
	var lines []string

	columns := m.packageColumns(w)
	innerW := columns.innerW
	nameW := columns.nameW
	colCurrent := columns.currentW
	colAvail := columns.availableW
	showAvail := columns.showAvail
	showSource := columns.showSource

	// Header
	hStyle := styleSubtleBold
	pkgHeader, _ := packageSortHeader(m.packages.sortMode, m.packages.sortDir)
	header := "  " + padRight(hStyle.Render(pkgHeader), nameW)
	if !columns.hideCurrent {
		header += padRight(hStyle.Render(truncate("Requested", max(1, colCurrent-1))), colCurrent)
	}
	if showAvail {
		header += padRight(hStyle.Render("Available"), colAvail)
	}
	if showSource {
		header += hStyle.Render(sourceHeader)
	}
	lines = append(lines, header)
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)

	// rows
	if len(m.packages.rows) == 0 && !m.awaitingWorkspace() {
		lines = append(lines, "")
		lines = append(lines, styleSubtle.Render("  No packages found"))
		if eco := m.selectedEco(); eco != nil {
			lines = append(lines, styleSubtle.Render("  Press / to search "+m.ecosystemName(eco.project.Ecosystem)))
		}
	}

	end := m.packages.scroll + visibleH
	if end > len(m.packages.rows) {
		end = len(m.packages.rows)
	}

	for i := m.packages.scroll; i < end; i++ {
		row := m.packages.rows[i]
		selected := i == m.packages.cursor
		if row.rule != nil {
			lines = append(lines, renderRule(m.ecosystemName(row.rule.ecosystem), innerW, styleSubtle.Render(fmt.Sprint(row.rule.count))+tallySeparator(row.rule.tallies)))
			continue
		}

		// icon
		icon := row.statusStyle().Render(row.statusIcon())
		if row.rule == nil && (row.model().Status() == model.StatusLoading || m.hasQueued(row) || m.ctx.Saving && m.isUpdating(row)) {
			// A row still waiting for its data or its queued action turns
			// with the footer's spinner, and so does a row whose update is
			// being saved, from the key press on: an update that MSBuild
			// must check first takes a moment, and the row shows it has
			// started.
			icon = m.ctx.Spinner.View()
		}

		// name; a move waiting for r is behind its lockfile too.
		name := renderPackageName(row, nameW, selected)
		pending := m.pendingMoveCell(row)
		if pending != "" && !row.model().LockBehind {
			r := *row.model()
			r.LockBehind = true
			name = renderNameCell(&r, nameW, selected)
		}

		current := ""
		if !columns.hideCurrent {
			current = renderCurrentVersion(row, colCurrent)
		}

		line := ""
		prefix := "  "
		if selected && focused {
			prefix = styleAccent.Render(glyph("▶") + " ")
		}
		line += prefix + icon + " " + name + current

		// available version (merged compatible + latest)
		if showAvail && pending != "" {
			// "1.4.0 on r": the update chosen, which r makes.
			line += padRight(styleYellow.Render(truncate(pending, max(1, colAvail-1))), colAvail)
		} else if showAvail {
			line += padRight(renderAvailableCell(row, colAvail), colAvail)
		}

		if showSource {
			line += styleSubtle.Render(row.source)
		}

		lines = append(lines, line)
	}

	for i, line := range lines {
		if style.Width(line) > innerW {
			lines[i] = truncateStyled(line, innerW)
		}
	}
	content := strings.Join(lines, "\n")

	s := stylePanel
	if focused {
		s = s.BorderForeground(colorAccent)
	}
	return renderToPanel(s, w, r.H, content)
}

// sourceHeader names the last column in every ecosystem: a NuGet source, a
// registry, or the CDN a LibMan library comes from.
const sourceHeader = "Source"

func tallySeparator(tallies string) string {
	if tallies == "" {
		return ""
	}
	return " " + tallies
}

// renderPackageName draws the Package column: the name, dim for a row guget
// cannot edit, a dim tag for a dependency that is not a regular one, and the
// lock tag while the lockfile is behind the request.
func renderPackageName(row packageRow, width int, selected bool) string {
	return renderNameCell(row.model(), width, selected)
}

func renderNameCell(r *model.Row, width int, selected bool) string {
	nameStyle := styleText
	var tags []string // styled
	tagsW := 0
	if tag := roleTag(r.Dep.Role); tag != "" {
		tags = append(tags, styleMuted.Render(tag))
		tagsW += 1 + len(tag)
	}
	if r.LockBehind {
		tags = append(tags, styleYellow.Render(lockBehindTag))
		tagsW += 1 + len(lockBehindTag)
	}
	if r.ReadOnly() {
		nameStyle = styleSubtle
	}
	if selected {
		nameStyle = styleAccentBold
	}
	// A module path or Maven coordinate keeps its distinguishing tail; a
	// dotted name such as a NuGet ID loses its end.
	fit := truncate
	if strings.ContainsAny(r.Name, "/:") {
		fit = truncateName
	}
	room := width - 1 - tagsW
	if len(tags) == 0 || room < 4 {
		return padRight(nameStyle.Render(fit(r.Name, width-1)), width)
	}
	return padRight(nameStyle.Render(fit(r.Name, room))+" "+strings.Join(tags, " "), width)
}

// rebuildPackageRows builds the rows of the selected project, or in All
// Projects every project's rows in one section per ecosystem.
func (m *App) rebuildPackageRows() {
	m.packages.settled.wanted = true
	var rows []packageRow
	if eco := m.selectedEco(); eco != nil {
		rows = m.sortedPackageRows(m.ecoRows([]*ecoProject{eco}, false))
	} else {
		rowsBy := make(map[ecosystem.ID][]packageRow)
		for _, id := range ecosystemOrder {
			if m.eco.filter != "" && m.eco.filter != id {
				continue
			}
			var projects []*ecoProject
			for _, p := range m.eco.projects {
				if p.project.Ecosystem == id {
					projects = append(projects, p)
				}
			}
			rowsBy[id] = m.sortedPackageRows(m.ecoRows(projects, true))
		}
		rows = sectionRows(ecosystemOrder, rowsBy)
	}

	m.packages.rows = rows
	m.detailRow, m.detailUpdates = nil, nil
	if m.packages.cursor >= len(rows) {
		m.packages.cursor = imax(0, len(rows)-1)
	}
	m.packages.cursor = m.selectableRow(m.packages.cursor, 1)
	m.clampOffset()
}

// sortedPackageRows sorts rows by the list's sort mode and direction
// (model.Sort), with the status sort's hoist of the rows other rows'
// updates wait for.
func (m *App) sortedPackageRows(rows []packageRow) []packageRow {
	m.showSettled(rows)
	model.SortFunc(rows, (*packageRow).model, m.packages.sortMode.model(), m.packages.sortDir)
	return rows
}

func (m *App) refreshDetail() {
	if m.packages.cursor >= len(m.packages.rows) || m.packages.rows[m.packages.cursor].rule != nil {
		m.setDetailHead(nil)
		m.detail.vp.SetContent("")
		return
	}
	row := m.packages.rows[m.packages.cursor]
	var head []string
	if row.eco != nil {
		head = detailHead(row.eco, max(10, m.detail.vp.Width()))
	}
	m.setDetailHead(head)
	m.detail.vp.SetContent(m.renderDetail(row))
	m.detail.vp.GotoTop()
}

// spinnerTick redraws the viewports whose text has the spinner in it, so
// it turns with the footer's: the detail panel of a row whose data is
// loading, and a tree whose vulnerability check runs. Their scroll stays.
// The other overlays draw their spinner on every frame.
func (m *App) spinnerTick() {
	if c := m.packages.cursor; c < len(m.packages.rows) && m.packages.rows[c].loading {
		offset := m.detail.vp.YOffset()
		m.refreshDetail()
		m.detail.vp.SetYOffset(offset)
	}
	if t := &m.depTree; t.active && t.pending && !t.loading && t.ecoRender != nil {
		offset := t.vp.YOffset()
		t.refreshContent()
		t.vp.SetYOffset(offset)
	}
}

func (m *App) clampOffset() {
	height := m.packageListHeight()
	clampListScroll(m.packages.cursor, &m.packages.scroll, height, len(m.packages.rows), 1)
	// The cursor skips a group's header, so going up to its first package
	// shows the header too.
	if top := m.packages.scroll; top > 0 && top == m.packages.cursor && height > 1 && m.packages.rows[top-1].rule != nil {
		m.packages.scroll--
	}
}
