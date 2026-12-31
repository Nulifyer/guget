package pnpmlock

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// shortHash is the hash pnpm writes for a peers suffix longer than 1000
// characters.
var shortHash = regexp.MustCompile(`^[0-9a-f]{32}$`)

// pnpm resolves peer dependencies after the rest of the tree, from the
// whole graph, on every install: a package with peers gets one snapshot
// for each set of providers it sees, keyed by its id and the dependency
// paths of those providers ("pv@1.0.0(pp@1.0.0)"). The writer does the
// same in two steps. unpeer takes the peers out of the lockfile read, so
// the builder works on packages and their own dependencies alone; the
// peer pass (peerLockfile) then resolves the peers of the graph the
// builder made. The lockfile read must come out of the peer pass as it
// was (checkPeers), or the change is left to pnpm: that proves the pass
// resolves this workspace's peers as pnpm did.

// peerDecl is a peer dependency as a package declares it.
type peerDecl struct {
	rng      string
	optional bool
}

// declaredPeers are the peers a packages entry records.
func declaredPeers(entry *Node) map[string]peerDecl {
	out := map[string]peerDecl{}
	peers := entry.Get("peerDependencies")
	for i, name := range peers.KeyList() {
		out[name] = peerDecl{rng: peers.Vals[i].S}
	}
	meta := entry.Get("peerDependenciesMeta")
	for i, name := range meta.KeyList() {
		if o := meta.Vals[i].Get("optional"); o != nil && o.S == "true" {
			d, ok := out[name]
			if !ok {
				d.rng = "*"
			}
			d.optional = true
			out[name] = d
		}
	}
	return out
}

// splitPeers splits a peers suffix, "(a@1.0.0(b@2.0.0))(b@2.0.0)", into
// its dependency paths.
func splitPeers(suffix string) ([]string, bool) {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(suffix); i++ {
		switch suffix[i] {
		case '(':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, false
			}
			if depth == 0 {
				out = append(out, suffix[start:i])
			}
		default:
			if depth == 0 {
				return nil, false
			}
		}
	}
	return out, depth == 0
}

// stripRef is a reference without its peers suffix.
func stripRef(ref, alias string) string {
	dp := refDepPath(ref, alias)
	if dp == "" {
		return ref
	}
	return depPathRef(pkgID(dp), alias)
}

// unpeer is lf with the peers taken out: importers and snapshots refer to
// package ids, each package has one snapshot with the dependencies it
// declares itself, and no snapshot records transitive peers.
func unpeer(lf *Node) (*Node, error) {
	out := lf.Clone()
	pkgIndex := index(lf.Get("packages"))
	snaps := lf.Get("snapshots")
	// Which declared peers each package takes as a regular dependency.
	regular := map[string]map[string]bool{}
	taken := map[string]map[string]bool{}
	maybe := map[string]map[string]bool{}
	for i, dp := range snaps.KeyList() {
		id := pkgID(dp)
		_, _, suffix := splitDepPath(dp)
		entries, ok := splitPeers(suffix)
		if !ok {
			return nil, unsupported("snapshot %s has a peers suffix guget does not read", dp)
		}
		inSuffix := map[string]bool{}
		hashed := false
		for _, e := range entries {
			if strings.HasPrefix(e, "patch_hash=") {
				return nil, unsupported("snapshot %s is patched", dp)
			}
			name, _, _ := splitDepPath(e)
			if name == "" {
				if len(entries) != 1 || !shortHash.MatchString(e) {
					return nil, unsupported("snapshot %s has a peers suffix guget does not read", dp)
				}
				hashed = true
				continue
			}
			inSuffix[name] = true
		}
		declared := declaredPeers(pkgIndex[id])
		s := snaps.Vals[i]
		if regular[id] == nil {
			regular[id], taken[id] = map[string]bool{}, map[string]bool{}
		}
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			for _, alias := range s.Get(sec).KeyList() {
				if _, ok := declared[alias]; !ok {
					continue
				}
				if sec == "optionalDependencies" && !declared[alias].optional {
					return nil, unsupported("snapshot %s lists its peer %s as optional", dp, alias)
				}
				switch {
				case hashed:
					// Peers whose names the hash hides: taken, unless
					// another snapshot shows the name as a dependency.
					if maybe[id] == nil {
						maybe[id] = map[string]bool{}
					}
					maybe[id][alias] = true
				case inSuffix[alias]:
					taken[id][alias] = true
				default:
					regular[id][alias] = true
				}
			}
		}
	}
	for id, names := range maybe {
		for name := range names {
			if !regular[id][name] {
				taken[id][name] = true
			}
		}
	}
	for id, names := range regular {
		for name := range names {
			if taken[id][name] {
				return nil, unsupported("%s takes %s as a peer in one snapshot and as a dependency in another", id, name)
			}
		}
	}
	newSnaps := NewMap()
	newIndex := map[string]*Node{}
	for i, dp := range snaps.KeyList() {
		id := pkgID(dp)
		s := snaps.Vals[i]
		u := NewMap()
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			m := s.Get(sec)
			um := NewMap()
			for j, alias := range m.KeyList() {
				if taken[id][alias] {
					continue
				}
				ref := m.Vals[j].S
				if strings.HasPrefix(ref, "link:") {
					return nil, unsupported("%s links %s", dp, alias)
				}
				um.Set(alias, NewStr(stripRef(ref, alias)))
			}
			if um.Len() > 0 {
				u.Set(sec, um)
			}
		}
		for j, k := range s.KeyList() {
			switch k {
			case "dependencies", "optionalDependencies", "transitivePeerDependencies":
			case "optional":
				u.Set(k, s.Vals[j].Clone())
			default:
				return nil, unsupported("snapshot %s has %s", dp, k)
			}
		}
		if prev := newIndex[id]; prev != nil {
			a, b := sorted(prev), sorted(u)
			a.Delete("optional")
			b.Delete("optional")
			if !Equal(a, b) {
				return nil, unsupported("the snapshots of %s have different dependencies", id)
			}
			continue
		}
		newIndex[id] = u
		newSnaps.Keys = append(newSnaps.Keys, id)
		newSnaps.Vals = append(newSnaps.Vals, u)
	}
	if newSnaps.Len() > 0 {
		out.Set("snapshots", newSnaps)
	}
	importers := out.Get("importers")
	for _, im := range importers.Vals {
		for _, sec := range sections {
			m := im.Get(sec)
			for j, alias := range m.KeyList() {
				e := m.Vals[j]
				if v := e.Get("version"); v != nil {
					v.S = stripRef(v.S, alias)
				}
			}
		}
	}
	return out, nil
}

// pgPkg is a package of the peer pass: its own dependencies and the peers
// it takes.
type pgPkg struct {
	id, name, version string
	kids              []pgKid
	taken             map[string]peerDecl
	takenNames        []string
}

type pgKid struct {
	alias, id string
	optional  bool
}

// prov is a package that provides a name to the packages below it: a
// project's dependency, or a package's.
type prov struct {
	id   string
	link string // a project's link: dependency
	// target is the folder a link points to, from the workspace root;
	// rootLink marks the workspace root's link in another project's scope.
	target   string
	rootLink bool
	hoisted  bool // a missing peer pnpm installed for the project
	// inRange is set where an optional peer takes it only in its range:
	// since pnpm 11, unless a required peer had it installed.
	inRange bool
	v       *variant
	in      map[string]*prov // the scope it resolves its peers in
	busy    bool
	old     string // its dependency path in the lockfile read
	// broken is set when it is in a cycle of peers among its siblings:
	// pnpm breaks the cycle by naming it by name and version, and every
	// package below that waits for its dependency path gets that name.
	broken bool
	// kid is set for a package's own dependency.
	kid bool
	// self is set where a package provides itself to those below it.
	self bool
	// fromRoot is set for the workspace root's in another project's scope.
	fromRoot bool
	// of is the missing peer it stands for, as a package's own dependency.
	of *prov
}

// variant is a package with the providers of every name its peers, or its
// dependencies' peers, look up above it.
type variant struct {
	n       int
	pkg     *pgPkg
	binding map[string]*prov // nil: missing; selfProv: the variant itself
	// kept are the providers above it that pnpm keeps for names its own
	// dependencies provide too: the same package.
	kept  map[string]*prov
	old   string
	state int
	kids  []*variant
	// resolved are the peers resolved for it and below it whose providers
	// are above it; own those it takes itself; missing the peers no
	// provider was found for, its own and its dependencies'.
	resolved    map[string]*variant
	own         map[string]*variant
	ownOptional map[string]bool
	ownMissing  map[string]peerDecl
	kidsMissing map[string]bool
	transitive  []string
	depPath     string
	// link is set for a workspace project a link provides as a peer: the
	// reference its dependents write.
	link string
	// plain are the resolved peers pnpm names by name and version alone
	// (see groupCycles).
	plain map[string]bool
	// inCycle is set where it is in a cycle of peers among its siblings,
	// outside where it is a dependency and is not.
	inCycle, outside bool
	// uses are the providers of its binding in each place it is reached;
	// ownProv the providers of the peers it takes.
	uses    []map[string]*prov
	ownProv map[string]*prov
}

var selfProv = &prov{}

// peerPass resolves the peers of a graph of packages.
type peerPass struct {
	pkgs map[string]*pgPkg
	rel  map[string][]string
	// shadow are the names of a package's dependencies that it or a
	// package below it looks up.
	shadow   map[string][]string
	interned map[string]*variant
	count    int
	err      error
}

func (g *peerPass) fail(format string, args ...any) {
	if g.err == nil {
		g.err = unsupported(format, args...)
	}
}

