package graphdraw

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ripgrep's workspace members and what requires what.
func ripgrep() *Graph {
	names := []string{"ripgrep", "grep-cli", "globset", "grep", "ignore", "grep-matcher", "grep-pcre2", "grep-printer", "grep-regex", "grep-searcher", "fuzz"}
	at := map[string]int{}
	g := &Graph{}
	for i, n := range names {
		at[n] = i
		g.Nodes = append(g.Nodes, Node{Name: n})
	}
	for _, e := range [][2]string{
		{"fuzz", "globset"}, {"grep", "grep-cli"}, {"grep", "grep-matcher"}, {"grep", "grep-pcre2"}, {"grep", "grep-printer"},
		{"grep", "grep-regex"}, {"grep", "grep-searcher"}, {"grep-cli", "globset"}, {"grep-pcre2", "grep-matcher"},
		{"grep-printer", "grep-matcher"}, {"grep-printer", "grep-regex"}, {"grep-printer", "grep-searcher"},
		{"grep-regex", "grep-matcher"}, {"grep-searcher", "grep-matcher"}, {"grep-searcher", "grep-regex"},
		{"ignore", "globset"}, {"ripgrep", "grep"}, {"ripgrep", "ignore"},
	} {
		g.Edges = append(g.Edges, [2]int{at[e[0]], at[e[1]]})
	}
	return g
}

func text(grid [][]Cell) string {
	var b strings.Builder
	for _, row := range grid {
		var line []rune
		for _, c := range row {
			line = append(line, c.Rune)
		}
		b.WriteString(strings.TrimRight(string(line), " ") + "\n")
	}
	return b.String()
}

// litWrong follows each cursor's lit lines cell by cell, joining wherever
// they touch, and returns the cursors whose lines reach a package that is
// not one of their requirers or requirements.
func litWrong(l *Layout) []string {
	segs := l.segNets()
	outp, inp := map[[2]int]int{}, map[[2]int]int{}
	for a := 0; a < l.n; a++ {
		outp[[2]int{l.outX[a], l.cy[a]}] = a
		inp[[2]int{l.X[l.layer[a]], l.cy[a]}] = a
	}
	var wrong []string
	for cur := 0; cur < l.n; cur++ {
		for _, side := range []struct {
			edges [][2]int
			ports map[[2]int]int
			start [2]int
			want  []int
		}{
			{edgesTo(l, cur), outp, [2]int{l.X[l.layer[cur]], l.cy[cur]}, l.pred[cur]},
			{edgesFrom(l, cur), inp, [2]int{l.outX[cur], l.cy[cur]}, l.succ[cur]},
		} {
			if len(side.edges) == 0 {
				continue
			}
			cells := map[[2]int]bool{}
			for _, e := range side.edges {
				for _, s := range l.path[e] {
					at := segs[s]
					for _, p := range l.pieces(at.k, at.nt, s[0], s[1]) {
						lo, hi := min(p.a, p.b), max(p.a, p.b)
						for v := lo; v <= hi; v++ {
							if p.vertical {
								cells[[2]int{p.at, v}] = true
							} else {
								cells[[2]int{v, p.at}] = true
							}
						}
					}
				}
			}
			seen := map[[2]int]bool{}
			stack := [][2]int{side.start}
			for len(stack) > 0 {
				c := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if seen[c] || !cells[c] {
					continue
				}
				seen[c] = true
				stack = append(stack, [2]int{c[0] + 1, c[1]}, [2]int{c[0] - 1, c[1]}, [2]int{c[0], c[1] + 1}, [2]int{c[0], c[1] - 1})
			}
			want := map[int]bool{}
			for _, w := range side.want {
				want[w] = true
			}
			for c := range seen {
				if p, ok := side.ports[c]; ok && p != cur && !want[p] {
					wrong = append(wrong, fmt.Sprintf("%s reaches %s", l.view.nodes[cur].Name, l.view.nodes[p].Name))
				}
			}
		}
	}
	return wrong
}

