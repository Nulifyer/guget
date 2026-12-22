package pypi

import "slices"

// demand is one requirement met while walking what a project installs.
type demand struct {
	name   string // as written
	spec   string
	known  bool // spec is what is asked, rather than not recorded
	extras []string
	// marker is when it holds, as far as that is not settled.
	marker string
	// to are the locked packages it was locked at; nil is every version
	// locked under the name.
	to []int
	// elsewhere is set for a declaration that comes from no index ("git
	// dependency"), and member for one that is a workspace member.
	elsewhere string
	member    bool
	// declared is set for a project's own requirement, and locked for one
	// the lockfile records, which its locked version fits.
	declared, locked bool
}

// vertex is one package on a walk: a workspace member, a locked package, a
// version the solver picked, or one it knows no version of.
type vertex struct {
	id, name, version string
	locked            int // index in the lockfile, or -1
	pick              *pick
	requires          []requirement // of the version picked
	marker            string        // where that is the one installed
	member            *member
	node              int
	done              map[string]bool // extras followed, "" for its own
}

// ask is a demand on a package and who makes it, for which of its extras:
// nil for a project's own.
type ask struct {
	from  *vertex
	extra string
	demand
	// where are the places it is made in.
	where places
}

// walk is one pass from the projects' requirements over everything they
// bring in.
type walk struct {
	graphBuilder
	s        *solver
	vertices map[string]*vertex
	order    []*vertex
	queue    []visited
	// asks are the demands on each package, by normalized name.
	asks map[string][]ask
	// todo are the packages with no version yet that every demand allows.
	todo map[string]bool
	// reads are the locked packages asked for an extra the lockfile does
	// not have.
	reads map[int]bool
	// hops are how one package leads to another, and reach the places each
	// is installed in for that.
	hops  map[part][]hop
	reach map[part]places
}

type visited struct {
	v      *vertex
	extras []string
}

// part is what a package needs for one of its extras, or for "" on its own.
type part struct {
	v     *vertex
	extra string
}

type hop struct {
	to     *vertex
	extras []string
	where  places
}

// walk follows roots. What a package requires for an extra counts only
// when something asks for that extra.
func (s *solver) walk(roots []demand) *walk {
	w := &walk{graphBuilder: newGraphBuilder(), s: s, vertices: map[string]*vertex{}, asks: map[string][]ask{}, todo: map[string]bool{}, reads: map[int]bool{}, hops: map[part][]hop{}, reach: map[part]places{}}
	for _, d := range roots {
		for _, v := range w.visit(nil, "", d) {
			w.nodes[v.node].Direct = true
		}
	}
	w.run()
	if s.a != nil {
		w.spread()
	}
	return w
}

// spread works out where each package is installed, and drops the demands
// made nowhere: a dependency a package has on old Pythons is none when the
// package itself is for new ones.
func (w *walk) spread() {
	todo := []part{{}}
	w.reach[part{}] = w.s.everywhere()
	for len(todo) > 0 {
		from := todo[0]
		todo = todo[1:]
		for _, h := range w.hops[from] {
			at := h.where & w.reach[from]
			for _, extra := range append([]string{""}, h.extras...) {
				to := part{h.to, normalize(extra)}
				if at&^w.reach[to] != 0 {
					w.reach[to] |= at
					todo = append(todo, to)
				}
			}
		}
	}
	for key, asks := range w.asks {
		for i := range asks {
			asks[i].where &= w.reach[part{asks[i].from, asks[i].extra}]
		}
		if asks = slices.DeleteFunc(asks, func(a ask) bool { return a.where == 0 }); len(asks) == 0 {
			delete(w.asks, key)
			delete(w.todo, key)
		} else {
			w.asks[key] = asks
		}
	}
}

// installs reports whether v is installed anywhere.
func (w *walk) installs(v *vertex) bool {
	return w.reach[part{v, ""}] != 0
}

func (w *walk) run() {
	for len(w.queue) > 0 {
		it := w.queue[0]
		w.queue = w.queue[1:]
		for _, extra := range append([]string{""}, it.extras...) {
			if extra != "" {
				extra = normalize(extra)
			}
			if it.v.done[extra] {
				continue
			}
			it.v.done[extra] = true
			for _, d := range w.s.requirementsOf(w, it.v, extra) {
				w.visit(it.v, extra, d)
			}
		}
	}
}

// visit adds what d, asked by from for its extra, leads to.
func (w *walk) visit(from *vertex, extra string, d demand) []*vertex {
	key := normalize(d.name)
	targets, settled := w.s.targets(key, d)
	var where places
	if w.s.a != nil {
		where = w.s.placesOf(d.marker)
	}
	if w.s.settling {
		w.asks[key] = append(w.asks[key], ask{from, extra, d, where})
		if !settled {
			w.todo[key] = true
		}
	}
	var out []*vertex
	for _, t := range targets {
		if t.locked >= 0 && t.locked == w.s.self || t.member != nil && t.member == w.s.selfMember {
			continue
		}
		v := w.vertices[t.id]
		if v == nil {
			v = &t
			v.done = map[string]bool{}
			v.node = w.node(v.id, v.name, v.version)
			w.vertices[v.id] = v
			w.order = append(w.order, v)
		}
		if from != nil {
			w.edge(from.node, v.node, d.spec)
		}
		if w.s.a != nil {
			w.hops[part{from, extra}] = append(w.hops[part{from, extra}], hop{v, d.extras, where})
		}
		w.queue = append(w.queue, visited{v, d.extras})
		out = append(out, v)
	}
	return out
}
