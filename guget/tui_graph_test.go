package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// chainGraph is app → lib-0 … lib-(n-1), each lib requiring the next, and
// every lib requiring shared.
func chainGraph(n int) ecosystem.Graph {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{{Name: "app", Version: "1.0.0", Direct: true}}}
	for i := range n {
		g.Nodes = append(g.Nodes, ecosystem.GraphNode{Name: fmt.Sprintf("lib-%d", i), Version: "1.0.0"})
	}
	shared := len(g.Nodes)
	g.Nodes = append(g.Nodes, ecosystem.GraphNode{Name: "shared", Version: "2.0.0"})
	g.Nodes[0].Requires = []ecosystem.Edge{{Node: 1}}
	for i := 1; i <= n; i++ {
		if i < n {
			g.Nodes[i].Requires = append(g.Nodes[i].Requires, ecosystem.Edge{Node: i + 1})
		}
		g.Nodes[i].Requires = append(g.Nodes[i].Requires, ecosystem.Edge{Node: shared})
	}
	return g
}

// projectGraphView is T's view of one project's graph g, the cursor on
// selected when g has it.
func projectGraphView(g ecosystem.Graph, selected string) *graphView {
	src := projectGraphModel(g, ecosystem.NuGet)
	start := -1
	if selected != "" {
		start = src.find(graphPackageID{src.nodes[0].ecosystem, selected})
	}
	return newGraphView(src, start)
}

func (gv *graphView) name(i int) string { return gv.nodes[i].name }

// fixText is every fix plan the graph holds, as text at width.
func fixText(gv *graphView, width int) string {
	var lines []string
	for node := range gv.src.Nodes {
		lines = append(lines, gv.fixLines(node, width)...)
	}
	return text.Strip(strings.Join(lines, "\n"))
}

func TestGraphViewOpensWhole(t *testing.T) {
	gv := projectGraphView(chainGraph(3), "")
	if gv.cursor != -1 {
		t.Errorf("cursor on %s, want nothing selected", gv.name(gv.cursor))
	}
	if caption := text.Strip(gv.caption(80, "")); caption != "" {
		t.Errorf("caption %q with nothing selected", caption)
	}
	// Wider than any screen, it is still drawn whole: the drawing pans.
	for _, n := range []int{60, 1600} {
		if v := projectGraphView(chainGraph(n), "lib-10").layout().View(); v.Len() != n+2 {
			t.Errorf("chain of %d drew %d packages", n, v.Len())
		}
	}
}

func TestGraphViewKeys(t *testing.T) {
	gv := projectGraphView(chainGraph(6), "")
	gv.layout()
	press := func(key string) {
		k := ui.Key{Text: key}
		if len([]rune(key)) == 1 {
			k.Code = []rune(key)[0]
		}
		if !gv.handleKey(key, k) {
			t.Fatalf("%q not used", key)
		}
		gv.layout()
	}
	press("c") // nothing to act on yet
	if gv.cursor != -1 {
		t.Fatalf("cursor %d before anything is selected", gv.cursor)
	}
	press("l")
	if gv.cursor < 0 || gv.name(gv.cursor) != "app" {
		t.Fatalf("the first arrow selected node %d, want app", gv.cursor)
	}
	press("l")
	if gv.name(gv.cursor) != "lib-0" {
		t.Fatalf("right from app went to %s", gv.name(gv.cursor))
	}
	// The graph only selects: no key narrows it.
	for _, key := range []string{"enter", "+", "-", "w"} {
		if gv.handleKey(key, ui.Key{Text: key}) || gv.layout().View().Len() != 8 {
			t.Errorf("%s did something to the graph", key)
		}
	}
	press("/")
	for _, r := range "shared" {
		press(string(r))
	}
	press("enter")
	if gv.name(gv.cursor) != "shared" || gv.finding {
		t.Errorf("find went to %s (finding %v)", gv.name(gv.cursor), gv.finding)
	}
}