func edgesTo(l *Layout, cur int) (out [][2]int) {
	for _, p := range l.pred[cur] {
		out = append(out, [2]int{p, cur})
	}
	return
}

func edgesFrom(l *Layout, cur int) (out [][2]int) {
	for _, s := range l.succ[cur] {
		out = append(out, [2]int{cur, s})
	}
	return
}

func TestRipgrepMembersFitAndStayTraceable(t *testing.T) {
	l := New(Whole(ripgrep()), Options{FitWidth: 110})
	if l.W > 110 {
		t.Errorf("width %d, want it within 110", l.W)
	}
	if w := litWrong(l); len(w) > 0 {
		t.Errorf("lit lines lead astray: %v", w)
	}
	// grep's lines into grep-matcher are implied by longer paths and
	// hidden: grep-matcher's requirers by drawn edges are the two nearest.
	g := ripgrep()
	matcher := 5
	in, _ := l.Neighbours(matcher)
	if len(in) != 2 {
		var names []string
		for _, i := range in {
			names = append(names, g.Nodes[i].Name)
		}
		t.Errorf("grep-matcher drawn requirers = %v, want grep-pcre2 and grep-regex", names)
	}
	out := text(l.Render(0, 0, l.W, l.H, matcher, DefaultGlyphs))
	for _, want := range []string{"›grep-matcher", "▶"} {
		if !strings.Contains(out, want) {
			t.Errorf("drawing lacks %q:\n%s", want, out)
		}
	}
}

func TestFocusColumnsAndCounts(t *testing.T) {
	g := ripgrep()
	v := Focus(g, 5, 1, 0) // grep-matcher, one hop
	if v.Len() != 6 {
		t.Fatalf("focus has %d packages, want grep-matcher and its 5 requirers", v.Len())
	}
	if v.Heads[0] != "required by" {
		t.Errorf("heads = %v", v.Heads)
	}
	if v.Before == 0 {
		t.Errorf("Before = 0; grep and ripgrep require the requirers")
	}
	l := New(v, Options{})
	if got := l.Columns(); got != 2 {
		t.Errorf("columns = %d, want 2", got)
	}
	if w := litWrong(l); len(w) > 0 {
		t.Errorf("lit lines lead astray: %v", w)
	}
}

func TestWholeBreaksCycles(t *testing.T) {
	g := &Graph{Nodes: []Node{{Name: "a"}, {Name: "b"}, {Name: "c"}}, Edges: [][2]int{{0, 1}, {1, 2}, {2, 0}, {1, 1}}}
	v := Whole(g)
	if v.Hidden != 2 {
		t.Errorf("Hidden = %d, want the closing edge and the self edge", v.Hidden)
	}
	if !v.Cycle[0] || !v.Cycle[1] {
		t.Errorf("Cycle = %v", v.Cycle)
	}
	l := New(v, Options{})
	if !strings.Contains(text(l.Render(0, 0, l.W, l.H, -1, DefaultGlyphs)), "↺") {
		t.Error("no cycle mark drawn")
	}
}

func TestMoveFollowsEdges(t *testing.T) {
	g := ripgrep()
	l := New(Whole(g), Options{})
	rip := 0
	next := l.Move(rip, 1, 0)
	if name := g.Nodes[next].Name; name != "grep" && name != "ignore" {
		t.Errorf("right from ripgrep went to %s", name)
	}
	if back := l.Move(next, -1, 0); back != rip {
		t.Errorf("left went to %s, want ripgrep", g.Nodes[back].Name)
	}
}

func TestNodeAtFindsDrawnName(t *testing.T) {
	g := ripgrep()
	l := New(Whole(g), Options{})
	for i := range g.Nodes {
		x, y, _ := l.Rect(i)
		if got := l.NodeAt(x+2, y); got != i {
			t.Errorf("NodeAt on %s = %d", g.Nodes[i].Name, got)
		}
	}
}

