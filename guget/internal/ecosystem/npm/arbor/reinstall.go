package arbor

import (
	"context"
	"errors"
	"slices"
)

// ErrPeerConflict is npm's ERESOLVE: peer dependencies that cannot all be
// met, in the tree as the lockfile has it.
var ErrPeerConflict = errors.New("could not resolve the dependency tree")

// Reinstall is Build for an edit npm refuses over the old lockfile
// (ErrPeerConflict): npm uninstall of the dependencies the edit moved, then
// npm install of what the manifests ask for. Their old entries, and what
// only they brought in, are then not there to conflict; every other package
// keeps its locked version. load loads a lockfile with the edited
// manifests. names are the dependencies uninstalled, none when the edit
// moved none: nothing is built then.
func Reinstall(ctx context.Context, reg Registry, lock *Object, load func(lock *Object) (*Tree, error), req Request, f Format) (res Result, names []string, err error) {
	tree, err := load(lock)
	if err != nil {
		return Result{}, nil, err
	}
	if names = tree.detachMoved(req); len(names) == 0 {
		return Result{}, nil, nil
	}
	left, err := Build(ctx, reg, tree, Request{StrictPeers: req.StrictPeers}, f)
	if err != nil {
		return Result{}, nil, err
	}
	if lock, err = ParseObject(left.Lockfile); err != nil {
		return Result{}, nil, err
	}
	if tree, err = load(lock); err != nil {
		return Result{}, nil, err
	}
	if res, err = Build(ctx, reg, tree, req, f); err != nil {
		return Result{}, nil, err
	}
	res.Changed = true
	return res, names, nil
}

// detachMoved drops the root's and the workspaces' edges the manifests moved
// away from the lockfile, as npm uninstall does, and returns their names: a
// dependency the lockfile records with another spec, which req moves or
// whose locked version the new spec leaves out.
func (t *Tree) detachMoved(req Request) []string {
	var names []string
	for _, n := range inventory(t.Root) {
		if !n.isTop() || n.Link {
			continue
		}
		recorded := newNode(n.Name, t.lock.Obj("packages").Obj(n.Location()).Clone())
		normalize(recorded.Pkg)
		recorded.loadEdges(true)
		for _, e := range sortedEdges(n) {
			old := recorded.EdgesOut[e.Name]
			if e.Type == edgeWorkspace || old == nil || old.rawSpec == e.rawSpec || e.valid() && !req.moves(n, e.Name) {
				continue
			}
			delete(n.EdgesOut, e.Name)
			if !slices.Contains(names, e.Name) {
				names = append(names, e.Name)
			}
		}
	}
	if len(names) > 0 {
		reload(t.Root)
	}
	return names
}

// moves reports whether the request names a version for top node n's own
// dependency on name.
func (r Request) moves(n *Node, name string) bool {
	return r.Update[name] != "" || r.Pin[name] != "" || r.Exact[name] != "" || r.Install[n.Location()][name] != ""
}
