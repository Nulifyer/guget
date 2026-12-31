package pnpmlock

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// How a package is reached, which decides where its dependencies come
// from: the lockfile (kept), or the registry (fresh); a dependency's
// dependency moved off the version the lockfile had (moved) prefers its old
// dependencies.
type reach int

const (
	reachKept reach = iota
	reachFresh
	reachMoved
)

// directDep is a project's own dependency, resolved.
type directDep struct {
	section, alias, specifier, ref string
	depPath                        string // "" for a link
	reach                          reach
}

// walkState is one round of the walk.
type walkState struct {
	projects []*project
	updated  map[string]bool // last round's names resolved afresh
	next     map[string]bool // this round's
	picked   map[string]bool // names this round picked a version for
	keyNames []string        // last round's picked names, which tell scopes apart
	seen     map[string]bool
	path     map[pathKey]bool // the packages above, on the way from the project
	ahead    map[string]bool  // kept packages lookahead has been through
	hoisting bool             // in the missing peers, which pnpm meets last
}

// maxVisits ends a walk through dependencies that lead to each other on so
// many paths, each with versions of its own, that it would take minutes.
const maxVisits = 200_000

// pathKey is a package on the walk's path, as visit reached it.
type pathKey struct {
	depPath string
	how     reach
	prev    string
}

// round walks every project's tree once. updated are the names pnpm
// resolves again wherever it meets them, as the last round found them;
// keyNames the names whose preferred versions tell scopes apart.
func (b *builder) round(projects []*project, updated map[string]bool, keyNames []string) ([][]directDep, map[string]bool, map[string]bool, error) {
	ws := &walkState{projects: projects, updated: updated, next: map[string]bool{}, picked: map[string]bool{},
		keyNames: keyNames, seen: map[string]bool{}, path: map[pathKey]bool{}, ahead: map[string]bool{}}
	b.direct, b.moved = make([]map[string]bool, len(projects)), map[string]bool{}
	all := make([][]directDep, len(projects))
	// Every project's own dependencies first, as pnpm resolves them all
	// before any dependency of theirs.
	var names []string
	for _, p := range projects {
		for _, s := range sections {
			for name := range p.m.section(s) {
				names = append(names, name)
			}
		}
	}
	b.prefetch(names)
	for i, p := range projects {
		deps, err := b.directDeps(p, ws)
		if err != nil {
			return nil, nil, nil, err
		}
		all[i] = deps
		b.direct[i] = map[string]bool{}
		for _, d := range deps {
			if d.reach != reachKept {
				b.direct[i][d.alias] = true
				ws.next[d.alias] = true
				b.moved[d.depPath] = true
			}
		}
	}
	for _, deps := range all {
		var kids []child
		var reaches []reach
		for _, d := range deps {
			if d.depPath != "" {
				kids = append(kids, child{depPath: d.depPath})
				reaches = append(reaches, d.reach)
			}
		}
		b.lookahead(ws, kids, reaches)
	}
	for i := range projects {
		sc := &scope{}
		for _, d := range all[i] {
			sc.name(d.alias)
			if d.depPath == "" {
				continue
			}
			name, version, _ := splitDepPath(d.depPath)
			sc.with(name, version, selector{kindVersion, b.directWeight()})
		}
		for _, d := range all[i] {
			if d.depPath == "" {
				continue
			}
			if err := b.visit(ws, d.depPath, d.reach, "", sc, 0, i); err != nil {
				return nil, nil, nil, err
			}
		}
		// The missing peers pnpm installed for the project, as kept; the
		// peer pass decides whether pnpm still installs them. pnpm picks a
		// new one after it resolved the rest, so what that brings does not
		// have others resolved again.
		hoisted := b.hoists[projects[i].id]
		ws.hoisting = true
		for _, name := range slices.Sorted(maps.Keys(hoisted)) {
			how, next := reachKept, ws.next
			if hoisted[name][1] == "" || b.in.since(11, "11.29.0") {
				how, ws.next = reachFresh, maps.Clone(next)
			}
			if err := b.visit(ws, hoisted[name][0], how, "", sc, 0, i); err != nil {
				return nil, nil, nil, err
			}
			ws.next = next
		}
		ws.hoisting = false
	}
	return all, ws.next, ws.picked, nil
}

