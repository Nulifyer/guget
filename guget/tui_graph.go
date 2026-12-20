package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nulifyer/guget/internal/graphdraw"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// T draws the project's resolved graph: layers are columns from left to
// right, the packages of a column stack in rows, and the cursor's lines
// are lit. A graph that fits opens whole; a larger one opens on a package
// with what is two hops from it each way.
const (
	graphDefaultHops = 2
	graphMaxHops     = 6
	// graphHopLimit stops a hop past the first that would bring a side of
	// a focus over this many packages.
	graphHopLimit = 150
	// A whole graph opens when it has at most graphWholeMax packages and
	// its drawing fits the overlay's width and graphWholeRows rows.
	graphWholeMax  = 200
	graphWholeRows = 80
	graphPanCols   = 8
	graphPanRows   = 4
	graphWheelRows = 3
	graphWheelCols = 6
)

// graphFocus is one view of T's history: the whole graph (node -1), or a
// package and how many hops each way.
type graphFocus struct {
	node, hops int
}

type graphLayoutKey struct {
	focus   graphFocus
	width   int
	version int
}

// graphView is T's drawn graph and where the user is in it.
type graphView struct {
	// base heads the title: the project, and "approximate" for a graph
	// guget estimated; "All Projects" for the workspace's graph.
	base       string
	src        *graphdraw.Graph
	nodes      []graphModelNode
	projects   int
	requiredBy []int
	requires   []int
	stack      []graphFocus
	cursor     int
	version    int

	lay    *graphdraw.Layout
	layKey graphLayoutKey

	x0, y0 int
	// follow brings the cursor into view at the next draw: after a key
	// moved it. Panning turns it off.
	follow bool
	// originX and originY are the terminal cell of the drawing's top-left
	// visible cell, as last drawn.
	originX, originY int
	areaW, areaH     int

	drag struct {
		active, moved  bool
		sx, sy, vx, vy int
	}
	finding bool
	query   string
	// note is a short exception for the caption, such as a find with no
	// match.
	note string
	// unread names the projects of a workspace graph whose graphs could
	// not be read.
	unread []string
	// vulnerable counts the packages the check found vulnerable; fixes
	// are their fix plans, by node, one per project that has the package.
	vulnerable int
	fixes      map[int][]graphFix
	// root is the workspace folder, for the files a fix names.
	root string
}

// graphFix is one vulnerable package's fix plan in one project.
type graphFix struct {
	// project names the project in a workspace graph; empty in one
	// project's.
	project string
	// file is the project's manifest relative to the workspace.
	file    string
	finding ecoTransitiveFinding
}

// newGraphView prepares src for T with the cursor on start: the whole
// graph opens when it fits width, else a focus on the cursor.
func newGraphView(src graphModel, start, width int) *graphView {
	gv := &graphView{src: &src.draw, nodes: src.nodes, projects: src.projects, follow: true}
	gv.requiredBy, gv.requires = gv.src.Degrees()
	if start < 0 || start >= len(src.nodes) {
		start = src.start()
	}
	gv.cursor = start
	if len(src.nodes) <= graphWholeMax {
		gv.stack = []graphFocus{{node: -1}}
		lay := gv.layout(width)
		if (lay.W <= width && lay.H <= graphWholeRows) || start < 0 {
			return gv
		}
	}
	gv.stack = []graphFocus{{node: start, hops: graphDefaultHops}}
	gv.lay = nil
	return gv
}

func (gv *graphView) top() graphFocus { return gv.stack[len(gv.stack)-1] }

// layout is the drawing of the current view at width, laid out once per
// view, width and set of marks.
func (gv *graphView) layout(width int) *graphdraw.Layout {
	key := graphLayoutKey{focus: gv.top(), width: width, version: gv.version}
	if gv.lay != nil && gv.layKey == key {
		return gv.lay
	}
	var v *graphdraw.View
	if f := gv.top(); f.node < 0 {
		v = graphdraw.Whole(gv.src)
	} else {
		v = graphdraw.Focus(gv.src, f.node, f.hops, graphHopLimit)
	}
	gv.lay, gv.layKey = graphdraw.New(v, graphdraw.Options{FitWidth: width}), key
	if v.Index(gv.cursor) < 0 && v.Focus >= 0 {
		gv.cursor = v.Orig[v.Focus]
	}
	return gv.lay
}

