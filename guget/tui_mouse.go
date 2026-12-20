package main

import (
	"fmt"
	ui "github.com/nulifyer/guget/internal/ui"
	"strings"
)

// mouseRect is a zero-based terminal-cell rectangle. The same layout values
// that size the rendered panels produce these rectangles, keeping pointer hit
// tests aligned with the view the user saw.
type mouseRect struct {
	x, y int
	w, h int
}

func (r mouseRect) contains(x, y int) bool {
	return r.w > 0 && r.h > 0 &&
		x >= r.x && x < r.x+r.w &&
		y >= r.y && y < r.y+r.h
}

type mouseHandler func(event ui.MouseEvent) ui.Effect

// mouseRegion describes one explicit interaction in the rendered frame.
// Regions are checked in order, so links and buttons can take precedence over
// broader row and panel targets.
type mouseRegion struct {
	rect  mouseRect
	click mouseHandler
	wheel mouseHandler
	// drag, when set, takes a left press in the region and then every
	// drag and the release, wherever the pointer goes, until the release.
	drag mouseHandler
}

// mouseLayout is an immutable snapshot captured by View. The terminal runtime invokes
// OnMouse for that rendered view, so resize or overlay changes cannot make an
// event use geometry from a different frame.
type mouseLayout struct {
	modal               bool
	captured            bool
	width, height       int
	sessionID           int
	workspaceGeneration int
	projectPath         string
	projectPaths        []string
	packageNames        []string
	modalKind           string
	modalSession        int

	projects mouseRect
	packages mouseRect
	detail   mouseRect
	log      mouseRect

	projectScroll int
	packageScroll int
	regions       []mouseRegion
}

type mouseInputMsg struct {
	event  ui.MouseEvent
	layout mouseLayout
}

func (m *App) activeMouseSessionID() int {
	for _, overlay := range m.overlays() {
		if overlay.IsActive() {
			if session, ok := overlay.(interface{ mouseSessionID() int }); ok {
				return session.mouseSessionID()
			}
		}
	}
	return 0
}

func (m *App) bindMouse(v *ui.Frame, layout mouseLayout) {
	if !m.mouse {
		return
	}
	layout.captured = true
	layout.width, layout.height = m.ctx.Width, m.ctx.Height
	layout.sessionID = m.activeMouseSessionID()
	layout.workspaceGeneration = m.workspaceGeneration
	layout.projectPath = m.selectedItemKey()
	if !layout.modal {
		for _, item := range m.projects.items {
			layout.projectPaths = append(layout.projectPaths, itemKey(item))
		}
		for _, row := range m.packages.rows {
			layout.packageNames = append(layout.packageNames, row.name)
		}
	}
	// OSC 8 links are discovered from the final rendered frame, after panel
	// joins, viewport scrolling, centering, and safety trimming. This keeps link
	// hit targets aligned without teaching every renderer about absolute cells.
	if layout.modal {
		if o := m.activeOverlay(); o != nil {
			layout.modalKind = fmt.Sprintf("%T", o)
			layout.modalSession = o.InstanceID()
		}
	}
	layout.regions = append(linkMouseRegions(v.Content), layout.regions...)
	v.MouseMode = ui.MouseModeCellMotion
	v.OnMouse = func(event ui.MouseEvent) ui.Effect {
		input := mouseInputMsg{event: event, layout: layout}
		// The runtime dispatches this callback on the event loop. Apply the
		// input before the next key; only its resulting work is asynchronous.
		return m.HandleEvent(input)
	}
}

func (m *App) mainMouseLayout(leftW, midW, rightW int) mouseLayout {
	if m.compactLogs() {
		return mouseLayout{log: mouseRect{w: m.layoutWidth(), h: m.logOuterHeight()}}
	}
	bodyH := m.bodyOuterHeight()
	layout := mouseLayout{
		projects:      mouseRect{x: 0, y: 0, w: leftW, h: bodyH},
		packages:      mouseRect{x: leftW, y: 0, w: midW, h: bodyH},
		detail:        mouseRect{x: leftW + midW, y: 0, w: rightW, h: bodyH},
		projectScroll: m.projects.scroll,
		packageScroll: m.packages.scroll,
	}
	if m.ctx.ShowLogs {
		layout.log = mouseRect{x: 0, y: bodyH, w: m.layoutWidth(), h: m.logOuterHeight()}
	}

	columns := m.packageColumns(midW)
	headerX := leftW + 2         // panel border + horizontal padding
	panelEnd := leftW + midW - 1 // exclude the right border
	packageHeaderW := 2 + columns.nameW
	_, directionOffset := packageSortHeader(m.packages.sortMode, m.packages.sortDir)
	directionX := headerX + 2 + directionOffset // two leading cells before "Package"
	if directionX < headerX+packageHeaderW && directionX < panelEnd {
		layout.regions = append(layout.regions, mouseRegion{
			rect: mouseRect{x: directionX, y: 1, w: 1, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				m.focus = focusPackages
				m.reversePackageSort()
				return nil
			},
		})
	}
	visiblePackageW := packageHeaderW
	if headerX+visiblePackageW > panelEnd {
		visiblePackageW = panelEnd - headerX
	}
	if visiblePackageW > 0 {
		layout.regions = append(layout.regions, mouseRegion{
			rect: mouseRect{x: headerX, y: 1, w: visiblePackageW, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				m.focus = focusPackages
				m.cyclePackageSort()
				return nil
			},
		})
	}
	headerX += packageHeaderW

	addSortRegion := func(width int, mode packageSortMode) {
		visibleW := width
		if headerX+visibleW > panelEnd {
			visibleW = panelEnd - headerX
		}
		if visibleW > 0 {
			layout.regions = append(layout.regions, mouseRegion{
				rect: mouseRect{x: headerX, y: 1, w: visibleW, h: 1},
				click: func(ui.MouseEvent) ui.Effect {
					m.focus = focusPackages
					m.setPackageSort(mode)
					return nil
				},
			})
		}
		headerX += width
	}
	addSortRegion(columns.currentW, sortByCurrent)
	if columns.showAvail {
		addSortRegion(columns.availableW, sortByAvailable)
	}
	if columns.showSource {
		addSortRegion(columns.sourceW, sortBySource)
	}
	return layout
}