// directDeps resolves project p's own dependencies.
func (b *builder) directDeps(p *project, ws *walkState) ([]directDep, error) {
	locked := map[string]string{}
	lockedSection := map[string]string{}
	lockedSpec := map[string]string{}
	for _, s := range sections {
		sec := p.old.Get(s)
		for i, alias := range sec.KeyList() {
			e := sec.Vals[i]
			locked[alias] = e.Str("version")
			lockedSection[alias] = s
			lockedSpec[alias] = e.Str("specifier")
		}
	}
	var out []directDep
	declared := map[string]string{}
	for _, s := range sections {
		sec := p.m.section(s)
		for _, alias := range slices.Sorted(maps.Keys(sec)) {
			if other, ok := declared[alias]; ok {
				return nil, unsupported("%s declares %s in both %s and %s", projectLabel(p.id), alias, other, s)
			}
			declared[alias] = s
			spec := b.override(alias, sec[alias])
			if b.changedOverrides[alias] {
				before := sec[alias]
				if o, ok := b.oldOverrides[alias]; ok {
					before = o
				}
				if before != spec {
					if _, ok := b.overrides[alias]; !ok {
						return nil, unsupported("the override of %s is removed", alias)
					}
					if kind, _ := selectorKind(spec); kind != kindVersion {
						return nil, unsupported("the override of %s is not an exact version", alias)
					}
				}
			}
			// It does so even where the spec comes out as it was.
			if kind, _ := selectorKind(spec); b.changedOverrides[alias] && b.in.Major >= 11 && kind != kindVersion {
				return nil, unsupported("pnpm %d resolves %s again as its override changes", b.in.Major, alias)
			}
			d := directDep{section: s, alias: alias, specifier: spec}
			ref := locked[alias]
			eff, err := b.effectiveSpec(alias, spec)
			if err != nil {
				return nil, err
			}
			if kind, _ := selectorKind(eff); kind == "" {
				// A link, a tarball, git, an alias: kept as it was, or left
				// to pnpm.
				if ref == "" || lockedSpec[alias] != spec || lockedSection[alias] != s {
					return nil, unsupported("%s's dependency %s@%s is not a registry spec", projectLabel(p.id), alias, spec)
				}
				d.ref = ref
				d.depPath = refDepPath(ref, alias)
				if d.depPath != "" {
					if n, _, _ := splitDepPath(d.depPath); n != alias {
						return nil, unsupported("%s's dependency %s is an alias", projectLabel(p.id), alias)
					}
				}
				out = append(out, d)
				continue
			}
			wanted := eff
			if v := b.in.pinFor(p.id, alias, sec[alias] != eff); v != "" && satisfies(v, eff) {
				wanted = v
			}
			lockedDP := ""
			if ref != "" && (lockedSpec[alias] == spec && !(b.in.Major == 11 && b.entryChanged(alias, spec)) || b.in.Major >= 12) {
				lockedDP = refDepPath(ref, alias)
			}
			if lockedDP != "" && b.refSatisfies(lockedDP, alias, wanted) {
				if n, _, suffix := splitDepPath(lockedDP); n != alias || suffix != "" {
					if suffix != "" && lockedSpec[alias] == spec && lockedSection[alias] == s {
						// Unchanged, with its peers resolved: kept.
						d.ref, d.depPath = ref, lockedDP
						out = append(out, d)
						continue
					}
					return nil, unsupported("%s's dependency %s has peer dependencies resolved", projectLabel(p.id), alias)
				}
				if lockedSpec[alias] != spec {
					// pnpm 12 keeps the version or takes a higher locked one.
					_, version, _ := splitDepPath(lockedDP)
					v, err := b.pick(alias, wanted, b.staticFor(p.id, alias))
					if err != nil {
						return nil, err
					}
					if v != version {
						return nil, unsupported("pnpm 12 may move %s's %s from %s to %s", projectLabel(p.id), alias, version, v)
					}
				}
				d.ref, d.depPath = ref, lockedDP
				out = append(out, d)
				continue
			}
			v, err := b.pick(alias, wanted, b.staticFor(p.id, alias))
			if err != nil {
				return nil, err
			}
			ws.picked[alias] = true
			d.depPath = alias + "@" + v
			d.ref = v
			// Its old version does not fit what is wanted now, so pnpm takes
			// nothing from its entry, not even dependencies that still fit.
			d.reach = reachFresh
			out = append(out, d)
		}
	}
	return out, nil
}

