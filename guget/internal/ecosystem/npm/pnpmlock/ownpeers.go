package pnpmlock

import (
	"maps"
	"slices"
)

// A package can list one name as a peer and as a dependency (ajv-formats
// and ajv). pnpm then takes the dependency out, so that the name is a peer
// alone. Since 11.28.0 it leaves an optional one in where nothing above the
// package brings the name, and the name is then no peer. Before 11.28.7 it
// left the peer out of the package's entry too, which guget does not follow.

// scopedPeers reports whether an optional peer that is a dependency too
// stays one where nothing above brings it.
func (in Input) scopedPeers() bool {
	return in.Major > 11 || in.since(11, "11.28.7")
}

// hidesOwnPeers reports whether the package's entry may say nothing of such
// a peer.
func (in Input) hidesOwnPeers() bool {
	return in.since(11, "11.27.2") && !in.scopedPeers()
}

// brings reports whether a package reached in sc at depth finds name above:
// among a project's own dependencies, or those of the packages above, but
// not beside it.
func (b *builder) brings(ws *walkState, sc *scope, depth, imp int, name string) (bool, error) {
	at := sc
	if depth > 0 {
		at = sc.parent
	}
	for s := at; s != nil; s = s.parent {
		if s.names[name] {
			return true, nil
		}
	}
	if _, installed := b.hoists[b.ids[imp]][name]; installed && ws.hoisting {
		// It depends on which missing peer pnpm installs first.
		return false, unsupported("pnpm may take %s from %s's missing peers", name, projectLabel(b.ids[imp]))
	}
	return false, nil
}

// ownDependencies is m without the dependencies that are peers for a
// package reached in sc at depth.
func (b *builder) ownDependencies(ws *walkState, m *Manifest, sc *scope, depth, imp int) (*Manifest, error) {
	var drop []string
	for _, name := range slices.Sorted(maps.Keys(m.PeerDependencies)) {
		if !has(m.Dependencies, name) {
			continue
		}
		if b.in.hidesOwnPeers() && m.PeerOptional[name] {
			return nil, unsupported("%s@%s lists %s as a peer and as a dependency", m.Name, m.Version, name)
		}
		if b.in.scopedPeers() && m.PeerOptional[name] {
			b.scopeDecides(name)
			if above, err := b.brings(ws, sc, depth, imp, name); err != nil {
				return nil, err
			} else if !above {
				continue
			}
		}
		drop = append(drop, name)
	}
	if drop == nil {
		return m, nil
	}
	out := *m
	out.Dependencies = maps.Clone(m.Dependencies)
	for _, name := range drop {
		delete(out.Dependencies, name)
	}
	return &out, nil
}

// scopeDecides has the walk tell scopes with name from those without it.
func (b *builder) scopeDecides(name string) {
	if !b.scoped[name] {
		b.scoped[name], b.scopedMore = true, true
	}
}

// keptPeer reports whether n, a package the lockfile keeps, has its
// dependency on name as a peer now. It refuses where a peer becomes a
// dependency again.
func (b *builder) keptPeer(ws *walkState, n *gnode, name string, sc *scope, depth, imp int) (bool, error) {
	if d, ok := declaredPeers(b.pkgs.Get(pkgID(n.depPath)))[name]; !ok || !d.optional {
		return false, nil
	}
	if !b.in.scopedPeers() {
		return false, unsupported("pnpm %s takes %s's %s as a peer", b.in.Version, n.depPath, name)
	}
	b.scopeDecides(name)
	return b.brings(ws, sc, depth, imp, name)
}

// checkKeptPeers refuses where n, a package the lockfile keeps, had a peer
// from above that nothing above brings now, and that is its dependency too.
func (b *builder) checkKeptPeers(ws *walkState, n *gnode, sc *scope, depth, imp int) error {
	id := pkgID(n.depPath)
	if b.in.hidesOwnPeers() {
		return b.checkHiddenPeers(ws, n, sc, depth, imp)
	}
	if !b.in.scopedPeers() {
		return nil
	}
	for _, name := range b.peers.bound()[id] {
		above, err := b.brings(ws, sc, depth, imp, name)
		if err != nil {
			return err
		}
		if above {
			continue
		}
		m, err := b.manifest(n.name, n.version)
		if err != nil {
			return fetchError(n.name, err)
		}
		if has(m.Dependencies, name) {
			return unsupported("pnpm makes %s %s's own dependency again", name, id)
		}
	}
	return nil
}

// checkHiddenPeers refuses where something above n, a package the lockfile
// keeps, brings a dependency that its manifest lists as a peer too: its entry
// may not say so.
func (b *builder) checkHiddenPeers(ws *walkState, n *gnode, sc *scope, depth, imp int) error {
	for _, s := range []string{"dependencies", "optionalDependencies"} {
		for _, name := range n.old.Get(s).KeyList() {
			if above, err := b.brings(ws, sc, depth, imp, name); err != nil {
				return err
			} else if !above {
				continue
			}
			m, err := b.manifest(n.name, n.version)
			if err != nil {
				return fetchError(n.name, err)
			}
			if _, peer := m.PeerDependencies[name]; peer {
				return unsupported("%s@%s lists %s as a peer and as a dependency", n.name, n.version, name)
			}
		}
	}
	return nil
}

// bound are the optional peers each package of the lockfile read has from
// above, by package id.
func (p *oldPeers) bound() map[string][]string {
	if p.boundTo != nil {
		return p.boundTo
	}
	p.boundTo = map[string][]string{}
	own, pkgs, snaps := index(p.unpeered.Get("snapshots")), index(p.lf.Get("packages")), p.lf.Get("snapshots")
	for i, dp := range snaps.KeyList() {
		id := pkgID(dp)
		for name, d := range declaredPeers(pkgs[id]) {
			if !d.optional || slices.Contains(p.boundTo[id], name) {
				continue
			}
			ref := func(s *Node) *Node {
				if r := s.Get("dependencies").Get(name); r != nil {
					return r
				}
				return s.Get("optionalDependencies").Get(name)
			}
			if ref(snaps.Vals[i]) != nil && ref(own[id]) == nil {
				p.boundTo[id] = append(p.boundTo[id], name)
			}
		}
	}
	for _, names := range p.boundTo {
		slices.Sort(names)
	}
	return p.boundTo
}

// scopeKey is a text form of which of the names in b.scoped sc brings.
func (b *builder) scopeKey(ws *walkState, sc *scope, depth, imp int) string {
	key := ""
	for _, name := range slices.Sorted(maps.Keys(b.scoped)) {
		switch above, err := b.brings(ws, sc, depth, imp, name); {
		case err != nil:
			key += name + "?"
		case above:
			key += name + "+"
		}
	}
	return key
}
