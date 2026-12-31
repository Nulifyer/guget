package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	style "github.com/nulifyer/guget/internal/ui/style"
)

func (m *App) footerKeys() []kv {
	// Overlay contexts — delegate to active overlay.
	for _, o := range m.overlays() {
		if o.IsActive() {
			return o.FooterKeys()
		}
	}

	if m.compactLogs() {
		return append([]kv{{"↑↓", "scroll"}, {"l", "close logs"}, {"?", "help"}}, m.quitKeys()...)
	}

	if m.awaitingWorkspace() {
		// Nothing says yet which ecosystems the workspace has, so no
		// package or project key can be promised.
		return append([]kv{{"?", "help"}}, m.quitKeys()...)
	}

	return m.panelFooterKeys(m.focus)
}

// panelFooterKeys are the keys of the focused panel. r/R restores NuGet
// and LibMan projects and updates the other ecosystems' lockfiles
// (ecoRefreshKeys), and is left out where guget restores no project.
func (m *App) panelFooterKeys(focus focusPanel) []kv {
	keys := m.panelKeys(focus)
	if !leavesRestore(m.eco.projects) {
		// Every project uses packages.config, which guget does not restore.
		keys = slices.DeleteFunc(keys, func(pair kv) bool { return pair.k == "r/R" })
	}
	return append(keys, m.quitKeys()...)
}

// quitKeys end the key row: "q quit", and while commands run "esc stop"
// before it, from the first second, so esc reads as stop and not quit.
func (m *App) quitKeys() []kv {
	if len(m.toolJobs()) > 0 {
		return []kv{{"esc", "stop"}, {"q", "quit"}}
	}
	return []kv{{"q", "quit"}}
}

func (m *App) panelKeys(focus focusPanel) []kv {
	switch focus {
	case focusProjects:
		return []kv{
			{"tab/↑↓", "nav"},
			{"enter", "packages"},
			{"^r", "reload"},
			m.ecoRefreshKeys(),
			{"T", "deps"},
			tuiActionKey("/"),
			{"?", "help"},
		}
	case focusPackages:
		return []kv{
			{"tab/↑↓", "nav"},
			tuiActionKey("u/U"),
			tuiActionKey("^u"),
			{"v", "version"},
			tuiActionKey("d"),
			{"o/O", "sort/dir"},
			{"t/T", "deps"},
			{"n", "notes"},
			m.ecoRefreshKeys(),
			{"^r", "reload"},
			tuiActionKey("/"),
			{"?", "help"},
		}
	case focusDetail:
		return []kv{
			{"tab", "focus"},
			{"esc", "back"},
			{"↑↓", "scroll"},
			tuiActionKey("u/U"),
			{"v", "version"},
			{"n", "notes"},
			{"^r", "reload"},
			m.ecoRefreshKeys(),
			{"?", "help"},
		}
	case focusLog:
		return []kv{
			{"tab", "focus"},
			{"↑↓", "scroll"},
			{"[ ]", "size"},
			{"l", "full screen"},
			{"?", "help"},
		}
	}

	return []kv{{"?", "help"}}
}

func (m *App) footerLines() int {
	return len(m.footerHints()) + 1 // +1 for status row
}

// packHints breaks keys into lines that fit width, separated by " · ".
func packHints(keys []kv, width int) [][]kv {
	var lines [][]kv
	var cur []kv
	curW := 0
	for _, pair := range keys {
		ew := style.Width(pair.k) + 1 + style.Width(pair.v)
		needed := ew
		if len(cur) > 0 {
			needed += 3 // " · "
		}
		if curW+needed > width && len(cur) > 0 {
			lines = append(lines, cur)
			cur, curW = nil, 0
			needed = ew
		}
		cur = append(cur, pair)
		curW += needed
	}
	if len(cur) > 0 {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		lines = [][]kv{nil}
	}
	return lines
}

