package main

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/graphdraw"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/remediation"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// T draws the project's resolved graph: layers are columns from left to
// right, the packages of a column stack in rows, and the cursor's lines
// are lit. Names are drawn whole and the drawing pans. It always shows the
// whole graph: keys and clicks select in it and move over it.
const (
	// graphSyncLayout is the most packages a graph may have to be laid out
	// again between two frames; a larger one is laid out off the event
	// loop while the last drawing stays. The first drawing is laid out
	// while T loads.
	graphSyncLayout = 100
	graphPanCols    = 8
	graphPanRows    = 4
	graphWheelRows  = 3
	graphWheelCols  = 6
)

// graphLayoutMsg carries the graph laid out off the event loop, with the
// marks of version.
type graphLayoutMsg struct {
	requestID int
	version   int
	lay       *graphdraw.Layout
}

// graphView is T's drawn graph and where the user is in it.
type graphView struct {
	// base heads the title: the project and its graph's graphQuality;
	// "All Projects" for the workspace's graph.
	base       string
	src        *graphdraw.Graph
	nodes      []graphModelNode
	projects   int
	requiredBy []int
	requires   []int
	// cursor is the selected node, or -1 until the user selects one.
	cursor int
	// version counts the changes of the graph's marks; layVersion is the
	// one lay draws.
	version    int
	lay        *graphdraw.Layout
	layVersion int
	// laying is set while pending is laid out off the event loop; lay is
	// the last drawing until then.
	laying  bool
	pending int

	x0, y0 int
	// follow brings the cursor into view at the next draw: after a key
	// moved it. Panning turns it off.
	follow bool
	// jumped has follow bring the cursor to the middle rather than just
	// into view: it went somewhere other than the next package over.
	jumped bool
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
	// problem says what one project's graph lacks (graphProblem); partial
	// counts the projects of a workspace graph whose graphs lack something.
	problem string
	partial int
	// vulnerable counts the packages the check found vulnerable; fixes
	// are their fix plans, by node, one per project that has the package.
	vulnerable int
	fixes      map[int][]graphFix
	// declared are the vulnerable packages a project declares itself, which
	// have no fix plan; moves say what the package list can do for them.
	declared map[int]bool
	moves    []declaredMove
	// declares reports whether a project drawn declares a package, so that
	// u in the package list moves it and u here does not (graphDeclares).
	declares func(id ecosystem.ID, name string) bool
	// root is the workspace folder, for the files a fix names.
	root string
}

// graphFix is one vulnerable package's fix plan in one project.
type graphFix struct {
	// project names the project in a workspace graph; empty in one
	// project's.
	project string
	// command is the guget update that u stands for.
	command string
	finding ecoTransitiveFinding
}

// newGraphView prepares src for T with the cursor on start, or on nothing
// when that is -1, and lays it out. It runs off the event loop, while T
// loads.
func newGraphView(src graphModel, start int) *graphView {
	gv := &graphView{src: &src.draw, nodes: src.nodes, projects: src.projects, follow: true, jumped: true}
	gv.requiredBy, gv.requires = gv.src.Degrees()
	for i, n := range gv.src.Nodes {
		if n.Alert {
			if gv.declared == nil {
				gv.declared = map[int]bool{}
			}
			gv.declared[i] = true
			gv.vulnerable++
		}
	}
	gv.cursor = start
	gv.layout()
	return gv
}

// layout is the drawing with the current marks; while a large graph is
// laid out off the event loop, the last drawing.
func (gv *graphView) layout() *graphdraw.Layout {
	if gv.lay == nil || gv.layVersion != gv.version && !(gv.laying && gv.pending == gv.version) {
		gv.laying = false
		gv.lay, gv.layVersion = graphdraw.New(graphdraw.Whole(gv.src), graphdraw.Options{}), gv.version
	}
	return gv.lay
}

// startLayout is the work that lays the graph out again off the event loop,
// after its marks changed, when it is too large to lay out between frames; nil otherwise.
func (s *depTreeOverlay) startLayout() ui.Effect {
	gv := s.gv
	if gv == nil || gv.lay == nil {
		return nil
	}
	version := gv.version
	if gv.layVersion == version || gv.laying && gv.pending == version || len(gv.nodes) <= graphSyncLayout {
		return nil
	}
	// Whole copies the nodes, so the marks may change meanwhile.
	v := graphdraw.Whole(gv.src)
	gv.laying, gv.pending = true, version
	id := s.requestID
	return func() ui.Event {
		return graphLayoutMsg{requestID: id, version: version, lay: graphdraw.New(v, graphdraw.Options{})}
	}
}

