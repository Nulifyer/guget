package graphdraw

import (
	"math"
	"slices"
	"sort"
	"unicode/utf8"
)

// Layout is a View placed on a grid: columns, rows, and the lines between
// columns. Real nodes keep their view index; the bends of edges that span
// several columns are dummy nodes after them.
type Layout struct {
	view *View
	n    int // real nodes; ids n and up are dummies

	edges [][2]int // edges drawn, between real nodes
	path  map[[2]int][][2]int
	pred  [][]int // real requirers of each real node, by drawn edges
	succ  [][]int

	layer  []int   // column of every node, dummies too
	layers [][]int // nodes of each column, top to bottom
	xs, xp [][]int // segment neighbours: next column, previous column
	index  [][2]int

	text []nodeText
	cy   []int

	// group is every node's group, dummies taking their line's; banded is
	// set when the view has two or more groups, each drawn in a band.
	group  []int
	banded bool
	// Bands are the groups' bands, top to bottom.
	Bands []Band

	// X is the first cell of each column, colw its width.
	X, colw []int
	gaps    []gap
	sp      int
	outX    []int

	// W and H are the size of the drawing in cells.
	W, H int
	// Crossings counts lines crossing lines; Joins lines joining a bus
	// another line also uses.
	Crossings, Joins int
}

// Band is one group's part of the drawing: row Y holds a rule with the
// group's name, and its packages are on the rows under it.
type Band struct {
	Y     int
	Label string
}

type nodeText struct {
	name, ver, marks string
	width            int
}

type gap struct {
	x, w  int
	ncols int
	nets  []*net
}

// net is a star between two columns: one requirer and what it requires,
// or one required package and its requirers. Its lines share one bus
// column (col), or run straight across when all its rows are one.
type net struct {
	id     int
	edges  [][2]int
	S, T   []int
	sy, ty map[int]bool
	lo, hi int
	col    int
	needs  bool
}

func (l *Layout) isDummy(i int) bool { return i >= l.n }

// View is the view the layout draws.
func (l *Layout) View() *View { return l.view }

// Options are the layout's choices.
type Options struct {
	// FitWidth is the width the layout tries to keep within, by cutting
	// names and packing lines; 0 never cuts.
	FitWidth int
}