// hintDropOrder is the order hints give way in when they do not fit the
// footer's one row: first the keys the help overlay explains, last the
// update and change keys.
var hintDropOrder = []string{"o/O", "n", "t/T", "T", "^r", "tab/↑↓", "tab", "↑↓", "enter", "[ ]", "l", "/", "d", "v", "^u"}

// keptHints never give way: help, which lists every key, and the keys
// that go back, stop, and quit.
var keptHints = []string{"?", "esc", "q"}

// footerHints are the key hints: one row on the main screen whatever the
// focus, so the panels keep their height when the focus moves or a
// command starts. Hints that do not fit give way in hintDropOrder, then
// from the front, except keptHints. An overlay's hints and the
// full-screen log's keep their own rows.
func (m *App) footerHints() [][]kv {
	keys := m.footerKeys()
	w := m.layoutWidth() - 4
	lines := packHints(keys, w)
	if m.overlayActive() || m.compactLogs() {
		return lines
	}
	for _, drop := range hintDropOrder {
		if len(lines) <= 1 {
			break
		}
		keys = slices.DeleteFunc(keys, func(pair kv) bool { return pair.k == drop })
		lines = packHints(keys, w)
	}
	for len(lines) > 1 {
		i := slices.IndexFunc(keys, func(pair kv) bool { return !slices.Contains(keptHints, pair.k) })
		if i < 0 {
			break
		}
		keys = slices.Delete(keys, i, i+1)
		lines = packHints(keys, w)
	}
	return lines[:1]
}

// overlayActive reports whether an overlay owns the footer.
func (m *App) overlayActive() bool {
	for _, o := range m.overlays() {
		if o.IsActive() {
			return true
		}
	}
	return false
}

// bodyOuterHeight returns the outer height for each main panel.
// Heights include borders and padding. Each component clips its content.
func (m *App) bodyOuterHeight() int {
	// footer is rendered without .Height(), so its rendered height is
	// footerLines() content + 1 top border.
	h := m.ctx.Height - m.footerLines() - 1
	if m.ctx.ShowLogs && !m.compactLogs() {
		h -= m.logOuterHeight()
	}
	return imax(5, h)
}

// panelContentHeight returns the usable content lines inside a panel.
// Panels have top and bottom borders, so content = outer - 2.
func (m *App) panelContentHeight() int {
	return m.bodyOuterHeight() - 2
}

func (m *App) packageListHeight() int {
	// content height minus column header (1) + divider (1)
	return imax(1, m.panelContentHeight()-2)
}

func (m *App) projectListHeight() int {
	// content height minus title row (1) + divider row (1)
	// each item = 3 lines (title + desc + spacing), last item needs only 2
	avail := m.panelContentHeight() - 2
	if avail < 2 {
		return 1
	}
	return 1 + (avail-2)/3
}

func (m *App) clampProjectOffset() {
	clampListScroll(m.projects.cursor, &m.projects.scroll, m.projectListHeight(), len(m.projects.items), 0)
}

// compactLogs reports whether the log fills the screen: l asked for it,
// or the terminal is too short for the panels and the log together.
func (m *App) compactLogs() bool {
	return m.ctx.ShowLogs && (m.ctx.LogFull || m.ctx.Height < 20)
}

// minBodyOuterHeight is the room the log panel leaves the other panels
// when [ and ] resize it.
const minBodyOuterHeight = 8

func (m *App) logOuterHeight() int {
	if m.compactLogs() {
		return max(4, m.ctx.Height-m.footerLines()-1)
	}
	return logPanelOuterHeight + m.logExtraRows()
}

// logExtraRows is the rows [ and ] added to the panel, as many as the
// terminal leaves room for.
func (m *App) logExtraRows() int {
	room := m.ctx.Height - m.footerLines() - 1 - minBodyOuterHeight - logPanelOuterHeight
	return max(min(m.log.extra, room), -(logPanelLines - minLogPanelLines))
}

// minLogPanelLines is the fewest history rows [ leaves the panel.
const minLogPanelLines = 2