// handleGraphLayout shows the graph laid out off the event loop, unless
// its marks changed again.
func (s *depTreeOverlay) handleGraphLayout(msg graphLayoutMsg) {
	gv := s.gv
	if !s.active || gv == nil || msg.requestID != s.requestID || !gv.laying || gv.pending != msg.version {
		return
	}
	gv.laying = false
	if msg.version == gv.version {
		gv.lay, gv.layVersion = msg.lay, msg.version
		// A jump brought the cursor into view on the old drawing; it does
		// so again on the new one.
		gv.follow = true
	}
}

// setVulnerable marks the graph's vulnerable packages and keeps their fix
// plans.
func (gv *graphView) setVulnerable(nodes map[int]bool, fixes map[int][]graphFix) {
	gv.vulnerable = 0
	for i := range gv.src.Nodes {
		gv.src.Nodes[i].Alert = nodes[i] || gv.declared[i]
		if gv.src.Nodes[i].Alert {
			gv.vulnerable++
		}
	}
	gv.fixes = fixes
	gv.version++
}

// nextVulnerable moves the cursor to the next vulnerable package after it,
// or before it when back.
func (gv *graphView) nextVulnerable(back bool) bool {
	n := len(gv.src.Nodes)
	if gv.vulnerable == 0 || n == 0 {
		return false
	}
	step := 1
	if back {
		step = n - 1
	}
	at := gv.cursor
	if at < 0 && back {
		at = 0 // so that the last one comes first
	}
	for range n {
		at = (at + step + n) % n
		if gv.src.Nodes[at].Alert {
			gv.goTo(at)
			return true
		}
	}
	return false
}

// goTo puts the cursor on node, in the middle of the window.
func (gv *graphView) goTo(node int) {
	gv.cursor = node
	gv.follow, gv.jumped = true, true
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
		command := fix.command
		if gv.declaresIt(node) {
			command = ""
		}
		lines := transitiveFindingLines(fix.finding, command, gv.root, width)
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
	if gv.declared[node] || len(plans) > 0 && gv.declaresIt(node) {
		lines = append(lines, styleMuted.Render("declared: "+gv.declaredAdvice(node)))
	}
	if len(lines) == 0 && node >= 0 && node < len(gv.src.Nodes) && gv.src.Nodes[node].Alert {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("not planned: T plans the first %d", ecoTransitivePlanLimit)))
	}
	return lines
}

// declaresIt reports whether a project drawn declares node's package, at
// this version or another.
func (gv *graphView) declaresIt(node int) bool {
	n := gv.nodes[node]
	return n.kind == graphKindDirect || gv.declares != nil && gv.declares(n.ecosystem, n.name)
}

// fixable reports whether u fixes the cursor's package in some project.
func (gv *graphView) fixable() bool {
	return gv.cursor >= 0 && !gv.declaresIt(gv.cursor) &&
		slices.ContainsFunc(gv.fixes[gv.cursor], func(f graphFix) bool { return remediation.Usable(f.finding.steps) != nil })
}

// declaredAdvice says how to move a package that projects declare: for a
// vulnerable one, the easiest way any of them has.
func (gv *graphView) declaredAdvice(node int) string {
	if !gv.declared[node] {
		return "its row in the package list moves it"
	}
	n, by, known := gv.nodes[node], moveNone, false
	for _, move := range gv.moves {
		if move.ecosystem == n.ecosystem && samePackage(n.ecosystem, n.name, move.name) {
			by, known = max(by, move.by), true
		}
	}
	switch {
	case !known || by == moveUpdate:
		return "u in the package list updates it"
	case by == moveAsk:
		return "u in the package list asks to move its pin"
	case by == moveByHand:
		return "edit its range by hand"
	case by == movePick:
		return "v in the package list picks a newer version"
	case by == moveUnknown:
		return "newer versions not known"
	case by == moveReadOnly:
		return "read-only here"
	}
	return "no newer version"
}

