package pnpmlock

import (
	"maps"
	"slices"
	"strings"
)

// lockfile assembles the lockfile from the walk: the projects' own
// dependencies, then a snapshot and a packages entry for every package
// reached.
func (b *builder) lockfile(projects []*project, direct [][]directDep) (*Node, error) {
	out := NewMap()
	out.Set("lockfileVersion", b.lf.Get("lockfileVersion").Clone())
	out.Set("settings", b.lf.Get("settings").Clone())

	catalogs := NewMap()
	importers := NewMap()
	for i, p := range projects {
		im := NewMap()
		for _, s := range sections {
			sec := NewMap()
			for _, d := range direct[i] {
				if d.section != s {
					continue
				}
				ref := d.ref
				if d.depPath != "" {
					ref = depPathRef(d.depPath, d.alias)
				}
				e := NewMap()
				e.Set("specifier", NewStr(d.specifier))
				e.Set("version", NewStr(ref))
				sec.Set(d.alias, e)
				if strings.HasPrefix(d.specifier, "catalog:") {
					name := strings.TrimPrefix(d.specifier, "catalog:")
					if name == "" {
						name = "default"
					}
					cat := catalogs.Get(name)
					if cat == nil {
						cat = NewMap()
						catalogs.Set(name, cat)
					}
					entry := NewMap()
					entry.Set("specifier", NewStr(b.in.Catalogs[name][d.alias]))
					entry.Set("version", NewStr(ref))
					if prev := cat.Get(d.alias); prev != nil && !Equal(prev, entry) {
						return nil, unsupported("projects resolve catalog entry %s differently", d.alias)
					}
					cat.Set(d.alias, entry)
				}
			}
			if sec.Len() > 0 {
				im.Set(s, sec)
			}
		}
		importers.Set(p.id, im)
	}
	if catalogs.Len() > 0 {
		out.Set("catalogs", catalogs)
	}
	if ov := b.overridesNode(); ov != nil {
		out.Set("overrides", ov)
	}
	out.Set("importers", importers)

	// Which packages only optional dependencies reach.
	required := map[string]bool{}
	var queue []string
	for i := range projects {
		for _, d := range direct[i] {
			if d.depPath != "" && d.section != "optionalDependencies" && !required[d.depPath] {
				required[d.depPath] = true
				queue = append(queue, d.depPath)
			}
		}
	}
	for len(queue) > 0 {
		dp := queue[0]
		queue = queue[1:]
		for _, c := range b.nodes[dp].children {
			if !c.optional && !required[c.depPath] && b.nodes[c.depPath] != nil {
				required[c.depPath] = true
				queue = append(queue, c.depPath)
			}
		}
	}

	if err := b.checkPeerReached(projects, direct); err != nil {
		return nil, err
	}

	packages := NewMap()
	snapshots := NewMap()
	for _, dp := range slices.Sorted(maps.Keys(b.nodes)) {
		n := b.nodes[dp]
		s, err := b.snapshot(n, !required[dp])
		if err != nil {
			return nil, err
		}
		snapshots.Set(dp, s)
		id := pkgID(dp)
		if packages.Get(id) != nil {
			continue
		}
		entry, err := b.packageEntry(n, id)
		if err != nil {
			return nil, err
		}
		packages.Set(id, entry)
	}
	if packages.Len() > 0 {
		out.Set("packages", packages)
	}
	if snapshots.Len() > 0 {
		out.Set("snapshots", snapshots)
	}
	Sort(out)
	return out, nil
}

// pkgID is a dependency path without its peers suffix.
func pkgID(dp string) string {
	name, version, _ := splitDepPath(dp)
	return name + "@" + version
}