// setVulnerable marks the graph's vulnerable packages and keeps their fix
// plans.
func (gv *graphView) setVulnerable(nodes map[int]bool, fixes map[int][]graphFix) {
	gv.vulnerable = 0
	for i := range gv.src.Nodes {
		gv.src.Nodes[i].Alert = nodes[i]
		if nodes[i] {
			gv.vulnerable++
		}
	}
	gv.fixes = fixes
	gv.version++
}

// nextVulnerable moves the cursor to the next vulnerable package after it,
// or before it when back; one outside the view opens as a focus.
func (gv *graphView) nextVulnerable(back bool) bool {
	n := len(gv.src.Nodes)
	if gv.vulnerable == 0 || n == 0 {
		return false
	}
	step := 1
	if back {
		step = n - 1
	}
	for i, at := 0, gv.cursor; i < n; i++ {
		at = (at + step + n) % n
		if gv.src.Nodes[at].Alert {
			gv.goTo(at)
			return true
		}
	}
	return false
}

// goTo puts the cursor on node, opening a focus on it when the view does
// not have it.
func (gv *graphView) goTo(node int) {
	if gv.lay != nil && gv.lay.View().Index(node) >= 0 {
		gv.cursor = node
		gv.follow = true
		return
	}
	hops := graphDefaultHops
	if f := gv.top(); f.node >= 0 {
		hops = f.hops
	}
	gv.focus(node, hops)
}

// fixLines are the fix plans of the cursor's package at width.
func (gv *graphView) fixLines(node, width int) []string {
	// Projects whose plans read the same share one, under their names.
	type plan struct {
		projects []string
		lines    []string
	}
	var plans []plan
	for _, fix := range gv.fixes[node] {
		lines := transitiveFindingLines(fix.finding, fix.file, gv.root, width)
		key := strings.Join(lines, "\n")
		shared := false
		for i := range plans {
			if strings.Join(plans[i].lines, "\n") == key {
				plans[i].projects = append(plans[i].projects, fix.project)
				shared = true
				break
			}
		}
		if !shared {
			plans = append(plans, plan{projects: []string{fix.project}, lines: lines})
		}
	}
	var lines []string
	for _, p := range plans {
		if names := strings.Join(p.projects, ", "); names != "" {
			lines = append(lines, clipStyled(styleAccentBold.Render(names), max(1, width)))
		}
		lines = append(lines, p.lines...)
	}
	if len(lines) == 0 && node >= 0 && node < len(gv.src.Nodes) && gv.src.Nodes[node].Alert {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("not planned: T plans the first %d", ecoTransitivePlanLimit)))
	}
	return lines
}

// fixHeight is how many rows the fix plans take under the drawing: the
// longest plan, at most a third of the overlay; none without a plan.
func (gv *graphView) fixHeight(width, overlayH int) int {
	if gv.vulnerable == 0 {
		return 0
	}
	h := 1
	for node := range gv.src.Nodes {
		if gv.src.Nodes[node].Alert {
			h = max(h, len(gv.fixLines(node, width)))
		}
	}
	return min(h, max(1, overlayH/3))
}

func (gv *graphView) viewCursor() int {
	if gv.lay == nil {
		return -1
	}
	return gv.lay.View().Index(gv.cursor)
}

// focus opens node with hops each way, as the next view of the history.
func (gv *graphView) focus(node, hops int) {
	gv.stack = append(gv.stack, graphFocus{node: node, hops: hops})
	gv.cursor = node
	gv.follow = true
}

func (gv *graphView) back() bool {
	if len(gv.stack) < 2 {
		return false
	}
	gv.stack = gv.stack[:len(gv.stack)-1]
	gv.follow = true
	return true
}

func (gv *graphView) setHops(delta int) bool {
	f := gv.top()
	if f.node < 0 {
		return false
	}
	hops := min(graphMaxHops, max(1, f.hops+delta))
	if hops == f.hops {
		return false
	}
	gv.stack[len(gv.stack)-1].hops = hops
	gv.follow = true
	return true
}