// effectiveSpec is the spec pnpm resolves for a project's dependency:
// its catalog entry for a catalog: spec.
func (b *builder) effectiveSpec(alias, spec string) (string, error) {
	if !strings.HasPrefix(spec, "catalog:") {
		return spec, nil
	}
	name := strings.TrimPrefix(spec, "catalog:")
	if name == "" {
		name = "default"
	}
	entry, ok := b.in.Catalogs[name][alias]
	if !ok {
		return "", unsupported("catalog %s has no %s", name, alias)
	}
	return entry, nil
}

// entryChanged reports whether the catalog entry that spec names for alias
// is another than the lockfile has: pnpm 11 then resolves the dependency
// again, as it does when the project's own range changes.
func (b *builder) entryChanged(alias, spec string) bool {
	name, ok := strings.CutPrefix(spec, "catalog:")
	if !ok {
		return false
	}
	if name == "" {
		name = "default"
	}
	was := b.peers.lf.Path("catalogs", name, alias)
	return was != nil && was.Str("specifier") != b.in.Catalogs[name][alias]
}

// pinFor is the version project id's own dependency on name moves to, or "".
// shared is set when the project takes its range from a catalog or an
// override.
func (in *Input) pinFor(id, name string, shared bool) string {
	if v := in.Pins[name]; v != "" {
		return v
	}
	if v := in.Picked[id][name]; v != "" || !shared {
		return v
	}
	for _, dir := range slices.Sorted(maps.Keys(in.Picked)) {
		if v := in.Picked[dir][name]; v != "" {
			return v
		}
	}
	return ""
}

// refSatisfies is pnpm's test of whether the lockfile's version of a
// dependency still serves the spec it wants.
func (b *builder) refSatisfies(depPath, alias, wanted string) bool {
	_, version, _ := splitDepPath(depPath)
	if kind, _ := selectorKind(wanted); kind != kindRange && kind != kindVersion {
		for _, im := range b.lf.Get("importers").Vals {
			for _, s := range sections {
				if e := im.Path(s, alias); e != nil && e.Str("specifier") == wanted {
					return true
				}
			}
		}
	}
	return satisfies(version, wanted)
}