// fixHeight is how many rows the cursor's fix plans take under the
// drawing, at most a third of the overlay; none when it has none, so the
// drawing has the room.
func (gv *graphView) fixHeight(width, overlayH int) int {
	if gv.vulnerable == 0 {
		return 0
	}
	return min(len(gv.fixLines(gv.cursor, width)), max(1, overlayH/3))
}

func (gv *graphView) viewCursor() int {
	if gv.lay == nil {
		return -1
	}
	return gv.lay.View().Index(gv.cursor)
}

func (gv *graphView) move(dx, dy int) {
	if gv.lay == nil {
		return
	}
	v := gv.lay.View()
	at := v.Index(gv.cursor)
	if at < 0 {
		// The first key selects what is at the top left of the window.
		if at = gv.lay.First(gv.x0, gv.y0, gv.areaW, gv.areaH); at < 0 {
			return
		}
		gv.cursor = v.Orig[at]
	} else {
		gv.cursor = v.Orig[gv.lay.Move(at, dx, dy)]
	}
	gv.follow, gv.jumped = true, false
}

func (gv *graphView) pan(dx, dy int) {
	gv.x0 += dx
	gv.y0 += dy
	gv.follow, gv.jumped = false, false
}

// clamp keeps the window over the drawing and, when follow is set, the
// cursor in view: with a margin after a step, in the middle after a jump,
// unless it is near there already.
func (gv *graphView) clamp(w, h int) {
	lay := gv.lay
	if gv.follow {
		if at := gv.viewCursor(); at >= 0 {
			x, y, cw := lay.Rect(at)
			mx, my := min(4, w/4), min(2, h/4)
			if gv.jumped {
				if mid := x + cw/2 - gv.x0; mid < w/4 || mid > w-w/4 {
					gv.x0 = x + cw/2 - w/2
				}
				if row := y - gv.y0; row < h/4 || row > h-h/4 {
					gv.y0 = y - h/2
				}
			}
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
		// A view still being laid out centres on its own drawing.
		gv.jumped = gv.jumped && gv.laying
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

// find moves to the next package after the cursor whose name has query, a
// name equal to it first, so finding again goes on to the next version.
func (gv *graphView) find(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return false
	}
	best, rank := -1, 3
	n := len(gv.nodes)
	for k := 1; k <= n; k++ {
		i := (gv.cursor + k + n) % n
		name := strings.ToLower(gv.nodes[i].name)
		r := 3
		switch {
		case name == q:
			r = 0
		case strings.HasPrefix(name, q):
			r = 1
		case strings.Contains(name, q):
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
	case graphdraw.ClassLineOut, graphdraw.ClassLineFar:
		return styleCyan
	case graphdraw.ClassLineIn, graphdraw.ClassCursorVersion:
		return styleAccent
	case graphdraw.ClassCursor, graphdraw.ClassGroup:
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
	return graphTitleFor(gv.base, gv.lay.View(), gv.projects, "", 0)
}

// graphTitleFor is a drawing's title: base, then what v shows, "App ·
// Serilog · 2 hops · 14 of 120" for a package and what is hops from it
// (guget graph PACKAGE), "All Projects · 3 projects · 120 packages" for a
// whole graph.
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
		if groups := gv.src.Groups; len(groups) > 1 {
			if g := gv.src.Nodes[gv.cursor].Group; g >= 0 && g < len(groups) {
				parts = append(parts, styleSubtle.Render(groups[g]))
			}
		}
		if fw := gv.nodes[gv.cursor].frameworks; len(fw) > 0 {
			parts = append(parts, styleSubtle.Render(strings.Join(fw, ", ")+" only"))
		}
		if node := gv.nodes[gv.cursor]; gv.projects > 0 && node.kind != graphKindProject {
			parts = append(parts, styleText.Render(fmt.Sprintf("in %s", plural(len(node.in), "project"))))
		}
		if gv.requiredBy[gv.cursor] > 0 {
			parts = append(parts, styleAccent.Render(fmt.Sprintf("required by %d", gv.requiredBy[gv.cursor])))
		}
		if why := gv.nodes[gv.cursor].unread; why != "" {
			parts = append(parts, styleYellow.Render(why))
		} else {
			parts = append(parts, styleCyan.Render(fmt.Sprintf("requires %d", gv.requires[gv.cursor])))
		}
		if gv.nodes[gv.cursor].approximate {
			parts = append(parts, styleMuted.Render("approximate"))
		}
		if problem := gv.nodes[gv.cursor].problem; problem != "" {
			parts = append(parts, styleYellow.Render(problem))
		}
	}
	if gv.note != "" {
		parts = append(parts, styleYellow.Render(gv.note))
	}
	if gv.problem != "" {
		parts = append(parts, styleYellow.Render(gv.problem))
	}
	if len(gv.unread) > 0 {
		parts = append(parts, styleYellow.Render(fmt.Sprintf("%d unread", len(gv.unread))))
	}
	if gv.partial > 0 {
		parts = append(parts, styleYellow.Render(fmt.Sprintf("%d incomplete", gv.partial)))
	}
	v := gv.lay.View()
	if v.Hidden > 0 {
		parts = append(parts, styleMuted.Render(fmt.Sprintf("%d closing cycles", v.Hidden)))
	}
	if gv.laying {
		parts = append(parts, styleMuted.Render("laying out…"))
	}
	if checking != "" {
		parts = append(parts, checking)
	} else if gv.vulnerable > 0 {
		parts = append(parts, styleRed.Render(fmt.Sprintf("%d vulnerable", gv.vulnerable)))
	}
	return truncateStyled(strings.Join(parts, sep), width)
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
	case "shift+up", "ctrl+up", "alt+up", "K":
		gv.pan(0, -graphPanRows)
	case "shift+down", "ctrl+down", "alt+down", "J":
		gv.pan(0, graphPanRows)
	case "shift+left", "ctrl+left", "alt+left", "H":
		gv.pan(-graphPanCols, 0)
	case "shift+right", "ctrl+right", "alt+right", "L":
		gv.pan(graphPanCols, 0)
	case "pgup":
		gv.pan(0, -max(1, gv.areaH-2))
	case "pgdown":
		gv.pan(0, max(1, gv.areaH-2))
	case "home":
		gv.x0, gv.follow = 0, false
	case "end":
		gv.x0, gv.follow = gv.lay.W, false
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
// a click selects a package, and the wheel scrolls (sideways with shift,
// or a sideways wheel).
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
				gv.cursor = gv.lay.View().Orig[at]
			}
		}
		gv.drag.active = false
	case ui.MouseWheel:
		// Terminals keep some modifiers for themselves: foot takes Shift,
		// so Ctrl and Alt scroll sideways too, as they pan with arrows.
		sideways := m.Shift || m.Ctrl || m.Alt
		switch {
		case m.Button == ui.MouseWheelLeft || (sideways && m.Button == ui.MouseWheelUp):
			gv.pan(-graphWheelCols, 0)
		case m.Button == ui.MouseWheelRight || (sideways && m.Button == ui.MouseWheelDown):
			gv.pan(graphWheelCols, 0)
		case m.Button == ui.MouseWheelUp:
			gv.pan(0, -graphWheelRows)
		case m.Button == ui.MouseWheelDown:
			gv.pan(0, graphWheelRows)
		}
	}
	return s.startLayout()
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
	lay := gv.layout()
	gv.areaW, gv.areaH = innerW, areaH
	gv.clamp(innerW, areaH)
	checking := ""
	if s.pending {
		checking = s.app.ctx.Spinner.View() + " " + styleMuted.Render("checking vulnerabilities")
	} else if s.fixing.id != 0 && s.fixing.node == gv.cursor {
		checking = s.app.ctx.Spinner.View() + " " + styleMuted.Render("planning fix")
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
	keys := []kv{{"↑↓←→", "move"}, {"shift+↑↓←→", "pan"}, {"/", "find"}}
	if s.gv.fixable() {
		keys = append(keys, kv{"u", "fix"})
	}
	if s.gv.vulnerable > 0 {
		keys = append(keys, kv{"n", "next vulnerable"})
	}
	return append(keys, kv{"esc", "close"})
}

// showGraph is whether the overlay draws the graph rather than text.
func (s *depTreeOverlay) showGraph() bool {
	return s.gv != nil && !s.loading && s.err == nil
}