func (gv *graphView) move(dx, dy int) {
	if gv.lay == nil {
		return
	}
	v := gv.lay.View()
	at := v.Index(gv.cursor)
	if at < 0 {
		return
	}
	gv.cursor = v.Orig[gv.lay.Move(at, dx, dy)]
	gv.follow = true
}

func (gv *graphView) pan(dx, dy int) {
	gv.x0 += dx
	gv.y0 += dy
	gv.follow = false
}

// clamp keeps the window over the drawing and, when follow is set, the
// cursor in view with a margin.
func (gv *graphView) clamp(w, h int) {
	lay := gv.lay
	if gv.follow {
		if at := gv.viewCursor(); at >= 0 {
			x, y, cw := lay.Rect(at)
			mx, my := min(4, w/4), min(2, h/4)
			if x < gv.x0+mx || x+cw > gv.x0+w-mx {
				if cw >= w {
					gv.x0 = x
				} else if x < gv.x0+mx {
					gv.x0 = x - mx
				} else {
					gv.x0 = x + cw - w + mx
				}
			}
			if y < gv.y0+my {
				gv.y0 = y - my
			} else if y >= gv.y0+h-my {
				gv.y0 = y - h + my + 1
			}
		}
		gv.follow = false
	}
	gv.x0 = max(0, min(gv.x0, lay.W-w))
	gv.y0 = max(0, min(gv.y0, lay.H-h))
}

// centre puts the cursor in the middle of the window.
func (gv *graphView) centre() {
	if at := gv.viewCursor(); at >= 0 {
		x, y, cw := gv.lay.Rect(at)
		gv.x0 = x + cw/2 - gv.areaW/2
		gv.y0 = y - gv.areaH/2
	}
}

// find moves to the first package whose name has query, a name equal to
// it first; one outside the view opens as a focus.
func (gv *graphView) find(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return false
	}
	best, rank := -1, 3
	for i, node := range gv.nodes {
		n := strings.ToLower(node.name)
		r := 3
		switch {
		case n == q:
			r = 0
		case strings.HasPrefix(n, q):
			r = 1
		case strings.Contains(n, q):
			r = 2
		}
		if r < rank {
			best, rank = i, r
		}
	}
	if best < 0 {
		return false
	}
	gv.goTo(best)
	return true
}

// graphGlyphs are the glyphs for this terminal: the legacy Windows console
// gets light square lines.
func graphGlyphs() graphdraw.Glyphs {
	g := graphdraw.DefaultGlyphs
	if legacyConsole {
		g.Heavy, g.Round = false, false
		g.Arrow = []rune(glyph(string(g.Arrow)))[0]
		g.Cycle = []rune(glyph(string(g.Cycle)))[0]
	}
	return g
}

func graphStyle(c graphdraw.Class) style.Style {
	switch c {
	case graphdraw.ClassLineDim:
		return styleBorder
	case graphdraw.ClassLine, graphdraw.ClassDim:
		return styleMuted
	case graphdraw.ClassLineOut:
		return styleCyan
	case graphdraw.ClassLineIn, graphdraw.ClassCursorVersion:
		return styleAccent
	case graphdraw.ClassCursor:
		return styleAccentBold
	case graphdraw.ClassNameDirect:
		return styleTextBold
	case graphdraw.ClassVersion:
		return styleSubtle
	case graphdraw.ClassCycle:
		return styleYellow
	case graphdraw.ClassAlert:
		return styleRed
	}
	return styleText
}

// renderCells styles a row of cells, one style per run of a class.
func renderCells(row []graphdraw.Cell) string {
	var b strings.Builder
	for i := 0; i < len(row); {
		j := i
		var run []rune
		for j < len(row) && row[j].Class == row[i].Class {
			run = append(run, row[j].Rune)
			j++
		}
		if row[i].Class == graphdraw.ClassNone {
			b.WriteString(string(run))
		} else {
			b.WriteString(graphStyle(row[i].Class).Render(string(run)))
		}
		i = j
	}
	return b.String()
}

