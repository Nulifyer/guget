package graphdraw

import "unicode/utf8"

// Class is what a cell shows, for the caller to style.
type Class uint8

const (
	ClassNone Class = iota
	// ClassLineDim is a line away from the cursor.
	ClassLineDim
	// ClassLine is a line when there is no cursor.
	ClassLine
	// ClassLineOut is a line from the cursor to what it requires.
	ClassLineOut
	// ClassLineFar is a line further on from a Node.Root cursor.
	ClassLineFar
	// ClassLineIn is a line from a requirer to the cursor.
	ClassLineIn
	// ClassCursor is the cursor's marker and name; ClassCursorVersion its
	// version.
	ClassCursor
	ClassCursorVersion
	// ClassName is a package's name, ClassNameDirect a direct package's.
	ClassName
	ClassNameDirect
	ClassVersion
	// ClassDim is a package away from the cursor.
	ClassDim
	// ClassCycle is the ↺ after a package on a cycle.
	ClassCycle
	// ClassAlert is the ▲ after a package Node.Alert marks.
	ClassAlert
	// ClassGroup is a group's name on its band's rule; the rule itself is
	// ClassLineDim.
	ClassGroup
)

// Cell is one terminal cell.
type Cell struct {
	Rune  rune
	Class Class
}

// Glyphs are the glyph choices a terminal can draw.
type Glyphs struct {
	// Heavy draws the cursor's lines with heavy box glyphs.
	Heavy bool
	// Round draws bends as arcs (╭) rather than corners (┌).
	Round bool
	// Arrow marks where a line enters a package; Cursor marks the cursor.
	Arrow, Cursor rune
	// Cycle and Alert follow a package on a cycle, or one Node.Alert marks.
	Cycle, Alert rune
}

// DefaultGlyphs are the glyphs for a terminal that draws box drawing,
// arcs and heavy lines.
var DefaultGlyphs = Glyphs{Heavy: true, Round: true, Arrow: '▶', Cursor: '›', Cycle: '↺', Alert: '▲'}

const (
	up, down, leftBit, rightBit = 1, 2, 4, 8
)

const (
	prioDim  = 1
	prioNorm = 2
	prioFar  = 3
	prioOut  = 4 // from here on, lines are heavy
	prioIn   = 5
)

var lineClass = map[int]Class{prioDim: ClassLineDim, prioNorm: ClassLine, prioFar: ClassLineFar, prioOut: ClassLineOut, prioIn: ClassLineIn}

var roundGlyphs = map[int]rune{
	up | down: '│', leftBit | rightBit: '─', down | rightBit: '╭', down | leftBit: '╮', up | rightBit: '╰', up | leftBit: '╯',
	up | down | rightBit: '├', up | down | leftBit: '┤', leftBit | rightBit | down: '┬', leftBit | rightBit | up: '┴', 15: '┼',
	up: '│', down: '│', leftBit: '─', rightBit: '─',
}

var squareGlyphs = func() map[int]rune {
	m := map[int]rune{}
	for k, v := range roundGlyphs {
		m[k] = v
	}
	m[down|rightBit], m[down|leftBit], m[up|rightBit], m[up|leftBit] = '┌', '┐', '└', '┘'
	return m
}()