func TestGraphMouseDragsClicksAndScrolls(t *testing.T) {
	app := newMouseTestApp()
	s := &depTreeOverlay{sectionBase: sectionBase{app: app, active: true}}
	s.gv = projectGraphView(chainGraph(30), "lib-10")
	gv := s.gv
	lay := gv.layout()
	gv.areaW, gv.areaH = 20, 3
	gv.clamp(20, 3)
	x0, y0 := gv.x0, gv.y0
	s.graphMouse(ui.MouseClick(ui.Mouse{X: 10, Y: 2, Button: ui.MouseLeft}))
	s.graphMouse(ui.MouseDrag(ui.Mouse{X: 7, Y: 1, Button: ui.MouseLeft}))
	if gv.x0 != x0+3 || gv.y0 != y0+1 {
		t.Errorf("drag moved the window to %d,%d from %d,%d; want it to follow the pointer", gv.x0, gv.y0, x0, y0)
	}
	s.graphMouse(ui.MouseRelease(ui.Mouse{X: 7, Y: 1, Button: ui.MouseLeft}))
	if gv.drag.active {
		t.Error("drag still active after the release")
	}
	// A click without a move selects the package under the pointer.
	v := lay.View()
	target := -1
	for i, o := range v.Orig {
		if o != gv.cursor {
			target = i
			break
		}
	}
	x, y, _ := lay.Rect(target)
	gv.x0, gv.y0 = 0, 0
	gv.originX, gv.originY = 0, 0
	for click := 1; click <= 2; click++ { // again on it changes nothing
		s.graphMouse(ui.MouseClick(ui.Mouse{X: x + 2, Y: y, Button: ui.MouseLeft}))
		s.graphMouse(ui.MouseRelease(ui.Mouse{X: x + 2, Y: y, Button: ui.MouseLeft}))
		if gv.cursor != v.Orig[target] {
			t.Errorf("click %d selected %s, want %s", click, gv.name(gv.cursor), gv.name(v.Orig[target]))
		}
	}
	// Shift and the wheel scroll sideways; the wheel alone scrolls down.
	gv.x0, gv.y0 = 10, 10
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelDown, Shift: true}))
	if gv.x0 != 10+graphWheelCols || gv.y0 != 10 {
		t.Errorf("shift+wheel moved to %d,%d", gv.x0, gv.y0)
	}
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelUp, Ctrl: true}))
	if gv.x0 != 10 || gv.y0 != 10 {
		t.Errorf("ctrl+wheel moved to %d,%d", gv.x0, gv.y0)
	}
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelRight}))
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelLeft}))
	if gv.x0 != 10 {
		t.Errorf("wheel left moved x to %d", gv.x0)
	}
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelDown}))
	if gv.y0 != 10+graphWheelRows {
		t.Errorf("wheel down moved y to %d", gv.y0)
	}
}

// A press in a region that drags captures the pointer: drags reach it
// wherever they go, until the release.
func TestMouseDragIsCapturedUntilRelease(t *testing.T) {
	app := newMouseTestApp()
	var got []string
	handler := func(e ui.MouseEvent) ui.Effect {
		got = append(got, fmt.Sprintf("%T", e))
		return nil
	}
	layout := mouseLayout{regions: []mouseRegion{{rect: mouseRect{x: 0, y: 0, w: 5, h: 5}, drag: handler}}}
	app.handleMouse(mouseInputMsg{event: ui.MouseClick(ui.Mouse{X: 1, Y: 1, Button: ui.MouseLeft}), layout: layout})
	app.handleMouse(mouseInputMsg{event: ui.MouseDrag(ui.Mouse{X: 50, Y: 30, Button: ui.MouseLeft}), layout: layout})
	app.handleMouse(mouseInputMsg{event: ui.MouseRelease(ui.Mouse{X: 50, Y: 30, Button: ui.MouseLeft}), layout: layout})
	app.handleMouse(mouseInputMsg{event: ui.MouseDrag(ui.Mouse{X: 2, Y: 2, Button: ui.MouseLeft}), layout: layout})
	want := []string{"ui.MouseClick", "ui.MouseDrag", "ui.MouseRelease"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("handler got %v, want %v", got, want)
	}
}