func (l mouseLayout) panelAt(x, y int) (focusPanel, bool) {
	switch {
	case l.projects.contains(x, y):
		return focusProjects, true
	case l.packages.contains(x, y):
		return focusPackages, true
	case l.detail.contains(x, y):
		return focusDetail, true
	case l.log.contains(x, y):
		return focusLog, true
	default:
		return 0, false
	}
}

func (l mouseLayout) projectIndexAt(x, y, total int) (int, bool) {
	if !l.projects.contains(x, y) {
		return 0, false
	}
	// Border, title, and divider occupy rows 0, 1, and 2. Project items
	// then occupy three rows each: title, description, and spacing.
	localY := y - l.projects.y
	if localY < 3 || localY >= l.projects.h-1 {
		return 0, false
	}
	index := l.projectScroll + (localY-3)/3
	return index, index >= 0 && index < total
}

func (l mouseLayout) packageIndexAt(x, y, total int) (int, bool) {
	if !l.packages.contains(x, y) {
		return 0, false
	}
	// Border, header, and divider occupy rows 0, 1, and 2. Every package
	// after that is one terminal row.
	localY := y - l.packages.y
	if localY < 3 || localY >= l.packages.h-1 {
		return 0, false
	}
	index := l.packageScroll + localY - 3
	return index, index >= 0 && index < total
}

func (m *App) handleMouse(input mouseInputMsg) ui.Effect {
	switch input.event.(type) {
	case ui.MouseDrag, ui.MouseRelease:
		capture := m.mouseCapture
		if _, released := input.event.(ui.MouseRelease); released {
			m.mouseCapture = nil
		}
		if capture != nil {
			return capture(input.event)
		}
		return nil
	}
	m.rememberFocusOutsideLog()
	if input.layout.captured {
		if input.layout.width != m.ctx.Width || input.layout.height != m.ctx.Height {
			return nil
		}
		if input.layout.modal != m.anyOverlayActive() || input.layout.sessionID != m.activeMouseSessionID() {
			return nil
		}
		if !input.layout.modal {
			if input.layout.workspaceGeneration != m.workspaceGeneration || input.layout.projectPath != m.selectedItemKey() {
				return nil
			}
		}
	}

	if m.terminalTooSmall() {
		return nil
	}
	if !input.layout.modal && m.anyOverlayActive() {
		return nil
	}
	if input.layout.modalKind != "" {
		o := m.activeOverlay()
		if o == nil || fmt.Sprintf("%T", o) != input.layout.modalKind || o.InstanceID() != input.layout.modalSession {
			return nil
		}
	}
	for _, region := range input.layout.regions {
		event := input.event.Mouse()
		if !region.rect.contains(event.X, event.Y) {
			continue
		}
		switch input.event.(type) {
		case ui.MouseClick:
			if event.Button == ui.MouseLeft && region.drag != nil {
				m.mouseCapture = region.drag
				return region.drag(input.event)
			}
			if event.Button == ui.MouseLeft && region.click != nil {
				return region.click(input.event)
			}
		case ui.MouseWheel:
			if region.wheel != nil {
				return region.wheel(input.event)
			}
		}
	}

	// Modal overlays own input. Main-screen clicks must never pass through an
	// overlay and trigger a package or project selection underneath it.
	if input.layout.modal {
		return nil
	}

	event := input.event.Mouse()
	target, ok := input.layout.panelAt(event.X, event.Y)
	if !ok {
		return nil
	}

	switch input.event.(type) {
	case ui.MouseClick:
		if event.Button != ui.MouseLeft {
			return nil
		}
		m.focus = target
		switch target {
		case focusProjects:
			total := len(m.projects.items)
			if input.layout.captured {
				total = len(input.layout.projectPaths)
			}
			if index, ok := input.layout.projectIndexAt(event.X, event.Y, total); ok {
				if !input.layout.captured {
					m.selectProjectIndex(index)
				} else {
					path := input.layout.projectPaths[index]
					for i, item := range m.projects.items {
						if itemKey(item) == path {
							m.selectProjectIndex(i)
							break
						}
					}
				}
			}
		case focusPackages:
			total := len(m.packages.rows)
			if input.layout.captured {
				total = len(input.layout.packageNames)
			}
			if index, ok := input.layout.packageIndexAt(event.X, event.Y, total); ok {
				if !input.layout.captured {
					m.selectPackageIndex(index)
				} else {
					name := input.layout.packageNames[index]
					if index < len(m.packages.rows) && m.packages.rows[index].name == name {
						m.selectPackageIndex(index)
						break
					}
					for i, row := range m.packages.rows {
						if strings.EqualFold(row.name, name) {
							m.selectPackageIndex(i)
							break
						}
					}
				}
			}
		}

	case ui.MouseWheel:
		switch target {
		case focusProjects:
			switch event.Button {
			case ui.MouseWheelUp:
				m.moveProjectCursor(-1)
			case ui.MouseWheelDown:
				m.moveProjectCursor(1)
			}
		case focusPackages:
			switch event.Button {
			case ui.MouseWheelUp:
				m.movePackageCursor(-1)
			case ui.MouseWheelDown:
				m.movePackageCursor(1)
			}
		case focusDetail:
			var cmd ui.Effect
			m.detail.vp, cmd = m.detail.vp.Update(input.event)
			return cmd
		case focusLog:
			if m.ctx.ShowLogs {
				var cmd ui.Effect
				m.log.vp, cmd = m.log.vp.Update(input.event)
				return cmd
			}
		}
	}
	return nil
}