func TestShortName(t *testing.T) {
	for _, c := range []struct{ name, ver, wantN, wantV string }{
		{"github.com/hashicorp/go-plugin", "v1.6.0", "go-plugin", "v1.6.0"},
		{"github.com/a/b/v2", "v2.1.0", "b/v2", "v2.1.0"},
		{"org.slf4j:slf4j-api", "2.0.9", "slf4j-api", "2.0.9"},
		{"wasi", "0.11.1+wasi-snapshot-preview1", "wasi", "0.11.1"},
		{"golang.org/x/sys", "v0.0.0-20240101000000-abcdefabcdef", "sys", ""},
	} {
		n, v := shortName(c.name, c.ver)
		if n != c.wantN || v != c.wantV {
			t.Errorf("shortName(%q, %q) = %q, %q", c.name, c.ver, n, v)
		}
	}
}

func TestRandomGraphsStayTraceable(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for round := range 40 {
		n := 5 + r.Intn(40)
		g := &Graph{}
		for i := range n {
			g.Nodes = append(g.Nodes, Node{Name: fmt.Sprintf("p%02d", i), Version: "1.0.0"})
		}
		for range n * 2 {
			a, b := r.Intn(n), r.Intn(n)
			if a < b {
				g.Edges = append(g.Edges, [2]int{a, b})
			}
		}
		for _, v := range []*View{Whole(g), Focus(g, r.Intn(n), 2, 150)} {
			l := New(v, Options{FitWidth: 120})
			if w := litWrong(l); len(w) > 0 {
				t.Errorf("round %d: lit lines lead astray: %v", round, w)
			}
		}
	}
}

// TestSampleGraphs lays out real graphs from GRAPHDRAW_SAMPLES, a JSON list
// of {name, nodes: [[id, name, version]], edges: [[id, id]]}, when it is
// set.
func TestSampleGraphs(t *testing.T) {
	path := os.Getenv("GRAPHDRAW_SAMPLES")
	if path == "" {
		t.Skip("GRAPHDRAW_SAMPLES not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var samples []struct {
		Name  string      `json:"name"`
		Nodes [][3]string `json:"nodes"`
		Edges [][2]string `json:"edges"`
	}
	if err := json.Unmarshal(data, &samples); err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		g := &Graph{}
		at := map[string]int{}
		for i, nd := range s.Nodes {
			at[nd[0]] = i
			g.Nodes = append(g.Nodes, Node{Name: nd[1], Version: nd[2]})
		}
		for _, e := range s.Edges {
			a, okA := at[e[0]]
			b, okB := at[e[1]]
			if okA && okB {
				g.Edges = append(g.Edges, [2]int{a, b})
			}
		}
		requiredBy, _ := g.Degrees()
		hub := 0
		for i := range requiredBy {
			if requiredBy[i] > requiredBy[hub] {
				hub = i
			}
		}
		start := time.Now()
		var whole *Layout
		if len(g.Nodes) <= 200 {
			whole = New(Whole(g), Options{FitWidth: 110})
		}
		wholeTime := time.Since(start)
		start = time.Now()
		focus := New(Focus(g, hub, 2, 150), Options{FitWidth: 110})
		focusTime := time.Since(start)
		wrong := litWrong(focus)
		desc := "-"
		if whole != nil {
			desc = fmt.Sprintf("%dx%d crossings %d (%v)", whole.W, whole.H, whole.Crossings, wholeTime.Round(time.Millisecond))
			wrong = append(wrong, litWrong(whole)...)
		}
		t.Logf("%-40s %4d packages · whole %s · focus %s %dx%d (%v) · wrong %d", s.Name, len(g.Nodes), desc, g.Nodes[hub].Name, focus.W, focus.H, focusTime.Round(time.Millisecond), len(wrong))
		if len(wrong) > 0 {
			t.Errorf("%s: %v", s.Name, wrong[:min(3, len(wrong))])
		}
	}
}