// New lays v out.
func New(v *View, opt Options) *Layout {
	l := &Layout{view: v, n: len(v.nodes)}
	n := l.n
	edges := v.edges
	if v.fixed == nil {
		implied := impliedEdges(n, edges)
		edges = slices.DeleteFunc(slices.Clone(edges), func(e [2]int) bool { return implied[e] })
	}
	l.edges = edges
	l.succ, l.pred = make([][]int, n), make([][]int, n)
	for _, e := range edges {
		l.succ[e[0]] = append(l.succ[e[0]], e[1])
		l.pred[e[1]] = append(l.pred[e[1]], e[0])
	}

	// 1. Columns: fixed by a focus, or the longest path, with packages
	// nothing requires pulled next to what they require.
	layer := make([]int, n)
	if v.fixed != nil {
		copy(layer, v.fixed)
	} else {
		indeg := make([]int, n)
		for i := range n {
			indeg[i] = len(l.pred[i])
		}
		var queue []int
		for i := range n {
			if indeg[i] == 0 {
				queue = append(queue, i)
			}
		}
		for len(queue) > 0 {
			a := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			for _, b := range l.succ[a] {
				layer[b] = max(layer[b], layer[a]+1)
				indeg[b]--
				if indeg[b] == 0 {
					queue = append(queue, b)
				}
			}
		}
		for i := range n {
			if len(l.pred[i]) == 0 && len(l.succ[i]) > 0 {
				lo := math.MaxInt
				for _, b := range l.succ[i] {
					lo = min(lo, layer[b])
				}
				layer[i] = lo - 1
			}
		}
	}
	nl := 1
	for _, k := range layer {
		nl = max(nl, k+1)
	}

	// 2. Edges that span columns: one chain of bends per requirer, or per
	// required package when it has more of them.
	longOut, longIn := make([]int, n), make([]int, n)
	for _, e := range edges {
		if layer[e[1]]-layer[e[0]] > 1 {
			longOut[e[0]]++
			longIn[e[1]]++
		}
	}
	type dkey struct {
		target    bool
		id, layer int
	}
	dummies := map[dkey]int{}
	l.layer = layer
	l.group = make([]int, n)
	present := map[int]bool{}
	for i, nd := range v.nodes {
		l.group[i] = nd.Group
		present[nd.Group] = true
	}
	l.banded = len(v.groups) > 1 && len(present) > 1
	l.path = map[[2]int][][2]int{}
	segs := map[[2]int]bool{}
	for _, e := range edges {
		u, w := e[0], e[1]
		if layer[w]-layer[u] == 1 {
			l.path[e] = [][2]int{e}
			segs[e] = true
			continue
		}
		key := dkey{false, u, 0}
		if longIn[w] > longOut[u] {
			key = dkey{true, w, 0}
		}
		chain := []int{u}
		for k := layer[u] + 1; k < layer[w]; k++ {
			key.layer = k
			d, ok := dummies[key]
			if !ok {
				d = len(l.layer)
				dummies[key] = d
				l.layer = append(l.layer, k)
				l.group = append(l.group, l.group[u])
			}
			chain = append(chain, d)
		}
		chain = append(chain, w)
		var p [][2]int
		for i := 0; i+1 < len(chain); i++ {
			s := [2]int{chain[i], chain[i+1]}
			p = append(p, s)
			segs[s] = true
		}
		l.path[e] = p
	}
	total := len(l.layer)
	l.xs, l.xp = make([][]int, total), make([][]int, total)
	segList := make([][2]int, 0, len(segs))
	for s := range segs {
		segList = append(segList, s)
	}
	slices.SortFunc(segList, func(a, b [2]int) int {
		if c := l.compare(a[0], b[0]); c != 0 {
			return c
		}
		return l.compare(a[1], b[1])
	})
	for _, s := range segList {
		l.xs[s[0]] = append(l.xs[s[0]], s[1])
		l.xp[s[1]] = append(l.xp[s[1]], s[0])
	}

	// 3. Order in a column: depth first so siblings start together, then
	// barycentre sweeps, then neighbour swaps.
	l.order(nl)
	if l.banded {
		// No line joins two groups, so keeping each together in a column
		// adds no crossing.
		for k, col := range l.layers {
			slices.SortStableFunc(col, func(a, b int) int { return l.group[a] - l.group[b] })
			for i, a := range col {
				l.index[a] = [2]int{k, i}
			}
		}
	}

	// 4. Text and rows.
	l.text = make([]nodeText, n)
	l.setText(28)
	l.cy = make([]int, total)
	for _, col := range l.layers {
		for i, a := range col {
			l.cy[a] = i
		}
	}
	for it := range 10 {
		both := it >= 8
		if it%2 == 0 {
			for k := 1; k < nl; k++ {
				l.place(k, true, both)
			}
		} else {
			for k := nl - 2; k >= 0; k-- {
				l.place(k, both, true)
			}
		}
	}
	l.band()

	// 5. Lines between columns; rows pushed apart where a line entering a
	// package would run into one leaving another.
	attempts := 80
	if len(segs) >= 600 {
		attempts = 8
	}
	for range attempts {
		l.gaps = l.gaps[:0]
		l.Crossings, l.Joins = 0, 0
		clash := -1
		for k := 0; k+1 < nl; k++ {
			g, crossings, joins, c := l.route(k)
			l.gaps = append(l.gaps, g)
			l.Crossings += crossings
			l.Joins += joins
			if clash < 0 {
				clash = c
			}
		}
		if clash < 0 {
			break
		}
		at := l.index[clash]
		for _, a := range l.layers[at[0]][at[1]:] {
			l.cy[a]++
		}
		l.band()
	}
	if !l.banded {
		top := math.MaxInt
		for _, y := range l.cy {
			top = min(top, y)
		}
		for i := range l.cy {
			l.cy[i] -= top
		}
	}

	// 6. Widths: names are cut, then bus columns packed, until the drawing
	// fits.
	fit := opt.FitWidth
	steps := []struct{ limit, sp int }{{64, 2}, {48, 2}, {40, 2}, {32, 2}, {28, 2}, {26, 2}, {24, 2}, {24, 1}, {22, 1}, {20, 1}, {18, 1}, {16, 1}, {14, 1}, {12, 1}}
	if fit <= 0 {
		fit = math.MaxInt
		steps = steps[:1]
		steps[0].limit = math.MaxInt
	}
	for _, step := range steps {
		l.setText(step.limit)
		l.sp = step.sp
		l.colw = make([]int, nl)
		for k, col := range l.layers {
			w, real, out := 0, false, false
			for _, a := range col {
				if l.isDummy(a) {
					continue
				}
				real = true
				w = max(w, l.text[a].width)
				out = out || len(l.xs[a]) > 0
			}
			switch {
			case !real:
				w = 1
			case out:
				w += 4
			default:
				w += 2
			}
			if h, ok := v.Heads[k]; ok {
				w = max(w, utf8.RuneCountInString(h)+2)
			}
			l.colw[k] = w
		}
		l.X = make([]int, nl)
		x := 0
		for k := range nl {
			l.X[k] = x
			x += l.colw[k]
			if k < nl-1 {
				g := &l.gaps[k]
				g.x = x
				g.w = 2
				if g.ncols > 0 {
					g.w = l.sp*(g.ncols-1) + 3
				}
				x += g.w
			}
		}
		l.W = x
		if x <= fit {
			break
		}
	}
	for _, b := range l.Bands {
		l.W = max(l.W, utf8.RuneCountInString(b.Label)+6)
	}
	l.H = 0
	for _, y := range l.cy {
		l.H = max(l.H, y+1)
	}
	l.outX = make([]int, total)
	for k, col := range l.layers {
		for _, a := range col {
			if l.isDummy(a) {
				l.outX[a] = l.X[k]
			} else {
				l.outX[a] = min(l.X[k]+l.colw[k]-1, l.X[k]+2+l.text[a].width+1)
			}
		}
	}
	return l
}