// graphTitle is the overlay's title with what the view shows.
func (gv *graphView) graphTitle() string {
	f, name := gv.top(), ""
	if f.node >= 0 {
		name = gv.nodes[f.node].name
	}
	return graphTitleFor(gv.base, gv.lay.View(), gv.projects, name, f.hops)
}

// graphTitleFor is a drawing's title: base, then what v shows, "App ·
// Serilog · 2 hops · 14 of 120" for a focus on a package, "All Projects ·
// 3 projects · 120 packages" for a whole graph.
func graphTitleFor(base string, v *graphdraw.View, projects int, focus string, hops int) string {
	if v.Focus >= 0 {
		word := fmt.Sprintf("%d hops", hops)
		if hops == 1 {
			word = "1 hop"
		}
		return fmt.Sprintf("%s · %s · %s · %d of %d", base, focus, word, v.Len(), v.Total)
	}
	if projects > 0 {
		return fmt.Sprintf("%s · %s · %s", base, plural(projects, "project"), plural(v.Total-projects, "package"))
	}
	return fmt.Sprintf("%s · %s", base, plural(v.Total, "package"))
}

func (gv *graphView) shortLabel(i int) (string, string) {
	n := gv.src.Nodes[i]
	return n.Name, n.Version
}

// caption is the line under the drawing: the cursor's name and counts,
// then exceptions.
func (gv *graphView) caption(width int, checking string) string {
	sep := styleMuted.Render(" · ")
	var parts []string
	if gv.finding {
		parts = append(parts, styleAccentBold.Render("/")+styleText.Render(gv.query)+styleAccent.Render("_"))
	} else if gv.cursor >= 0 {
		name, ver := gv.shortLabel(gv.cursor)
		head := styleAccentBold.Render(name)
		if ver != "" {
			head += " " + styleAccent.Render(ver)
		}
		if gv.src.Nodes[gv.cursor].Alert {
			head += " " + styleRed.Render(glyph(statusGlyphs[model.StatusVulnerable].icon)+" vulnerable")
		}
		parts = append(parts, head)
		if node := gv.nodes[gv.cursor]; gv.projects > 0 && node.kind != graphKindProject {
			parts = append(parts, styleText.Render(fmt.Sprintf("in %s", plural(len(node.in), "project"))))
		}
		if gv.requiredBy[gv.cursor] > 0 {
			parts = append(parts, styleAccent.Render(fmt.Sprintf("required by %d", gv.requiredBy[gv.cursor])))
		}
		parts = append(parts, styleCyan.Render(fmt.Sprintf("requires %d", gv.requires[gv.cursor])))
	}
	if gv.note != "" {
		parts = append(parts, styleYellow.Render(gv.note))
	}
	if len(gv.unread) > 0 {
		parts = append(parts, styleYellow.Render(fmt.Sprintf("%d unread", len(gv.unread))))
	}
	v := gv.lay.View()
	if v.Hidden > 0 {
		word := "not drawn"
		if v.Focus < 0 {
			word = "closing cycles"
		}
		parts = append(parts, styleMuted.Render(fmt.Sprintf("%d %s", v.Hidden, word)))
	}
	if v.Capped {
		parts = append(parts, styleYellow.Render("hops capped"))
	}
	if more := gv.offView(); more != "" {
		parts = append(parts, styleYellow.Render("more "+more))
	}
	if checking != "" {
		parts = append(parts, checking)
	} else if gv.vulnerable > 0 {
		parts = append(parts, styleRed.Render(fmt.Sprintf("%d vulnerable", gv.vulnerable)))
	}
	return truncateStyled(strings.Join(parts, sep), width)
}

// offView is how far the drawing runs past the window: "←4 →30 ↓12".
func (gv *graphView) offView() string {
	var out []string
	if gv.x0 > 0 {
		out = append(out, fmt.Sprintf("←%d", gv.x0))
	}
	if r := gv.lay.W - gv.x0 - gv.areaW; r > 0 {
		out = append(out, fmt.Sprintf("→%d", r))
	}
	if gv.y0 > 0 {
		out = append(out, fmt.Sprintf("↑%d", gv.y0))
	}
	if r := gv.lay.H - gv.y0 - gv.areaH; r > 0 {
		out = append(out, fmt.Sprintf("↓%d", r))
	}
	return strings.Join(out, " ")
}