func TestGroupsAreDrawnInBandsOfTheirOwn(t *testing.T) {
	g := &Graph{Groups: []string{"npm", "Cargo"}}
	add := func(name string, group int) int {
		g.Nodes = append(g.Nodes, Node{Name: name, Version: "1.0.0", Group: group})
		return len(g.Nodes) - 1
	}
	web, api := add("web", 0), add("api", 1)
	for _, name := range []string{"react", "vite", "zod"} {
		g.Edges = append(g.Edges, [2]int{web, add(name, 0)})
	}
	for _, name := range []string{"serde", "tokio"} {
		g.Edges = append(g.Edges, [2]int{api, add(name, 1)})
	}
	l := New(Whole(g), Options{})
	if len(l.Bands) != 2 || l.Bands[0].Label != "npm" || l.Bands[1].Label != "Cargo" {
		t.Fatalf("bands = %+v", l.Bands)
	}
	for i, nd := range g.Nodes {
		_, y, _ := l.Rect(i)
		top, bottom := l.Bands[nd.Group].Y, l.H
		if nd.Group+1 < len(l.Bands) {
			bottom = l.Bands[nd.Group+1].Y - 1
		}
		if y <= top || y >= bottom {
			t.Errorf("%s on row %d, outside its band %d..%d", nd.Name, y, top, bottom)
		}
	}
	drawn := text(l.Render(0, 0, l.W, l.H, -1, DefaultGlyphs))
	for _, want := range []string{"── npm ─", "── Cargo ─"} {
		if !strings.Contains(drawn, want) {
			t.Errorf("drawing lacks %q:\n%s", want, drawn)
		}
	}
	// Sideways moves stay in the cursor's band.
	for i, nd := range g.Nodes {
		if to := l.Move(i, 1, 0); g.Nodes[to].Group != nd.Group {
			t.Errorf("right from %s went to %s in another band", nd.Name, g.Nodes[to].Name)
		}
	}
	// Hops past the edge of the graph end the walk.
	if v := Focus(g, web, 1<<40, 0); v.Len() != 4 || v.Before != 0 || v.After != 0 {
		t.Errorf("focus on web: %d packages, %d before, %d after", v.Len(), v.Before, v.After)
	}
	if one := New(Whole(&Graph{Nodes: g.Nodes[:1], Groups: g.Groups}), Options{}); len(one.Bands) != 0 {
		t.Errorf("one group drew bands: %+v", one.Bands)
	}
	t.Log("\n" + drawn)
}

// With the cursor on a Root, everything it leads to is lit: heavy lines to
// what it requires, light ones further on. What only another root leads to
// stays dim, and so does what is further on from any other node.
func TestRootLightsAllItLeadsTo(t *testing.T) {
	g := &Graph{Nodes: []Node{
		{Name: "api", Root: true}, {Name: "web", Root: true},
		{Name: "hosting"}, {Name: "options"}, {Name: "primitives"}, {Name: "redis"}, {Name: "pipelines"},
	}, Edges: [][2]int{{0, 2}, {2, 3}, {3, 4}, {1, 5}, {5, 6}, {5, 4}}}
	v := Whole(g)
	l := New(v, Options{})
	drawn := func(cursor int) (names map[string]Class, lines map[Class]int) {
		grid := l.Render(0, 0, l.W, l.H, v.Index(cursor), DefaultGlyphs)
		names, lines = map[string]Class{}, map[Class]int{}
		for i, n := range g.Nodes {
			x, y, _ := l.Rect(v.Index(i))
			names[n.Name] = grid[y][x+2].Class
		}
		for _, row := range grid {
			for _, c := range row {
				lines[c.Class]++
			}
		}
		return names, lines
	}
	names, lines := drawn(0)
	want := map[string]Class{"api": ClassCursor, "hosting": ClassName, "options": ClassName, "primitives": ClassName, "web": ClassDim, "redis": ClassDim, "pipelines": ClassDim}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("names %v, want %v", names, want)
	}
	if lines[ClassLineOut] == 0 || lines[ClassLineFar] == 0 || lines[ClassLineDim] == 0 {
		t.Errorf("lines %v, want near, far and dim ones", lines)
	}
	names, lines = drawn(2)
	if names["primitives"] != ClassDim || lines[ClassLineFar] != 0 {
		t.Errorf("on a package: primitives %v, %d far cells", names["primitives"], lines[ClassLineFar])
	}
}
