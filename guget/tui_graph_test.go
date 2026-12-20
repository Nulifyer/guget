package main

import (
	"fmt"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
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

func TestGraphViewOpensWholeWhenItFits(t *testing.T) {
	gv := newGraphView(chainGraph(3), ecosystem.NuGet, "", 200)
	if f := gv.top(); f.node != -1 {
		t.Fatalf("opened %+v, want the whole graph", f)
	}
	if gv.names[gv.cursor] != "app" {
		t.Errorf("cursor on %s, want the direct package", gv.names[gv.cursor])
	}
}

func TestGraphViewOpensAFocusWhenTooWide(t *testing.T) {
	gv := newGraphView(chainGraph(30), ecosystem.NuGet, "lib-10", 60)
	f := gv.top()
	if f.node < 0 || gv.names[f.node] != "lib-10" || f.hops != graphDefaultHops {
		t.Fatalf("opened %+v, want lib-10 with %d hops", f, graphDefaultHops)
	}
	lay := gv.layout(60)
	if got := lay.View().Len(); got != 6 {
		t.Errorf("focus has %d packages, want lib-10, two each way, and shared", got)
	}
}

func TestGraphViewKeys(t *testing.T) {
	gv := newGraphView(chainGraph(3), ecosystem.NuGet, "", 200)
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
	if gv.names[gv.cursor] != "lib-0" {
		t.Fatalf("right from app went to %s", gv.names[gv.cursor])
	}
	press("enter")
	if f := gv.top(); gv.names[f.node] != "lib-0" || len(gv.stack) != 2 {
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
	if gv.names[gv.cursor] != "shared" || gv.finding {
		t.Errorf("find went to %s (finding %v)", gv.names[gv.cursor], gv.finding)
	}
}

func TestGraphMouseDragsClicksAndScrolls(t *testing.T) {
	app := newMouseTestApp()
	s := &depTreeOverlay{sectionBase: sectionBase{app: app, active: true}}
	s.gv = newGraphView(chainGraph(30), ecosystem.NuGet, "lib-10", 40)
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
		t.Errorf("click selected %s, want %s", gv.names[gv.cursor], gv.names[v.Orig[target]])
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