// weighted is the box glyph for each arm weight (up, down, left, right):
// 0 none, 1 light, 2 heavy.
var weighted = map[[4]int]rune{
	{0, 0, 0, 1}: '╶', {0, 0, 0, 2}: '╺', {0, 0, 1, 0}: '╴', {0, 0, 1, 1}: '─',
	{0, 0, 1, 2}: '╼', {0, 0, 2, 0}: '╸', {0, 0, 2, 1}: '╾', {0, 0, 2, 2}: '━',
	{0, 1, 0, 0}: '╷', {0, 1, 0, 1}: '┌', {0, 1, 0, 2}: '┍', {0, 1, 1, 0}: '┐',
	{0, 1, 1, 1}: '┬', {0, 1, 1, 2}: '┮', {0, 1, 2, 0}: '┑', {0, 1, 2, 1}: '┭',
	{0, 1, 2, 2}: '┯', {0, 2, 0, 0}: '╻', {0, 2, 0, 1}: '┎', {0, 2, 0, 2}: '┏',
	{0, 2, 1, 0}: '┒', {0, 2, 1, 1}: '┰', {0, 2, 1, 2}: '┲', {0, 2, 2, 0}: '┓',
	{0, 2, 2, 1}: '┱', {0, 2, 2, 2}: '┳', {1, 0, 0, 0}: '╵', {1, 0, 0, 1}: '└',
	{1, 0, 0, 2}: '┕', {1, 0, 1, 0}: '┘', {1, 0, 1, 1}: '┴', {1, 0, 1, 2}: '┶',
	{1, 0, 2, 0}: '┙', {1, 0, 2, 1}: '┵', {1, 0, 2, 2}: '┷', {1, 1, 0, 0}: '│',
	{1, 1, 0, 1}: '├', {1, 1, 0, 2}: '┝', {1, 1, 1, 0}: '┤', {1, 1, 1, 1}: '┼',
	{1, 1, 1, 2}: '┾', {1, 1, 2, 0}: '┥', {1, 1, 2, 1}: '┽', {1, 1, 2, 2}: '┿',
	{1, 2, 0, 0}: '╽', {1, 2, 0, 1}: '┟', {1, 2, 0, 2}: '┢', {1, 2, 1, 0}: '┧',
	{1, 2, 1, 1}: '╁', {1, 2, 1, 2}: '╆', {1, 2, 2, 0}: '┪', {1, 2, 2, 1}: '╅',
	{1, 2, 2, 2}: '╈', {2, 0, 0, 0}: '╹', {2, 0, 0, 1}: '┖', {2, 0, 0, 2}: '┗',
	{2, 0, 1, 0}: '┚', {2, 0, 1, 1}: '┸', {2, 0, 1, 2}: '┺', {2, 0, 2, 0}: '┛',
	{2, 0, 2, 1}: '┹', {2, 0, 2, 2}: '┻', {2, 1, 0, 0}: '╿', {2, 1, 0, 1}: '┞',
	{2, 1, 0, 2}: '┡', {2, 1, 1, 0}: '┦', {2, 1, 1, 1}: '╀', {2, 1, 1, 2}: '╄',
	{2, 1, 2, 0}: '┩', {2, 1, 2, 1}: '╃', {2, 1, 2, 2}: '╇', {2, 2, 0, 0}: '┃',
	{2, 2, 0, 1}: '┠', {2, 2, 0, 2}: '┣', {2, 2, 1, 0}: '┨', {2, 2, 1, 1}: '╂',
	{2, 2, 1, 2}: '╊', {2, 2, 2, 0}: '┫', {2, 2, 2, 1}: '╉', {2, 2, 2, 2}: '╋',
}

type half struct {
	bit, prio, net int
}

type piece struct {
	vertical bool
	a, b, at int // from a to b, at row (horizontal) or column (vertical)
}

// pieces are the straight parts of one segment in the gap after column k.
func (l *Layout) pieces(k int, nt *net, a, b int) []piece {
	g := l.gaps[k]
	xa, xb := l.outX[a], l.X[k+1]
	ya, yb := l.cy[a], l.cy[b]
	if nt.col < 0 {
		return []piece{{false, xa, xb, ya}}
	}
	xc := g.x + 1 + l.sp*nt.col
	return []piece{{false, xa, xc, ya}, {true, ya, yb, xc}, {false, xc, xb, yb}}
}

func (l *Layout) segNets() map[[2]int]struct {
	k  int
	nt *net
} {
	out := map[[2]int]struct {
		k  int
		nt *net
	}{}
	for k, g := range l.gaps {
		for _, nt := range g.nets {
			for _, e := range nt.edges {
				out[e] = struct {
					k  int
					nt *net
				}{k, nt}
			}
		}
	}
	return out
}