// newPeerPass reads the packages of an unpeered lockfile.
func newPeerPass(u *Node) (*peerPass, error) {
	g := &peerPass{pkgs: map[string]*pgPkg{}, rel: map[string][]string{}, shadow: map[string][]string{}, interned: map[string]*variant{}}
	pkgs := u.Get("packages")
	snaps := u.Get("snapshots")
	allPeers := map[string]bool{}
	pkgIndex := index(pkgs)
	for _, e := range pkgIndex {
		for name := range declaredPeers(e) {
			allPeers[name] = true
		}
	}
	for i, id := range snaps.KeyList() {
		s := snaps.Vals[i]
		name, version, _ := splitDepPath(id)
		p := &pgPkg{id: id, name: name, version: version, taken: map[string]peerDecl{}}
		deps := map[string]bool{}
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			m := s.Get(sec)
			for j, alias := range m.KeyList() {
				dp := refDepPath(m.Vals[j].S, alias)
				kidName, _, _ := splitDepPath(dp)
				if kidName != alias && (allPeers[alias] || allPeers[kidName]) {
					return nil, unsupported("%s depends on %s under the alias %s, and a package takes one of them as a peer", id, kidName, alias)
				}
				p.kids = append(p.kids, pgKid{alias: alias, id: dp, optional: sec == "optionalDependencies"})
				deps[alias] = true
			}
		}
		entry := pkgIndex[id]
		if entry == nil {
			return nil, unsupported("the lockfile has no package %s", id)
		}
		for peer, d := range declaredPeers(entry) {
			if peer == name {
				continue
			}
			if m := s.Get("dependencies"); m.Get(peer) != nil {
				continue
			}
			if m := s.Get("optionalDependencies"); m.Get(peer) != nil {
				return nil, unsupported("%s takes %s as a peer and an optional dependency", id, peer)
			}
			d.rng = peerVersionRange(d.rng)
			p.taken[peer] = d
		}
		p.takenNames = slices.Sorted(maps.Keys(p.taken))
		g.pkgs[id] = p
	}
	for _, p := range g.pkgs {
		for _, k := range p.kids {
			if g.pkgs[k.id] == nil {
				return nil, unsupported("the lockfile has no snapshot %s", k.id)
			}
		}
	}
	g.relevant()
	return g, nil
}

// relevant finds, for every package, the names its peers or its
// dependencies' peers look up above it: those its own dependencies do not
// provide.
func (g *peerPass) relevant() {
	sets := map[string]map[string]bool{}
	for id, p := range g.pkgs {
		s := map[string]bool{}
		for _, name := range p.takenNames {
			if !p.hasKid(name) {
				s[name] = true
			}
		}
		sets[id] = s
	}
	for changed := true; changed; {
		changed = false
		for id, p := range g.pkgs {
			s := sets[id]
			for _, k := range p.kids {
				for name := range sets[k.id] {
					if !s[name] && !p.hasKid(name) {
						s[name] = true
						changed = true
					}
				}
			}
		}
	}
	for id, s := range sets {
		g.rel[id] = slices.Sorted(maps.Keys(s))
	}
	for id, p := range g.pkgs {
		looked := map[string]bool{}
		for _, name := range p.takenNames {
			looked[name] = true
		}
		for _, k := range p.kids {
			for name := range sets[k.id] {
				looked[name] = true
			}
		}
		var names []string
		for _, k := range p.kids {
			if looked[k.alias] {
				names = append(names, k.alias)
			}
		}
		g.shadow[id] = names
	}
}

func (p *pgPkg) kid(alias string) pgKid {
	for _, k := range p.kids {
		if k.alias == alias {
			return k
		}
	}
	return pgKid{}
}

func (p *pgPkg) hasKid(alias string) bool {
	for _, k := range p.kids {
		if k.alias == alias {
			return true
		}
	}
	return false
}

// variantIn is the variant of package id in scope sc, where self is the
// provider that names it there.
func (g *peerPass) variantIn(id string, sc map[string]*prov, self *prov) *variant {
	p := g.pkgs[id]
	var key strings.Builder
	key.WriteString(id)
	binding := map[string]*prov{}
	for _, name := range g.rel[id] {
		pr := sc[name]
		key.WriteString("|" + name + "=")
		switch {
		case pr == nil:
			key.WriteString("-")
			continue
		case pr == self:
			key.WriteString("@")
			binding[name] = selfProv
			continue
		case pr.link != "":
			key.WriteString("L" + pr.link + "|" + pr.target)
			binding[name] = pr
			continue
		}
		pv := g.resolveProv(pr)
		if pv == nil {
			return nil
		}
		key.WriteString(strconv.Itoa(pv.n))
		if pr.hoisted {
			key.WriteString("h")
		}
		binding[name] = pr
	}
	// A dependency that is also the provider above of a name looked up
	// below: pnpm keeps the provider above when it is the same package.
	var kept map[string]*prov
	for _, name := range g.shadow[id] {
		k := p.kid(name)
		pr := sc[name]
		key.WriteString("|" + name + "~")
		if pr == nil || pr == self || pr.link != "" || pr.id != k.id {
			continue
		}
		pv := g.resolveProv(pr)
		if pv == nil {
			return nil
		}
		if g.diamond(p, k, pv, sc) {
			// pnpm takes its own dependency then.
			continue
		}
		if g.err != nil {
			return nil
		}
		key.WriteString(strconv.Itoa(pv.n))
		if kept == nil {
			kept = map[string]*prov{}
		}
		kept[name] = pr
	}
	use := map[string]*prov{}
	for name, pr := range binding {
		use[name] = pr
	}
	for name, pr := range kept {
		use[name] = pr
	}
	if self.v != nil {
		// It looked itself up on the way: it is a variant of its own.
		self.v.binding, self.v.kept = binding, kept
		self.v.uses = append(self.v.uses, use)
		return self.v
	}
	if v := g.interned[key.String()]; v != nil {
		if v.old == "" {
			v.old = self.old
		}
		v.uses = append(v.uses, use)
		return v
	}
	g.count++
	v := &variant{n: g.count, pkg: p, binding: binding, kept: kept, old: self.old, uses: []map[string]*prov{use}}
	g.interned[key.String()] = v
	return v
}

// linkVariant is the workspace project link pr provides as the peer
// name. pnpm names it by its folder from the workspace root, with "+" for
// "/", and the root by an empty version.
func (g *peerPass) linkVariant(name string, pr *prov) *variant {
	if pr.rootLink {
		g.fail("a peer resolves to the workspace root's link %s from another project", name)
		return nil
	}
	key := "L|" + name + "|" + pr.link + "|" + pr.target
	if v := g.interned[key]; v != nil {
		return v
	}
	version := ""
	if pr.target != "." {
		version = strings.ReplaceAll(pr.target, "/", "+")
	}
	g.count++
	id := name + "@" + version
	v := &variant{n: g.count, pkg: &pgPkg{id: id, name: name, version: version}, depPath: id, link: pr.link,
		state: 2, resolved: map[string]*variant{}, own: map[string]*variant{}, plain: map[string]bool{}}
	g.interned[key] = v
	return v
}

// diamond reports whether pnpm takes p's own dependency k rather than the
// same package above it (inherited, in p's scope sc): when a peer of k's
// resolves to another package above inherited than below p, and a package
// below p takes k and that peer as peers.
func (g *peerPass) diamond(p *pgPkg, k pgKid, inherited *variant, sc map[string]*prov) bool {
	kp := g.pkgs[k.id]
	conflicting := map[string]bool{}
	for _, q := range kp.takenNames {
		if kp.hasKid(q) {
			g.fail("%s takes %s as a peer and depends on it too", kp.id, q)
			return false
		}
		was := inherited.binding[q]
		if was == nil {
			continue
		}
		wasID := was.id
		if was == selfProv {
			wasID = kp.id
		}
		nowID := ""
		if p.hasKid(q) {
			nowID = p.kid(q).id
		} else if pr := sc[q]; pr != nil {
			nowID = pr.id
			if pr.link != "" {
				nowID = pr.link
			}
		} else {
			continue
		}
		if wasID != nowID {
			conflicting[q] = true
		}
	}
	if len(conflicting) == 0 {
		return false
	}
	seen := map[string]bool{}
	pending := []string{}
	for _, c := range p.kids {
		pending = append(pending, c.id)
	}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[id] {
			continue
		}
		d := g.pkgs[id]
		if _, ok := d.taken[kp.name]; ok {
			for q := range conflicting {
				if _, ok := d.taken[q]; ok {
					return true
				}
			}
		}
		if d.hasKid(kp.name) {
			continue
		}
		seen[id] = true
		for _, c := range d.kids {
			pending = append(pending, c.id)
		}
	}
	return false
}

// resolveProv is the variant pr provides. A provider whose variant
// depends on itself, through the providers of the names it looks up, is a
// variant of its own: its place in the tree tells it apart.
func (g *peerPass) resolveProv(pr *prov) *variant {
	if pr.v != nil || g.err != nil {
		return pr.v
	}
	if pr.busy {
		g.count++
		pr.v = &variant{n: g.count, pkg: g.pkgs[pr.id], old: pr.old}
		return pr.v
	}
	pr.busy = true
	v := g.variantIn(pr.id, pr.in, pr)
	pr.busy = false
	if pr.v == nil {
		pr.v = v
	}
	return pr.v
}