// headLine is the column headings over the window: "required by",
// "requires · 2"; they stay while the drawing scrolls.
func (gv *graphView) headLine(width int) string {
	v := gv.lay.View()
	row := []rune(strings.Repeat(" ", width))
	for k, h := range v.Heads {
		x := gv.lay.HeadX(k) - gv.x0
		for _, r := range h {
			if x >= 0 && x < width {
				row[x] = r
			}
			x++
		}
	}
	return styleMuted.Render(strings.TrimRight(string(row), " "))
}

// handleKey is a key in the drawn graph; it reports whether it used it.
func (gv *graphView) handleKey(key string, k ui.Key) bool {
	if gv.finding {
		switch key {
		case "esc":
			gv.finding, gv.query = false, ""
		case "enter":
			gv.finding = false
			if !gv.find(gv.query) {
				gv.note = "no match"
			}
			gv.query = ""
		case "backspace":
			if r := []rune(gv.query); len(r) > 0 {
				gv.query = string(r[:len(r)-1])
			}
		default:
			if k.Mod&(ui.ModCtrl|ui.ModAlt) != 0 {
				break
			}
			if k.Text != "" {
				gv.query += k.Text
			} else if utf8.RuneCountInString(key) == 1 {
				gv.query += key
			}
		}
		return true
	}
	gv.note = ""
	switch key {
	case "up", "k":
		gv.move(0, -1)
	case "down", "j":
		gv.move(0, 1)
	case "left", "h":
		gv.move(-1, 0)
	case "right", "l":
		gv.move(1, 0)
	case "shift+up", "K":
		gv.pan(0, -graphPanRows)
	case "shift+down", "J":
		gv.pan(0, graphPanRows)
	case "shift+left", "H":
		gv.pan(-graphPanCols, 0)
	case "shift+right", "L":
		gv.pan(graphPanCols, 0)
	case "pgup":
		gv.pan(0, -max(1, gv.areaH-2))
	case "pgdown":
		gv.pan(0, max(1, gv.areaH-2))
	case "home":
		gv.x0, gv.follow = 0, false
	case "end":
		gv.x0, gv.follow = gv.lay.W, false
	case "enter":
		if gv.cursor >= 0 {
			hops := graphDefaultHops
			if f := gv.top(); f.node >= 0 {
				hops = f.hops
			}
			if f := gv.top(); f.node != gv.cursor || f.hops != hops {
				gv.focus(gv.cursor, hops)
			}
		}
	case "+", "=":
		if !gv.setHops(1) && gv.top().node < 0 && gv.cursor >= 0 {
			gv.focus(gv.cursor, 1)
		}
	case "-":
		gv.setHops(-1)
	case "backspace":
		gv.back()
	case "c":
		gv.centre()
	case "n":
		gv.nextVulnerable(false)
	case "N":
		gv.nextVulnerable(true)
	case "/":
		gv.finding, gv.query = true, ""
	default:
		return false
	}
	return true
}