// In the workspace's graph the projects are the roots, a package at one
// version is one node whatever the projects that have it, and a project
// one graph references is that project's node.
func TestWorkspaceGraphJoinsProjects(t *testing.T) {
	api := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Acme.Lib", Local: true, Direct: true, Manifest: "/src/Lib/Lib.csproj", Requires: []ecosystem.Edge{{Node: 2}}},
		{Name: "Serilog", Version: "4.0.0", Direct: true, Requires: []ecosystem.Edge{{Node: 2}}},
		{Name: "System.Text.Json", Version: "8.0.5"},
	}}
	lib := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "system.text.json", Version: "8.0.5", Direct: true},
		{Name: "Polly", Version: "8.4.0", Direct: true},
	}}
	src, at := workspaceGraphModel([]graphProject{
		{name: "Api.csproj", manifest: "/src/Api/Api.csproj", id: ecosystem.NuGet, graph: api},
		{name: "Lib.csproj", manifest: "/src/Lib/Lib.csproj", id: ecosystem.NuGet, graph: lib},
		{name: "Broken.csproj", id: ecosystem.NuGet, unread: true, why: "no source has Gone"},
	})
	if src.projects != 3 || len(src.nodes) != 6 {
		t.Fatalf("%d projects, nodes %+v", src.projects, src.nodes)
	}
	if at[0][0] != 1 {
		t.Errorf("Api's Lib is node %d, want the project Lib", at[0][0])
	}
	stj := at[0][2]
	if at[1][0] != stj || len(src.nodes[stj].in) != 2 {
		t.Errorf("System.Text.Json: %d and %d, in %v", stj, at[1][0], src.nodes[stj].in)
	}
	edges := map[[2]int]bool{}
	for _, e := range src.draw.Edges {
		if edges[e] {
			t.Errorf("edge %v twice", e)
		}
		edges[e] = true
	}
	for _, want := range [][2]int{{0, 1}, {0, at[0][1]}, {1, stj}, {1, at[1][1]}, {at[0][1], stj}} {
		if !edges[want] {
			t.Errorf("no edge %v in %v", want, src.draw.Edges)
		}
	}
	gv := newGraphView(src, stj)
	gv.layout()
	if c := gv.caption(200, ""); !strings.Contains(text.Strip(c), "in 2 projects") {
		t.Errorf("caption %q", text.Strip(c))
	}
	if title := gv.graphTitle(); title != " · 3 projects · 3 packages" {
		t.Errorf("title %q", title)
	}
	// The caption of a project without a graph says why.
	gv.cursor = 2
	if c := text.Strip(gv.caption(200, "")); !strings.Contains(c, "Broken.csproj no graph · no source has Gone") || strings.Contains(c, "requires") {
		t.Errorf("caption %q", c)
	}
}

// Each ecosystem of an All Projects graph is drawn in a band of its own,
// under a rule with its name, and the caption names the cursor's.
func TestWorkspaceGraphBandsEcosystems(t *testing.T) {
	web := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "react", Version: "19.0.0", Direct: true},
		{Name: "vite", Version: "6.0.0", Direct: true},
	}}
	api := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "serde", Version: "1.0.200", Direct: true},
	}}
	src, _ := workspaceGraphModel([]graphProject{
		{name: "web", id: ecosystem.NPM, ecosystemName: "npm", graph: web},
		{name: "api", id: ecosystem.Cargo, ecosystemName: "Cargo", graph: api},
	})
	gv := newGraphView(src, 0)
	lay := gv.layout()
	var rows []string
	for _, cells := range lay.Render(0, 0, lay.W, lay.H, -1, graphGlyphs()) {
		rows = append(rows, text.Strip(renderCells(cells)))
	}
	drawn := strings.Join(rows, "\n")
	npm, cargo := strings.Index(drawn, "npm"), strings.Index(drawn, "Cargo")
	if npm < 0 || cargo < 0 || npm > strings.Index(drawn, "react") || cargo > strings.Index(drawn, "serde") || strings.Index(drawn, "react") > cargo {
		t.Errorf("bands out of place:\n%s", drawn)
	}
	if c := text.Strip(gv.caption(200, "")); !strings.Contains(c, "web · npm") {
		t.Errorf("caption %q", c)
	}
}