// resolve resolves the peers of v and of everything below it.
func (g *peerPass) resolve(v *variant, oldSnaps map[string]*Node) {
	if v == nil || g.err != nil || v.state == 2 {
		return
	}
	if v.state == 1 {
		if len(g.rel[v.pkg.id]) > 0 {
			g.fail("%s resolves peers in a dependency cycle", v.pkg.id)
		}
		return
	}
	v.state = 1
	v.resolved, v.own, v.ownOptional = map[string]*variant{}, map[string]*variant{}, map[string]bool{}
	v.ownProv = map[string]*prov{}
	v.ownMissing, v.kidsMissing = map[string]peerDecl{}, map[string]bool{}
	sc := map[string]*prov{}
	for name, pr := range v.binding {
		if pr == selfProv {
			sc[name] = &prov{id: v.pkg.id, v: v, self: true}
			continue
		}
		sc[name] = pr
	}
	var oldSnap *Node
	if v.old != "" {
		oldSnap = oldSnaps[v.old]
	}
	kidProvs := make([]*prov, len(v.pkg.kids))
	for i, k := range v.pkg.kids {
		pr := &prov{id: k.id, in: sc, kid: true}
		if oldSnap != nil {
			sec := "dependencies"
			if k.optional {
				sec = "optionalDependencies"
			}
			if ref := oldSnap.Get(sec).Get(k.alias); ref != nil {
				pr.old = refDepPath(ref.S, k.alias)
			}
		}
		kidProvs[i] = pr
		sc[k.alias] = pr
	}
	for name, pr := range v.kept {
		if pr.hoisted {
			// It stands for v's own dependency now: a peer takes it outside
			// its range too.
			own := *pr
			own.hoisted, own.of = false, pr
			pr = &own
		}
		sc[name] = pr
	}
	for i := range v.pkg.kids {
		kv := g.resolveProv(kidProvs[i])
		if g.err != nil {
			return
		}
		v.kids = append(v.kids, kv)
		g.resolve(kv, oldSnaps)
		if g.err != nil {
			return
		}
		for name, pv := range kv.resolved {
			if v.pkg.hasKid(name) {
				continue
			}
			if prev, ok := v.resolved[name]; ok && prev != pv {
				g.fail("%s's dependencies resolve the peer %s to different packages", v.pkg.id, name)
				return
			}
			v.resolved[name] = pv
		}
		for name := range kv.ownMissing {
			v.kidsMissing[name] = true
		}
		for name := range kv.kidsMissing {
			v.kidsMissing[name] = true
		}
	}
	aliases := make([]string, len(v.pkg.kids))
	for i, k := range v.pkg.kids {
		aliases[i] = k.alias
	}
	g.groupCycles(aliases, kidProvs, v.kids, v.kept)
	for _, name := range v.pkg.takenNames {
		d := v.pkg.taken[name]
		pr := sc[name]
		if pr != nil && pr.hoisted && pr.inRange && d.optional {
			ok, sure := peerSatisfies(g.pkgs[pr.id].version, d.rng)
			if !sure {
				g.fail("guget does not compare %s with %s's peer range %s", pr.id, v.pkg.id, d.rng)
				return
			}
			if !ok {
				pr = nil
			}
		}
		if pr == nil {
			v.ownMissing[name] = d
			continue
		}
		var pv *variant
		if pr.link != "" {
			pv = g.linkVariant(name, pr)
		} else {
			pv = g.resolveProv(pr)
		}
		if pv == nil {
			return
		}
		v.own[name] = pv
		v.ownProv[name] = pr
		v.ownOptional[name] = d.optional
		v.resolved[name] = pv
	}
	if pv, ok := v.resolved[v.pkg.name]; ok && pv.pkg.id == v.pkg.id {
		delete(v.resolved, v.pkg.name)
	}
	ts := map[string]bool{}
	for name := range v.resolved {
		ts[name] = true
	}
	for name := range v.kidsMissing {
		ts[name] = true
	}
	for name := range v.pkg.taken {
		delete(ts, name)
	}
	v.transitive = slices.Sorted(maps.Keys(ts))
	v.state = 2
}

// paths finds the dependency path of every variant in vs: its id, and
// the dependency paths of the providers of its resolved peers, sorted. A
// provider whose own path depends on the variant's, through the peers of
// the two, counts as its name and version, as pnpm breaks such a cycle.
func (g *peerPass) paths(vs []*variant) {
	// Tarjan's strongly connected components over the provider edges;
	// a component is done after every component it reaches.
	idx := map[*variant]int{}
	low := map[*variant]int{}
	on := map[*variant]bool{}
	var stack []*variant
	counter := 0
	var connect func(v *variant)
	connect = func(v *variant) {
		idx[v], low[v] = counter, counter
		counter++
		stack = append(stack, v)
		on[v] = true
		for _, name := range slices.Sorted(maps.Keys(v.resolved)) {
			if v.plain[name] {
				continue
			}
			w := v.resolved[name]
			if _, seen := idx[w]; !seen {
				connect(w)
				low[v] = min(low[v], low[w])
			} else if on[w] {
				low[v] = min(low[v], idx[w])
			}
		}
		if low[v] != idx[v] {
			return
		}
		var comp []*variant
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			on[w] = false
			comp = append(comp, w)
			if w == v {
				break
			}
		}
		in := map[*variant]bool{}
		for _, w := range comp {
			in[w] = true
		}
		for _, w := range comp {
			g.pathOf(w, in)
		}
	}
	for _, v := range vs {
		if _, seen := idx[v]; !seen {
			connect(v)
		}
	}
}

// pathOf sets v's dependency path, where cycle is the component of
// variants whose paths depend on each other with v.
func (g *peerPass) pathOf(v *variant, cycle map[*variant]bool) {
	if len(v.resolved) == 0 {
		v.depPath = v.pkg.id
		return
	}
	var ids []string
	for name, pv := range v.resolved {
		if v.plain[name] {
			ids = append(ids, pv.pkg.id)
			continue
		}
		if len(cycle) > 1 && cycle[pv] {
			g.fail("the peers of %s depend on each other", v.pkg.id)
			return
		}
		ids = append(ids, pv.depPath)
	}
	slices.Sort(ids)
	suffix := strings.Join(ids, ")(")
	if len(suffix) > 1000 {
		sum := sha256.Sum256([]byte(suffix))
		suffix = hex.EncodeToString(sum[:])[:32]
	}
	v.depPath = v.pkg.id + "(" + suffix + ")"
}

// groupCycles finds, among siblings (members, by alias), those whose peers
// form a cycle: each member names a sibling of the cycle it resolves as a
// peer by name and version. pnpm finds these cycles among the packages it
// resolves together, and writes the peers of the cycle so.
func (g *peerPass) groupCycles(aliases []string, provs []*prov, members []*variant, kept map[string]*prov) {
	at := map[string]int{}
	for i, a := range aliases {
		if kept[a] == nil {
			at[a] = i
		}
	}
	edges := make([][]int, len(aliases))
	for i, m := range members {
		for _, name := range slices.Sorted(maps.Keys(m.resolved)) {
			if j, ok := at[name]; ok {
				edges[i] = append(edges[i], j)
			}
		}
	}
	inCycle := make([]bool, len(aliases))
	idx := make([]int, len(aliases))
	low := make([]int, len(aliases))
	on := make([]bool, len(aliases))
	for i := range idx {
		idx[i] = -1
	}
	var stack []int
	counter := 0
	var connect func(i int)
	connect = func(i int) {
		idx[i], low[i] = counter, counter
		counter++
		stack = append(stack, i)
		on[i] = true
		for _, j := range edges[i] {
			if j == i {
				inCycle[i] = true
			}
			if idx[j] < 0 {
				connect(j)
				low[i] = min(low[i], low[j])
			} else if on[j] {
				low[i] = min(low[i], idx[j])
			}
		}
		if low[i] != idx[i] {
			return
		}
		var comp []int
		for {
			j := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			on[j] = false
			comp = append(comp, j)
			if j == i {
				break
			}
		}
		if len(comp) > 1 {
			for _, j := range comp {
				inCycle[j] = true
			}
		}
	}
	for i := range aliases {
		if idx[i] < 0 {
			connect(i)
		}
	}
	for i, pr := range provs {
		if inCycle[i] {
			pr.broken = true
			members[i].inCycle = true
		} else {
			members[i].outside = true
		}
	}
}

// plainPeers finds which of v's resolved peers pnpm names by name and
// version: those whose providers are broken out of a cycle of peers.
func (g *peerPass) plainPeers(v *variant) {
	v.plain = map[string]bool{}
	for i, use := range v.uses {
		plain := map[string]bool{}
		for name := range v.resolved {
			pr := v.ownProv[name]
			if pr == nil {
				pr = use[name]
			}
			if pr == nil || pr == selfProv {
				continue
			}
			if pr.self && pr.v.inCycle && pr.v.outside {
				g.fail("pnpm names the peers of %s differently in different places", v.pkg.id)
				return
			}
			if pr.broken || pr.of != nil && pr.of.broken || pr.self && pr.v.inCycle {
				plain[name] = true
			}
		}
		if i > 0 && !maps.Equal(plain, v.plain) {
			g.fail("pnpm names the peers of %s differently in different places", v.pkg.id)
			return
		}
		v.plain = plain
	}
}

// peerSatisfies is pnpm's test of a peer's provider, which takes
// prereleases into account; sure is false where guget cannot tell.
func peerSatisfies(version, rng string) (ok, sure bool) {
	if strings.Contains(version, "-") {
		return false, false
	}
	return satisfies(version, rng), true
}

// fitsAll reports whether version is in every range.
func fitsAll(version string, ranges []string) bool {
	return !slices.ContainsFunc(ranges, func(rng string) bool {
		ok, _ := peerSatisfies(version, rng)
		return !ok
	})
}

// peerProject is a project as the peer pass sees it.
type peerProject struct {
	id   string
	im   *Node            // its unpeered importer
	root map[string]*prov // what it provides to its dependencies
	deps []string         // its own dependencies' aliases, in order
	// hoisted are the missing peers pnpm installed for it: name to
	// package id, with its old dependency path.
	hoisted map[string][2]string
}

// takesRoots reports whether v, in p, takes its peer name from the workspace
// root's dependencies. v is shared with the root where all it takes is the
// same, so its own providers do not tell.
func (p *peerProject) takesRoots(v *variant, name string) bool {
	pr, own := p.root[name], v.ownProv[name]
	return p.id != "." && pr != nil && pr.fromRoot && pr.link == "" && own != nil && !own.kid && own.of == nil && pr.v == v.own[name]
}

// peerResult is what the peer pass resolved.
type peerResult struct {
	g        *peerPass
	projects []*peerProject
	// root is what the workspace root provides to the other projects.
	root map[string]*prov
	// missing are the required peers each project's tree lacks, with the
	// ranges asked for them.
	missing map[string]map[string][]string
	// missingOptional are the optional peers it lacks.
	missingOptional map[string]map[string][]string
	// below are the packages that provide a peer below each project, by
	// name: pnpm makes one the project's own where it lacks the name.
	below map[string]map[string]map[string]bool
	// beside are those of below that the package's own sibling provides.
	beside map[string]map[string]map[string]bool
	// open are the packages that take a missing optional peer in any
	// version, by name: before pnpm 11 one that names it in
	// peerDependenciesMeta alone, which the lockfile does not tell apart,
	// does not have it installed.
	open map[string]map[string]map[string]bool
}