func keyMouseHandler(handle func(ui.KeyEvent) ui.Effect, code rune) mouseHandler {
	return func(ui.MouseEvent) ui.Effect {
		return handle(ui.KeyPress(ui.Key{Code: code}))
	}
}

func verticalWheelHandler(handle func(ui.KeyEvent) ui.Effect) mouseHandler {
	return func(event ui.MouseEvent) ui.Effect {
		var code rune
		switch event.Mouse().Button {
		case ui.MouseWheelUp:
			code = ui.KeyUp
		case ui.MouseWheelDown:
			code = ui.KeyDown
		default:
			return nil
		}
		return handle(ui.KeyPress(ui.Key{Code: code}))
	}
}

func (m *App) selectProjectIndex(index int) {
	if index < 0 || index >= len(m.projects.items) {
		return
	}
	changed := index != m.projects.cursor
	m.projects.cursor = index
	m.clampProjectOffset()
	if !changed {
		return
	}
	m.packages.cursor = 0
	m.packages.scroll = 0
	m.packages.atTop = true
	m.rebuildPackageRows()
	m.refreshDetail()
}

// selectedRowRefusal explains why a NuGet-only package action does not
// apply to the selected row, or "".
func (m *App) selectedRowRefusal(action string) string {
	if m.packages.cursor < 0 || m.packages.cursor >= len(m.packages.rows) {
		return ""
	}
	return m.ecoRefusal(m.packages.rows[m.packages.cursor], action)
}

// selectedEcoRow is the selected row when it belongs to an ecosystem other
// than NuGet.
func (m *App) selectedEcoRow() (packageRow, bool) {
	if m.packages.cursor < 0 || m.packages.cursor >= len(m.packages.rows) {
		return packageRow{}, false
	}
	row := m.packages.rows[m.packages.cursor]
	return row, row.eco != nil
}

func (m *App) moveProjectCursor(delta int) {
	if len(m.projects.items) == 0 {
		return
	}
	index := m.projects.cursor + delta
	if index < 0 {
		index = 0
	}
	if index >= len(m.projects.items) {
		index = len(m.projects.items) - 1
	}
	m.selectProjectIndex(index)
}

func (m *App) selectPackageIndex(index int) {
	if index < 0 || index >= len(m.packages.rows) || m.packages.rows[index].rule != nil {
		return
	}
	changed := index != m.packages.cursor
	m.packages.cursor = index
	m.packages.atTop = false
	m.clampOffset()
	if changed {
		m.refreshDetail()
	}
}

func (m *App) movePackageCursor(delta int) {
	if len(m.packages.rows) == 0 {
		return
	}
	index := m.packages.cursor + delta
	if index < 0 {
		index = 0
	}
	if index >= len(m.packages.rows) {
		index = len(m.packages.rows) - 1
	}
	direction := 1
	if delta < 0 {
		direction = -1
	}
	m.selectPackageIndex(m.selectableRow(index, direction))
}
