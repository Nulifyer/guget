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
// are lit. Names are drawn whole and the drawing pans. The whole graph
// opens; a very large one opens on a package with what is two hops from it
// each way, and the hops have no limit.
const (
	graphDefaultHops = 2
	// graphSyncLayout is the most packages a view may have to be laid out
	// between two frames; a larger one is laid out off the event loop
	// while the last drawing stays.
	graphSyncLayout = 100
	// graphWholeMax is the most packages of a graph that opens whole. The
	// first drawing is laid out while T loads.
	graphWholeMax = 1500
	// graphLayoutCache is how many drawings are kept, so going back does
	// not lay a view out again.
	graphLayoutCache = 8
	graphPanCols     = 8
	graphPanRows     = 4
	graphWheelRows   = 3
	graphWheelCols   = 6
)

// graphFocus is one view of T's history: the whole graph (node -1), or a
// package and how many hops each way. jump is a focus that / or n opened,
// which the next jump replaces rather than adding a view to go back
// through.
type graphFocus struct {
	node, hops int
	jump       bool
}

type graphLayoutKey struct {
	focus   graphFocus
	version int
}

// graphLayoutMsg carries a view laid out off the event loop.
type graphLayoutMsg struct {
	requestID int
	key       graphLayoutKey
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
	stack      []graphFocus
	// cursor is the selected node, or -1 until the user selects one.
	cursor  int
	version int

	lay    *graphdraw.Layout
	layKey graphLayoutKey
	// cache are the last drawings, newest last.
	cache []graphCached
	// laying is set while pending is laid out off the event loop; lay is
	// the last drawing until then.
	laying  bool
	pending graphLayoutKey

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
	// problem says what one project's graph lacks (graphProblem); partial
	// counts the projects of a workspace graph whose graphs lack something.
	problem string
	partial int
	// vulnerable counts the packages the check found vulnerable; fixes
	// are their fix plans, by node, one per project that has the package.
	vulnerable int
	fixes      map[int][]graphFix
	// declared are the vulnerable packages a project declares itself, which
	// have no fix plan: u updates them.
	declared map[int]bool
	// root is the workspace folder, for the files a fix names.
	root string
}