// n goes to the next vulnerable package, and its fix plan shows under the
// drawing.
func TestGraphNextVulnerableShowsItsPlan(t *testing.T) {
	initTheme("auto-dark", false)
	gv := projectGraphView(chainGraph(3), "")
	gv.layout()
	finding := ecoTransitiveFinding{name: "shared", version: "2.0.0", severity: "high", paths: []string{"app 1.0.0 > lib-0 1.0.0 > shared 2.0.0"}}
	gv.setVulnerable(map[int]bool{4: true}, map[int][]graphFix{4: {{command: "guget update shared --file app/app.csproj", finding: finding}}})
	for _, key := range []string{"N", "n"} {
		gv.cursor = -1
		if !gv.handleKey(key, ui.Key{}) || gv.cursor != 4 {
			t.Fatalf("%s went to %d", key, gv.cursor)
		}
	}
	lines := text.Strip(strings.Join(gv.fixLines(gv.cursor, 120), "\n"))
	for _, want := range []string{"shared 2.0.0 high", "via app 1.0.0 > lib-0 1.0.0 > shared 2.0.0"} {
		if !strings.Contains(lines, want) {
			t.Errorf("no %q in\n%s", want, lines)
		}
	}
	if h := gv.fixHeight(120, 40); h != 2 {
		t.Errorf("fix rows %d", h)
	}
	// Away from a vulnerable package, the drawing has the room.
	gv.cursor = 0
	if h := gv.fixHeight(120, 40); h != 0 {
		t.Errorf("fix rows %d off the vulnerable package", h)
	}
}

// Esc and q close T.
func TestGraphEscAndQClose(t *testing.T) {
	for _, key := range []ui.Key{{Code: ui.KeyEscape}, {Code: 'q', Text: "q"}} {
		s := &depTreeOverlay{sectionBase: sectionBase{app: newMouseTestApp(), active: true}}
		s.gv = projectGraphView(chainGraph(30), "lib-10")
		s.HandleKey(ui.KeyPress(key))
		if s.active {
			t.Errorf("%s did not close", ui.KeyPress(key).String())
		}
	}
}

// A jump, as n and / make, brings the package to the middle of the window;
// an arrow scrolls no more than it has to.
func TestGraphJumpsCentre(t *testing.T) {
	gv := projectGraphView(chainGraph(60), "")
	const w, h = 100, 3
	gv.layout()
	gv.clamp(w, h)
	middle := func() bool {
		x, _, cw := gv.lay.Rect(gv.viewCursor())
		mid := x + cw/2 - gv.x0
		return mid >= w/4 && mid <= w-w/4
	}
	gv.setVulnerable(map[int]bool{21: true, 40: true}, nil)
	for _, key := range []string{"n", "n", "N"} {
		gv.handleKey(key, ui.Key{})
		gv.layout()
		gv.clamp(w, h)
		if !middle() {
			t.Errorf("%s left %s at the edge of the window", key, gv.name(gv.cursor))
		}
	}
	if !gv.find("lib-50") {
		t.Fatal("lib-50 not found")
	}
	gv.clamp(w, h)
	if !middle() {
		t.Error("find left lib-50 at the edge of the window")
	}
	x0 := gv.x0
	gv.handleKey("right", ui.Key{})
	gv.clamp(w, h)
	if gv.x0 != x0 {
		t.Errorf("one step inside the window scrolled it from %d to %d", x0, gv.x0)
	}
}