// visit decides the dependencies of the package at depPath, reached as
// how in scope sc at depth (a project's own dependency is depth 0) under
// project imp, then visits them.
func (b *builder) visit(ws *walkState, depPath string, how reach, prev string, sc *scope, depth, imp int) error {
	at := -1
	if depth == 0 {
		// Which names moved by then differs from project to project
		// (seesUpdate).
		at = imp
	}
	key := fmt.Sprintf("%s|%d|%s|%d|%s", depPath, how, prev, at, b.prefsKey(ws.keyNames, sc, imp)+b.scopeKey(ws, sc, depth, imp))
	if ws.seen[key] {
		return nil
	}
	ws.seen[key] = true
	if len(ws.seen) > maxVisits {
		return unsupported("too many paths lead to %s", depPath)
	}
	// Below itself pnpm has resolved it already. A version weighs more with
	// each round there (prefer), so its key would never be the same.
	on := pathKey{depPath, how, prev}
	if ws.path[on] {
		return nil
	}
	ws.path[on] = true
	defer delete(ws.path, on)
	n := b.nodes[depPath]
	if n == nil {
		name, version, _ := splitDepPath(depPath)
		n = &gnode{depPath: depPath, name: name, version: version, old: b.snap.Get(depPath)}
		b.nodes[depPath] = n
	}
	var kids []child
	var reaches []reach
	var prevs []string
	var err error
	switch how {
	case reachKept:
		kids, reaches, prevs, err = b.keptChildren(ws, n, sc, depth, imp)
	default:
		var prevDeps map[string]string
		if how == reachMoved {
			if old := b.snap.Get(prev); old != nil {
				prevDeps = snapshotRefs(old)
			}
		}
		n.fresh = true
		kids, reaches, prevs, err = b.freshChildren(ws, n, prevDeps, sc, depth, imp)
	}
	if err != nil {
		return err
	}
	if n.decided {
		if !slices.Equal(n.children, kids) {
			return unsupported("pnpm resolves %s's dependencies differently depending on which path reaches it first", depPath)
		}
	} else {
		n.children, n.decided = kids, true
	}
	if b.in.Major >= 12 {
		from := visited{depPath, how != reachKept}
		if depth == 0 && !ws.hoisting {
			b.visits[visited{}] = append(b.visits[visited{}], from)
		}
		for i, c := range kids {
			b.visits[from] = append(b.visits[from], visited{c.depPath, reaches[i] != reachKept})
		}
	}
	b.lookahead(ws, kids, reaches)
	inner := &scope{parent: sc}
	for _, c := range kids {
		name, version, _ := splitDepPath(c.depPath)
		inner.name(c.alias)
		inner.with(name, version, selector{kindVersion, b.resolvedWeight()})
	}
	for i, c := range kids {
		if c.depPath == depPath {
			continue
		}
		if err := b.visit(ws, c.depPath, reaches[i], prevs[i], inner, depth+1, imp); err != nil {
			return err
		}
	}
	return nil
}

// visited is a package as the walk reached it: resolved afresh, or kept
// from the lockfile.
type visited struct {
	depPath string
	fresh   bool
}

// keptFirst reports whether the walk reaches the package at depPath
// through its lockfile entry closer to a project than afresh: pnpm 12
// takes its dependencies from where it meets the package first.
func (b *builder) keptFirst(depPath string) bool {
	seen := map[visited]bool{}
	for level := []visited{{}}; len(level) > 0; {
		var next []visited
		kept, fresh := false, false
		for _, v := range level {
			for _, to := range b.visits[v] {
				if seen[to] {
					continue
				}
				seen[to] = true
				next = append(next, to)
				if to.depPath == depPath {
					kept, fresh = kept || !to.fresh, fresh || to.fresh
				}
			}
		}
		if kept || fresh {
			return !fresh
		}
		level = next
	}
	return false
}

// walkLookahead turns lookahead on; tests turn it off to compare.
var walkLookahead = true

// lookahead starts fetching, in the background, what visiting kids will
// read, so the walk, which goes depth first, finds it fetched: a fresh or
// moved package's manifest and its dependencies' documents, and a kept
// package's manifest when it resolves a dependency again. The walk still
// decides in its own order.
func (b *builder) lookahead(ws *walkState, kids []child, reaches []reach) {
	if !walkLookahead {
		return
	}
	for i, c := range kids {
		name, version, _ := splitDepPath(c.depPath)
		if reaches[i] == reachKept {
			b.aheadKept(ws, c.depPath)
			continue
		}
		b.aheadGo(func() {
			m, err := b.manifest(name, version)
			if err != nil || freshProblem(c.depPath, m) != nil {
				return
			}
			for _, n := range freshNames(m) {
				if has(m.PeerDependencies, n) {
					// ownDependencies may take it out.
					continue
				}
				b.aheadGo(func() { b.packument(n) })
			}
		})
	}
}

// maxAhead bounds the lookahead fetches running at once; 16, as arbor,
// costs pnpm-workspace/update about 2%.
const maxAhead = 32

// aheadGo runs a lookahead fetch in the background, maxAhead at a time.
func (b *builder) aheadGo(f func()) {
	b.ahead.Go(func() {
		b.aheadSem <- struct{}{}
		defer func() { <-b.aheadSem }()
		f()
	})
}