// band moves each group's rows under the one before, with a blank row
// and the group's rule row between them.
func (l *Layout) band() {
	if !l.banded {
		return
	}
	lo, hi := map[int]int{}, map[int]int{}
	for a, g := range l.group {
		if y, ok := lo[g]; !ok || l.cy[a] < y {
			lo[g] = l.cy[a]
		}
		if y, ok := hi[g]; !ok || l.cy[a] > y {
			hi[g] = l.cy[a]
		}
	}
	groups := make([]int, 0, len(lo))
	for g := range lo {
		groups = append(groups, g)
	}
	slices.Sort(groups)
	shift := map[int]int{}
	l.Bands = l.Bands[:0]
	next := 1
	for _, g := range groups {
		shift[g] = next - lo[g]
		label := ""
		if g >= 0 && g < len(l.view.groups) {
			label = l.view.groups[g]
		}
		l.Bands = append(l.Bands, Band{Y: next - 1, Label: label})
		next = hi[g] + shift[g] + 3
	}
	for a, g := range l.group {
		l.cy[a] += shift[g]
	}
}

// compare orders nodes for a stable start: dummies first, then by name.
func (l *Layout) compare(a, b int) int {
	da, db := l.isDummy(a), l.isDummy(b)
	switch {
	case da && db:
		return a - b
	case da:
		return -1
	case db:
		return 1
	}
	return compareNodes(l.view.nodes, a, b)
}

