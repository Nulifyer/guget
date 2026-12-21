package bunlock

import (
	"slices"
	"strings"
)

// tree is one node_modules folder of bun's hoisted layout: the root's,
// or the one inside a placed package.
type tree struct {
	id     int
	parent int // -1 for the root
	// edge is the placed dependency that owns the folder: its owner and
	// index in the owner's dependencies.
	owner *node
	index int
	path  string // the package path, "" for the root
	depth int
	// rows are the dependencies placed in the folder.
	rows   []row
	placed map[string]row
}

type row struct {
	owner *node
	index int
}

func (r row) dep() Dep      { return r.owner.deps[r.index] }
func (r row) target() *node { return r.owner.res[r.index] }

type fill struct {
	tree int
	row  row
	// hoistRoot is the highest folder the subtree's rows may go to: the
	// root's, or the folder of the package that bundles them.
	hoistRoot int
}

type hoister struct {
	// root is the root of the graph being hoisted.
	root  *node
	trees []*tree
	queue []fill
	// peerRows are the peer rows placed in a folder of their own: no
	// copy above served them.
	peerRows []row
}

// sortedRows is a package's dependencies in the order bun hoists them:
// by kind (workspaces, dev, optional, prod, peer), then by name.
func sortedRows(n *node) []row {
	rows := make([]row, len(n.deps))
	for i := range n.deps {
		rows[i] = row{n, i}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		if c := cmpBehavior(a.dep().Behavior, b.dep().Behavior); c != 0 {
			return c
		}
		return strings.Compare(a.dep().Name, b.dep().Name)
	})
	return rows
}

// subtree is bun's processSubtree: it opens the folder of the package
// that edge places in parent and places each of its dependencies there
// or higher up.
func (h *hoister) subtree(parent int, edge *row, hoistRoot int) {
	var pkg *node
	t := &tree{id: len(h.trees), parent: parent, placed: map[string]row{}}
	if edge == nil {
		t.parent = -1
	} else {
		pkg = edge.target()
		t.owner, t.index = edge.owner, edge.index
		p := h.trees[parent]
		t.depth = p.depth + 1
		t.path = edge.dep().Name
		if p.path != "" {
			t.path = p.path + "/" + t.path
		}
	}
	if pkg == nil && edge != nil {
		return
	}
	n := pkg
	if edge == nil {
		n = h.root
	}
	if len(n.deps) == 0 {
		return
	}
	// A dependency that links back to a workspace from inside that
	// workspace's own folders adds nothing.
	if edge != nil && edge.dep().Behavior&Workspace == 0 && n.pkg != nil && n.pkg.Workspace {
		for id := parent; id >= 0; id = h.trees[id].parent {
			o := h.trees[id]
			if o.owner != nil && o.owner.res[o.index] == n {
				return
			}
		}
	}
	h.trees = append(h.trees, t)
	for _, r := range sortedRows(n) {
		target := r.target()
		if target == nil {
			continue
		}
		// A bundled dependency stays in its bundler's folder, and its own
		// dependencies go no higher.
		bundled := r.dep().Behavior&Bundled != 0
		at, ok, root := t.id, true, t.id
		if !bundled {
			at, ok = h.hoist(t.id, r, n, true, hoistRoot)
			root = hoistRoot
		}
		if !ok {
			continue
		}
		dest := h.trees[at]
		dest.rows = append(dest.rows, r)
		if r.dep().Behavior&Peer != 0 {
			h.peerRows = append(h.peerRows, r)
		}
		if _, exists := dest.placed[r.dep().Name]; !exists {
			dest.placed[r.dep().Name] = r
		}
		if len(target.deps) > 0 {
			h.queue = append(h.queue, fill{at, r, root})
		}
	}
	if len(t.rows) == 0 && t.id == len(h.trees)-1 {
		h.trees = h.trees[:len(h.trees)-1]
	}
}

const dependencyLoop = -1

// hoist is bun's hoistDependency without peer probes: the folder
// to place row in (ok), or none when the name is already there with the
// same package. A folder with another package of the name stops the walk
// up, and the row stays in its own package's folder.
func (h *hoister) hoist(self int, r row, owner *node, asDefined bool, hoistRoot int) (int, bool) {
	t := h.trees[self]
	name := r.dep().Name
	if placed, ok := t.placed[name]; ok {
		if placed.target() == r.target() {
			return 0, false
		}
		if placed.owner == owner {
			// The same package lists the name in another group.
			return 0, false
		}
		// A peer shares a copy in its range, and any copy the root
		// itself depends on.
		if d := r.dep(); d.Behavior&Peer != 0 && (placed.owner == h.root || inRange(d, placed.target())) {
			return 0, false
		}
		return dependencyLoop, true
	}
	if t.parent >= 0 && self != hoistRoot {
		at, ok := h.hoist(t.parent, r, owner, false, hoistRoot)
		if !asDefined || at != dependencyLoop {
			return at, ok
		}
	}
	// A bundle does not hold a copy of the package that bundles it.
	if self == hoistRoot && t.owner != nil && t.owner.res[t.index] == r.target() && t.owner.deps[t.index].Name == name {
		return 0, false
	}
	return self, true
}

// hoist lays the graph out in folders as bun's tree builder does and
// fills out's packages in bun's order: by folder depth and path, then by
// name.
func (g *graph) hoist(out *Lockfile) (*hoister, error) {
	var h *hoister
	if g.rel == bun14 {
		var err error
		if h, err = g.hoist14(); err != nil {
			return nil, err
		}
	} else {
		h = &hoister{root: g.root}
		h.subtree(-1, nil, 0)
		for len(h.queue) > 0 {
			f := h.queue[0]
			h.queue = h.queue[1:]
			r := f.row
			h.subtree(f.tree, &r, f.hoistRoot)
		}
	}
	trees := slices.Clone(h.trees)
	slices.SortStableFunc(trees, func(a, b *tree) int {
		if a.depth != b.depth {
			return a.depth - b.depth
		}
		return strings.Compare(a.path, b.path)
	})
	for _, t := range trees {
		rows := slices.Clone(t.rows)
		slices.SortStableFunc(rows, func(a, b row) int { return strings.Compare(a.dep().Name, b.dep().Name) })
		for _, r := range rows {
			if r.target() == nil {
				// A peer that never resolved.
				continue
			}
			key := r.dep().Name
			if t.path != "" {
				key = t.path + "/" + key
			}
			if _, dup := out.Packages[key]; dup {
				return nil, unsupported("two packages at %s", key)
			}
			out.Keys = append(out.Keys, key)
			out.Packages[key] = r.target().pkg
			if r.dep().Behavior&Bundled != 0 {
				out.Bundled[key] = true
			}
		}
	}
	return h, nil
}

// inRange reports whether registry package n satisfies d's range.
func inRange(d Dep, n *node) bool {
	if n == nil || n.pkg == nil || n.pkg.Workspace {
		return false
	}
	r, ok := parseRange(d.Range)
	return ok && r.Satisfies(n.semver)
}
