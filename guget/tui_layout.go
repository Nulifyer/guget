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
		return []kv{{"↑↓", "scroll"}, {"l", "close logs"}, {"?", "help"}, {"esc/q", "quit"}}
	}

	if m.awaitingWorkspace() {
		// Nothing says yet which ecosystems the workspace has, so no
		// package or project key can be promised.
		return []kv{{"?", "help"}, {"esc/q", "quit"}}
	}

	if m.ecoSelection() {
		return m.ecoFooterKeys()
	}
	return m.mainFooterKeys()
}

// ecoSelection reports whether the keys in effect are those of a project or
// package outside NuGet: one is selected, or the workspace has no .NET.
func (m *App) ecoSelection() bool {
	if len(m.eco.projects) == 0 {
		return false
	}
	if len(m.ctx.ParsedProjects) == 0 && len(m.ctx.PropsProjects) == 0 {
		return true
	}
	switch m.focus {
	case focusProjects:
		return m.selectedItem().eco != nil
	case focusPackages, focusDetail:
		if m.packages.cursor >= 0 && m.packages.cursor < len(m.packages.rows) {
			return m.packages.rows[m.packages.cursor].eco != nil
		}
		return m.selectedItem().eco != nil
	}
	return false
}

// ecoFooterKeys are the keys that work on a project or package outside
// NuGet: the same as NuGet's, with r/R updating lockfiles or restoring
// LibMan libraries.
func (m *App) ecoFooterKeys() []kv { return m.ecoFooterKeysFor(m.focus) }

func (m *App) ecoFooterKeysFor(focus focusPanel) []kv {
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
			{"esc/q", "quit"},
		}
	case focusPackages:
		return []kv{
			{"tab/↑↓", "nav"},
			tuiActionKey("u/U"),
			tuiActionKey("a/A"),
			{"v", "version"},
			tuiActionKey("d"),
			{"o/O", "sort/dir"},
			{"t/T", "deps"},
			{"n", "notes"},
			m.ecoRefreshKeys(),
			{"^r", "reload"},
			tuiActionKey("/"),
			{"?", "help"},
			{"esc/q", "quit"},
		}
	case focusDetail:
		return []kv{
			{"tab", "focus"},
			{"↑↓", "scroll"},
			{"v", "version"},
			{"n", "notes"},
			{"^r", "reload"},
			m.ecoRefreshKeys(),
			{"?", "help"},
			{"esc/q", "quit"},
		}
	}
	return m.mainFooterKeysFor(focus)
}

// mainFooterKeys are the main screen's keys for the focused panel.
func (m *App) mainFooterKeys() []kv { return m.mainFooterKeysFor(m.focus) }