// Shift, ctrl, or alt with an arrow pans without moving the cursor.
func TestGraphModifiedArrowsPan(t *testing.T) {
	gv := projectGraphView(chainGraph(30), "lib-10")
	gv.layout()
	gv.areaW, gv.areaH = 20, 3
	cursor := gv.cursor
	for _, key := range []string{"shift+right", "ctrl+right", "alt+left"} {
		x0, y0 := gv.x0, gv.y0
		if !gv.handleKey(key, ui.Key{}) {
			t.Fatalf("%s not used", key)
		}
		gv.clamp(20, 3)
		if gv.cursor != cursor || (gv.x0 == x0 && gv.y0 == y0) {
			t.Errorf("%s: cursor %d→%d, window %d,%d→%d,%d", key, cursor, gv.cursor, x0, y0, gv.x0, gv.y0)
		}
	}
}

// A graph too large to lay out between frames is laid out again off the
// event loop when its marks change; the last drawing stays until then.
func TestLargeGraphViewIsLaidOutOffTheEventLoop(t *testing.T) {
	s := &depTreeOverlay{sectionBase: sectionBase{app: newMouseTestApp(), active: true}}
	s.gv = projectGraphView(chainGraph(graphSyncLayout+50), "lib-5")
	old := s.gv.layout()
	if s.startLayout() != nil {
		t.Fatal("laid out again with nothing changed")
	}
	s.gv.setVulnerable(map[int]bool{3: true}, nil)
	effect := s.startLayout()
	if effect == nil || !s.gv.laying || s.gv.layout() != old {
		t.Fatalf("effect %v laying %v", effect != nil, s.gv.laying)
	}
	msg, ok := effect().(graphLayoutMsg)
	if !ok {
		t.Fatal("the effect did not lay the graph out")
	}
	s.gv.follow = false
	s.handleGraphLayout(msg)
	if s.gv.laying || s.gv.layout() == old || s.gv.layout() != msg.lay {
		t.Errorf("laying %v, or the new drawing does not show", s.gv.laying)
	}
	// The new drawing brings the cursor into view, as the key did on the
	// old one.
	if !s.gv.follow {
		t.Error("the new drawing does not follow the cursor")
	}
}

// / goes to a package anywhere in the graph; / again goes on to the next
// match.
func TestGraphFindGoesOn(t *testing.T) {
	g := chainGraph(60)
	g.Nodes = append(g.Nodes, ecosystem.GraphNode{Name: "shared", Version: "2.0.0"})
	gv := projectGraphView(g, "lib-10")
	gv.layout()
	find := func(q string) {
		gv.handleKey("/", ui.Key{Code: '/'})
		gv.query = q
		gv.handleKey("enter", ui.Key{Code: ui.KeyEnter})
		gv.layout()
	}
	find("lib-50")
	if gv.name(gv.cursor) != "lib-50" {
		t.Fatalf("cursor on %s", gv.name(gv.cursor))
	}
	find("shared")
	first := gv.cursor
	find("shared")
	if gv.cursor == first || gv.name(gv.cursor) != "shared" {
		t.Errorf("find again stayed on node %d", first)
	}
}

// [×] closes T, and the footer says esc does.
func TestGraphCloseButtonCloses(t *testing.T) {
	app := newMouseTestApp()
	s := &app.depTree
	s.app, s.active, s.basePct = app, true, 100
	s.gv = projectGraphView(chainGraph(30), "lib-10")
	s.renderGraph()
	keys := fmt.Sprint(s.graphFooterKeys())
	if !strings.Contains(keys, "esc close") {
		t.Errorf("footer %s", keys)
	}
	s.mouseRegions[0].click(ui.MouseClick(ui.Mouse{Button: ui.MouseLeft}))
	if s.active {
		t.Error("[×] did not close T")
	}
}