// runPeers resolves the peers of u's importers. hoisted are the missing
// peers pnpm installed for each project, and first the pass without them;
// old, when set, is the lockfile
// read, whose dependency paths are followed alongside.
func runPeers(u *Node, hoisted map[string]map[string][2]string, first *peerResult, old *Node, in Input) (*peerResult, error) {
	major := in.Major
	g, err := newPeerPass(u)
	if err != nil {
		return nil, err
	}
	var oldSnaps map[string]*Node
	var oldImporters *Node
	if old != nil {
		oldSnaps, oldImporters = index(old.Get("snapshots")), old.Get("importers")
	}
	importers := u.Get("importers")
	res := &peerResult{g: g, missing: map[string]map[string][]string{}, missingOptional: map[string]map[string][]string{}, below: map[string]map[string]map[string]bool{}, open: map[string]map[string]map[string]bool{}, beside: map[string]map[string]map[string]bool{}}
	byID := map[string]*peerProject{}
	for i, id := range importers.KeyList() {
		p := &peerProject{id: id, im: importers.Vals[i], root: map[string]*prov{}, hoisted: hoisted[id]}
		res.projects = append(res.projects, p)
		byID[id] = p
	}
	build := func(p *peerProject) error {
		for name, h := range p.hoisted {
			if g.pkgs[h[0]] == nil {
				return unsupported("the lockfile has no snapshot %s", h[0])
			}
			p.root[name] = &prov{id: h[0], hoisted: true, in: p.root, old: h[1],
				inRange: major >= 11 && len(first.missing[p.id][name]) == 0}
		}
		for _, sec := range sections {
			m := p.im.Get(sec)
			for j, alias := range m.KeyList() {
				ref := m.Vals[j].Str("version")
				pr := &prov{in: p.root}
				if strings.HasPrefix(ref, "link:") {
					pr.link = ref
					pr.target = path.Clean(path.Join(p.id, strings.TrimPrefix(ref, "link:")))
				} else {
					pr.id = refDepPath(ref, alias)
					if name, _, _ := splitDepPath(pr.id); name != alias {
						return unsupported("%s's dependency %s is an alias", projectLabel(p.id), alias)
					}
					if g.pkgs[pr.id] == nil {
						return unsupported("the lockfile has no snapshot %s", pr.id)
					}
					if oldImporters != nil {
						if e := oldImporters.Get(p.id).Path(sec, alias); e != nil {
							pr.old = refDepPath(e.Str("version"), alias)
						}
					}
				}
				p.root[alias] = pr
				p.deps = append(p.deps, alias)
			}
		}
		return nil
	}
	root := byID["."]
	if root != nil {
		if err := build(root); err != nil {
			return nil, err
		}
		res.root = root.root
	}
	for _, p := range res.projects {
		if p == root {
			continue
		}
		if root != nil && len(res.projects) > 1 {
			// pnpm resolves peers from the workspace root's dependencies
			// too (resolve-peers-from-workspace-root).
			for name, pr := range root.root {
				if pr.link != "" {
					p.root[name] = &prov{link: pr.link, target: pr.target, rootLink: true, in: p.root}
					continue
				}
				// It installs one for the project, which takes its own peers
				// from the project.
				own := *pr
				own.in, own.fromRoot, own.v = p.root, true, nil
				p.root[name] = &own
			}
		}
		if err := build(p); err != nil {
			return nil, err
		}
	}
	for _, p := range res.projects {
		for _, alias := range p.deps {
			pr := p.root[alias]
			if pr.link != "" {
				continue
			}
			g.resolve(g.resolveProv(pr), oldSnaps)
		}
		var own, installed siblings
		for _, alias := range p.deps {
			if pr := p.root[alias]; pr.link == "" {
				own.add(alias, pr)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(p.hoisted)) {
			g.resolve(g.resolveProv(p.root[name]), oldSnaps)
			installed.add(name, p.root[name])
		}
		for more := true; more && g.err == nil; {
			more = false
			for _, name := range slices.Sorted(maps.Keys(p.root)) {
				if pr := p.root[name]; pr.fromRoot && pr.v != nil && !slices.Contains(installed.aliases, name) {
					g.resolve(pr.v, oldSnaps)
					installed.add(name, pr)
					more = true
				}
			}
		}
		if g.err != nil {
			return nil, g.err
		}
		if in.since(11, "11.11.0") || major == 12 {
			// pnpm resolves those it installs after the project's own.
			g.groupCycles(own.aliases, own.provs, own.members, nil)
			g.groupCycles(installed.aliases, installed.provs, installed.members, nil)
			own.join(installed)
			own = own.unbroken()
		} else {
			own.join(installed)
		}
		g.groupCycles(own.aliases, own.provs, own.members, nil)
		if g.err != nil {
			return nil, g.err
		}
		res.missing[p.id] = map[string][]string{}
		res.missingOptional[p.id] = map[string][]string{}
		res.below[p.id], res.open[p.id], res.beside[p.id] = map[string]map[string]bool{}, map[string]map[string]bool{}, map[string]map[string]bool{}
		note := func(in map[string]map[string]bool, name, id string) {
			if in[name] == nil {
				in[name] = map[string]bool{}
			}
			in[name][id] = true
		}
		for _, v := range res.reachable(p) {
			for _, k := range v.kids {
				for name, pr := range k.ownProv {
					sibling := slices.ContainsFunc(v.kids, func(o *variant) bool { return o.pkg.id == pr.id })
					if (pr.kid || pr.of != nil) && sibling && (major >= 11 || k.pkg.taken[name].rng != "*") {
						note(res.beside[p.id], name, pr.id)
					}
				}
			}
			for name, pr := range v.ownProv {
				if pr.kid || pr.of != nil {
					note(res.below[p.id], name, pr.id)
				}
			}
			for name, d := range v.ownMissing {
				if d.optional {
					if d.rng == "*" && major < 11 {
						note(res.open[p.id], name, v.pkg.id)
					}
					res.missingOptional[p.id][name] = append(res.missingOptional[p.id][name], d.rng)
				} else {
					res.missing[p.id][name] = append(res.missing[p.id][name], d.rng)
				}
			}
		}
	}
	return res, nil
}

// siblings are packages pnpm resolves the peers of together.
type siblings struct {
	aliases []string
	provs   []*prov
	members []*variant
}

func (s *siblings) add(alias string, pr *prov) {
	s.aliases, s.provs, s.members = append(s.aliases, alias), append(s.provs, pr), append(s.members, pr.v)
}

func (s *siblings) join(o siblings) {
	for i, alias := range o.aliases {
		s.add(alias, o.provs[i])
	}
}

// unbroken are those in no cycle found yet.
func (s siblings) unbroken() siblings {
	var out siblings
	for i, alias := range s.aliases {
		if !s.provs[i].broken {
			out.add(alias, s.provs[i])
		}
	}
	return out
}

// reachable are the variants project p reaches, in a fixed order.
func (r *peerResult) reachable(p *peerProject) []*variant {
	var out []*variant
	seen := map[*variant]bool{}
	var walk func(v *variant)
	walk = func(v *variant) {
		if v == nil || seen[v] || v.link != "" {
			return
		}
		seen[v] = true
		out = append(out, v)
		for _, k := range v.kids {
			walk(k)
		}
		for _, name := range slices.Sorted(maps.Keys(v.own)) {
			walk(v.own[name])
		}
	}
	for _, alias := range p.deps {
		if pr := p.root[alias]; pr.link == "" {
			walk(pr.v)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.hoisted)) {
		walk(p.root[name].v)
	}
	return out
}

// lockfile writes u again with the peers resolved: importers refer to
// dependency paths, and every variant reached has a snapshot.
func (r *peerResult) lockfile(u *Node, in Input) (*Node, error) {
	g := r.g
	out := u.Clone()
	newSnaps := NewMap()
	newIndex := map[string]*Node{}
	byID := map[string][]string{}
	var all []*variant
	for _, p := range r.projects {
		all = append(all, r.reachable(p)...)
	}
	if in.namesCyclesLast() {
		seen := map[*variant]bool{}
		all = slices.DeleteFunc(all, func(v *variant) bool { was := seen[v]; seen[v] = true; return was })
		g.nameCycles(all)
	} else {
		for _, v := range all {
			g.plainPeers(v)
		}
	}
	if g.err != nil {
		return nil, g.err
	}
	g.paths(all)
	if g.err != nil {
		return nil, g.err
	}
	for _, p := range r.projects {
		for _, v := range r.reachable(p) {
			dp := v.depPath
			s := NewMap()
			deps, opt := NewMap(), NewMap()
			for i, k := range v.pkg.kids {
				ref := NewStr(depPathRef(v.kids[i].depPath, k.alias))
				if k.optional {
					opt.Set(k.alias, ref)
				} else {
					deps.Set(k.alias, ref)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(v.own)) {
				ref := NewStr(depPathRef(v.own[name].depPath, name))
				if v.own[name].link != "" {
					ref = NewStr(v.own[name].link)
				}
				if v.ownOptional[name] {
					opt.Set(name, ref)
				} else {
					deps.Set(name, ref)
				}
			}
			if g.err != nil {
				return nil, g.err
			}
			if deps.Len() > 0 {
				s.Set("dependencies", deps)
			}
			if opt.Len() > 0 {
				s.Set("optionalDependencies", opt)
			}
			if len(v.transitive) > 0 {
				seq := &Node{Kind: Seq}
				for _, name := range v.transitive {
					seq.Items = append(seq.Items, NewStr(name))
				}
				s.Set("transitivePeerDependencies", seq)
			}
			if prev := newIndex[dp]; prev != nil {
				if !Equal(sorted(prev), sorted(s)) {
					return nil, unsupported("%s resolves its peers in two ways that pnpm writes as one", dp)
				}
				continue
			}
			newIndex[dp] = s
			newSnaps.Keys = append(newSnaps.Keys, dp)
			newSnaps.Vals = append(newSnaps.Vals, s)
			byID[v.pkg.id] = append(byID[v.pkg.id], dp)
		}
	}
	for id, dps := range byID {
		if len(dps) > 1 && dedupable(newIndex, dps) {
			return nil, unsupported("pnpm may merge the snapshots of %s (dedupe-peer-dependents)", id)
		}
	}
	importers := out.Get("importers")
	for _, p := range r.projects {
		im := importers.Get(p.id)
		for _, sec := range sections {
			m := im.Get(sec)
			for j, alias := range m.KeyList() {
				pr := p.root[alias]
				if pr.link != "" {
					continue
				}
				m.Vals[j].Get("version").S = depPathRef(pr.v.depPath, alias)
			}
		}
	}
	markOptional(importers, newIndex)
	if newSnaps.Len() > 0 {
		out.Set("snapshots", newSnaps)
	} else {
		out.Delete("snapshots")
	}
	// Packages no snapshot is left for.
	if pkgs := out.Get("packages"); pkgs != nil {
		keep := NewMap()
		for i, id := range pkgs.KeyList() {
			if len(byID[id]) > 0 {
				keep.Set(id, pkgs.Vals[i])
			}
		}
		if keep.Len() > 0 {
			out.Set("packages", keep)
		} else {
			out.Delete("packages")
		}
	}
	Sort(out)
	return out, g.err
}

// dedupable reports whether pnpm's dedupe-peer-dependents could merge one
// of the snapshots dps of one package into another: one has every
// dependency and every peer of the other, each dependency the same
// snapshot or one that could take the other's place itself.
func dedupable(snaps map[string]*Node, dps []string) bool {
	children := func(dp string) map[string]string {
		out := map[string]string{}
		s := snaps[dp]
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			m := s.Get(sec)
			for i, alias := range m.KeyList() {
				out[alias] = refDepPath(m.Vals[i].S, alias)
			}
		}
		return out
	}
	peerNames := func(dp string) map[string]bool {
		_, _, suffix := splitDepPath(dp)
		out := map[string]bool{}
		entries, _ := splitPeers(suffix)
		for _, e := range entries {
			name, _, _ := splitDepPath(e)
			out[name] = true
		}
		return out
	}
	covers := func(a, b string) bool {
		pairs := [][2]string{{a, b}}
		for i := 0; i < len(pairs); i++ {
			a, b := pairs[i][0], pairs[i][1]
			ka, kb := children(a), children(b)
			pa, pb := peerNames(a), peerNames(b)
			if len(ka)+len(pa) < len(kb)+len(pb) {
				return false
			}
			for name := range pb {
				if !pa[name] {
					return false
				}
			}
			for alias, dp := range kb {
				other, has := ka[alias]
				if !has || pkgID(other) != pkgID(dp) {
					return false
				}
				if pair := [2]string{other, dp}; other != dp && !slices.Contains(pairs, pair) {
					pairs = append(pairs, pair)
				}
			}
		}
		return true
	}
	for _, a := range dps {
		for _, b := range dps {
			if a != b && covers(a, b) {
				return true
			}
		}
	}
	return false
}

// hoistedPeers finds the missing peers pnpm installed for each project of
// the lockfile read: where a package's required peer has no provider in
// its tree, the snapshot names the package pnpm installed for it. It also
// returns the pass that found them, run without any.
func hoistedPeers(old, u *Node, in Input) (map[string]map[string][2]string, *peerResult, error) {
	res, err := runPeers(u, nil, nil, old, in)
	if err != nil {
		return nil, nil, err
	}
	oldSnaps := index(old.Get("snapshots"))
	out := map[string]map[string][2]string{}
	for _, p := range res.projects {
		found := map[string]map[string]bool{}
		for _, v := range res.reachable(p) {
			for name, d := range v.ownMissing {
				if v.old == "" || oldSnaps[v.old] == nil {
					if d.optional {
						continue
					}
					return nil, nil, unsupported("guget does not find which %s pnpm installed for %s's missing peer", name, projectLabel(p.id))
				}
				s := oldSnaps[v.old]
				ref := s.Get("dependencies").Get(name)
				if ref == nil {
					ref = s.Get("optionalDependencies").Get(name)
				}
				if ref == nil {
					if d.optional {
						continue
					}
					return nil, nil, unsupported("pnpm left %s's peer %s missing", v.pkg.id, name)
				}
				if found[name] == nil {
					found[name] = map[string]bool{}
				}
				found[name][refDepPath(ref.S, name)] = true
			}
		}
		for name, dps := range found {
			if len(dps) != 1 {
				return nil, nil, unsupported("pnpm installed more than one %s for %s's missing peers", name, projectLabel(p.id))
			}
			dp := slices.Collect(maps.Keys(dps))[0]
			if out[p.id] == nil {
				out[p.id] = map[string][2]string{}
			}
			out[p.id][name] = [2]string{pkgID(dp), dp}
		}
	}
	return out, res, nil
}

// oldPeers is what the lockfile read says of peers.
type oldPeers struct {
	lf, unpeered *Node // the lockfile read, with its peers and without
	// hoisted are the missing peers pnpm installed for each project.
	hoisted map[string]map[string][2]string
	// first is the peer pass on it without those, full with them.
	first, full *peerResult
	boundTo     map[string][]string // bound
}

// selfCheckPeers runs the peer pass on the lockfile read and reports why
// the writer leaves it to pnpm when the pass does not give it back as it
// is. It returns the lockfile without its peers, which the builder works
// on, and what it read of them.
func selfCheckPeers(lf *Node, in Input) (*Node, *oldPeers, error) {
	snaps := lf.Get("snapshots")
	for i, id := range snaps.KeyList() {
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			deps := snaps.Vals[i].Get(sec)
			for j, alias := range deps.KeyList() {
				if deps.Vals[j].S == "link:." {
					// pnpm 12 writes a link to the workspace root so.
					return nil, nil, unsupported("%s links %s to the workspace root", id, alias)
				}
			}
		}
	}
	u, err := unpeer(lf)
	if err != nil {
		return nil, nil, err
	}
	hoisted, first, err := hoistedPeers(lf, u, in)
	if err != nil {
		return nil, nil, err
	}
	res, err := runPeers(u, hoisted, first, nil, in)
	if err != nil {
		return nil, nil, err
	}
	again, err := res.lockfile(u, in)
	if err != nil {
		return nil, nil, err
	}
	for _, key := range []string{"importers", "snapshots", "packages"} {
		if !Equal(again.Get(key), lf.Get(key)) {
			if debugPeers != nil {
				debugPeers(key, lf.Get(key), again.Get(key))
			}
			return nil, nil, unsupported("guget does not resolve its peer dependencies as pnpm did (%s)", firstDifference(key, lf.Get(key), again.Get(key)))
		}
	}
	return u, &oldPeers{lf: lf, unpeered: u, hoisted: hoisted, first: first, full: res}, nil
}