// aheadKept is lookahead for the kept package at depPath and the kept
// packages under it, which the snapshot names: each one's manifest and
// the documents it picks from when it resolves a dependency again.
func (b *builder) aheadKept(ws *walkState, depPath string) {
	if ws.ahead[depPath] {
		return
	}
	ws.ahead[depPath] = true
	old := b.snap.Get(depPath)
	if old == nil {
		return
	}
	peers := declaredPeers(b.pkgs.Get(pkgID(depPath)))
	if b.rereads(ws, old, peers) {
		name, version, _ := splitDepPath(depPath)
		b.aheadGo(func() { b.manifest(name, version) })
	}
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		deps := old.Get(sec)
		for i, alias := range deps.KeyList() {
			if _, peer := peers[alias]; b.changedOverrides[alias] || peer {
				continue
			}
			if b.isUpdated(ws, alias) {
				// keptChildren picks its version again.
				b.aheadGo(func() { b.packument(alias) })
				continue
			}
			if dp := refDepPath(deps.Vals[i].S, alias); dp != "" {
				b.aheadKept(ws, dp)
			}
		}
	}
}

// rereads reports whether keptChildren reads the manifest of the kept
// snapshot old, which lists peers: when it resolves one of its dependencies
// again.
func (b *builder) rereads(ws *walkState, old *Node, peers map[string]peerDecl) bool {
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		for _, alias := range old.Get(sec).KeyList() {
			if _, peer := peers[alias]; !peer && (b.changedOverrides[alias] || b.isUpdated(ws, alias)) {
				return true
			}
		}
	}
	return false
}

// snapshotRefs are a snapshot's dependencies, alias to reference.
func snapshotRefs(s *Node) map[string]string {
	out := map[string]string{}
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		m := s.Get(sec)
		for i, k := range m.KeyList() {
			out[k] = m.Vals[i].S
		}
	}
	return out
}

// keptChildren are the dependencies of a package the lockfile keeps:
// those it records, except names pnpm resolves again.
func (b *builder) keptChildren(ws *walkState, n *gnode, sc *scope, depth, imp int) ([]child, []reach, []string, error) {
	if n.old == nil {
		return nil, nil, nil, unsupported("the lockfile has no snapshot %s", n.depPath)
	}
	if err := b.checkKeptPeers(ws, n, sc, depth, imp); err != nil {
		return nil, nil, nil, err
	}
	var kids []child
	var reaches []reach
	var prevs []string
	var m *Manifest
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		deps := n.old.Get(sec)
		for i, alias := range deps.KeyList() {
			ref := deps.Vals[i].S
			dp := refDepPath(ref, alias)
			if dp == "" {
				return nil, nil, nil, unsupported("%s links %s", n.depPath, alias)
			}
			if peer, err := b.keptPeer(ws, n, alias, sc, depth, imp); err != nil {
				return nil, nil, nil, err
			} else if peer {
				continue
			}
			c := child{alias: alias, depPath: dp, optional: sec == "optionalDependencies"}
			how := reachKept
			prev := ""
			if b.changedOverrides[alias] || b.isUpdated(ws, alias) {
				if m == nil {
					var err error
					m, err = b.manifest(n.name, n.version)
					if err != nil {
						return nil, nil, nil, fetchError(n.name, err)
					}
				}
				spec, ok := m.Dependencies[alias]
				if !ok {
					spec, ok = m.OptionalDependencies[alias]
				}
				if !ok {
					return nil, nil, nil, unsupported("%s's manifest does not list %s", n.depPath, alias)
				}
				name, version, suffix := splitDepPath(dp)
				if name != alias || suffix != "" {
					return nil, nil, nil, unsupported("%s's dependency %s would be resolved again", n.depPath, alias)
				}
				if v, err := b.overrideMove(alias, spec, version); err != nil {
					return nil, nil, nil, err
				} else if v != "" {
					ws.picked[alias] = true
					ws.next[alias] = true
					c.depPath = alias + "@" + v
					kids = append(kids, c)
					reaches = append(reaches, reachMoved)
					prevs = append(prevs, dp)
					continue
				}
				if !b.isUpdated(ws, alias) {
					kids = append(kids, c)
					reaches = append(reaches, how)
					prevs = append(prevs, prev)
					continue
				}
				spec = b.override(alias, spec)
				v, err := b.pick(alias, spec, b.prefsFor(alias, sc, -1))
				if err != nil {
					return nil, nil, nil, err
				}
				if higher := b.higherDirect(b.prefsFor(alias, sc, -1), version, spec); higher != "" {
					v = higher
				}
				ws.picked[alias] = true
				if v != version {
					if err := b.keepsHigher(n.depPath, alias, version, v); err != nil {
						return nil, nil, nil, err
					}
					if !b.seesUpdate(alias, depth+1, imp) {
						return nil, nil, nil, unsupported("pnpm moves %s under %s depending on the order it resolves packages", alias, n.depPath)
					}
					ws.next[alias] = true
					prev = dp
					dp = alias + "@" + v
					c.depPath = dp
					how = reachMoved
				}
			}
			kids = append(kids, c)
			reaches = append(reaches, how)
			prevs = append(prevs, prev)
		}
	}
	return kids, reaches, prevs, nil
}