// A package a multi-targeting project resolves in only some of its
// frameworks is marked with them.
func TestGraphNamesPartialFrameworks(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "App.Lib", Version: "1.0.0", Direct: true, Frameworks: []string{"net48", "net8.0"}, Requires: []ecosystem.Edge{{Node: 1}}},
		{Name: "System.Memory", Version: "4.5.5", Frameworks: []string{"net48"}},
	}}
	gv := projectGraphView(g, "System.Memory")
	gv.layout()
	if c := text.Strip(gv.caption(200, "")); !strings.Contains(c, "net48 only") {
		t.Errorf("caption %q", c)
	}
	gv.cursor = 0
	if c := text.Strip(gv.caption(200, "")); strings.Contains(c, "only") {
		t.Errorf("caption %q", c)
	}
}

// A vulnerable package the project declares is marked from its row, before
// and after the transitive ones are assessed, and n finds both.
func TestGraphMarksDeclaredVulnerable(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "AutoMapper", Version: "13.0.1", Direct: true, Requires: []ecosystem.Edge{{Node: 1}}},
		{Name: "Options", Version: "6.0.0"},
		{Name: "Dapper", Version: "2.1.66", Direct: true},
	}}
	declared := declaredVulnerable(&ecoProject{
		project: ecosystem.Project{Dependencies: []ecosystem.Dependency{{Name: "automapper"}, {Name: "Dapper"}}},
		assessments: []ecosystem.Assessment{
			{Advisories: []ecosystem.Advisory{{ID: "GHSA-1"}}},
			{Advisories: []ecosystem.Advisory{{ID: "note", Informational: "unmaintained"}}},
		},
	})
	src, at := workspaceGraphModel([]graphProject{{name: "App.csproj", id: ecosystem.NuGet, graph: g}})
	src.markVulnerable(g, ecosystem.NuGet, at[0], declared)
	gv := newGraphView(src, 0)
	mapper, options := at[0][0], at[0][1]
	if gv.vulnerable != 1 || !gv.src.Nodes[mapper].Alert {
		t.Fatalf("%d vulnerable before the assessment, want AutoMapper", gv.vulnerable)
	}
	gv.setVulnerable(map[int]bool{options: true}, nil)
	if gv.vulnerable != 2 || !gv.src.Nodes[mapper].Alert || !gv.src.Nodes[options].Alert {
		t.Fatalf("%d vulnerable after the assessment, want 2", gv.vulnerable)
	}
	if !gv.nextVulnerable(false) || gv.cursor != mapper {
		t.Fatalf("n went to %d, want AutoMapper (%d)", gv.cursor, mapper)
	}
	if lines := text.Strip(strings.Join(gv.fixLines(mapper, 80), "\n")); lines != "declared: u in the package list updates it" {
		t.Errorf("under the drawing: %q", lines)
	}
}

// T on a file projects import says so in the status row; it opens nothing.
func TestGraphOfAnImportedFileIsRefused(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.openEcoGraph(&ecoProject{project: ecosystem.Project{Name: "Directory.Packages.props", Imported: true}})
	if m.depTree.active || !strings.Contains(m.ctx.StatusLine, "No graph") {
		t.Errorf("overlay open %v, status %q", m.depTree.active, m.ctx.StatusLine)
	}
}

// T from the Projects panel opens with nothing selected; from the package
// list, on its package.
func TestGraphOpensOnThePackageListsPackageOnly(t *testing.T) {
	initTheme("auto-dark", false)
	noDotnet(t)
	root, _ := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), false, false)
	for _, project := range []string{"All Projects", "App.csproj"} {
		g := newGoldenApp(t, root, 140, 40)
		g.selectProject(project)
		g.m.focus = focusProjects
		g.press("T")
		if gv := g.m.depTree.gv; gv == nil || gv.cursor != -1 {
			t.Errorf("%s: from the Projects panel: something is selected", project)
		}
		g.press("esc")
		g.m.focus = focusPackages
		g.press("T")
		if gv := g.m.depTree.gv; gv == nil || gv.cursor < 0 || gv.name(gv.cursor) != "Top" {
			t.Errorf("%s: from the package list: not on Top", project)
		}
	}
}