// errHoists asks for another build with the missing peers in b.hoists.
var errHoists = unsupported("pnpm installs other missing peers")

// peerLockfile resolves the peers of out, the builder's lockfile without
// peers, as pnpm does once it has resolved every package.
func (b *builder) peerLockfile(out *Node) (*Node, error) {
	first, err := runPeers(out, nil, nil, b.peers.lf, b.in)
	if err != nil {
		return nil, err
	}
	hoisted, open, err := b.carryHoists(out, first)
	if err != nil {
		return nil, err
	}
	snaps := index(out.Get("snapshots"))
	absent := func() bool {
		for _, m := range hoisted {
			for _, h := range m {
				if snaps[h[0]] == nil {
					return true
				}
			}
		}
		return false
	}
	if len(open) > 0 && !absent() {
		// pnpm picks optional peers once it has resolved the required ones.
		if err := b.hoistOptional(out, first, hoisted, open); err != nil {
			return nil, err
		}
	}
	visit, again := map[string]map[string][2]string{}, absent()
	for id, m := range hoisted {
		visit[id] = map[string][2]string{}
		for name, h := range m {
			if _, visited := b.hoists[id][name]; visited || h[1] != "" || snaps[h[0]] == nil {
				visit[id][name] = h
			}
		}
		for _, name := range open[id] {
			// Not picked yet where a required one is absent.
			if h, visited := b.hoists[id][name]; visited && hoisted[id][name][0] == "" && absent() {
				visit[id][name] = h
			}
		}
	}
	for id, m := range b.hoists {
		for name, h := range m {
			again = again || hoisted[id][name][0] != h[0]
		}
	}
	if again {
		// The walk has yet to resolve what these depend on, or resolved
		// what pnpm no longer installs.
		b.hoists = visit
		return nil, errHoists
	}
	res, err := runPeers(out, hoisted, first, b.peers.lf, b.in)
	if err != nil {
		return nil, err
	}
	for _, p := range res.projects {
		for _, name := range slices.Sorted(maps.Keys(res.missing[p.id])) {
			// pnpm hoists again for what the installed peers lack.
			return nil, unsupported("pnpm installs %s for %s's missing peer", name, projectLabel(p.id))
		}
	}
	if err := b.checkOptional(out, first, res); err != nil {
		return nil, err
	}
	if err := b.checkWithheld(res); err != nil {
		return nil, err
	}
	if err := b.checkRaised(res); err != nil {
		return nil, err
	}
	if err := b.checkStrict(res); err != nil {
		return nil, err
	}
	final, err := res.lockfile(out, b.in)
	if err != nil {
		return nil, err
	}
	if err := b.checkPinned(res); err != nil {
		return nil, err
	}
	b.peerEdges(res, final)
	for id, m := range hoisted {
		for name, h := range m {
			if b.peers.hoisted[id][name][1] != "" && h[1] == "" && !slices.Contains(b.rebuilt, name) {
				b.rebuilt = append(b.rebuilt, name)
			}
		}
	}
	slices.Sort(b.rebuilt)
	return final, nil
}