// graphMouse is the pointer over the drawing: drag pans it as a map,
// a click selects a package and a click on the cursor focuses it, and the
// wheel scrolls (sideways with shift, or a sideways wheel).
func (s *depTreeOverlay) graphMouse(event ui.MouseEvent) ui.Effect {
	gv := s.gv
	if !s.active || gv == nil || gv.lay == nil {
		return nil
	}
	m := event.Mouse()
	switch event.(type) {
	case ui.MouseClick:
		if m.Button == ui.MouseLeft {
			gv.drag.active, gv.drag.moved = true, false
			gv.drag.sx, gv.drag.sy, gv.drag.vx, gv.drag.vy = m.X, m.Y, gv.x0, gv.y0
		}
	case ui.MouseDrag:
		if gv.drag.active {
			dx, dy := m.X-gv.drag.sx, m.Y-gv.drag.sy
			if dx != 0 || dy != 0 {
				gv.drag.moved = true
			}
			gv.x0, gv.y0 = gv.drag.vx-dx, gv.drag.vy-dy
			gv.follow = false
		}
	case ui.MouseRelease:
		if gv.drag.active && !gv.drag.moved {
			at := gv.lay.NodeAt(m.X-gv.originX+gv.x0, m.Y-gv.originY+gv.y0)
			if at >= 0 {
				node := gv.lay.View().Orig[at]
				if node == gv.cursor {
					gv.handleKey("enter", ui.Key{Code: ui.KeyEnter})
				} else {
					gv.cursor = node
				}
			}
		}
		gv.drag.active = false
	case ui.MouseWheel:
		switch {
		case m.Button == ui.MouseWheelLeft || (m.Shift && m.Button == ui.MouseWheelUp):
			gv.pan(-graphWheelCols, 0)
		case m.Button == ui.MouseWheelRight || (m.Shift && m.Button == ui.MouseWheelDown):
			gv.pan(graphWheelCols, 0)
		case m.Button == ui.MouseWheelUp:
			gv.pan(0, -graphWheelRows)
		case m.Button == ui.MouseWheelDown:
			gv.pan(0, graphWheelRows)
		}
	}
	return nil
}

// renderGraph is the overlay with the drawn graph.
func (s *depTreeOverlay) renderGraph() string {
	gv := s.gv
	overlayW, overlayH := s.app.depTreeOverlaySize()
	innerW := overlayW - 6
	fixH := gv.fixHeight(innerW, overlayH)
	areaH := max(1, overlayH-5)
	if fixH > 0 {
		areaH = max(1, areaH-fixH-1)
	}
	lay := gv.layout(innerW)
	gv.areaW, gv.areaH = innerW, areaH
	gv.clamp(innerW, areaH)
	checking := ""
	if s.pending {
		checking = s.app.ctx.Spinner.View() + " " + styleMuted.Render("checking vulnerabilities")
	}
	lines := []string{
		overlayTitleLine(gv.graphTitle(), innerW),
		styleBorder.Render(strings.Repeat("─", innerW)),
		gv.headLine(innerW),
	}
	for _, row := range lay.Render(gv.x0, gv.y0, innerW, areaH, gv.viewCursor(), graphGlyphs()) {
		lines = append(lines, strings.TrimRight(renderCells(row), " "))
	}
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
		gv.caption(innerW, checking),
	)
	if fixH > 0 {
		fix := gv.fixLines(gv.cursor, innerW)
		if len(fix) > fixH {
			fix = append(fix[:fixH-1], styleMuted.Render(fmt.Sprintf("… %d more lines", len(fix)-fixH+1)))
		}
		lines = append(lines, "")
		lines = append(lines, fix...)
		for range fixH - len(fix) {
			lines = append(lines, "")
		}
	}
	box := styleOverlay.Width(overlayW).Render(strings.Join(lines, "\n"))
	left := imax(0, (s.app.ctx.Width-style.Width(box))/2)
	top := imax(0, (s.app.overlayHeight()-style.Height(box))/2)
	gv.originX, gv.originY = left+overlayContentX, top+overlayContentY+3
	area := mouseRect{x: overlayContentX, y: overlayContentY + 3, w: innerW, h: areaH}
	regions := []mouseRegion{
		overlayCloseRegion(overlayW, s.HandleKey),
		{rect: area, drag: s.graphMouse, wheel: s.graphMouse},
	}
	return s.centerOverlayInteractive(box, regions)
}

func (s *depTreeOverlay) graphFooterKeys() []kv {
	if s.gv.finding {
		return []kv{{"enter", "find"}, {"esc", "cancel"}}
	}
	keys := []kv{{"↑↓←→", "move"}, {"enter", "focus"}, {"+ -", "hops"}, {"bksp", "back"}, {"HJKL", "pan"}, {"/", "find"}}
	if s.gv.vulnerable > 0 {
		keys = append(keys, kv{"n", "next vulnerable"})
	}
	return append(keys, kv{"esc", "close"})
}

// showGraph is whether the overlay draws the graph rather than text.
func (s *depTreeOverlay) showGraph() bool {
	return s.gv != nil && !s.loading && s.err == nil
}