// Under the drawing, a vulnerable package the project declares names the key
// that moves it, if one does.
func TestGraphNamesTheKeyThatMovesADeclaredPackage(t *testing.T) {
	bubble(testGraphNamesTheKeyThatMovesADeclaredPackage)(t)
}

func testGraphNamesTheKeyThatMovesADeclaredPackage(t *testing.T) {
	for _, tt := range []struct {
		name     string
		versions []ecosystem.PublishedVersion
		readOnly bool
		want     string
	}{
		{"an update target", npmVersions("18.3.1", "18.2.0"), false, "declared: u in the package list updates it"},
		{"only one the project cannot use", []ecosystem.PublishedVersion{
			{Version: "19.0.0", Compat: ecosystem.Incompatible}, {Version: "18.2.0", Compat: ecosystem.Compatible},
		}, false, "declared: v in the package list picks a newer version"},
		{"nothing newer", npmVersions("18.2.0", "18.1.0"), false, "declared: no newer version"},
		{"no versions", nil, false, "declared: newer versions not known"},
		{"read-only", npmVersions("18.3.1", "18.2.0"), true, "declared: read-only here"},
	} {
		for _, all := range []bool{false, true} {
			m, _, _ := newManagedEcosystemApp(t)
			selectEcoProject(t, m, ecosystem.NPM)
			p := m.selectedEco()
			p.assessments = make([]ecosystem.Assessment, len(p.project.Dependencies))
			for i := range p.project.Dependencies {
				if dep := &p.project.Dependencies[i]; dep.Name == "react" {
					dep.Resolved, dep.Edit.Supported = "18.2.0", !tt.readOnly
					p.assessments[i] = ecosystem.Assessment{Versions: tt.versions, Advisories: []ecosystem.Advisory{{ID: "GHSA-1", Severity: "high"}}}
				}
			}
			m.rebuildPackageRows()
			moves := m.declaredMoves(p)
			if all {
				m.selectProjectIndex(0)
				moves = m.declaredMoves(m.eco.projects...)
			}
			src := projectGraphModel(ecosystem.Graph{Nodes: []ecosystem.GraphNode{{Name: "react", Version: "18.2.0", Direct: true}}}, ecosystem.NPM)
			src.markVulnerable(ecosystem.Graph{Nodes: []ecosystem.GraphNode{{Name: "react", Direct: true}}}, ecosystem.NPM, nil, declaredVulnerable(p))
			gv := newGraphView(src, 0)
			gv.moves = moves
			if got := text.Strip(strings.Join(gv.fixLines(0, 80), "\n")); got != tt.want {
				t.Errorf("%s, all projects %v: %q, want %q", tt.name, all, got, tt.want)
			}
		}
	}
}

// T hands the graph those keys, for one project and for all.
func TestGraphOpensWithTheKeysThatMoveItsPackages(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	p := m.selectedEco()
	p.assessments = make([]ecosystem.Assessment, len(p.project.Dependencies))
	for i := range p.project.Dependencies {
		if dep := &p.project.Dependencies[i]; dep.Name == "react" {
			dep.Resolved = "18.2.0"
			p.assessments[i] = ecosystem.Assessment{Versions: npmVersions("18.2.0"), Advisories: []ecosystem.Advisory{{ID: "GHSA-1", Severity: "high"}}}
		}
	}
	m.rebuildPackageRows()
	for _, open := range []func() ui.Effect{func() ui.Effect { return m.openEcoGraph(p) }, m.openWorkspaceGraph} {
		msg := open()().(ecoTreeReadyMsg)
		if msg.graph == nil {
			t.Fatalf("no graph: %v", msg.err)
		}
		node := msg.graph.src.Nodes
		for i := range node {
			if msg.graph.declared[i] {
				if got := msg.graph.declaredAdvice(i); got != "no newer version" {
					t.Errorf("%s: %q", node[i].Name, got)
				}
			}
		}
		if len(msg.graph.declared) != 1 {
			t.Errorf("%d declared vulnerable packages", len(msg.graph.declared))
		}
	}
}