// carryHoists are the missing peers pnpm installs for each project of out.
// pnpm picks them from the versions the whole graph holds, the ranges asked
// for and the projects' specs; guget keeps the lockfile's picks where none
// of those changed, and picks a required one again where they did
// (pickHoist). open are the optional ones that changed (hoistOptional).
func (b *builder) carryHoists(out *Node, first *peerResult) (hoisted map[string]map[string][2]string, open map[string][]string, err error) {
	oldFirst := b.peers.first
	oldV, newV := oldFirst.versions(), first.versions()
	oldSpecs, newSpecs := specsByName(b.peers.lf.Get("importers")), specsByName(out.Get("importers"))
	unchanged := func(name string) bool {
		pinned := b.in.pinFor("", name, true) != ""
		return !pinned && slices.Equal(oldV[name], newV[name]) && slices.Equal(oldSpecs[name], newSpecs[name])
	}
	known := func(name string) bool {
		if len(newV[name]) > 0 {
			return true
		}
		for _, dp := range b.snap.Keys {
			if n, _, _ := splitDepPath(dp); n == name {
				return true
			}
		}
		return false
	}
	idle := true
	for _, k := range []string{"importers", "catalogs", "overrides"} {
		idle = idle && equalNodes(out.Get(k), b.peers.unpeered.Get(k))
	}
	// Where pnpm does not look in the lockfile, an optional peer goes once
	// nothing else brings it.
	tiers, picks := b.in.optionalTiers()
	stays := idle || !picks || tiers.locked
	hoisted, open = map[string]map[string][2]string{}, map[string][]string{}
	for _, p := range first.projects {
		was := b.peers.hoisted[p.id]
		keep := func(name string) {
			if hoisted[p.id] == nil {
				hoisted[p.id] = map[string][2]string{}
			}
			hoisted[p.id][name] = was[name]
		}
		for _, name := range slices.Sorted(maps.Keys(first.missing[p.id])) {
			ranges := first.missing[p.id][name]
			same := sameRanges(ranges, oldFirst.missing[p.id][name])
			if b.in.Major < 12 {
				// It asks for what the optional peers of the name allow too.
				same = same && sameRanges(first.missingOptional[p.id][name], oldFirst.missingOptional[p.id][name])
				ranges = slices.Concat(ranges, first.missingOptional[p.id][name])
			}
			_, old, _ := splitDepPath(was[name][0])
			if _, ok := was[name]; ok && unchanged(name) && same {
				// Without a lockfile pnpm may have picked it before it had
				// resolved the version it prefers now, and picks it again
				// once anything changes.
				if idle {
					keep(name)
					continue
				}
				if id, err := b.pickHoist(name, projectLabel(p.id), ranges, newV[name], old, newSpecs[name]); err != nil || id == was[name][0] {
					keep(name)
					continue
				}
			}
			id, err := b.pickHoist(name, projectLabel(p.id), ranges, newV[name], old, newSpecs[name])
			if err != nil {
				return nil, nil, err
			}
			if optional := first.missingOptional[p.id][name]; len(optional) > 0 && b.in.Major == 11 && !b.in.since(11, "11.28.12") {
				// Before, pnpm counts the optional ones only where it finds
				// them along with a required one.
				alone, err := b.pickHoist(name, projectLabel(p.id), first.missing[p.id][name], newV[name], old, newSpecs[name])
				if err != nil {
					return nil, nil, err
				}
				if alone != id {
					return nil, nil, unsupported("pnpm picks %s again for %s's optional peer", name, projectLabel(p.id))
				}
			}
			if id == was[name][0] {
				keep(name)
				continue
			}
			if hoisted[p.id] == nil {
				hoisted[p.id] = map[string][2]string{}
			}
			hoisted[p.id][name] = [2]string{id, ""}
		}
		// fromRoot reports whether the project took name from what pnpm
		// installed for the workspace root. Before pnpm 11 a package that
		// gives no range for name loses it with the root's.
		fromRoot := func(name string) bool {
			return b.in.Major < 11 && p.id != "." && was[name][0] != "" && was[name][0] == b.peers.hoisted["."][name][0]
		}
		// shared reports whether the project cannot have installed name itself.
		// pnpm gives its packages the peers of an equal one elsewhere that has
		// more of them, for as long as that one is there.
		shared := func(name string) bool {
			_, old, _ := splitDepPath(was[name][0])
			return len(first.below[p.id][name]) == 0 && !fitsAll(old, first.missingOptional[p.id][name])
		}
		for _, name := range slices.Sorted(maps.Keys(first.missingOptional[p.id])) {
			_, required := first.missing[p.id][name]
			_, had := was[name]
			_, wasMissing := oldFirst.missingOptional[p.id][name]
			_, wasRequired := oldFirst.missing[p.id][name]
			same := wasMissing && wasRequired == required && unchanged(name) && maps.Equal(first.below[p.id][name], oldFirst.below[p.id][name]) &&
				maps.Equal(first.open[p.id][name], oldFirst.open[p.id][name]) &&
				sameRanges(first.missingOptional[p.id][name], oldFirst.missingOptional[p.id][name])
			switch {
			case required && (same || b.picksOptional()):
				// It takes the required one.
			case had && same && stays && !(fromRoot(name) && hoisted["."][name][0] != was[name][0]) && !shared(name):
				keep(name)
			case !required && b.picksOptional():
				open[p.id] = append(open[p.id], name)
			case had:
				return nil, nil, unsupported("pnpm picks %s again for %s's optional peer", name, projectLabel(p.id))
			case same || !known(name):
				// pnpm leaves it missing, as it did.
			default:
				return nil, nil, unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(p.id))
			}
		}
	}
	if b.in.Major < 11 && !b.in.since(10, "10.20.0") {
		// Before, pnpm may install one a package below provides, too.
		for _, p := range first.projects {
			for _, name := range slices.Sorted(maps.Keys(first.missing[p.id])) {
				for _, id := range slices.Sorted(maps.Keys(first.below[p.id][name])) {
					if id != hoisted[p.id][name][0] {
						return nil, nil, unsupported("pnpm may install %s for %s's missing peer", id, projectLabel(p.id))
					}
				}
			}
		}
	}
	return hoisted, open, onePerName(hoisted)
}

// onePerName refuses where projects take different packages for a missing
// peer: pnpm picks for each project in turn, and a pick for one is a version
// the next may prefer.
func onePerName(hoisted map[string]map[string][2]string) error {
	ids := map[string]string{}
	for _, m := range hoisted {
		for name, h := range m {
			if id, ok := ids[name]; ok && id != h[0] {
				return unsupported("pnpm installs %s for more than one project's missing peers", name)
			}
			ids[name] = h[0]
		}
	}
	return nil
}

// peerTiers is how a release picks the version of a missing peer that
// several versions fit.
type peerTiers struct {
	resolved bool      // one resolved for other packages goes before the lockfile's
	locked   bool      // the lockfile's count at all
	bound    boundTier // the ones the project's packages had for it go first
}

// boundTier is which of a project's dependencies in the lockfile count for
// the versions its packages had for a peer.
type boundTier int

const (
	boundNone      boundTier = iota
	boundAll                 // every one, removed ones too
	boundSame                // not one whose range changed
	boundUntouched           // nor one that is removed
)

// optionalTiers is how the pnpm that writes the lockfile picks optional
// peers, false when guget does not know.
func (in Input) optionalTiers() (peerTiers, bool) {
	switch {
	case in.Major < 11, in.since(11, "11.7.0") && !in.since(11, "11.28.6"):
		return peerTiers{locked: true}, true
	case in.since(11, "11.28.7"):
		return peerTiers{resolved: true, locked: true, bound: boundSame}, true
	case in.since(12, "12.25.0"):
		return peerTiers{resolved: true, bound: boundUntouched}, true
	case in.since(12, "12.21.0") && !in.since(12, "12.23.1"):
		return peerTiers{resolved: true, locked: true, bound: boundUntouched}, true
	case in.Major == 12 && !in.since(12, "12.20.1"):
		return peerTiers{resolved: true, locked: true, bound: boundAll}, true
	}
	return peerTiers{}, false
}

// picksOptional reports whether the writer knows how the pnpm that writes
// the lockfile picks optional peers.
func (b *builder) picksOptional() bool {
	_, known := b.in.optionalTiers()
	return known
}

// hoistOptional adds to hoisted what pnpm installs for the optional peers
// open: a version it has already for another package, or none.
func (b *builder) hoistOptional(out *Node, first *peerResult, hoisted map[string]map[string][2]string, open map[string][]string) error {
	res, err := runPeers(out, hoisted, first, b.peers.lf, b.in)
	if err != nil {
		return err
	}
	picks := map[string]map[string][2]string{}
	for _, p := range res.projects {
		picks[p.id] = maps.Clone(hoisted[p.id])
		for _, name := range open[p.id] {
			v, err := b.pickOptional(out, first, res, p, name)
			if err != nil {
				return err
			}
			if v == "" {
				continue
			}
			if picks[p.id] == nil {
				picks[p.id] = map[string][2]string{}
			}
			picks[p.id][name] = [2]string{name + "@" + v, ""}
			if was := b.peers.hoisted[p.id][name]; was[0] == name+"@"+v {
				picks[p.id][name] = was
			}
		}
	}
	maps.Copy(hoisted, picks)
	return onePerName(hoisted)
}

// pickOptional is the version pnpm takes for project at's missing optional
// peer name, or "".
func (b *builder) pickOptional(out *Node, first, res *peerResult, at *peerProject, name string) (string, error) {
	below := res.below[at.id][name]
	if at.id != "." && len(res.below["."][name]) > 0 {
		// The root has one from below then, and so does the project.
		return "", unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(at.id))
	}
	if len(below) == 0 {
		return b.pickFitting(out, first, res, at, name)
	}
	// A package below has it for another one there, and the project's get
	// that one, in range or not. pnpm does not see it for a package it
	// reaches again through others.
	id := slices.Collect(maps.Keys(below))[0]
	sure := len(below) == 1 && res.beside[at.id][name][id]
	if sure && b.in.Major >= 11 {
		// Later ones may prefer another version that fits.
		v, err := b.pickFitting(out, first, res, at, name)
		sure = err == nil && v == res.g.pkgs[id].version
	}
	if !sure {
		return "", unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(at.id))
	}
	return res.g.pkgs[id].version, nil
}

// pickFitting is the version pnpm picks for it by range, or "": the highest
// that every package without it allows, of those it resolved for other
// packages and those the lockfile has. A peer that only
// peerDependenciesMeta names gets none up to pnpm 10. pnpm 11 looks in the
// lockfile only where it resolved none (peerTiers), and pnpm 12 does not.
func (b *builder) pickFitting(out *Node, first, res *peerResult, at *peerProject, name string) (string, error) {
	ranges := res.missingOptional[at.id][name]
	if b.in.Major < 11 && slices.Contains(ranges, "*") {
		// The lockfile has "*" for a peer without a range too.
		ranges = nil
		for _, v := range res.reachable(at) {
			d, ok := v.ownMissing[name]
			if !ok {
				continue
			}
			if d.rng == "*" {
				m, err := b.manifest(v.pkg.name, v.pkg.version)
				if err != nil {
					return "", fetchError(v.pkg.name, err)
				}
				if !has(m.PeerDependencies, name) {
					continue
				}
			}
			ranges = append(ranges, d.rng)
		}
	}
	if len(ranges) == 0 {
		return "", nil
	}
	fitting := func(versions []string) []string {
		var fits []string
		for _, v := range versions {
			if !slices.Contains(fits, v) && fitsAll(v, ranges) {
				fits = append(fits, v)
			}
		}
		return fits
	}
	tiers, _ := b.in.optionalTiers()
	resolved, locked := fitting(res.versions()[name]), fitting(b.locked(name))
	fits := resolved
	if tiers.locked && (!tiers.resolved || len(resolved) == 0) {
		fits = fitting(slices.Concat(resolved, locked))
	}
	if tiers.bound != boundNone {
		had := b.boundPeers(out, at.id, name, tiers.bound)
		if kept := slices.DeleteFunc(slices.Clone(fits), func(v string) bool { return !slices.Contains(had, v) }); len(kept) > 0 {
			fits = kept
		}
	}
	best := maxSatisfying(fits, "*")
	if best == "" && b.in.Major < 11 && slices.ContainsFunc(slices.Concat(res.versions()[name], b.locked(name)), func(v string) bool {
		return slices.ContainsFunc(ranges, func(rng string) bool { ok, _ := peerSatisfies(v, rng); return ok })
	}) {
		// pnpm does not count some takers, and one may fit the others.
		return "", unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(at.id))
	}
	if best == "" {
		return "", nil
	}
	// pnpm 11 and 12 weigh several by more than the version. They do not
	// see one yet that is there as another missing peer alone.
	several := b.in.Major >= 11 && !slices.Contains(first.versions()[name], best) && len(fitting(slices.Concat(resolved, locked))) > 1
	specs := specsByName(out.Get("importers"))[name]
	rooted := slices.ContainsFunc(specs, func(s string) bool { return strings.HasPrefix(s, ".\x00") })
	if several || rooted || !peersInRange(out.Get("packages").Get(name+"@"+best), at) {
		// pnpm weighs the root's spec and what the version asks for.
		return "", unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(at.id))
	}
	return best, nil
}

