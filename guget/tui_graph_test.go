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
func projectGraphView(g ecosystem.Graph, selected string, width int) *graphView {
	src := projectGraphModel(g, ecosystem.NuGet)
	start := -1
	if selected != "" {
		start = src.find(selected)
	}
	return newGraphView(src, start, width)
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

func TestGraphViewOpensWholeWhenItFits(t *testing.T) {
	gv := projectGraphView(chainGraph(3), "", 200)
	if f := gv.top(); f.node != -1 {
		t.Fatalf("opened %+v, want the whole graph", f)
	}
	if gv.name(gv.cursor) != "app" {
		t.Errorf("cursor on %s, want the direct package", gv.name(gv.cursor))
	}
}

func TestGraphViewOpensAFocusWhenTooWide(t *testing.T) {
	gv := projectGraphView(chainGraph(30), "lib-10", 60)
	f := gv.top()
	if f.node < 0 || gv.name(f.node) != "lib-10" || f.hops != graphDefaultHops {
		t.Fatalf("opened %+v, want lib-10 with %d hops", f, graphDefaultHops)
	}
	lay := gv.layout(60)
	if got := lay.View().Len(); got != 6 {
		t.Errorf("focus has %d packages, want lib-10, two each way, and shared", got)
	}
}

func TestGraphViewKeys(t *testing.T) {
	gv := projectGraphView(chainGraph(3), "", 200)
	gv.layout(200)
	press := func(key string) {
		k := ui.Key{Text: key}
		if len([]rune(key)) == 1 {
			k.Code = []rune(key)[0]
		}
		if !gv.handleKey(key, k) {
			t.Fatalf("%q not used", key)
		}
		gv.layout(200)
	}
	press("l")
	if gv.name(gv.cursor) != "lib-0" {
		t.Fatalf("right from app went to %s", gv.name(gv.cursor))
	}
	press("enter")
	if f := gv.top(); gv.name(f.node) != "lib-0" || len(gv.stack) != 2 {
		t.Fatalf("enter: stack %+v", gv.stack)
	}
	press("+")
	if gv.top().hops != graphDefaultHops+1 {
		t.Errorf("+ gave %d hops", gv.top().hops)
	}
	press("-")
	press("-")
	if gv.top().hops != graphDefaultHops-1 {
		t.Errorf("- - gave %d hops", gv.top().hops)
	}
	press("backspace")
	if gv.top().node != -1 {
		t.Errorf("backspace left %+v", gv.top())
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
	s.gv = projectGraphView(chainGraph(30), "lib-10", 40)
	gv := s.gv
	lay := gv.layout(40)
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
	s.graphMouse(ui.MouseClick(ui.Mouse{X: x + 2, Y: y, Button: ui.MouseLeft}))
	s.graphMouse(ui.MouseRelease(ui.Mouse{X: x + 2, Y: y, Button: ui.MouseLeft}))
	if gv.cursor != v.Orig[target] {
		t.Errorf("click selected %s, want %s", gv.name(gv.cursor), gv.name(v.Orig[target]))
	}
	// Shift and the wheel scroll sideways; the wheel alone scrolls down.
	gv.x0, gv.y0 = 10, 10
	s.graphMouse(ui.MouseWheel(ui.Mouse{Button: ui.MouseWheelDown, Shift: true}))
	if gv.x0 != 10+graphWheelCols || gv.y0 != 10 {
		t.Errorf("shift+wheel moved to %d,%d", gv.x0, gv.y0)
	}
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
		{Name: "Lib", Local: true, Direct: true, Requires: []ecosystem.Edge{{Node: 2}}},
		{Name: "Serilog", Version: "4.0.0", Direct: true, Requires: []ecosystem.Edge{{Node: 2}}},
		{Name: "System.Text.Json", Version: "8.0.5"},
	}}
	lib := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "system.text.json", Version: "8.0.5", Direct: true},
		{Name: "Polly", Version: "8.4.0", Direct: true},
	}}
	src, at := workspaceGraphModel([]graphProject{
		{name: "Api", id: ecosystem.NuGet, graph: api},
		{name: "Lib", id: ecosystem.NuGet, graph: lib},
		{name: "Broken", id: ecosystem.NuGet, unread: true},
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
	gv := newGraphView(src, stj, 200)
	gv.layout(200)
	if c := gv.caption(200, ""); !strings.Contains(text.Strip(c), "in 2 projects") {
		t.Errorf("caption %q", text.Strip(c))
	}
	if title := gv.graphTitle(); title != " · 3 projects · 3 packages" {
		t.Errorf("title %q", title)
	}
}

// n goes to the next vulnerable package, and its fix plan shows under the
// drawing.
func TestGraphNextVulnerableShowsItsPlan(t *testing.T) {
	initTheme("auto-dark", false)
	gv := projectGraphView(chainGraph(3), "", 200)
	gv.layout(200)
	finding := ecoTransitiveFinding{name: "shared", version: "2.0.0", severity: "high", paths: []string{"app 1.0.0 > lib-0 1.0.0 > shared 2.0.0"}}
	gv.setVulnerable(map[int]bool{4: true}, map[int][]graphFix{4: {{file: "app/app.csproj", finding: finding}}})
	if !gv.handleKey("n", ui.Key{Code: 'n', Text: "n"}) || gv.cursor != 4 {
		t.Fatalf("n went to %d", gv.cursor)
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
}