// higherDirect is the version above the locked one that a project's own
// dependency newly has and spec allows, or "": pnpm 11 takes it since
// 11.8.0, though the locked one weighs more before 11.28.7.
func (b *builder) higherDirect(p *prefs, version, spec string) string {
	if !b.in.heavyLock() || !b.in.since(11, "11.8.0") {
		return ""
	}
	var fits []string
	for key, s := range p.sel {
		if s.kind == kindVersion && s.weight >= b.directWeight() && s.weight < b.lockWeight() && satisfies(key, spec) {
			fits = append(fits, key)
		}
	}
	best := maxSatisfying(append(fits, version), "*")
	if best == version {
		return ""
	}
	return best
}

// isUpdated reports whether pnpm resolves alias again where the lockfile
// has it: a name it resolved afresh, in pnpm 11 since 11.28.3 only a
// project's own.
func (b *builder) isUpdated(ws *walkState, alias string) bool {
	if !b.in.since(11, "11.28.3") && ws.updated[alias] {
		return true
	}
	for _, d := range b.direct {
		if d[alias] {
			return true
		}
	}
	return false
}

// seesUpdate reports whether a dependency named alias at depth under
// project imp is resolved again in every order pnpm may run in: pnpm
// decides a project's grandchildren after it knows which of its own
// dependencies moved, and everything deeper after every project's.
func (b *builder) seesUpdate(alias string, depth, imp int) bool {
	if b.direct[imp][alias] {
		return true
	}
	if depth < 2 {
		return false
	}
	for _, d := range b.direct {
		if d[alias] {
			return true
		}
	}
	return false
}