// boundPeers are the versions of name that the lockfile's project id has for
// the peers of the packages under its dependencies that tier counts, from
// their suffixes, given out's ranges; those of every package for a project
// the lockfile does not list.
func (b *builder) boundPeers(out *Node, id, name string, tier boundTier) []string {
	specs := map[string]string{}
	for _, sec := range sections {
		m := out.Path("importers", id, sec)
		for i, alias := range m.KeyList() {
			specs[alias] = m.Vals[i].Str("specifier")
		}
	}
	var refs []string
	if im := b.peers.lf.Path("importers", id); im != nil {
		for _, sec := range sections {
			m := im.Get(sec)
			for i, alias := range m.KeyList() {
				spec, stays := specs[alias]
				changed := stays && (spec != m.Vals[i].Str("specifier") || b.entryChanged(alias, spec))
				if changed && tier != boundAll || !stays && tier == boundUntouched {
					continue
				}
				refs = append(refs, m.Vals[i].Str("version"))
			}
		}
	} else {
		refs = b.peers.lf.Get("snapshots").KeyList()
	}
	var versions []string
	for _, ref := range refs {
		for {
			_, rest, ok := strings.Cut(ref, "("+name+"@")
			if !ok {
				break
			}
			end := strings.IndexAny(rest, "()")
			if end < 0 {
				break
			}
			if v := rest[:end]; !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
			ref = rest[end:]
		}
	}
	return versions
}

// peersInRange reports whether project p has every peer package pkg takes,
// in range.
func peersInRange(pkg *Node, p *peerProject) bool {
	for name, d := range declaredPeers(pkg) {
		pr := p.root[name]
		if pr == nil || pr.link != "" {
			return false
		}
		_, version, _ := splitDepPath(pr.id)
		if ok, _ := peerSatisfies(version, d.rng); !ok {
			return false
		}
	}
	return true
}

// pickHoist is the package pnpm installs for project's missing peer name,
// which ranges ask for: the highest version the graph resolved to that
// every range allows, else the one the lockfile had for it (old), else the
// highest of the lockfile's that fits, else the registry's. Before pnpm 11.12
// it is the highest of the graph's and the lockfile's, in the range or not,
// unless a range is an exact version, since 10.30.2.
// guget refuses where pnpm would weigh a project's spec of name too.
func (b *builder) pickHoist(name, project string, ranges, resolved []string, old string, specs []string) (string, error) {
	if len(specs) > 0 {
		return "", unsupported("pnpm installs %s for %s's missing peer", name, project)
	}
	ranges = slices.Compact(slices.Sorted(slices.Values(ranges)))
	locked := b.locked(name)
	fits := func(v string) bool {
		return !slices.ContainsFunc(ranges, func(rng string) bool { ok, _ := peerSatisfies(v, rng); return !ok })
	}
	for _, v := range slices.Concat(resolved, locked) {
		if _, sure := peerSatisfies(v, ranges[0]); !sure {
			return "", unsupported("pnpm installs %s for %s's missing peer", name, project)
		}
	}
	tiers := [][]string{resolved, {old}, locked}
	if !b.in.since(11, "11.28.2") && b.in.since(11, "11.12.0") {
		tiers = [][]string{slices.Concat(resolved, locked)}
	}
	if b.in.Major < 11 || b.in.Major == 11 && !b.in.since(11, "11.12.0") {
		tiers = nil
		exact := slices.ContainsFunc(ranges, func(rng string) bool { kind, _ := selectorKind(rng); return kind == kindVersion }) && (b.in.Major == 11 || b.in.since(10, "10.30.2"))
		if best := maxSatisfying(slices.Concat(resolved, locked), "*"); best != "" && (!exact || fits(best)) {
			if !fits(best) && len(ranges) > 1 {
				return "", unsupported("pnpm installs %s for %s's missing peer", name, project)
			}
			return name + "@" + best, nil
		}
	}
	for _, tier := range tiers {
		if best := maxSatisfying(slices.DeleteFunc(slices.Clone(tier), func(v string) bool { return v == "" || !fits(v) }), "*"); best != "" {
			return name + "@" + best, nil
		}
	}
	// pnpm asks for what all ranges allow: the pick for one of them that
	// fits the others too.
	for _, rng := range ranges {
		v, err := b.pick(name, peerVersionRange(rng), b.static[name])
		if err != nil {
			return "", err
		}
		if fits(v) {
			return name + "@" + v, nil
		}
	}
	return "", unsupported("pnpm installs %s from the registry for %s's missing peer", name, project)
}

// versions are the versions of each name the pass reaches, sorted.
func (r *peerResult) versions() map[string][]string {
	out := map[string][]string{}
	for _, p := range r.projects {
		for _, v := range r.reachable(p) {
			if !slices.Contains(out[v.pkg.name], v.pkg.version) {
				out[v.pkg.name] = append(out[v.pkg.name], v.pkg.version)
			}
		}
	}
	for _, vs := range out {
		slices.Sort(vs)
	}
	return out
}

// specsByName are the specifiers the projects give each name, sorted.
func specsByName(importers *Node) map[string][]string {
	out := map[string][]string{}
	for i, id := range importers.KeyList() {
		for _, sec := range sections {
			m := importers.Vals[i].Get(sec)
			for j, alias := range m.KeyList() {
				out[alias] = append(out[alias], id+"\x00"+sec+"\x00"+m.Vals[j].Str("specifier"))
			}
		}
	}
	for _, s := range out {
		slices.Sort(s)
	}
	return out
}