// snapshot is n's snapshots entry, without peers: the lockfile's own
// when n keeps its dependencies, else one written from them.
func (b *builder) snapshot(n *gnode, optional bool) (*Node, error) {
	if n.old != nil && sameChildren(n.old, n.children) {
		s := n.old.Clone()
		s.Delete("optional")
		if optional {
			s.Set("optional", NewBool(true))
		}
		return s, nil
	}
	s := NewMap()
	deps, opt := NewMap(), NewMap()
	for _, c := range n.children {
		if c.optional {
			opt.Set(c.alias, NewStr(depPathRef(c.depPath, c.alias)))
		} else {
			deps.Set(c.alias, NewStr(depPathRef(c.depPath, c.alias)))
		}
	}
	if deps.Len() > 0 {
		s.Set("dependencies", deps)
	}
	if opt.Len() > 0 {
		s.Set("optionalDependencies", opt)
	}
	if optional {
		s.Set("optional", NewBool(true))
	}
	return s, nil
}

// sameChildren reports whether snapshot s records exactly children.
func sameChildren(s *Node, children []child) bool {
	want := map[string]child{}
	for _, c := range children {
		want[c.alias] = c
	}
	count := 0
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		m := s.Get(sec)
		for i, alias := range m.KeyList() {
			c, ok := want[alias]
			if !ok || c.optional != (sec == "optionalDependencies") || refDepPath(m.Vals[i].S, alias) != c.depPath {
				return false
			}
			count++
		}
	}
	return count == len(children)
}

// packageEntry is the packages entry for id: the lockfile's when it has
// one and pnpm takes it from there, else one written from the manifest.
// Its libc is written with every other entry's (refreshLibc).
func (b *builder) packageEntry(n *gnode, id string) (*Node, error) {
	old := b.pkgs.Get(id)
	if old != nil && !n.fresh {
		return old.Clone(), nil
	}
	m, err := b.manifest(n.name, n.version)
	if err != nil {
		return nil, fetchError(n.name, err)
	}
	if m.Unsupported != "" {
		return nil, unsupported("%s: %s", id, m.Unsupported)
	}
	if m.Integrity == "" {
		return nil, unsupported("%s has no integrity", id)
	}
	if !standardTarball(m.Registry, n.name, n.version, m.Tarball) {
		return nil, unsupported("%s's tarball is not at its registry's usual path", id)
	}
	e := NewMap()
	res := NewMap()
	res.Set("integrity", NewStr(m.Integrity))
	e.Set("resolution", res)
	if len(m.Engines) > 0 {
		eng := NewMap()
		for _, k := range slices.Sorted(maps.Keys(m.Engines)) {
			eng.Set(k, NewStr(m.Engines[k]))
		}
		e.Set("engines", eng)
	}
	if m.CPU != nil {
		e.Set("cpu", m.CPU.Clone())
	}
	if m.OS != nil {
		e.Set("os", m.OS.Clone())
	}
	if m.Deprecated != "" {
		e.Set("deprecated", NewStr(m.Deprecated))
	}
	if m.HasBin {
		e.Set("hasBin", NewBool(true))
	}
	setPeers(e, n.name, m)
	if old != nil && !Equal(sorted(old), sorted(e)) {
		if !n.fresh {
			return old.Clone(), nil
		}
		if b.in.Major >= 12 && b.reused[id] {
			return nil, unsupported("pnpm 12 reads %s again in one place and keeps it in another", id)
		}
		if b.in.Major == 11 && !b.resolves {
			// pnpm 11 may keep the lockfile's entry of a version it has.
			return nil, unsupported("the registry changed %s since the lockfile was written", id)
		}
		// pnpm writes what the registry says now.
	}
	return e, nil
}

func sorted(n *Node) *Node {
	c := n.Clone()
	sortDeep(c, priorityLess(packageFieldOrder))
	return c
}

