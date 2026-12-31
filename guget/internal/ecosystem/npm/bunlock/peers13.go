package bunlock

import "context"

// resolvePeers13 resolves the peers of new packages as bun 1.3 does once
// the dependencies are: one by one, each to the highest copy in its range,
// else to any copy of the name, else to the registry's pick, whose own
// dependencies and peers follow.
func (g *graph) resolvePeers13(ctx context.Context) error {
	first, had := len(g.appended), map[string]bool{}
	for name, all := range g.byName {
		had[name] = len(all) > 0
	}
	for at := 0; at < len(g.appended); at++ {
		n := g.appended[at]
		for _, r := range g.openPeers(n) {
			if r.target() != nil {
				continue
			}
			to := g.highestSatisfying(r.dep())
			if all := g.byName[r.dep().Name]; to == nil && len(all) > 0 {
				to = all[0]
			}
			if to != nil {
				n.res[r.index] = to
				continue
			}
			had := len(g.appended)
			if err := g.installPeer(ctx, r); err != nil {
				return err
			}
			if err := g.resolveNew(ctx, g.appended[had:len(g.appended):len(g.appended)]); err != nil {
				return err
			}
		}
	}
	return g.checkPeers13(ctx, g.appended[first:], had)
}

// rebindProjects13 binds an out of range peer of a changed workspace to a copy
// in range that the edit brought.
func (g *graph) rebindProjects13(projects []*project) {
	for _, p := range projects {
		if !p.moves {
			continue
		}
		for i, d := range p.n.deps {
			if t := p.n.res[i]; d.Behavior&Peer == 0 || d.Behavior.isOptionalPeer() || t == nil || inRange(d, t) {
				continue
			}
			if c := g.highestSatisfying(d); c != nil {
				p.n.res[i] = c
			}
		}
	}
}

// checkPeers13 refuses a peer whose copy depends on the order the registry
// answers in: one of a name the peers of new packages brought (in fresh)
// that would have got another version, or another copy, before that one
// came. had are the names with a copy before.
func (g *graph) checkPeers13(ctx context.Context, fresh []*node, had map[string]bool) error {
	came := map[string]*node{}
	for _, n := range fresh {
		came[n.pkg.Name] = n
	}
	for _, n := range g.appended {
		for _, r := range g.openPeers(n) {
			d := r.dep()
			c := came[d.Name]
			if c == nil || had[d.Name] && !inRange(d, c) {
				continue
			}
			doc, err := g.packument(ctx, d.Name)
			if err != nil {
				return err
			}
			m, err := pick(doc, d.Range, g.rel)
			if err != nil {
				return err
			}
			if had[d.Name] || m == nil || m.Version != c.pkg.Version {
				return unsupported("bun 1.3 dedupes %s's peer %s", n.pkg.id(), d.Name)
			}
		}
	}
	return nil
}