type graphCached struct {
	key graphLayoutKey
	lay *graphdraw.Layout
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

// newGraphView prepares src for T with the cursor on start, or on nothing
// when that is -1, and lays out its first view: the whole graph, or a
// focus on start, or on src.start, when the graph is very large. It runs off the event loop, while T loads.
func newGraphView(src graphModel, start int) *graphView {
	gv := &graphView{src: &src.draw, nodes: src.nodes, projects: src.projects, follow: true}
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
	gv.stack = []graphFocus{{node: -1}}
	if len(src.nodes) > graphWholeMax {
		if start < 0 {
			start = src.start()
		}
		gv.stack = []graphFocus{{node: start, hops: graphDefaultHops}}
	}
	gv.cursor = start
	gv.layout()
	return gv
}

func (gv *graphView) top() graphFocus { return gv.stack[len(gv.stack)-1] }

func (gv *graphView) want() graphLayoutKey {
	return graphLayoutKey{focus: gv.top(), version: gv.version}
}

// view is what f shows. Its nodes are copies, so a layout of it may run
// off the event loop while the marks change.
func (gv *graphView) view(f graphFocus) *graphdraw.View {
	if f.node < 0 {
		return graphdraw.Whole(gv.src)
	}
	return graphdraw.Focus(gv.src, f.node, f.hops, 0)
}

// layout is the drawing of the current view, laid out once per view and
// set of marks; while a large view is laid out off the event loop, the
// last drawing.
func (gv *graphView) layout() *graphdraw.Layout {
	key := gv.want()
	if gv.lay != nil && gv.layKey == key {
		return gv.lay
	}
	if lay := gv.cached(key); lay != nil {
		gv.laying = false
		gv.install(key, lay)
		return gv.lay
	}
	if gv.lay != nil && gv.laying && gv.pending == key {
		return gv.lay
	}
	gv.laying = false
	gv.install(key, graphdraw.New(gv.view(key.focus), graphdraw.Options{}))
	return gv.lay
}

func (gv *graphView) cached(key graphLayoutKey) *graphdraw.Layout {
	for _, c := range gv.cache {
		if c.key == key {
			return c.lay
		}
	}
	return nil
}

// install makes lay, the drawing of key, the one shown.
func (gv *graphView) install(key graphLayoutKey, lay *graphdraw.Layout) {
	gv.lay, gv.layKey = lay, key
	if gv.cached(key) == nil {
		gv.cache = append(gv.cache, graphCached{key, lay})
		if len(gv.cache) > graphLayoutCache {
			gv.cache = gv.cache[1:]
		}
	}
	if v := lay.View(); v.Index(gv.cursor) < 0 && v.Focus >= 0 {
		gv.cursor = v.Orig[v.Focus]
	}
}

// startLayout is the work that lays out the current view off the event
// loop when it is too large to lay out between frames; nil otherwise.
func (s *depTreeOverlay) startLayout() ui.Effect {
	gv := s.gv
	if gv == nil || gv.lay == nil {
		return nil
	}
	key := gv.want()
	if gv.layKey == key || gv.laying && gv.pending == key || gv.cached(key) != nil {
		return nil
	}
	v := gv.view(key.focus)
	if v.Len() <= graphSyncLayout {
		return nil
	}
	gv.laying, gv.pending = true, key
	id := s.requestID
	return func() ui.Event {
		return graphLayoutMsg{requestID: id, key: key, lay: graphdraw.New(v, graphdraw.Options{})}
	}
}

// handleGraphLayout shows a view laid out off the event loop, unless the
// user has moved on.
func (s *depTreeOverlay) handleGraphLayout(msg graphLayoutMsg) {
	gv := s.gv
	if !s.active || gv == nil || msg.requestID != s.requestID || !gv.laying || gv.pending != msg.key {
		return
	}
	gv.laying = false
	if msg.key == gv.want() {
		gv.install(msg.key, msg.lay)
		// The key that asked for the view brought the cursor into view
		// on the old drawing; it does so again on the new one.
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

// goTo puts the cursor on node, opening a focus on it when the view does
// not have it; that focus takes the place of one the last jump opened.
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
	if gv.top().jump {
		gv.stack = gv.stack[:len(gv.stack)-1]
	}
	gv.focus(node, hops)
	gv.stack[len(gv.stack)-1].jump = true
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
	if gv.declared[node] {
		lines = append(lines, styleMuted.Render("declared: u in the package list updates it"))
	}
	if len(lines) == 0 && node >= 0 && node < len(gv.src.Nodes) && gv.src.Nodes[node].Alert {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("not planned: T plans the first %d", ecoTransitivePlanLimit)))
	}
	return lines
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

// setHops shows delta more hops around the focus; none past the edge of
// the graph, where the view already has all that is linked to it.
func (gv *graphView) setHops(delta int) bool {
	f := gv.top()
	if f.node < 0 {
		return false
	}
	if delta > 0 && gv.lay != nil && gv.layKey.focus == f {
		if v := gv.lay.View(); v.Before == 0 && v.After == 0 {
			gv.note = "all linked shown"
			return false
		}
	}
	hops := max(1, f.hops+delta)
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
		// The first key selects what is at the top left of the window.
		if at = gv.lay.First(gv.x0, gv.y0, gv.areaW, gv.areaH); at < 0 {
			return
		}
		gv.cursor = v.Orig[at]
	} else {
		gv.cursor = v.Orig[gv.lay.Move(at, dx, dy)]
	}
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

// find moves to the next package after the cursor whose name has query, a
// name equal to it first, so finding again goes on to the next version;
// one outside the view opens as a focus.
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
		word := "not drawn"
		if v.Focus < 0 {
			word = "closing cycles"
		}
		parts = append(parts, styleMuted.Render(fmt.Sprintf("%d %s", v.Hidden, word)))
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
	case "w":
		if gv.top().node >= 0 {
			gv.stack = append(gv.stack, graphFocus{node: -1})
			gv.follow = true
		}
	case "+", "=":
		if !gv.setHops(1) && gv.top().node < 0 && gv.cursor >= 0 {
			gv.focus(gv.cursor, 1)
		}
	case "-":
		gv.setHops(-1)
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
	// [×] closes; Esc, which it stands for elsewhere, goes back here.
	closeRegion := overlayCloseRegion(overlayW, s.HandleKey)
	closeRegion.click = func(ui.MouseEvent) ui.Effect {
		s.closeOverlay()
		return nil
	}
	regions := []mouseRegion{
		closeRegion,
		{rect: area, drag: s.graphMouse, wheel: s.graphMouse},
	}
	return s.centerOverlayInteractive(box, regions)
}

func (s *depTreeOverlay) graphFooterKeys() []kv {
	if s.gv.finding {
		return []kv{{"enter", "find"}, {"esc", "cancel"}}
	}
	keys := []kv{{"↑↓←→", "move"}, {"shift+↑↓←→", "pan"}, {"enter", "focus"}, {"+ -", "hops"}, {"/", "find"}}
	if s.gv.top().node >= 0 {
		keys = append(keys, kv{"w", "whole"})
	}
	if s.gv.vulnerable > 0 {
		keys = append(keys, kv{"n", "next vulnerable"})
	}
	if len(s.gv.stack) > 1 {
		return append(keys, kv{"esc", "back"}, kv{"q", "close"})
	}
	return append(keys, kv{"esc", "close"})
}

// showGraph is whether the overlay draws the graph rather than text.
func (s *depTreeOverlay) showGraph() bool {
	return s.gv != nil && !s.loading && s.err == nil
}