func (m *App) logContentHeight() int { return max(1, m.logOuterHeight()-4) }

func (m *App) relayout() {
	if m.compactLogs() {
		m.focus = focusLog
	}
	rightW := m.detailWidth()
	oldDetailWidth := m.detail.vp.Width()
	m.detail.vp.SetWidth(rightW - 4)
	m.setDetailHead(m.detail.head)
	if m.detail.vp.Width() != oldDetailWidth {
		offset := m.detail.vp.YOffset()
		m.refreshDetail()
		m.detail.vp.SetYOffset(offset)
	}
	if m.releaseNotes.active {
		m.releaseNotes.resizeViewport()
	}
	if m.depTree.active {
		w, h := m.depTreeOverlaySize()
		m.depTree.vp.SetWidth(max(1, w-6))
		m.depTree.vp.SetHeight(max(1, h-2))
	}
	if m.ctx.ShowLogs {
		follow := m.log.vp.AtBottom()
		oldLogWidth := m.log.vp.Width()
		m.log.vp.SetWidth(m.layoutWidth() - 4) // stylePanel: hBorder(2) + hPadding(2) = 4
		m.log.contentHeight = m.logContentHeight()
		m.fitLogViewport()
		if m.log.vp.Width() != oldLogWidth {
			m.updateLogView() // long entries wrap to the panel width
		}
		if follow {
			m.log.vp.GotoBottom()
		}
	}
	m.clampOffset()
	m.clampProjectOffset()
}

// narrowLayoutBelow is the width under which the package list gets the
// room the detail panel would take: beside two other panels, either the
// list or the detail is too narrow to read.
const narrowLayoutBelow = 120

// narrowLayout reports whether the terminal shows two panels at a time:
// Projects and the package list, or, with the detail focused, the list
// and the detail.
func (m *App) narrowLayout() bool { return m.layoutWidth() < narrowLayoutBelow }

// narrowPanelWidths are the panels of a narrow terminal. The list keeps
// the room for Available; the detail shows when it has the focus (tab,
// or enter on a package), in the place of the Projects panel.
func (m *App) narrowPanelWidths(focus focusPanel) (left, mid, right int) {
	lw := m.layoutWidth()
	if focus == focusDetail {
		// The list beside the detail keeps room for a package name and
		// both version columns (48 cells) while the detail can have 30.
		hi := lw - 48
		if hi < 30 {
			hi = min(30, lw-40)
		}
		right = clampW(lw*45/100+m.detail.widthOffset, 30, hi)
		return 0, lw - right, right
	}
	left = clampW(22+m.projects.widthOffset, 14, lw-56)
	return left, lw - left, 0
}

// detailWidth is the detail panel's width, also while a narrow terminal
// hides it, so its text is wrapped for when it shows.
func (m *App) detailWidth() int {
	if m.narrowLayout() {
		_, _, right := m.narrowPanelWidths(focusDetail)
		return right
	}
	_, _, right := m.panelWidths()
	return right
}

// minPackageW is the package list's width beside two other panels: room
// for a name and both version columns.
const minPackageW = 64

// detailBaseWidth is the detail panel's width before [ and ] resize it.
// Of the columns a wide terminal adds, the list gets three in four, for
// whole names, versions, and sources, and the detail one, up to its
// widest.
func (m *App) detailBaseWidth() int {
	extra := m.layoutWidth() - m.projects.baseWidth - minPackageW - m.detail.baseWidth
	if extra <= 0 {
		return m.detail.baseWidth
	}
	return min(m.detail.baseWidth+extra/4, maxDetailBaseWidth)
}

// maxDetailBaseWidth is where the detail stops growing by itself, until
// the list is at its widest (panelWidths) too.
const maxDetailBaseWidth = 64

