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

	if err := b.checkPeers(); err != nil {
		return nil, err
	}
	b.reachEdges(direct)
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

// snapshot is n's snapshots entry: the lockfile's own when n keeps its
// dependencies, else one written from them.
func (b *builder) snapshot(n *gnode, optional bool) (*Node, error) {
	if n.old != nil && sameChildren(n.old, n.children) {
		s := n.old.Clone()
		s.Delete("optional")
		if optional {
			s.Set("optional", NewBool(true))
		}
		return s, nil
	}
	_, _, suffix := splitDepPath(n.depPath)
	if n.old != nil && (suffix != "" || n.old.Get("transitivePeerDependencies") != nil) {
		return b.patchSnapshot(n, optional)
	}
	s := NewMap()
	deps, opt := NewMap(), NewMap()
	for _, c := range n.children {
		if cn := b.nodes[c.depPath]; cn != nil && cn.old != nil && cn.old.Get("transitivePeerDependencies") != nil {
			return nil, unsupported("%s's dependency %s has transitive peer dependencies", n.depPath, c.depPath)
		}
		if b.peerPackage(c.depPath) {
			return nil, unsupported("%s's dependency %s has peer dependencies", n.depPath, c.depPath)
		}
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

// patchSnapshot is the snapshot of n, whose peers pnpm resolved, when
// only dependencies that take no part in peer resolution move: each is
// the same name, at another version, with no peers of its own or below
// it, and not one of n's peers. pnpm then keeps n's peers as they were.
func (b *builder) patchSnapshot(n *gnode, optional bool) (*Node, error) {
	refuse := func() (*Node, error) {
		return nil, unsupported("%s has peer dependencies resolved, and its dependencies change", n.depPath)
	}
	now := map[string]child{}
	for _, c := range n.children {
		now[c.alias] = c
	}
	peers := b.pkgs.Get(pkgID(n.depPath)).Get("peerDependencies")
	s := n.old.Clone()
	count := 0
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		m := s.Get(sec)
		for i, alias := range m.KeyList() {
			c, ok := now[alias]
			if !ok || c.optional != (sec == "optionalDependencies") {
				return refuse()
			}
			count++
			was := refDepPath(m.Vals[i].S, alias)
			if was == c.depPath {
				continue
			}
			if peers.Get(alias) != nil || !b.peerFree(was) || !b.peerFree(c.depPath) {
				return refuse()
			}
			m.Vals[i] = NewStr(depPathRef(c.depPath, alias))
		}
	}
	if count != len(n.children) {
		return refuse()
	}
	s.Delete("optional")
	if optional {
		s.Set("optional", NewBool(true))
	}
	return s, nil
}

// peerFree reports whether the package at dp has no peers, resolved or
// transitive, as the lockfile or the new tree has it.
func (b *builder) peerFree(dp string) bool {
	name, _, suffix := splitDepPath(dp)
	if name == "" || suffix != "" || b.peerPackage(dp) {
		return false
	}
	if old := b.snap.Get(dp); old != nil && old.Get("transitivePeerDependencies") != nil {
		return false
	}
	if n := b.nodes[dp]; n != nil && n.fresh {
		m, err := b.manifest(n.name, n.version)
		if err != nil || len(m.PeerDependencies) > 0 || len(m.PeerMeta) > 0 {
			return false
		}
	}
	return true
}

// peerPackage reports whether the lockfile's packages entry for dp lists
// peer dependencies.
func (b *builder) peerPackage(dp string) bool {
	e := b.pkgs.Get(pkgID(dp))
	return e != nil && (e.Get("peerDependencies") != nil || e.Get("peerDependenciesMeta") != nil)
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
	if old != nil && !Equal(sorted(old), sorted(e)) {
		if !n.fresh {
			return old.Clone(), nil
		}
		if b.in.Major >= 11 && !b.resolves {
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

// checkPeerReached refuses a change when a package the lockfile reaches
// only as another package's resolved peer would get other dependencies
// now. pnpm resolves such a package again after the rest, with no
// lockfile entry to keep its dependencies from, so it picks each one from
// the versions it prefers.
func (b *builder) checkPeerReached(projects []*project, direct [][]directDep) error {
	reached := map[string]bool{}
	var queue []string
	reach := func(dp string) {
		if !reached[dp] {
			reached[dp] = true
			queue = append(queue, dp)
		}
	}
	for i := range projects {
		for _, d := range direct[i] {
			if d.depPath != "" {
				reach(d.depPath)
			}
		}
	}
	// Edges to a package its parent lists as a peer, decided once
	// nothing else reaches the package.
	type edge struct {
		parent *gnode
		c      child
	}
	var deferred []edge
	walk := func() {
		for len(queue) > 0 {
			n := b.nodes[queue[0]]
			queue = queue[1:]
			if n == nil {
				continue
			}
			var peers *Node
			if !n.fresh {
				peers = b.pkgs.Get(pkgID(n.depPath)).Get("peerDependencies")
			}
			for _, c := range n.children {
				if peers.Get(c.alias) != nil {
					deferred = append(deferred, edge{n, c})
					continue
				}
				reach(c.depPath)
			}
		}
	}
	walk()
	for len(deferred) > 0 {
		edges := deferred
		deferred = nil
		var ids [][2]string
		for _, e := range edges {
			if !reached[e.c.depPath] {
				ids = append(ids, [2]string{e.parent.name, e.parent.version})
			}
		}
		b.prefetchManifests(ids)
		for _, e := range edges {
			if reached[e.c.depPath] {
				continue
			}
			// A package may list a name as a peer and as a dependency.
			m, err := b.manifest(e.parent.name, e.parent.version)
			if err != nil {
				return fetchError(e.parent.name, err)
			}
			if has(m.Dependencies, e.c.alias) || has(m.OptionalDependencies, e.c.alias) {
				reach(e.c.depPath)
			}
		}
		walk()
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

// checkPeers refuses a change that moves a package some package lists as
// a peer dependency: pnpm would resolve that peer again.
func (b *builder) checkPeers() error {
	oldVersions := map[string]map[string]bool{}
	for _, dp := range b.snap.Keys {
		name, version, _ := splitDepPath(dp)
		if oldVersions[name] == nil {
			oldVersions[name] = map[string]bool{}
		}
		oldVersions[name][version] = true
	}
	newVersions := map[string]map[string]bool{}
	for dp, n := range b.nodes {
		if newVersions[n.name] == nil {
			newVersions[n.name] = map[string]bool{}
		}
		_, version, _ := splitDepPath(dp)
		newVersions[n.name][version] = true
	}
	changed := map[string]bool{}
	for name, vs := range oldVersions {
		if !maps.Equal(vs, newVersions[name]) {
			changed[name] = true
		}
	}
	for name := range newVersions {
		if oldVersions[name] == nil {
			changed[name] = true
		}
	}
	for i, id := range b.pkgs.Keys {
		e := b.pkgs.Vals[i]
		for _, f := range []string{"peerDependencies", "peerDependenciesMeta"} {
			for _, peer := range e.Get(f).KeyList() {
				if changed[peer] {
					return unsupported("%s is a peer dependency of %s", peer, id)
				}
			}
		}
	}
	return nil
}