func sameRanges(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// checkOptional refuses where pnpm may install another optional peer after
// the missing peers it installed: for what those packages ask, from the
// versions they brought, or for a project whose peer guget takes from the
// workspace root.
func (b *builder) checkOptional(out *Node, first, res *peerResult) error {
	old, now, g := b.peers.full.versions(), res.versions(), res.g
	for _, p := range res.projects {
		for _, name := range slices.Sorted(maps.Keys(res.missingOptional[p.id])) {
			was, had := b.peers.full.missingOptional[p.id][name]
			if had && slices.Equal(old[name], now[name]) && sameRanges(was, res.missingOptional[p.id][name]) || len(b.locked(name)) == 0 && len(now[name]) == 0 {
				continue
			}
			if b.hoistable(name, res.missingOptional[p.id][name], now[name]) != nil {
				if b.picksOptional() {
					if v, err := b.pickOptional(out, first, res, p, name); err == nil && v == "" {
						continue
					}
				}
				return unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(p.id))
			}
		}
		fromRoot := map[string][]string{}
		for _, v := range res.reachable(p) {
			for name := range v.ownProv {
				if !p.takesRoots(v, name) {
					continue
				}
				if v.ownOptional[name] {
					fromRoot[name] = append(fromRoot[name], v.pkg.taken[name].rng)
				}
				if b.in.Major < 11 && !b.in.since(10, "10.20.0") {
					// Before, pnpm installs the highest version it knows, and
					// not the root's.
					if best := maxSatisfying(slices.Concat(now[name], b.locked(name)), "*"); best != g.pkgs[p.root[name].id].version {
						return unsupported("pnpm may install %s@%s for %s's missing peer", name, best, projectLabel(p.id))
					}
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(fromRoot)) {
			version := res.g.pkgs[res.root[name].id].version
			versions := b.hoistable(name, fromRoot[name], now[name])
			if !maps.Equal(b.peers.full.below[p.id][name], res.below[p.id][name]) {
				for id := range res.below[p.id][name] {
					versions = append(versions, res.g.pkgs[id].version)
				}
			}
			if b.in.Major >= 11 && !fitsAll(version, fromRoot[name]) && slices.ContainsFunc(res.reachable(p), func(v *variant) bool {
				return v.pkg.hasKid(name) && slices.ContainsFunc(v.kids, func(k *variant) bool { return k.ownProv[name] != nil })
			}) {
				// A package below has it for another one there. It is the
				// project's then, and pnpm keeps it from those it does not fit.
				return unsupported("pnpm may leave %s out for %s's optional peer", name, projectLabel(p.id))
			}
			for _, v := range versions {
				if v != version {
					return unsupported("pnpm may install %s for %s's optional peer", name, projectLabel(p.id))
				}
			}
		}
	}
	return nil
}

// hoistable are the versions of name pnpm may install for an optional peer
// every one of ranges asks for: from those resolved and the lockfile's.
func (b *builder) hoistable(name string, ranges, resolved []string) []string {
	var out []string
	for _, v := range slices.Concat(resolved, b.locked(name)) {
		if !slices.ContainsFunc(ranges, func(rng string) bool { ok, sure := peerSatisfies(v, rng); return sure && !ok }) {
			out = append(out, v)
		}
	}
	return out
}

// locked are the versions of name the lockfile read has.
func (b *builder) locked(name string) []string {
	var out []string
	for _, dp := range b.snap.Keys {
		if n, v, _ := splitDepPath(dp); n == name {
			out = append(out, v)
		}
	}
	return out
}

// checkStrict refuses where pnpm's install fails over a peer outside its
// range, an optional one too. pnpm add in pnpm 10 and 11 only warns.
func (b *builder) checkStrict(res *peerResult) error {
	if !b.in.StrictPeers || b.in.Major < 12 && len(b.in.Picked) > 0 {
		return nil
	}
	for _, p := range res.projects {
		for _, v := range res.reachable(p) {
			for _, name := range v.pkg.takenNames {
				pr := v.ownProv[name]
				if pr == nil {
					continue
				}
				version := ""
				if pr.link == "" {
					version = res.g.pkgs[pr.id].version
				} else if i := slices.IndexFunc(b.in.Projects, func(q Project) bool { return q.Dir == pr.target }); i >= 0 {
					var m manifest
					if json.Unmarshal(b.in.Projects[i].Manifest, &m) == nil {
						version = m.Version
					}
				}
				rng := v.pkg.taken[name].rng
				if ok, _ := peerSatisfies(version, rng); !ok {
					return unsupported("strictPeerDependencies is set, and %s takes the peer %s %s, which is at %s", v.pkg.id, name, rng, version)
				}
			}
		}
	}
	return nil
}

// checkWithheld refuses where a package goes without an optional peer that
// the project has installed outside its range, and pnpm may give it: below
// a package that had it in the lockfile, or in a project that sees the
// version the workspace root picked.
func (b *builder) checkWithheld(res *peerResult) error {
	if b.in.Major < 11 {
		return nil
	}
	oldSnaps := index(b.peers.lf.Get("snapshots"))
	for _, p := range res.projects {
		for name, pr := range p.root {
			if !pr.hoisted {
				continue
			}
			_, own := p.hoisted[name]
			other := !own && len(res.below["."][name]) == 0
			type at struct {
				v    *variant
				kept bool
			}
			seen := map[at]bool{}
			var gives func(v *variant, kept bool) bool
			gives = func(v *variant, kept bool) bool {
				if s := oldSnaps[v.old]; s != nil && (s.Path("dependencies", name) != nil || s.Path("optionalDependencies", name) != nil) {
					kept = true
				}
				if seen[at{v, kept}] {
					return false
				}
				seen[at{v, kept}] = true
				if d, missing := v.ownMissing[name]; missing && d.optional && (kept || other) {
					return true
				}
				return slices.ContainsFunc(v.kids, func(k *variant) bool { return gives(k, kept) })
			}
			for _, d := range p.root {
				if d.v != nil && gives(d.v, false) {
					return unsupported("pnpm may give %s to a package it does not fit in %s", name, projectLabel(p.id))
				}
			}
		}
	}
	return nil
}

// checkRaised refuses where pnpm 12 may move a project's own dependency to
// a version in the range a new package requires as a peer.
func (b *builder) checkRaised(res *peerResult) error {
	if b.in.Major < 12 {
		return nil
	}
	for _, p := range res.projects {
		specs := map[string]string{}
		for _, sec := range sections {
			m := p.im.Get(sec)
			for i, alias := range m.KeyList() {
				specs[alias] = m.Vals[i].Str("specifier")
			}
		}
		for _, v := range res.reachable(p) {
			for _, name := range v.pkg.takenNames {
				pr, d := v.ownProv[name], v.pkg.taken[name]
				if pr == nil || pr != p.root[name] || pr.link != "" || d.optional || b.snap.Get(v.pkg.id) != nil {
					continue
				}
				if kind, _ := selectorKind(specs[name]); specs[name] == "" || kind == kindVersion {
					continue
				}
				if ok, _ := peerSatisfies(res.g.pkgs[pr.id].version, d.rng); !ok {
					return unsupported("pnpm 12 may move %s's %s for %s's peer", projectLabel(p.id), name, v.pkg.id)
				}
			}
		}
	}
	return nil
}

// checkPinned refuses where pnpm 11 or 12 may keep a peer at the provider the
// lockfile names (lockfile pinning): a package pnpm takes from the
// lockfile, whose peer now resolves to another provider while the old
// one is still in the graph and in the peer's range. Since 11.28.12 only a
// package with no dependencies or peers of its own is kept. Before, any
// package whose name has no peers is. A project's own dependency that this
// edit moved or added wins over it.
func (b *builder) checkPinned(res *peerResult) error {
	if b.in.Major < 11 {
		return nil
	}
	oldSnaps := index(b.peers.lf.Get("snapshots"))
	leavesOnly := b.in.since(11, "11.28.12") || b.in.since(12, "12.25.0")
	pins := map[string]bool{}
	type use struct {
		p *peerProject
		v *variant
	}
	var all []use
	for _, p := range res.projects {
		for _, v := range res.reachable(p) {
			all = append(all, use{p, v})
			_, _, suffix := splitDepPath(v.depPath)
			if len(v.pkg.kids) == 0 && len(v.pkg.taken) == 0 || !leavesOnly && suffix == "" {
				pins[v.depPath] = true
			}
		}
	}
	for _, u := range all {
		v := u.v
		s := oldSnaps[v.old]
		if s == nil || v.depPath == v.old || pkgID(v.old) != v.pkg.id {
			continue
		}
		if pr := u.p.root[v.pkg.name]; pr != nil && pr.fromRoot && pr.v == v && oldSnaps[v.depPath] != nil {
			// old is the root's, and the project had this one.
			continue
		}
		for _, name := range v.pkg.takenNames {
			ref := s.Get("dependencies").Get(name)
			if ref == nil {
				ref = s.Get("optionalDependencies").Get(name)
			}
			if ref == nil {
				continue
			}
			was := refDepPath(ref.S, name)
			now := ""
			if w := v.own[name]; w != nil {
				now = w.depPath
			}
			if pr := u.p.root[name]; pr != nil && slices.Contains(u.p.deps, name) && pr.v == v.own[name] && pkgID(pr.old) != pr.id {
				continue
			}
			_, version, _ := splitDepPath(was)
			if fits, sure := peerSatisfies(version, v.pkg.taken[name].rng); sure && !fits {
				continue
			}
			if was != now && pins[was] {
				return unsupported("pnpm may keep %s's peer %s at %s", v.pkg.id, name, pkgID(was))
			}
		}
	}
	return nil
}

// peerEdges records how each package of the final lockfile is reached,
// for libc: through a regular or optional dependency, or as a peer.
func (b *builder) peerEdges(res *peerResult, final *Node) {
	b.edges = map[string]edgeKinds{}
	add := func(dp string, optional, peer bool) {
		id := pkgID(dp)
		k := b.edges[id]
		switch {
		case peer:
			k.peer = true
		case optional:
			k.optional = true
		default:
			k.regular = true
		}
		b.edges[id] = k
	}
	for _, p := range res.projects {
		for _, sec := range sections {
			m := p.im.Get(sec)
			for _, alias := range m.KeyList() {
				if pr := p.root[alias]; pr != nil && pr.link == "" {
					add(pr.id, sec == "optionalDependencies", false)
				}
			}
		}
		for _, h := range p.hoisted {
			add(h[0], false, true)
		}
	}
	snaps := final.Get("snapshots")
	for i, dp := range snaps.KeyList() {
		pkg := res.g.pkgs[pkgID(dp)]
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			m := snaps.Vals[i].Get(sec)
			for j, alias := range m.KeyList() {
				if strings.HasPrefix(m.Vals[j].S, "link:") {
					continue
				}
				_, peer := pkg.taken[alias]
				add(refDepPath(m.Vals[j].S, alias), sec == "optionalDependencies", peer)
			}
		}
	}
}

// firstDifference names the first entry of a lockfile section that
// differs between want and got.
func firstDifference(section string, want, got *Node) string {
	for i, k := range want.KeyList() {
		if !Equal(want.Vals[i], got.Get(k)) {
			return fmt.Sprintf("%s %s", section, k)
		}
	}
	for _, k := range got.KeyList() {
		if want.Get(k) == nil {
			return fmt.Sprintf("%s %s", section, k)
		}
	}
	return section
}

// index maps the keys of m to their values.
func index(m *Node) map[string]*Node {
	out := make(map[string]*Node, m.Len())
	for i, k := range m.KeyList() {
		out[k] = m.Vals[i]
	}
	return out
}

// markOptional marks the snapshots only optional dependencies reach, as
// pnpm does when it writes the lockfile: optional unless an importer's
// dependencies or devDependencies reach it through dependencies alone.
func markOptional(importers *Node, snaps map[string]*Node) {
	required := map[string]bool{}
	var queue []string
	reach := func(m *Node) {
		for i, alias := range m.KeyList() {
			dp := refDepPath(m.Vals[i].S, alias)
			if snaps[dp] != nil && !required[dp] {
				required[dp] = true
				queue = append(queue, dp)
			}
		}
	}
	for _, im := range importers.Vals {
		for _, sec := range []string{"dependencies", "devDependencies"} {
			m := im.Get(sec)
			for i, alias := range m.KeyList() {
				dp := refDepPath(m.Vals[i].Str("version"), alias)
				if snaps[dp] != nil && !required[dp] {
					required[dp] = true
					queue = append(queue, dp)
				}
			}
		}
	}
	for len(queue) > 0 {
		dp := queue[0]
		queue = queue[1:]
		reach(snaps[dp].Get("dependencies"))
	}
	for dp, s := range snaps {
		s.Delete("optional")
		if !required[dp] {
			s.Set("optional", NewBool(true))
		}
	}
}

// debugPeers, when set, is told where the peer pass differs from the
// lockfile read.
var debugPeers func(section string, want, got *Node)

// peerVersionRange is the range pnpm checks a peer's provider against:
// the version part of an npm: alias or a named registry's spec, and "*"
// for what has none.
func peerVersionRange(rng string) string {
	if strings.Contains(rng, "||") {
		parts := strings.Split(rng, "||")
		for i, part := range parts {
			parts[i] = peerVersionRange(strings.TrimSpace(part))
		}
		return strings.Join(parts, " || ")
	}
	if !strings.Contains(rng, ":") {
		return rng
	}
	if body, ok := strings.CutPrefix(rng, "workspace:"); ok {
		if kind, _ := selectorKind(body); body != "" && (kind == kindRange || kind == kindVersion) {
			return body
		}
		return "*"
	}
	body := rng[strings.Index(rng, ":")+1:]
	if kind, _ := selectorKind(body); kind == kindRange || kind == kindVersion {
		return body
	}
	if at := strings.LastIndex(body, "@"); at > 0 {
		if kind, _ := selectorKind(body[at+1:]); kind == kindRange || kind == kindVersion {
			return body[at+1:]
		}
	}
	return "*"
}