func (m *App) mainFooterKeysFor(focus focusPanel) []kv {
	switch focus {
	case focusProjects:
		return []kv{
			{"tab/↑↓", "nav"},
			{"enter", "packages"},
			{"^r", "reload"},
			tuiActionKey("r/R"),
			{"T", "deps"},
			tuiActionKey("/"),
			{"?", "help"},
			{"esc/q", "quit"},
		}

	case focusPackages:
		// The same in All Projects, where u and U both reach every project:
		// the hints must not change with the selected project.
		return []kv{
			{"tab/↑↓", "nav"},
			tuiActionKey("u/U"),
			tuiActionKey("a/A"),
			{"v", "version"},
			tuiActionKey("d"),
			{"o/O", "sort/dir"},
			{"t/T", "deps"},
			{"n", "notes"},
			{"^r", "reload"},
			tuiActionKey("r/R"),
			tuiActionKey("/"),
			{"?", "help"},
			{"esc/q", "quit"},
		}

	case focusDetail:
		return []kv{
			{"tab", "focus"},
			{"↑↓", "scroll"},
			{"v", "version"},
			{"n", "notes"},
			{"^r", "reload"},
			tuiActionKey("r/R"),
			{"?", "help"},
			{"esc/q", "quit"},
		}

	case focusLog:
		return []kv{
			{"tab", "focus"},
			{"↑↓", "scroll"},
			{"l", "close"},
			{"?", "help"},
			{"esc/q", "quit"},
		}
	}

	return []kv{{"?", "help"}, {"esc/q", "quit"}}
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

// hintDropOrder is the order hints give way in when the footer's height is
// fixed; ? help never does.
var hintDropOrder = []string{"/", "n", "T", "t/T", "^r", "d", "v", "o/O", "tab/↑↓", "tab", "↑↓", "enter", "esc/q"}

// footerHints are the key hint lines. Their height is that of the tallest
// panel's NuGet hints (or the other ecosystems' when there is no .NET), so
// neither moving the focus between panels nor moving between a NuGet row
// and an npm row resizes the panels; hints that do not fit give way.
func (m *App) footerHints() [][]kv {
	keys := m.footerKeys()
	w := m.layoutWidth() - 4
	lines := packHints(keys, w)
	if m.overlayActive() || m.compactLogs() {
		return lines
	}
	reference := m.mainFooterKeysFor
	if len(m.eco.projects) > 0 && len(m.ctx.ParsedProjects) == 0 && len(m.ctx.PropsProjects) == 0 {
		reference = m.ecoFooterKeysFor
	}
	height := len(packHints(reference(m.focus), w))
	for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail} {
		height = max(height, len(packHints(reference(focus), w)))
	}
	for _, drop := range hintDropOrder {
		if len(lines) <= height {
			break
		}
		keys = slices.DeleteFunc(keys, func(pair kv) bool { return pair.k == drop })
		lines = packHints(keys, w)
	}
	for len(lines) < height {
		lines = append(lines, nil)
	}
	return lines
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

func (m *App) compactLogs() bool { return m.ctx.ShowLogs && m.ctx.Height < 20 }
func (m *App) logOuterHeight() int {
	if m.compactLogs() {
		return max(4, m.ctx.Height-m.footerLines()-1)
	}
	return logPanelOuterHeight
}

func (m *App) logContentHeight() int { return max(1, m.logOuterHeight()-4) }

func (m *App) relayout() {
	if m.compactLogs() {
		m.focus = focusLog
	}
	_, _, rightW := m.panelWidths()
	// viewport height = panel content height - title(1) - divider(1)
	innerH := m.panelContentHeight() - 2
	oldDetailWidth := m.detail.vp.Width()
	m.detail.vp.SetWidth(rightW - 4)
	m.detail.vp.SetHeight(innerH)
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
		m.log.vp.SetHeight(m.logContentHeight())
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

func (m *App) panelWidths() (left, mid, right int) {
	lw := m.layoutWidth()
	// Widths include borders.
	// So the three panel widths must sum to exactly lw.

	left = m.projects.baseWidth + m.projects.widthOffset
	right = m.detail.baseWidth + m.detail.widthOffset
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
	minPackageW := 40
	if lw >= 100 {
		minPackageW = 64
	}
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

	// Status line — always reserve the row so height is stable.
	statusStr := ""
	if len(m.toolJobs()) > 0 {
		statusStr = m.toolJobStatus(w - m.scopeStripRoom(w))
	} else if m.ctx.Restoring {
		statusStr = m.ctx.Spinner.View() + styleAccent.Render(restoringStatus(m.restoringProjects))
	} else if m.eco.refreshing > 0 {
		statusStr = m.ctx.Spinner.View() + styleAccent.Render(refreshingStatus(m.eco.refreshing, m.eco.restoring))
	} else if m.ctx.Saving && m.timeNow().Sub(m.savingSince) >= savingNoticeDelay {
		statusStr = m.ctx.Spinner.View() + styleAccent.Render(" saving...")
	} else if m.ctx.Reloading {
		statusStr = m.ctx.Spinner.View() + styleAccent.Render(" reloading...")
	} else if m.ctx.StatusLine != "" {
		s := styleGreen
		if m.ctx.StatusIsErr {
			s = styleRed
		}
		statusStr = s.Render(m.ctx.StatusLine)
		if m.ctx.LoadingDone < m.ctx.LoadingTotal {
			progress := fmt.Sprintf(" (%d/%d packages loaded)", m.ctx.LoadingDone, m.ctx.LoadingTotal)
			if style.Width(statusStr)+style.Width(progress) <= w {
				statusStr += styleSubtle.Render(progress)
			}
		}
	} else if m.ctx.LoadingDone < m.ctx.LoadingTotal {
		statusStr = m.ctx.Spinner.View() + styleAccent.Render(
			fmt.Sprintf(" loading packages... (%d/%d)", m.ctx.LoadingDone, m.ctx.LoadingTotal),
		)
	}

	busy := m.ctx.Restoring || m.eco.refreshing > 0 || m.ctx.Saving || m.ctx.Reloading || m.ctx.LoadingDone < m.ctx.LoadingTotal
	if !busy && m.updateVersion != "" && (m.ctx.StatusLine == "" || !m.ctx.StatusIsErr) {
		notice := fmt.Sprintf("guget %s available · guget self-update", m.updateVersion)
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

	statusStr = m.withScopeStrip(statusStr, w)
	statusStr = truncateStyled(statusStr, w)
	return styleFooterBar.
		Width(m.layoutWidth()).
		Render(statusStr + "\n" + keybinds)
}

// withScopeStrip right-aligns the ecosystem filter on the status row when
// the workspace has several ecosystems: "e/E show  all  [npm]  Go" in full,
// "e/E ‹npm› 2/4" when the status needs the room. An error keeps all of its
// room; the strip goes first.
func (m *App) withScopeStrip(status string, width int) string {
	if !m.multiEcosystem() || m.overlayActive() {
		return status
	}
	full, short := m.scopeStrips()
	statusW := style.Width(status)
	const gap = 2
	for _, strip := range []string{full, short} {
		if stripW := style.Width(strip); statusW+gap+stripW <= width {
			return status + strings.Repeat(" ", width-statusW-stripW) + strip
		}
	}
	if m.ctx.StatusIsErr && status != "" && !m.ctx.Restoring && m.eco.refreshing == 0 {
		return status
	}
	stripW := style.Width(short)
	if stripW+gap > width {
		return status
	}
	status = truncateStyled(status, width-stripW-gap)
	return status + strings.Repeat(" ", width-style.Width(status)-stripW) + short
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