// checkPeerReached refuses a change when a package only a project's
// missing peer reaches (one pnpm installed for it, auto-install-peers)
// would get other dependencies now. pnpm resolves such a package after the
// rest, with no lockfile entry to keep its dependencies from, so it picks
// each one from the versions it prefers.
func (b *builder) checkPeerReached(projects []*project, direct [][]directDep) error {
	reached := map[string]bool{}
	var queue []string
	for i := range projects {
		for _, d := range direct[i] {
			if d.depPath != "" && !reached[d.depPath] {
				reached[d.depPath] = true
				queue = append(queue, d.depPath)
			}
		}
	}
	for len(queue) > 0 {
		n := b.nodes[queue[0]]
		queue = queue[1:]
		if n == nil {
			continue
		}
		for _, c := range n.children {
			if !reached[c.depPath] {
				reached[c.depPath] = true
				queue = append(queue, c.depPath)
			}
		}
	}
	var again []string
	var ids [][2]string
	for _, dp := range slices.Sorted(maps.Keys(b.nodes)) {
		if n := b.nodes[dp]; !reached[dp] && !n.fresh && len(n.children) > 0 {
			again = append(again, dp)
			ids = append(ids, [2]string{n.name, n.version})
		}
	}
	b.prefetchManifests(ids)
	type want struct{ dp, alias, spec, version string }
	var picks []want
	var names []string
	for _, dp := range again {
		n := b.nodes[dp]
		m, err := b.manifest(n.name, n.version)
		if err != nil {
			return fetchError(n.name, err)
		}
		for _, c := range n.children {
			spec, ok := m.Dependencies[c.alias]
			if !ok {
				spec, ok = m.OptionalDependencies[c.alias]
			}
			if !ok {
				if has(m.PeerDependencies, c.alias) {
					continue // its own peer, resolved as peers are
				}
				return unsupported("pnpm resolves %s's dependency %s again", dp, c.alias)
			}
			name, version, _ := splitDepPath(c.depPath)
			if name != c.alias {
				return unsupported("pnpm resolves %s's dependency %s again", dp, c.alias)
			}
			spec = b.override(c.alias, spec)
			if b.onlyLocked(c.alias, spec, version) {
				continue
			}
			picks = append(picks, want{dp, c.alias, spec, version})
			names = append(names, c.alias)
		}
	}
	b.prefetch(names)
	for _, w := range picks {
		v, err := b.pick(w.alias, w.spec, b.static[w.alias])
		if err != nil {
			return err
		}
		if v != w.version {
			return unsupported("pnpm resolves %s's dependency %s again, to %s", w.dp, w.alias, v)
		}
	}
	return nil
}

// onlyLocked reports whether pnpm, resolving a package reached only as a
// peer again, keeps version for spec of name whatever the registry holds:
// it is the only version the lockfile has that spec allows, and no
// project asks for name by range or tag, so it is the version pnpm
// prefers.
func (b *builder) onlyLocked(name, spec, version string) bool {
	p := b.static[name]
	if p == nil {
		return false
	}
	for _, k := range p.keys {
		if p.sel[k].kind != kindVersion {
			return false
		}
	}
	var allowed []string
	for _, dp := range b.snap.Keys {
		if n, v, _ := splitDepPath(dp); n == name && satisfies(v, spec) && !slices.Contains(allowed, v) {
			allowed = append(allowed, v)
		}
	}
	return len(allowed) == 1 && allowed[0] == version
}

// setPeers writes the peers manifest m declares into packages entry e, as
// pnpm records them: every peer but the package itself and its optional
// dependencies, an optional one only peerDependenciesMeta names at "*".
func setPeers(e *Node, name string, m *Manifest) {
	peers, meta := NewMap(), NewMap()
	skip := func(peer string) bool { return peer == name || has(m.OptionalDependencies, peer) }
	for _, peer := range slices.Sorted(maps.Keys(m.PeerDependencies)) {
		if !skip(peer) {
			peers.Set(peer, NewStr(m.PeerDependencies[peer]))
		}
	}
	for _, peer := range slices.Sorted(maps.Keys(m.PeerOptional)) {
		if !m.PeerOptional[peer] || skip(peer) {
			continue
		}
		if peers.Get(peer) == nil {
			peers.Set(peer, NewStr("*"))
		}
		opt := NewMap()
		opt.Set("optional", NewBool(true))
		meta.Set(peer, opt)
	}
	if peers.Len() > 0 {
		e.Set("peerDependencies", peers)
	}
	if meta.Len() > 0 {
		e.Set("peerDependenciesMeta", meta)
	}
}