func (l *Layout) order(nl int) {
	total := len(l.layer)
	layers := make([][]int, nl)
	seen := make([]bool, total)
	visit := func(start int) {
		stack := []int{start}
		for len(stack) > 0 {
			a := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[a] {
				continue
			}
			seen[a] = true
			layers[l.layer[a]] = append(layers[l.layer[a]], a)
			for i := len(l.xs[a]) - 1; i >= 0; i-- {
				stack = append(stack, l.xs[a][i])
			}
		}
	}
	var roots []int
	for a := range total {
		if len(l.xp[a]) == 0 {
			roots = append(roots, a)
		}
	}
	slices.SortStableFunc(roots, func(a, b int) int {
		if l.layer[a] != l.layer[b] {
			return l.layer[a] - l.layer[b]
		}
		return l.compare(a, b)
	})
	for _, a := range roots {
		visit(a)
	}
	for a := range total {
		visit(a)
	}
	pos := make([]int, total)
	index := func(ls [][]int) {
		for _, col := range ls {
			for i, a := range col {
				pos[a] = i
			}
		}
	}
	gapPairs := func(ls [][]int, k int) [][2]int {
		var pairs [][2]int
		for _, a := range ls[k] {
			for _, b := range l.xs[a] {
				pairs = append(pairs, [2]int{pos[a], pos[b]})
			}
		}
		return pairs
	}
	crossings := func(ls [][]int) int {
		index(ls)
		c := 0
		for k := 0; k+1 < nl; k++ {
			c += inversions(gapPairs(ls, k))
		}
		return c
	}
	clone := func(ls [][]int) [][]int {
		out := make([][]int, len(ls))
		for i := range ls {
			out[i] = slices.Clone(ls[i])
		}
		return out
	}
	best, bestC := clone(layers), crossings(layers)
	bary := make([]float64, total)
	for it := 0; it < 24 && bestC > 0; it++ {
		down := it%2 == 0
		ks := make([]int, 0, nl)
		if down {
			for k := 1; k < nl; k++ {
				ks = append(ks, k)
			}
		} else {
			for k := nl - 2; k >= 0; k-- {
				ks = append(ks, k)
			}
		}
		for _, k := range ks {
			ref := k + 1
			if down {
				ref = k - 1
			}
			for i, a := range layers[ref] {
				pos[a] = i
			}
			for i, a := range layers[k] {
				nb := l.xs[a]
				if down {
					nb = l.xp[a]
				}
				if len(nb) == 0 {
					bary[a] = float64(i)
					continue
				}
				sum := 0
				for _, b := range nb {
					sum += pos[b]
				}
				bary[a] = float64(sum) / float64(len(nb))
			}
			col := layers[k]
			here := make(map[int]int, len(col))
			for i, a := range col {
				here[a] = i
			}
			sort.SliceStable(col, func(i, j int) bool {
				a, b := col[i], col[j]
				if bary[a] != bary[b] {
					return bary[a] < bary[b]
				}
				return here[a] < here[b]
			})
		}
		if c := crossings(layers); c < bestC {
			best, bestC = clone(layers), c
		}
	}
	layers = best
	if bestC > 0 && total <= 700 {
		for range 4 {
			improved := false
			for k := range nl {
				index(layers)
				local := func() int {
					c := 0
					if k > 0 {
						c += inversions(gapPairs(layers, k-1))
					}
					if k < nl-1 {
						c += inversions(gapPairs(layers, k))
					}
					return c
				}
				cur := local()
				col := layers[k]
				for i := 0; i+1 < len(col); i++ {
					a, b := col[i], col[i+1]
					col[i], col[i+1] = b, a
					pos[a], pos[b] = i+1, i
					if c := local(); c < cur {
						cur, improved = c, true
					} else {
						col[i], col[i+1] = a, b
						pos[a], pos[b] = i, i+1
					}
				}
			}
			if !improved {
				break
			}
		}
	}
	l.layers = layers
	l.index = make([][2]int, total)
	for k, col := range layers {
		for i, a := range col {
			l.index[a] = [2]int{k, i}
		}
	}
}