func (m *App) panelWidths() (left, mid, right int) {
	if m.narrowLayout() {
		return m.narrowPanelWidths(m.focus)
	}
	lw := m.layoutWidth()
	// Widths include borders.
	// So the three panel widths must sum to exactly lw.

	left = m.projects.baseWidth + m.projects.widthOffset
	right = m.detailBaseWidth() + m.detail.widthOffset
	if left < m.projects.minWidth {
		left = m.projects.minWidth
	}
	if right < m.detail.minWidth {
		right = m.detail.minWidth
	}
	mid = lw - left - right

	if mid > 130 {
		mid = 130
		right = lw - left - mid
	}

	// Keep package names and requested versions readable on narrow terminals.
	// Share the remaining columns between the side panels in their chosen ratio.
	const minW = 10
	if mid < minPackageW {
		sideW := lw - minPackageW
		left = max(minW, min(sideW-minW, sideW*left/max(1, left+right)))
		right = sideW - left
		mid = minPackageW
	}

	return
}

func (m *App) overlayHeight() int {
	return m.ctx.Height - m.footerLines() - 1 // footer content + top border
}

func (m *App) renderFooter() string {
	w := m.layoutWidth() - 4 // padding
	sep := styleMuted.Render(" · ")
	sepW := 3

	var lines []string
	for _, line := range m.footerHints() {
		entries := make([]string, len(line))
		for i, pair := range line {
			entries[i] = styleAccentBold.Render(pair.k) + " " + styleSubtle.Render(pair.v)
		}
		lines = append(lines, strings.Join(entries, sep))
	}
	keybinds := strings.Join(lines, "\n")

	note := ""
	if !m.busyLine() {
		note = m.pendingRestoreNote()
	}
	busy := m.ctx.Restoring || m.eco.refreshing > 0 || m.ctx.Saving || m.ctx.Reloading || m.readingUpdate || m.settles.waiting || m.ctx.LoadingDone < m.ctx.LoadingTotal
	notice := ""
	if !busy && m.updateVersion != "" && (m.ctx.StatusLine == "" || !m.ctx.StatusIsErr) {
		notice = fmt.Sprintf("guget %s available · guget self-update", m.updateVersion)
	}

	// Status line — always reserve the row so height is stable.
	statusStr := ""
	statusW := w - m.scopeStripRoom(w)
	busyRow := func(text string) string {
		parts := append([]string{m.ctx.Spinner.View() + styleAccent.Render(text)}, m.busyTail()...)
		return truncateStyled(strings.Join(parts, sep), statusW)
	}
	if len(m.toolJobs()) > 0 {
		statusStr = m.toolJobStatus(statusW)
	} else if m.ctx.Restoring {
		statusStr = busyRow(restoringStatus(m.restoringProjects))
	} else if m.eco.refreshing > 0 {
		statusStr = busyRow(refreshingStatus(m.eco.refreshing, m.eco.restoring))
	} else if m.ctx.Saving && (m.timeNow().Sub(m.savingSince) >= savingNoticeDelay || len(m.actionQueue) > 0 || m.shown != nil) {
		statusStr = busyRow(" saving...")
	} else if m.ctx.Reloading {
		statusStr = busyRow(" reloading...")
	} else if m.readingUpdate {
		what := " checking dependencies..."
		if len(m.actionQueue) > 0 && m.actionQueue[0].label != "" {
			what = " checking dependencies of " + m.actionQueue[0].label + "..."
		}
		statusStr = busyRow(what)
	} else if text := m.settlingText(); text != "" {
		statusStr = busyRow(text)
	} else if line := m.loadingLine(statusW); line != "" {
		statusStr = line
	} else if m.ctx.StatusLine != "" {
		s := statusStyle(m.ctx.StatusLine, m.ctx.StatusIsErr)
		text := m.ctx.StatusLine
		if bare := strings.Replace(text, packagesConfigHint, "", 1); bare != text {
			// The restore is said once: by the note when it has room, else
			// by the status, in its place.
			beside := bare
			if notice != "" {
				beside += " · " + notice
			}
			if m.missingPackagesNote() == "" || m.noteFits(beside, note, w) {
				text = bare
			} else {
				note = m.pendingEditsNote()
			}
		}
		room := statusW
		if m.ctx.StatusIsErr {
			room = w // an error keeps all of its room; the filter goes first
		}
		statusStr = s.Render(fitStatus(text, room))
	}

	if notice != "" {
		if statusStr == "" {
			notice += " · ctrl+x dismiss"
		}
		notice = truncate(notice, w)
		if statusStr != "" {
			remaining := w - style.Width(notice) - sepW
			if remaining > 0 {
				statusStr = truncate(statusStr, remaining) + sep
			} else {
				statusStr = ""
			}
		}
		statusStr += styleSubtle.Render(notice)
	}

	statusStr = m.withScopeStrip(statusStr, note, w)
	statusStr = truncateStyled(statusStr, w)
	return styleFooterBar.
		Width(m.layoutWidth()).
		Render(statusStr + "\n" + keybinds)
}

