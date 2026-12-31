package bunlock

import "context"

// changedOverrides are the names whose override is new or not the one
// bun.lock lists.
func (g *graph) changedOverrides(was []Dep) (map[string]bool, error) {
	changed, old := map[string]bool{}, map[string]string{}
	for _, d := range was {
		if _, ok := g.overrides[d.Name]; !ok {
			// bun moves some packages the old copy still fits too.
			return nil, unsupported("package.json no longer overrides %s", d.Name)
		}
		old[d.Name] = d.Range
	}
	for name, r := range g.overrides {
		if before, ok := old[name]; ok && before == r {
			continue
		}
		if g.members[name] != nil || g.memberNamed(name) {
			return nil, unsupported("the override of workspace %s changes", name)
		}
		changed[name] = true
	}
	return changed, nil
}

// applyOverrides resolves the locked packages' dependencies on the names in
// changed again where their package is not one they now allow, and returns
// the packages that brings. bindPeers refuses the peers.
func (g *graph) applyOverrides(ctx context.Context, changed map[string]bool) ([]*node, error) {
	var brought []*node
	if len(changed) == 0 {
		return nil, nil
	}
	for _, n := range g.all() {
		if n.isProject() || !n.loaded {
			continue // resolved with the edit
		}
		for i, d := range n.deps {
			if !changed[d.Name] {
				continue
			}
			if d.Behavior&Peer != 0 {
				return nil, unsupported("%s's peer %s is overridden", n.label(), d.Name)
			}
			if d.Behavior&(Optional|Bundled|Workspace) != 0 || n.res[i] == nil {
				return nil, unsupported("the override of %s, which %s asks for, changes", d.Name, n.label())
			}
			r, ok := parseRange(g.want(d))
			if !ok {
				return nil, unsupported("%s's range %q is not a version range", d.Name, d.Range)
			}
			if r.Satisfies(n.res[i].semver) {
				continue
			}
			to, err := g.resolve(ctx, n, d)
			if err != nil {
				return nil, err
			}
			n.res[i] = to
			delete(n.split, i)
			if !to.loaded {
				brought = append(brought, to)
			}
		}
	}
	return brought, nil
}