// place moves the rows of column k toward the median row of their
// neighbours on the chosen sides, keeping the column's order and one row
// between packages.
func (l *Layout) place(k int, before, after bool) {
	col := l.layers[k]
	if len(col) == 0 {
		return
	}
	want := make([]float64, len(col))
	wts := make([]float64, len(col))
	for i, a := range col {
		var nb []int
		if before {
			for _, b := range l.xp[a] {
				nb = append(nb, l.cy[b])
			}
		}
		if after {
			for _, b := range l.xs[a] {
				nb = append(nb, l.cy[b])
			}
		}
		if len(nb) == 0 {
			want[i], wts[i] = float64(l.cy[a]), 0.05
			continue
		}
		slices.Sort(nb)
		want[i] = float64(nb[(len(nb)-1)/2]+nb[len(nb)/2]) / 2
		if l.isDummy(a) {
			wts[i] = 4
		} else {
			wts[i] = 1 + 0.2*float64(len(nb))
		}
	}
	targets := make([]float64, len(col))
	for i := range col {
		targets[i] = want[i] - float64(i)
	}
	fit := pav(targets, wts)
	prev := math.MinInt
	for i, a := range col {
		y := int(math.RoundToEven(fit[i])) + i
		if prev != math.MinInt {
			y = max(y, prev+1)
		}
		l.cy[a] = y
		prev = y
	}
}

const bad = 1000