// withScopeStrip right-aligns the ecosystem filter on the status row when
// the workspace has several ecosystems: "e/E show  all  [npm]  Go" in full,
// "e/E ‹npm› 2/4" when the status needs the room. note, when set, goes
// before it, and is dropped before the strip shortens the status. An error
// keeps all of its room; the strip goes first.
func (m *App) withScopeStrip(status, note string, width int) string {
	var rights []string
	if m.multiEcosystem() && !m.overlayActive() {
		full, short := m.scopeStrips()
		if note != "" {
			rights = append(rights, note+"  "+full, note+"  "+short)
		}
		rights = append(rights, full, short)
	} else if note != "" {
		rights = []string{note}
	} else {
		return status
	}
	statusW := style.Width(status)
	const gap = 2
	for _, right := range rights {
		if rightW := style.Width(right); statusW+gap+rightW <= width {
			return status + strings.Repeat(" ", width-statusW-rightW) + right
		}
	}
	if m.ctx.StatusIsErr && status != "" && !m.ctx.Restoring && m.eco.refreshing == 0 {
		return status
	}
	last := rights[len(rights)-1]
	lastW := style.Width(last)
	if lastW+gap > width {
		return status
	}
	status = truncateStyled(status, width-lastW-gap)
	return status + strings.Repeat(" ", width-style.Width(status)-lastW) + last
}

// noteFits reports whether withScopeStrip shows note beside the whole status.
func (m *App) noteFits(status, note string, width int) bool {
	if m.multiEcosystem() && !m.overlayActive() {
		_, short := m.scopeStrips()
		note += "  " + short
	}
	const gap = 2
	return style.Width(status)+gap+style.Width(note) <= width
}

// scopeStripRoom is the width withScopeStrip takes from a status row of
// width cells at least: its short form and the gap, or 0 without a strip.
func (m *App) scopeStripRoom(width int) int {
	if !m.multiEcosystem() || m.overlayActive() {
		return 0
	}
	_, short := m.scopeStrips()
	if room := style.Width(short) + 2; room <= width {
		return room
	}
	return 0
}

// scopeStrips are the ecosystem filter's full and short forms.
func (m *App) scopeStrips() (full, short string) {
	present := m.presentEcosystems()
	choices := append([]ecosystem.ID{""}, present...)
	at := max(0, slices.Index(choices, m.eco.filter))
	name := func(id ecosystem.ID) string {
		if id == "" {
			return "all"
		}
		return m.ecosystemName(id)
	}

	full = styleAccentBold.Render("e/E") + " " + styleSubtle.Render("show")
	for i, id := range choices {
		if i == at {
			full += "  " + styleMuted.Render("[") + styleAccentBold.Render(name(id)) + styleMuted.Render("]")
		} else {
			full += "  " + styleSubtle.Render(name(id))
		}
	}
	short = styleAccentBold.Render("e/E") + " " + styleMuted.Render("‹") + styleAccentBold.Render(name(choices[at])) +
		styleMuted.Render("›") + " " + styleSubtle.Render(fmt.Sprintf("%d/%d", at+1, len(choices)))
	return full, short
}