// Neighbours are cursor's requirers and requirements by drawn edges.
func (l *Layout) Neighbours(cursor int) (requirers, requirements []int) {
	if cursor < 0 || cursor >= l.n {
		return nil, nil
	}
	return l.pred[cursor], l.succ[cursor]
}

// reach is everything a leads to by drawn edges, a itself included.
func (l *Layout) reach(a int) map[int]bool {
	out := map[int]bool{a: true}
	for todo := []int{a}; len(todo) > 0; {
		n := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, b := range l.succ[n] {
			if !out[b] {
				out[b] = true
				todo = append(todo, b)
			}
		}
	}
	return out
}

// Render draws the window of the drawing whose top-left cell is (x0, y0),
// w by h cells, with cursor (a view index, or -1) and its lines lit.
func (l *Layout) Render(x0, y0, w, h, cursor int, glyphs Glyphs) [][]Cell {
	grid := make([][]Cell, max(0, h))
	for i := range grid {
		grid[i] = make([]Cell, max(0, w))
		for j := range grid[i] {
			grid[i][j].Rune = ' '
		}
	}
	put := func(x, y int, r rune, c Class) {
		x, y = x-x0, y-y0
		if y >= 0 && y < h && x >= 0 && x < w {
			grid[y][x] = Cell{r, c}
		}
	}
	text := func(x, y int, s string, c Class) {
		for _, r := range s {
			put(x, y, r, c)
			x++
		}
	}
	for _, b := range l.Bands {
		if b.Y < y0 || b.Y >= y0+h {
			continue
		}
		// The rule spans what is shown and its name stays at the left, so
		// both are there wherever the drawing is panned.
		for x := x0; x < x0+w; x++ {
			put(x, b.Y, '─', ClassLineDim)
		}
		if b.Label != "" {
			put(x0+2, b.Y, ' ', ClassNone)
			text(x0+3, b.Y, b.Label, ClassGroup)
			put(x0+3+utf8.RuneCountInString(b.Label), b.Y, ' ', ClassNone)
		}
	}
	lit := cursor >= 0 && cursor < l.n
	state := map[int]int{}
	segPrio := map[[2]int]int{}
	var reach map[int]bool
	if lit && l.view.nodes[cursor].Root {
		reach = l.reach(cursor)
	}
	for _, e := range l.edges {
		p := prioNorm
		if lit {
			switch {
			case e[1] == cursor:
				p = prioIn
				state[e[0]] = prioIn
			case e[0] == cursor:
				p = prioOut
				state[e[1]] = prioOut
			case reach[e[0]]:
				p = prioFar
				state[e[1]] = max(state[e[1]], prioFar)
			default:
				p = prioDim
			}
		}
		for _, s := range l.path[e] {
			segPrio[s] = max(segPrio[s], p)
		}
	}
	cells := map[[2]int][]half{}
	addH := func(x1, x2, y, p, id int) {
		if y < y0 || y >= y0+h {
			return
		}
		if x1 > x2 {
			x1, x2 = x2, x1
		}
		for x := max(x1, x0-1); x <= min(x2, x0+w); x++ {
			if x > x1 {
				cells[[2]int{x, y}] = append(cells[[2]int{x, y}], half{leftBit, p, id})
			}
			if x < x2 {
				cells[[2]int{x, y}] = append(cells[[2]int{x, y}], half{rightBit, p, id})
			}
		}
	}
	addV := func(x, y1, y2, p, id int) {
		if x < x0 || x >= x0+w {
			return
		}
		if y1 > y2 {
			y1, y2 = y2, y1
		}
		for y := max(y1, y0-1); y <= min(y2, y0+h); y++ {
			if y > y1 {
				cells[[2]int{x, y}] = append(cells[[2]int{x, y}], half{up, p, id})
			}
			if y < y2 {
				cells[[2]int{x, y}] = append(cells[[2]int{x, y}], half{down, p, id})
			}
		}
	}
	ins := map[int]int{}
	for s, at := range l.segNets() {
		p, ok := segPrio[s]
		if !ok {
			p = prioDim
		}
		a, b := s[0], s[1]
		ya, yb := l.cy[a], l.cy[b]
		if max(ya, yb) >= y0-1 && min(ya, yb) <= y0+h {
			for _, pc := range l.pieces(at.k, at.nt, a, b) {
				if pc.vertical {
					addV(pc.at, pc.a, pc.b, p, at.nt.id)
				} else {
					addH(pc.a, pc.b, pc.at, p, at.nt.id)
				}
			}
		}
		if !l.isDummy(b) {
			ins[b] = max(ins[b], p)
		}
	}
	chars := squareGlyphs
	if glyphs.Round {
		chars = roundGlyphs
	}
	for at, halves := range cells {
		mask, best := 0, 0
		type netMask struct{ mask, prio int }
		per := map[int]netMask{}
		for _, hf := range halves {
			mask |= hf.bit
			best = max(best, hf.prio)
			m := per[hf.net]
			per[hf.net] = netMask{m.mask | hf.bit, max(m.prio, hf.prio)}
		}
		c := chars[mask]
		p := best
		if glyphs.Heavy && best >= prioOut {
			var arms [4]int
			for _, hf := range halves {
				wgt := 1
				if hf.prio >= prioOut {
					wgt = 2
				}
				i := armIndex(hf.bit)
				arms[i] = max(arms[i], wgt)
			}
			// A line's end cell still draws a whole cell.
			switch {
			case arms == [4]int{arms[0], 0, 0, 0}:
				arms[1] = arms[0]
			case arms == [4]int{0, arms[1], 0, 0}:
				arms[0] = arms[1]
			case arms == [4]int{0, 0, arms[2], 0}:
				arms[3] = arms[2]
			case arms == [4]int{0, 0, 0, arms[3]}:
				arms[2] = arms[3]
			}
			if r, ok := weighted[arms]; ok {
				c = r
			}
		}
		if mask == 15 && len(per) > 1 {
			crossing := true
			vs, hs := 0, 0
			for _, m := range per {
				switch m.mask {
				case up | down:
					vs = max(vs, m.prio)
				case leftBit | rightBit:
					hs = max(hs, m.prio)
				default:
					crossing = false
				}
			}
			if crossing {
				// Two lines cross without joining: one passes over.
				if hs > vs {
					c, p = '─', hs
					if glyphs.Heavy && hs >= prioOut {
						c = '━'
					}
				} else {
					c, p = '│', vs
					if glyphs.Heavy && vs >= prioOut {
						c = '┃'
					}
				}
			}
		}
		put(at[0], at[1], c, lineClass[p])
	}
	for k, col := range l.layers {
		X, W := l.X[k], l.colw[k]
		if X+W <= x0 || X >= x0+w {
			continue
		}
		for _, a := range col {
			if l.isDummy(a) {
				continue
			}
			y := l.cy[a]
			if y < y0 || y >= y0+h {
				continue
			}
			t := l.text[a]
			direct := l.view.nodes[a].Direct
			nameC, verC := ClassName, ClassVersion
			if direct {
				nameC = ClassNameDirect
			}
			dimmed := false
			switch {
			case a == cursor:
				nameC, verC = ClassCursor, ClassCursorVersion
				put(X+1, y, glyphs.Cursor, ClassCursor)
			case state[a] != 0:
			case lit:
				nameC, verC, dimmed = ClassDim, ClassDim, true
			}
			text(X+2, y, t.name, nameC)
			x := X + 2 + utf8.RuneCountInString(t.name)
			if t.ver != "" {
				text(x+1, y, t.ver, verC)
				x += 1 + utf8.RuneCountInString(t.ver)
			}
			if t.marks != "" {
				x++
				for _, r := range t.marks {
					switch r {
					case '↺':
						c := ClassCycle
						if dimmed || a == cursor {
							c = verC
						}
						put(x, y, glyphs.Cycle, c)
					case '▲':
						put(x, y, glyphs.Alert, ClassAlert)
					}
					x++
				}
			}
			if p, ok := ins[a]; ok {
				put(X, y, glyphs.Arrow, lineClass[p])
			}
		}
	}
	return grid
}