// route groups the lines of the gap after column k into nets and gives
// each net that needs one a bus column, ordered to cut crossings; it
// returns the first package whose entering line runs into a leaving line
// (or -1).
func (l *Layout) route(k int) (g gap, crossings, joins, clash int) {
	clash = -1
	type seg struct{ a, b int }
	var ge []seg
	outd, ind := map[int]int{}, map[int]int{}
	for _, a := range l.layers[k] {
		for _, b := range l.xs[a] {
			ge = append(ge, seg{a, b})
			outd[a]++
			ind[b]++
		}
	}
	type skey struct {
		target bool
		id     int
	}
	stars := map[skey]*net{}
	var keys []skey
	for _, s := range ge {
		key := skey{false, s.a}
		if ind[s.b] > outd[s.a] {
			key = skey{true, s.b}
		}
		nt, ok := stars[key]
		if !ok {
			nt = &net{id: k<<20 | len(keys), sy: map[int]bool{}, ty: map[int]bool{}, col: -1}
			stars[key] = nt
			keys = append(keys, key)
		}
		nt.edges = append(nt.edges, [2]int{s.a, s.b})
	}
	byY := func(ns []int) {
		slices.SortStableFunc(ns, func(a, b int) int { return l.cy[a] - l.cy[b] })
	}
	var nets, colled []*net
	for _, key := range keys {
		nt := stars[key]
		for _, e := range nt.edges {
			if !slices.Contains(nt.S, e[0]) {
				nt.S = append(nt.S, e[0])
			}
			if !slices.Contains(nt.T, e[1]) {
				nt.T = append(nt.T, e[1])
			}
		}
		byY(nt.S)
		byY(nt.T)
		nt.lo, nt.hi = math.MaxInt, math.MinInt
		for _, a := range nt.S {
			nt.sy[l.cy[a]] = true
			nt.lo, nt.hi = min(nt.lo, l.cy[a]), max(nt.hi, l.cy[a])
		}
		for _, b := range nt.T {
			nt.ty[l.cy[b]] = true
			nt.lo, nt.hi = min(nt.lo, l.cy[b]), max(nt.hi, l.cy[b])
		}
		nt.needs = nt.lo != nt.hi
		nets = append(nets, nt)
		if nt.needs {
			colled = append(colled, nt)
		}
	}
	slices.SortStableFunc(colled, func(a, b *net) int {
		if a.lo != b.lo {
			return a.lo - b.lo
		}
		return a.hi - b.hi
	})
	// left scores A's bus column left of B's: crossings, joins, and
	// collisions, where a line entering a package runs into a line
	// leaving another on the same row.
	left := func(A, B *net) (c, j, b int) {
		for y := range A.ty {
			if B.lo <= y && y <= B.hi {
				switch {
				case B.ty[y]:
					j++
				case B.sy[y]:
					b++
				default:
					c++
				}
			}
		}
		for y := range B.sy {
			if A.lo <= y && y <= A.hi {
				switch {
				case A.sy[y]:
					j++
				case !A.ty[y]:
					c++
				}
			}
		}
		return
	}
	var cols [][]*net
	for _, nt := range colled {
		placed := false
		for i := range cols {
			if cols[i][len(cols[i])-1].hi+1 <= nt.lo {
				cols[i] = append(cols[i], nt)
				placed = true
				break
			}
		}
		if !placed {
			cols = append(cols, []*net{nt})
		}
	}
	memo := map[[2]int]float64{}
	pc := func(A, B *net) float64 {
		key := [2]int{A.id, B.id}
		if v, ok := memo[key]; ok {
			return v
		}
		c, j, b := left(A, B)
		v := float64(c) + 0.25*float64(j) + bad*float64(b)
		memo[key] = v
		return v
	}
	cc := func(ca, cb []*net) float64 {
		s := 0.0
		for _, A := range ca {
			for _, B := range cb {
				s += pc(A, B)
			}
		}
		return s
	}
	totalCost := func(order [][]*net) float64 {
		s := 0.0
		for i := range order {
			for j := i + 1; j < len(order); j++ {
				s += cc(order[i], order[j])
			}
		}
		return s
	}
	switch {
	case len(cols) > 1 && len(cols) <= 6:
		best, bestCost := slices.Clone(cols), totalCost(cols)
		permute(len(cols), func(p []int) {
			order := make([][]*net, len(p))
			for i, x := range p {
				order[i] = cols[x]
			}
			if c := totalCost(order); c < bestCost {
				best, bestCost = order, c
			}
		})
		cols = best
	case len(cols) > 6:
		rounds := 40
		if len(colled) >= 120 {
			rounds = 6
		}
		for range rounds {
			moved := false
			for i := 0; i+1 < len(cols); i++ {
				if cc(cols[i+1], cols[i]) < cc(cols[i], cols[i+1]) {
					cols[i], cols[i+1] = cols[i+1], cols[i]
					moved = true
				}
			}
			if !moved {
				break
			}
		}
	}
	if len(colled) < 120 {
		for range 30 {
			hi, hj := -1, -1
			var hb *net
			for i := range cols {
				for j := i + 1; j < len(cols); j++ {
					for _, A := range cols[i] {
						for _, B := range cols[j] {
							if _, _, b := left(A, B); b > 0 {
								hi, hj, hb = i, j, B
							}
						}
					}
				}
			}
			if hb == nil {
				break
			}
			cols[hj] = slices.DeleteFunc(cols[hj], func(x *net) bool { return x == hb })
			cols = slices.Insert(cols, hi, []*net{hb})
			cols = slices.DeleteFunc(cols, func(c []*net) bool { return len(c) == 0 })
		}
	}
	for i, col := range cols {
		for _, nt := range col {
			nt.col = i
		}
	}
	for i := range cols {
		for j := i + 1; j < len(cols); j++ {
			for _, A := range cols[i] {
				for _, B := range cols[j] {
					c, jn, b := left(A, B)
					crossings += c
					joins += jn
					if b > 0 && clash < 0 {
						for _, t := range A.T {
							if B.sy[l.cy[t]] {
								clash = t
								break
							}
						}
					}
				}
			}
		}
	}
	for _, nt := range nets {
		if nt.needs {
			continue
		}
		for _, m := range colled {
			if m.lo < nt.lo && nt.lo < m.hi {
				crossings++
			}
		}
	}
	return gap{nets: nets, ncols: len(cols)}, crossings, joins, clash
}

// setText shortens names to limit cells, keeping their ends, and long
// versions; math.MaxInt shortens neither.
func (l *Layout) setText(limit int) {
	for i, nd := range l.view.nodes {
		name, ver := shortName(nd.Name, nd.Version)
		if limit < math.MaxInt && utf8.RuneCountInString(ver) > 12 {
			ver = string([]rune(ver)[:11]) + "…"
		}
		if utf8.RuneCountInString(name) > limit {
			r := []rune(name)
			tail := limit / 3
			name = string(r[:limit-1-tail]) + "…" + string(r[len(r)-tail:])
		}
		if limit < 20 && utf8.RuneCountInString(ver) > 7 {
			ver = string([]rune(ver)[:6]) + "…"
		}
		var marks string
		if l.view.Cycle != nil && l.view.Cycle[i] {
			marks += "↺"
		}
		if nd.Alert {
			marks += "▲"
		}
		w := utf8.RuneCountInString(name)
		if ver != "" {
			w += 1 + utf8.RuneCountInString(ver)
		}
		if marks != "" {
			w += 1 + utf8.RuneCountInString(marks)
		}
		l.text[i] = nodeText{name: name, ver: ver, marks: marks, width: w}
	}
}