// freshChildren are the dependencies of a package pnpm resolves from its
// manifest.
func (b *builder) freshChildren(ws *walkState, n *gnode, prevDeps map[string]string, sc *scope, depth, imp int) ([]child, []reach, []string, error) {
	m, err := b.manifest(n.name, n.version)
	if err != nil {
		return nil, nil, nil, fetchError(n.name, err)
	}
	if err := freshProblem(n.depPath, m); err != nil {
		return nil, nil, nil, err
	}
	if m, err = b.ownDependencies(ws, m, sc, depth, imp); err != nil {
		return nil, nil, nil, err
	}
	wanted := map[string]string{}
	maps.Copy(wanted, m.OptionalDependencies)
	maps.Copy(wanted, m.Dependencies)
	names := freshNames(m)
	b.prefetch(names)
	var kids []child
	var reaches []reach
	var prevs []string
	for _, alias := range names {
		spec := b.override(alias, wanted[alias])
		c := child{alias: alias, optional: has(m.OptionalDependencies, alias)}
		kind, _ := selectorKind(spec)
		if kind == "" {
			return nil, nil, nil, unsupported("%s depends on %s@%s, not a registry spec", n.depPath, alias, spec)
		}
		if ref := prevDeps[alias]; ref != "" && kind == kindRange {
			dp := refDepPath(ref, alias)
			if name, version, suffix := splitDepPath(dp); name == alias && suffix == "" && satisfies(version, spec) {
				c.depPath = dp
				how, prev := reachKept, ""
				if b.isUpdated(ws, alias) {
					v, err := b.pick(alias, spec, b.prefsFor(alias, sc, -1))
					if err != nil {
						return nil, nil, nil, err
					}
					ws.picked[alias] = true
					if v != version {
						if err := b.keepsHigher(n.depPath, alias, version, v); err != nil {
							return nil, nil, nil, err
						}
						if !b.seesUpdate(alias, depth+1, imp) {
							return nil, nil, nil, unsupported("pnpm moves %s under %s depending on the order it resolves packages", alias, n.depPath)
						}
						ws.next[alias] = true
						how, prev, c.depPath = reachMoved, dp, alias+"@"+v
					}
				}
				kids = append(kids, c)
				reaches = append(reaches, how)
				prevs = append(prevs, prev)
				continue
			}
		}
		p := b.prefsFor(alias, sc, imp)
		if b.in.Major >= 12 && n.old == nil {
			b.preferResolved(p, alias, sc)
		}
		locked := lockedChild(n.old, alias, spec)
		if locked != "" && b.in.since(11, "11.28.0") {
			if ws.hoisting {
				// pnpm does not always keep it under a missing peer.
				if v, err := b.pick(alias, spec, p); err != nil || v != locked {
					return nil, nil, nil, unsupported("pnpm may resolve %s's %s again", n.depPath, alias)
				}
			}
			p = &prefs{}
			p.add(locked, selector{kindVersion, 1})
		}
		v, err := b.pick(alias, spec, p)
		if err == nil && locked != "" {
			err = b.keepsHigher(n.depPath, alias, locked, v)
		}
		if err == nil && b.in.Major >= 12 {
			if _, peer, _ := splitDepPath(b.peers.hoisted[b.ids[imp]][alias][0]); peer != "" && peer != v && satisfies(peer, spec) {
				err = unsupported("pnpm 12 may give %s the %s@%s it installs for %s's missing peer", n.depPath, alias, peer, projectLabel(b.ids[imp]))
			}
		}
		if err == nil && b.in.Major >= 12 && n.old != nil {
			// pnpm 12 takes the resolved one here too, unless it reaches the
			// package through its lockfile entry first (keptFirst).
			b.preferResolved(p, alias, sc)
			if other, err := b.pick(alias, spec, p); err != nil || other != v {
				n.unsure = alias
			}
		}
		if err != nil {
			return nil, nil, nil, err
		}
		ws.picked[alias] = true
		ws.next[alias] = true
		c.depPath = alias + "@" + v
		kids = append(kids, c)
		reaches = append(reaches, reachFresh)
		prevs = append(prevs, "")
	}
	return kids, reaches, prevs, nil
}

// lockedChild is the version of the dependency alias in the lockfile's
// snapshot old, where spec allows it, or "".
func lockedChild(old *Node, alias, spec string) string {
	for _, sec := range []string{"dependencies", "optionalDependencies"} {
		if ref := old.Get(sec).Get(alias); ref != nil {
			if name, version, _ := splitDepPath(refDepPath(ref.S, alias)); name == alias && satisfies(version, spec) {
				return version
			}
		}
	}
	return ""
}

// freshProblem is why the writer cannot resolve the package at depPath
// from its manifest m as pnpm does, or nil.
func freshProblem(depPath string, m *Manifest) error {
	if m.Unsupported != "" {
		return unsupported("%s: %s", depPath, m.Unsupported)
	}
	for peer, rng := range m.PeerDependencies {
		if strings.HasPrefix(rng, "catalog:") {
			return unsupported("%s takes its peer %s from a catalog", depPath, peer)
		}
	}
	if m.Bundled {
		return unsupported("%s bundles dependencies", depPath)
	}
	return nil
}

// freshNames are the names a fresh package's manifest m depends on,
// sorted.
func freshNames(m *Manifest) []string {
	names := make([]string, 0, len(m.Dependencies)+len(m.OptionalDependencies))
	for n := range m.Dependencies {
		names = append(names, n)
	}
	for n := range m.OptionalDependencies {
		if !has(m.Dependencies, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}