// NodeAt is the view index of the package drawn at cell (x, y), or -1.
func (l *Layout) NodeAt(x, y int) int {
	for k, col := range l.layers {
		if x < l.X[k] || x >= l.X[k]+l.colw[k] {
			continue
		}
		for _, a := range col {
			if !l.isDummy(a) && l.cy[a] == y && x < l.X[k]+2+l.text[a].width {
				return a
			}
		}
	}
	return -1
}

// Rect is the cells package i takes: its column's first cell and width,
// and its row.
func (l *Layout) Rect(i int) (x, y, w int) {
	k := l.layer[i]
	return l.X[k], l.cy[i], l.colw[k]
}

// First is the top package of the leftmost column in the window at
// (x0, y0), w by h cells; of the whole drawing when the window has none,
// and -1 when there is none at all.
func (l *Layout) First(x0, y0, w, h int) int {
	first := -1
	for k, col := range l.layers {
		for _, a := range col {
			if l.isDummy(a) {
				continue
			}
			if first < 0 {
				first = a
			}
			if y := l.cy[a]; l.X[k] >= x0 && l.X[k] < x0+w && y >= y0 && y < y0+h {
				return a
			}
		}
	}
	return first
}

// HeadX is the first cell of column k's heading, or -1 when the column is
// not drawn.
func (l *Layout) HeadX(k int) int {
	if k < 0 || k >= len(l.X) {
		return -1
	}
	return l.X[k] + 2
}