// impliedEdges are the edges a longer path already implies, in a graph
// without cycles.
func impliedEdges(n int, edges [][2]int) map[[2]int]bool {
	succ := make([][]int, n)
	indeg := make([]int, n)
	for _, e := range edges {
		succ[e[0]] = append(succ[e[0]], e[1])
		indeg[e[1]]++
	}
	var order []int
	queue := []int{}
	for i := range n {
		if indeg[i] == 0 {
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		a := queue[0]
		queue = queue[1:]
		order = append(order, a)
		for _, b := range succ[a] {
			indeg[b]--
			if indeg[b] == 0 {
				queue = append(queue, b)
			}
		}
	}
	words := (n + 63) / 64
	below := make([][]uint64, n)
	for i := len(order) - 1; i >= 0; i-- {
		a := order[i]
		set := make([]uint64, words)
		for _, b := range succ[a] {
			set[b/64] |= 1 << (b % 64)
			if below[b] != nil {
				for w := range set {
					set[w] |= below[b][w]
				}
			}
		}
		below[a] = set
	}
	out := map[[2]int]bool{}
	for _, e := range edges {
		for _, w := range succ[e[0]] {
			if w != e[1] && below[w] != nil && below[w][e[1]/64]&(1<<(e[1]%64)) != 0 {
				out[e] = true
				break
			}
		}
	}
	return out
}

// pav fits a non-decreasing sequence to targets by weighted least squares
// (pool adjacent violators).
func pav(targets, weights []float64) []float64 {
	type block struct {
		w, wy float64
		n     int
	}
	var blocks []block
	for i, t := range targets {
		blocks = append(blocks, block{weights[i], weights[i] * t, 1})
		for len(blocks) > 1 {
			a, b := blocks[len(blocks)-2], blocks[len(blocks)-1]
			if a.wy/a.w <= b.wy/b.w {
				break
			}
			blocks = blocks[:len(blocks)-1]
			blocks[len(blocks)-1] = block{a.w + b.w, a.wy + b.wy, a.n + b.n}
		}
	}
	out := make([]float64, 0, len(targets))
	for _, b := range blocks {
		for range b.n {
			out = append(out, b.wy/b.w)
		}
	}
	return out
}

// inversions counts crossings between two columns: pairs of (row in the
// left column, row in the right).
func inversions(pairs [][2]int) int {
	slices.SortFunc(pairs, func(a, b [2]int) int {
		if a[0] != b[0] {
			return a[0] - b[0]
		}
		return a[1] - b[1]
	})
	size := 2
	for _, p := range pairs {
		size = max(size, p[1]+2)
	}
	tree := make([]int, size+1)
	total, seen := 0, 0
	for _, p := range pairs {
		s := 0
		for k := p[1] + 1; k > 0; k -= k & -k {
			s += tree[k]
		}
		total += seen - s
		for k := p[1] + 1; k <= size; k += k & -k {
			tree[k]++
		}
		seen++
	}
	return total
}

// permute calls f with every order of 0..n-1 (Heap's algorithm).
func permute(n int, f func([]int)) {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	c := make([]int, n)
	f(p)
	for i := 0; i < n; {
		if c[i] < i {
			if i%2 == 0 {
				p[0], p[i] = p[i], p[0]
			} else {
				p[c[i]], p[i] = p[i], p[c[i]]
			}
			f(p)
			c[i]++
			i = 0
		} else {
			c[i] = 0
			i++
		}
	}
}