// Move is the package the cursor moves to: up or down its column (dy), or
// left to a requirer and right to a requirement (dx), the nearest row
// first; where it has none, to the nearest package of the next column
// that has one. It returns cursor when there is nowhere to go.
func (l *Layout) Move(cursor, dx, dy int) int {
	if cursor < 0 || cursor >= l.n {
		return cursor
	}
	k, i := l.index[cursor][0], l.index[cursor][1]
	if dy != 0 {
		col := l.layers[k]
		for j := i + dy; j >= 0 && j < len(col); j += dy {
			if !l.isDummy(col[j]) {
				return col[j]
			}
		}
		return cursor
	}
	if dx == 0 {
		return cursor
	}
	near := func(cands []int) int {
		best, bestD := -1, 0
		for _, c := range cands {
			d := l.cy[c] - l.cy[cursor]
			if d < 0 {
				d = -d
			}
			if best < 0 || d < bestD {
				best, bestD = c, d
			}
		}
		return best
	}
	linked := l.succ[cursor]
	if dx < 0 {
		linked = l.pred[cursor]
	}
	if len(linked) > 0 {
		target := l.layer[linked[0]]
		for _, c := range linked {
			if (dx < 0 && l.layer[c] > target) || (dx > 0 && l.layer[c] < target) {
				target = l.layer[c]
			}
		}
		var cands []int
		for _, c := range linked {
			if l.layer[c] == target {
				cands = append(cands, c)
			}
		}
		return near(cands)
	}
	for j := k + dx; j >= 0 && j < len(l.layers); j += dx {
		var real []int
		for _, c := range l.layers[j] {
			// A band's packages are a graph of their own: the cursor
			// leaves one only up or down.
			if !l.isDummy(c) && (!l.banded || l.group[c] == l.group[cursor]) {
				real = append(real, c)
			}
		}
		if len(real) > 0 {
			return near(real)
		}
	}
	return cursor
}

// Columns is the number of columns.
func (l *Layout) Columns() int { return len(l.layers) }

func armIndex(bit int) int {
	switch bit {
	case up:
		return 0
	case down:
		return 1
	case leftBit:
		return 2
	}
	return 3
}
