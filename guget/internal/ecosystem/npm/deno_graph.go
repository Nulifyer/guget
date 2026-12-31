package npm

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

// The resolution of deno install (2.9) for npm packages, from the packages
// deno.lock has: first every dependency that is not a peer, breadth first;
// then a version for each required peer no root has; then one version of a
// package where its ranges allow one; then the peers of each package, from
// the packages above it; and last the merging of copies of a package that
// differ only in peers.

// denoID is a package as deno.lock names it: name@version, then the peers
// it was resolved with, each with its own.
type denoID struct {
	nv    denoNV
	peers []*denoID
}

func (id *denoID) String() string { return id.nv.name + "@" + id.suffixed() }

// suffixed is the id without the package's name.
func (id *denoID) suffixed() string {
	var b strings.Builder
	b.WriteString(id.nv.version)
	id.writePeers(&b, 1)
	return b.String()
}

func (id *denoID) writePeers(b *strings.Builder, level int) {
	for _, p := range id.peers {
		b.WriteString(strings.Repeat("_", level))
		b.WriteString(strings.ReplaceAll(p.nv.name, "/", "+") + "@" + p.nv.version)
		p.writePeers(b, level+1)
	}
}

func parseDenoID(s string) (*denoID, bool) {
	rest, id, ok := parseDenoIDAt(s, 0)
	return id, ok && rest == ""
}

func parseDenoIDAt(s string, level int) (string, *denoID, bool) {
	at := strings.IndexByte(s[min(1, len(s)):], '@') + 1
	if at <= 0 {
		return s, nil, false
	}
	name, rest := s[:at], s[at+1:]
	if level > 0 {
		name = strings.ReplaceAll(name, "+", "/")
	}
	end := strings.IndexByte(rest, '_')
	if end < 0 {
		end = len(rest)
	}
	id := &denoID{nv: denoNV{name, rest[:end]}}
	if v, ok := parseDenoVersion(rest[:end]); !ok || v.String() != rest[:end] {
		return s, nil, false
	}
	rest = rest[end:]
	for len(rest)-len(strings.TrimLeft(rest, "_")) == level+1 {
		after, peer, ok := parseDenoIDAt(rest[level+1:], level+1)
		if !ok {
			return s, nil, false
		}
		id.peers = append(id.peers, peer)
		rest = after
	}
	return rest, id, true
}

// denoLocked is a package of deno.lock.
type denoLocked struct {
	id   *denoID
	deps map[string]string // by the package's name for it, the id
	// alike is what two entries of one version share when deno takes them
	// as the same package, besides the versions of their dependencies.
	alike string
}

// denoRoot is a requirement of the project.
type denoRoot struct {
	name string
	req  *denoReq
	pin  string // the version guget moves it to, where deno takes a new one
	id   string // the locked package it has, or ""
}

type denoKid struct {
	key string
	id  int
}

type denoNode struct {
	kids    []denoKid // by key
	noPeers bool
}

func (n *denoNode) kid(key string) (int, bool) {
	i, ok := slices.BinarySearchFunc(n.kids, key, func(k denoKid, key string) int { return cmp.Compare(k.key, key) })
	if !ok {
		return 0, false
	}
	return n.kids[i].id, true
}

type denoResolved struct {
	nv    denoNV
	peers []int
}

func (r denoResolved) hash() string {
	var b strings.Builder
	b.WriteString(r.nv.String())
	for _, p := range r.peers {
		b.WriteString(" " + strconv.Itoa(p))
	}
	return b.String()
}

// denoPath is a way from a root down to a package.
type denoPath struct {
	above *denoPath // nil for a root
	id    int
	key   string
	nv    denoNV
	// circular are the packages below that depend on this one again.
	circular []*denoPath
}

func (p *denoPath) ancestor(nv denoNV) *denoPath {
	for a := p.above; a != nil; a = a.above {
		if a.nv == nv {
			return a
		}
	}
	return nil
}

// upTo are the packages between p and the one with id, bottom up.
func (p *denoPath) upTo(id int) []*denoPath {
	var out []*denoPath
	for a := p.above; a != nil && a.id != id; a = a.above {
		out = append(out, a)
	}
	return out
}

// denoGraphState resolves one time. Deno walks some of its tables in the
// order of their hashes, which guget does not know; seed picks an order for
// those walks.
type denoGraphState struct {
	reg  *denoRegistry
	seed uint64

	roots    []denoRoot
	reqs     []denoNV // the version of each root
	rootIDs  map[denoNV]int
	versions map[string]map[string]bool
	nodes    []*denoNode
	resolved map[int]denoResolved
	byHash   map[string]int

	// known are the versions whose dependencies the resolution has read.
	known     map[denoNV]bool
	pending   []*denoPath
	requeued  map[[2]int]bool
	moved     map[int]int
	fallbacks map[string]int

	pure  map[denoNV]bool
	cache map[denoNV][]*denoPeers
	steps int
}

// denoPackageOut is a package of the resolved graph.
type denoPackageOut struct {
	id   *denoID
	deps map[string]*denoID
}

type denoResult struct {
	roots    []*denoID // by the roots given
	packages map[string]*denoPackageOut
}

// resolveDeno resolves roots from what is locked. Where the order deno
// walks its tables in could decide the outcome, it reports so.
func resolveDeno(ctx context.Context, reg *denoRegistry, locked map[string]*denoLocked, roots []denoRoot) (*denoResult, error) {
	var first *denoResult
	for seed := range uint64(denoOrders) {
		g := &denoGraphState{reg: reg, seed: seed, roots: roots}
		got, err := g.run(ctx, locked)
		if err != nil {
			return nil, err
		}
		if first == nil {
			first = got
		} else if name := first.differs(got); name != "" {
			return nil, refuse("guget does not know which peers deno gives %s", name)
		}
	}
	return first, nil
}

// denoOrders is how many orders resolveDeno tries. A graph that depends on
// the order mostly shows it by the second, and now and then as late as the
// tenth.
const denoOrders = 64

// differs is a package r and o do not have alike, or "".
func (r *denoResult) differs(o *denoResult) string {
	for i, id := range r.roots {
		if id.String() != o.roots[i].String() {
			return id.nv.name
		}
	}
	for _, pair := range [][2]*denoResult{{r, o}, {o, r}} {
		for _, id := range slices.Sorted(maps.Keys(pair[0].packages)) {
			a, b := pair[0].packages[id], pair[1].packages[id]
			if b == nil || !maps.EqualFunc(a.deps, b.deps, func(x, y *denoID) bool { return x.String() == y.String() }) {
				return a.id.nv.name
			}
		}
	}
	return ""
}

func (g *denoGraphState) run(ctx context.Context, locked map[string]*denoLocked) (*denoResult, error) {
	g.rootIDs = map[denoNV]int{}
	g.versions = map[string]map[string]bool{}
	g.resolved, g.byHash = map[int]denoResolved{}, map[string]int{}
	g.known = map[denoNV]bool{}
	g.requeued, g.moved, g.fallbacks = map[[2]int]bool{}, map[int]int{}, map[string]int{}
	if err := g.fromLock(locked); err != nil {
		return nil, err
	}
	var names []string
	for _, r := range g.roots {
		names = append(names, r.name)
	}
	if err := g.reg.load(ctx, names); err != nil {
		return nil, err
	}
	for i := range g.roots {
		if err := g.addRoot(i); err != nil {
			return nil, err
		}
	}
	if err := g.drain(ctx); err != nil {
		return nil, err
	}
	for range 10 {
		before := len(g.fallbacks)
		if err := g.addMissingPeers(ctx); err != nil {
			return nil, err
		}
		if err := g.drain(ctx); err != nil {
			return nil, err
		}
		if len(g.fallbacks) == before {
			break
		}
	}
	if err := g.share(ctx); err != nil {
		return nil, err
	}
	if err := g.drain(ctx); err != nil {
		return nil, err
	}
	if err := g.resolvePeers(ctx); err != nil {
		return nil, err
	}
	if err := g.mergeCopies(); err != nil {
		return nil, err
	}
	return g.result()
}

// order permutes items, which are sorted, as seed says.
func order[T any](seed uint64, items []T) []T {
	switch seed {
	case 0:
	case 1:
		slices.Reverse(items)
	default:
		rand.New(rand.NewPCG(seed, uint64(len(items)))).Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
	}
	return items
}

// ids are the packages of the graph, in seed's order.
func (g *denoGraphState) ids() []int { return order(g.seed, slices.Sorted(maps.Keys(g.resolved))) }

func (g *denoGraphState) newNode(nv denoNV) int {
	g.nodes = append(g.nodes, &denoNode{})
	if g.versions[nv.name] == nil {
		g.versions[nv.name] = map[string]bool{}
	}
	g.versions[nv.name][nv.version] = true
	return len(g.nodes) - 1
}

func (g *denoGraphState) setResolved(id int, r denoResolved) {
	if old, ok := g.resolved[id]; ok {
		delete(g.byHash, old.hash())
	}
	g.resolved[id] = r
	g.byHash[r.hash()] = id
}

func (g *denoGraphState) nodeFor(r denoResolved) (id int, created bool) {
	if id, ok := g.byHash[r.hash()]; ok {
		return id, false
	}
	id = g.newNode(r.nv)
	g.setResolved(id, r)
	return id, true
}

// add is the package at nv, with no peers, and notes what it needs.
func (g *denoGraphState) add(nv denoNV) (int, error) {
	id, _ := g.nodeFor(denoResolved{nv: nv})
	entries, err := g.learn(nv)
	if len(entries) == 0 {
		g.nodes[id].noPeers = true
	}
	return id, err
}

func (g *denoGraphState) learn(nv denoNV) ([]denoEntry, error) {
	entries, err := g.reg.entries(nv)
	if err == nil {
		g.known[nv] = true
	}
	return entries, err
}

// entries are nv's dependencies, or none where nothing asked for them.
func (g *denoGraphState) entries(nv denoNV) []denoEntry {
	if !g.known[nv] {
		return nil
	}
	return g.reg.deps[nv]
}

func (g *denoGraphState) setKid(parent int, key string, kid int) error {
	if parent == kid {
		return refuse("deno does not resolve %s, which needs itself", g.resolved[parent].nv)
	}
	n := g.nodes[parent]
	i, ok := slices.BinarySearchFunc(n.kids, key, func(k denoKid, key string) int { return cmp.Compare(k.key, key) })
	if ok {
		n.kids[i].id = kid
	} else {
		n.kids = slices.Insert(n.kids, i, denoKid{key, kid})
	}
	return nil
}

// mergeLocked merges the entries of one version whose dependencies are at
// the same versions, as deno does when it reads the lockfile.
func mergeLocked(locked map[string]*denoLocked, roots []denoRoot) (map[string]*denoLocked, []denoRoot) {
	packages := maps.Clone(locked)
	roots = slices.Clone(roots)
	for {
		same := map[string][]string{}
		for _, id := range slices.Sorted(maps.Keys(packages)) {
			p := packages[id]
			var b strings.Builder
			b.WriteString(p.id.nv.String() + "\n" + p.alike)
			for _, key := range slices.Sorted(maps.Keys(p.deps)) {
				dep, _ := parseDenoID(p.deps[key])
				b.WriteString("\n" + key + " " + dep.nv.String())
			}
			same[b.String()] = append(same[b.String()], id)
		}
		merged := map[string]string{}
		for _, ids := range same {
			keep := ids[0]
			for _, id := range ids {
				if len(id) < len(keep) {
					keep = id
				}
			}
			for _, id := range ids {
				if id != keep {
					merged[id] = keep
				}
			}
		}
		if len(merged) == 0 {
			return packages, roots
		}
		for i := range roots {
			if to := merged[roots[i].id]; to != "" {
				roots[i].id = to
			}
		}
		for id, p := range packages {
			if merged[id] != "" {
				delete(packages, id)
				continue
			}
			deps := maps.Clone(p.deps)
			for key, dep := range deps {
				if to := merged[dep]; to != "" {
					deps[key] = to
				}
			}
			packages[id] = &denoLocked{id: p.id, deps: deps, alike: p.alike}
		}
	}
}

// fromLock makes the graph of what the locked roots reach.
func (g *denoGraphState) fromLock(locked map[string]*denoLocked) error {
	packages, roots := mergeLocked(locked, g.roots)
	created := map[string]int{}
	type chain struct {
		id    string
		above *chain
	}
	var get func(id *denoID, above *chain) (int, error)
	get = func(id *denoID, above *chain) (int, error) {
		text := id.String()
		if n, ok := created[text]; ok {
			return n, nil
		}
		node := g.newNode(id.nv)
		created[text] = node
		here := &chain{text, above}
		r := denoResolved{nv: id.nv}
		for _, p := range id.peers {
			n, err := get(p, here)
			if err != nil {
				return 0, err
			}
			r.peers = append(r.peers, n)
		}
		p := packages[text]
		if p == nil {
			// A circular peer, or one named without its own peers.
			for a := above; a != nil && p == nil; a = a.above {
				if q := packages[a.id]; q != nil && q.id.nv == id.nv {
					p = q
				}
			}
			if p == nil {
				var same []*denoLocked
				for _, q := range packages {
					if q.id.nv == id.nv {
						same = append(same, q)
					}
				}
				if len(same) > 0 {
					p = slices.MinFunc(same, func(a, b *denoLocked) int { return compareDenoID(a.id, b.id) })
				}
			}
		}
		if p != nil {
			for _, key := range order(g.seed, slices.Sorted(maps.Keys(p.deps))) {
				dep, _ := parseDenoID(p.deps[key])
				kid, err := get(dep, here)
				if err != nil {
					return 0, err
				}
				if kid != node {
					if err := g.setKid(node, key, kid); err != nil {
						return 0, err
					}
				}
			}
		}
		g.setResolved(node, r)
		return node, nil
	}
	g.reqs = make([]denoNV, len(roots))
	byNV := map[denoNV]*denoID{}
	for i, r := range roots {
		if r.id != "" {
			p := packages[r.id]
			if p == nil {
				return fmt.Errorf("deno.lock: %s is not locked", r.id)
			}
			g.reqs[i], byNV[p.id.nv] = p.id.nv, p.id
		}
	}
	for _, nv := range order(g.seed, slices.SortedFunc(maps.Keys(byNV), compareDenoNV)) {
		n, err := get(byNV[nv], nil)
		if err != nil {
			return err
		}
		g.rootIDs[nv] = n
	}
	return nil
}

func compareDenoID(a, b *denoID) int {
	if c := compareDenoNV(a.nv, b.nv); c != 0 {
		return c
	}
	return slices.CompareFunc(a.peers, b.peers, compareDenoID)
}

func (g *denoGraphState) sortedRoots() []denoNV {
	return slices.SortedFunc(maps.Keys(g.rootIDs), compareDenoNV)
}

// addRoot gives root i a version, where the lockfile has none: another
// root's, else the newest in the graph, else the registry's.
func (g *denoGraphState) addRoot(i int) error {
	r := g.roots[i]
	if g.reqs[i] != (denoNV{}) {
		return nil
	}
	// The same requirement, asked for by another package.json.
	for j := range i {
		if g.roots[j].name == r.name && g.roots[j].req.key == r.req.key {
			g.reqs[i] = g.reqs[j]
			return nil
		}
	}
	doc, err := g.reg.doc(r.name)
	if err != nil {
		return err
	}
	for _, nv := range g.sortedRoots() {
		if nv.name != r.name {
			continue
		}
		if ok, err := doc.satisfies(r.req, doc.version(nv.version)); err == nil && ok {
			g.reqs[i] = nv
			return nil
		}
	}
	version, err := g.inGraph(doc, r.name, r.req)
	if err != nil {
		return err
	}
	if version == "" {
		if version, err = doc.pick(r.req); err != nil {
			return err
		}
		if v, ok := doc.versions[r.pin]; ok && doc.allowed(r.pin) && r.req.tag == "" && r.req.allows(v) {
			version = r.pin
		}
	}
	nv := denoNV{r.name, version}
	id, err := g.add(nv)
	if err != nil {
		return err
	}
	g.pending = append(g.pending, &denoPath{id: id, nv: nv})
	g.reqs[i], g.rootIDs[nv] = nv, id
	return nil
}

func (d *denoDoc) version(v string) denoVersion {
	if parsed, ok := d.versions[v]; ok {
		return parsed
	}
	parsed, _ := parseDenoVersion(v)
	return parsed
}

// inGraph is the newest version of name in the graph that req allows, or
// "".
func (g *denoGraphState) inGraph(doc *denoDoc, name string, req *denoReq) (string, error) {
	best := ""
	for v := range g.versions[name] {
		ok, err := doc.satisfies(req, doc.version(v))
		if err != nil {
			return "", err
		}
		if ok && (best == "" || doc.version(v).compare(doc.version(best)) > 0) {
			best = v
		}
	}
	if best != "" {
		if _, ok := doc.Versions[best]; !ok {
			return "", refuse("%s@%s is no longer in the registry", name, best)
		}
	}
	return best, nil
}

// drain resolves the dependencies of the packages still to look at, and of
// those they bring, in the order they were met.
func (g *denoGraphState) drain(ctx context.Context) error {
	// A package without peers below it is dropped as it is met, not later.
	take := func() []*denoPath {
		met := slices.DeleteFunc(g.pending, func(p *denoPath) bool { return g.nodes[p.id].noPeers })
		g.pending = nil
		return met
	}
	round := take()
	for len(round) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		// What this round asks the registry, all at once.
		var names []string
		for _, p := range round {
			names = append(names, g.resolved[p.id].nv.name)
		}
		if err := g.reg.load(ctx, names); err != nil {
			return err
		}
		names = nil
		for _, p := range round {
			entries, err := g.reg.entries(g.resolved[p.id].nv)
			if err != nil {
				return err
			}
			for i := range entries {
				names = append(names, entries[i].name)
			}
		}
		if err := g.reg.load(ctx, names); err != nil {
			return err
		}
		var next []*denoPath
		for _, p := range round {
			if err := g.look(p); err != nil {
				return err
			}
			next = append(next, take()...)
		}
		round = next
	}
	return nil
}

// look resolves the dependencies of the package at p.
func (g *denoGraphState) look(p *denoPath) error {
	entries, err := g.learn(g.resolved[p.id].nv)
	if err != nil {
		return err
	}
	peers := false
	for i := range entries {
		e := &entries[i]
		doc, err := g.reg.doc(e.name)
		if err != nil {
			if e.kind == denoOptionalPeer && g.reg.missing(e.name) {
				continue
			}
			return err
		}
		if e.kind != denoDep {
			peers = true
			continue
		}
		kid, ok := g.nodes[p.id].kid(e.key)
		if ok {
			nv := g.resolved[kid].nv
			below := &denoPath{above: p, id: kid, key: e.key, nv: nv}
			if a := p.ancestor(nv); a != nil {
				if err := g.linkCircular(a, below); err != nil {
					return err
				}
			} else if !g.nodes[kid].noPeers {
				at := [2]int{g.canonical(p.id), g.canonical(kid)}
				if !g.requeued[at] {
					g.requeued[at] = true
					g.pending = append(g.pending, below)
				}
			}
		} else if kid, err = g.addDependency(p, e, doc); err != nil {
			return err
		}
		if !g.nodes[kid].noPeers {
			peers = true
		}
	}
	if !peers {
		g.nodes[p.id].noPeers = true
	}
	return nil
}

func (g *denoGraphState) canonical(id int) int {
	for {
		to, ok := g.moved[id]
		if !ok {
			return id
		}
		id = to
	}
}

func (g *denoGraphState) addDependency(p *denoPath, e *denoEntry, doc *denoDoc) (int, error) {
	version, err := g.inGraph(doc, e.name, e.req)
	if err != nil {
		return 0, err
	}
	if version == "" {
		if version, err = doc.pick(e.req); err != nil {
			return 0, err
		}
	}
	nv := denoNV{e.name, version}
	id, err := g.add(nv)
	if err != nil {
		return 0, err
	}
	if nv == p.nv {
		return id, nil // a package that needs itself
	}
	a := p.ancestor(nv)
	if a != nil {
		id = a.id
	}
	below := &denoPath{above: p, id: id, key: e.key, nv: nv}
	if a != nil {
		return id, g.linkCircular(a, below)
	}
	if err := g.setKid(p.id, e.key, id); err != nil {
		return 0, err
	}
	g.pending = append(g.pending, below)
	return id, nil
}

type denoNodeNV struct {
	id int
	nv denoNV
}

// linkCircular records that below depends on ancestor, which is above it:
// what lies between takes the ancestor's peers.
func (g *denoGraphState) linkCircular(ancestor, below *denoPath) error {
	between := below.upTo(ancestor.id)
	if len(between) == 0 {
		return refuse("deno does not resolve %s, which needs itself", ancestor.nv)
	}
	var peers []denoNodeNV
	for _, p := range g.resolved[ancestor.id].peers {
		peers = append(peers, denoNodeNV{p, g.resolved[p].nv})
	}
	if len(peers) > 0 {
		if err := g.givePeers(between, peers); err != nil {
			return err
		}
	}
	if err := g.setKid(between[0].id, below.key, below.id); err != nil {
		return err
	}
	ancestor.circular = append(ancestor.circular, below)
	return nil
}

// givePeers adds peers to the packages of path, from the top.
func (g *denoGraphState) givePeers(path []*denoPath, peers []denoNodeNV) error {
	if g.steps++; g.steps > denoMaxSteps {
		return refuse("guget does not follow the circular dependencies of %s", path[0].nv.name)
	}
	for _, at := range slices.Backward(path) {
		old := at.id
		r := g.resolved[old]
		had := map[denoNV]bool{}
		for _, p := range r.peers {
			if q, ok := g.resolved[p]; ok {
				had[q.nv] = true
			}
		}
		next := denoResolved{nv: r.nv, peers: slices.Clone(r.peers)}
		for _, p := range peers {
			if _, own := g.nodes[old].kid(p.nv.name); own || p.nv == r.nv || had[p.nv] {
				continue
			}
			next.peers = append(next.peers, p.id)
		}
		if len(next.peers) == len(r.peers) {
			continue
		}
		id, created := g.nodeFor(next)
		if old != id {
			g.moved[old] = id
		}
		if created {
			for _, k := range slices.Clone(g.nodes[old].kids) {
				if err := g.setKid(id, k.key, k.id); err != nil {
					return err
				}
			}
			g.nodes[id].noPeers = g.nodes[old].noPeers
		}
		at.id = id
		for _, below := range slices.Clone(at.circular) {
			between := below.upTo(id)
			if len(between) == 0 {
				return refuse("deno does not resolve %s, which needs itself", at.nv)
			}
			if err := g.givePeers(between, peers); err != nil {
				return err
			}
			below.id = id
			if err := g.setKid(between[0].id, below.key, below.id); err != nil {
				return err
			}
		}
		if at.above == nil {
			g.rootIDs[at.nv] = id
		} else if err := g.setKid(at.above.id, at.key, id); err != nil {
			return err
		}
	}
	return nil
}

// denoMaxSteps bounds a resolution that does not come to an end.
const denoMaxSteps = 5_000_000

// addMissingPeers takes a version from the registry for each required peer
// that no root has.
func (g *denoGraphState) addMissingPeers(ctx context.Context) error {
	needed := map[string]*denoReq{}
	seen := map[denoNV]bool{}
	for _, id := range g.ids() {
		nv := g.resolved[id].nv
		if seen[nv] {
			continue
		}
		seen[nv] = true
		entries := g.entries(nv)
		for i := range entries {
			if e := &entries[i]; e.kind == denoPeer && needed[e.name] == nil {
				needed[e.name] = e.asked()
			}
		}
	}
	var names []string
	for _, name := range slices.Sorted(maps.Keys(needed)) {
		req := needed[name]
		if _, ok := g.fallbacks[name]; ok {
			continue
		}
		if !slices.ContainsFunc(g.sortedRoots(), func(nv denoNV) bool {
			v, _ := parseDenoVersion(nv.version)
			return nv.name == name && (req.tag != "" || req.allows(v))
		}) {
			names = append(names, name)
		}
	}
	if err := g.reg.load(ctx, names); err != nil {
		return err
	}
	for _, name := range names {
		doc, err := g.reg.doc(name)
		if err != nil {
			if g.reg.missing(name) {
				continue
			}
			return err
		}
		version, err := doc.pick(needed[name])
		if err != nil {
			continue // deno goes on without it
		}
		nv := denoNV{name, version}
		id, err := g.add(nv)
		if err != nil {
			return err
		}
		g.fallbacks[name] = id
		g.pending = append(g.pending, &denoPath{id: id, nv: nv})
	}
	return nil
}

// share moves the ranges on a package to one version of the graph that all
// of them allow, or each to the newest it allows.
func (g *denoGraphState) share(ctx context.Context) error {
	asked := map[string]map[string][]*denoReq{} // by package and version
	ask := func(nv denoNV, req *denoReq) {
		if asked[nv.name] == nil {
			asked[nv.name] = map[string][]*denoReq{}
		}
		asked[nv.name][nv.version] = append(asked[nv.name][nv.version], req)
	}
	seen := map[int]bool{}
	var queue []int
	for i, nv := range g.reqs {
		if id, ok := g.rootIDs[nv]; ok {
			ask(nv, g.roots[i].req)
			if !seen[id] {
				seen[id] = true
				queue = append(queue, id)
			}
		}
	}
	for len(queue) > 0 {
		var names []string
		for _, id := range queue {
			names = append(names, g.resolved[id].nv.name)
		}
		if err := g.reg.load(ctx, names); err != nil {
			return err
		}
		round := queue
		queue = nil
		for _, id := range round {
			entries, err := g.learn(g.resolved[id].nv)
			if err != nil {
				return err
			}
			for i := range entries {
				e := &entries[i]
				kid, ok := g.nodes[id].kid(e.key)
				if !ok {
					continue
				}
				ask(g.resolved[kid].nv, e.asked())
				if !seen[kid] {
					seen[kid] = true
					queue = append(queue, kid)
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(g.fallbacks)) {
		nv := g.resolved[g.fallbacks[name]].nv
		for _, r := range g.resolved {
			entries := g.entries(r.nv)
			for i := range entries {
				if e := &entries[i]; e.name == name && e.kind != denoDep {
					ask(nv, e.asked())
				}
			}
		}
	}

	final := map[string]map[string]string{} // by package and range
	for _, name := range slices.Sorted(maps.Keys(asked)) {
		if len(asked[name]) <= 1 {
			continue
		}
		if err := g.reg.load(ctx, []string{name}); err != nil {
			return err
		}
		doc, err := g.reg.doc(name)
		if err != nil {
			return err
		}
		to := denoShare(doc, asked[name])
		if len(to) == 0 {
			continue
		}
		for v := range g.versions[name] {
			if !slices.Contains(slices.Collect(maps.Values(to)), v) {
				delete(g.versions[name], v)
			}
		}
		final[name] = to
	}
	if len(final) == 0 {
		return nil
	}

	before := slices.Clone(g.reqs)
	for i, nv := range g.reqs {
		v := final[nv.name][g.roots[i].req.key]
		if v == "" || v == nv.version {
			continue
		}
		next := denoNV{nv.name, v}
		id, _ := g.nodeFor(denoResolved{nv: next})
		g.reqs[i], g.rootIDs[next] = next, id
	}
	for _, nv := range before {
		if !slices.Contains(g.reqs, nv) {
			delete(g.rootIDs, nv)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(g.fallbacks)) {
		nv := g.resolved[g.fallbacks[name]].nv
		to := final[nv.name]
		if to == nil {
			continue
		}
		targets := slices.Compact(slices.Sorted(maps.Values(to)))
		if slices.Contains(targets, nv.version) {
			continue
		}
		id, _ := g.nodeFor(denoResolved{nv: denoNV{nv.name, order(g.seed, targets)[0]}})
		g.fallbacks[name] = id
	}
	for id, n := range g.nodes {
		n.noPeers = false
		r, ok := g.resolved[id]
		if !ok {
			continue
		}
		entries := g.entries(r.nv)
		for i := range entries {
			e := &entries[i]
			kid, ok := n.kid(e.key)
			if !ok {
				continue
			}
			nv := g.resolved[kid].nv
			if v := final[nv.name][e.asked().key]; v != "" && v != nv.version {
				n.kids = slices.DeleteFunc(n.kids, func(k denoKid) bool { return k.key == e.key })
			}
		}
	}
	clear(g.requeued)
	for _, nv := range g.sortedRoots() {
		g.pending = append(g.pending, &denoPath{id: g.rootIDs[nv], nv: nv})
	}
	return nil
}

// denoShare gives each range asked for a version among those it is asked
// for at.
func denoShare(doc *denoDoc, asked map[string][]*denoReq) map[string]string {
	reqs := map[string]*denoReq{}
	for _, rs := range asked {
		for _, r := range rs {
			reqs[r.key] = r
		}
	}
	versions := slices.SortedFunc(maps.Keys(asked), func(a, b string) int { return doc.version(b).compare(doc.version(a)) })
	allows := func(r *denoReq, v string) bool {
		ok, err := doc.satisfies(r, doc.version(v))
		return err == nil && ok
	}
	to := map[string]string{}
	for _, v := range versions {
		all := true
		for _, r := range reqs {
			all = all && allows(r, v)
		}
		if all {
			for key := range reqs {
				to[key] = v
			}
			return to
		}
	}
	for _, v := range versions {
		for key, r := range reqs {
			if to[key] == "" && allows(r, v) {
				to[key] = v
			}
		}
	}
	return to
}

// denoScope is the packages a package's peers are looked up in: its
// parents' and their dependencies, the nearest first.
type denoScope struct {
	above *denoScope
	ids   map[string]int
}

func (s *denoScope) get(name string) (int, bool) {
	for ; s != nil; s = s.above {
		if id, ok := s.ids[name]; ok {
			return id, true
		}
	}
	return 0, false
}

func (s *denoScope) add(name string, id int) {
	if _, ok := s.get(name); !ok {
		s.ids[name] = id
	}
}

// denoPeers is what a package's peers came to: those from above it, those
// not found, and the package as it is with them.
type denoPeers struct {
	resolved map[string]int
	missing  map[string]bool
	optional map[string]bool // optional peers not found
	id       int
}

func (g *denoGraphState) resolvePeers(ctx context.Context) error {
	g.pure, g.cache = map[denoNV]bool{}, map[denoNV][]*denoPeers{}
	scope := &denoScope{ids: map[string]int{}}
	roots := g.sortedRoots()
	ids := make([]int, len(roots))
	for i, nv := range roots {
		ids[i] = g.rootIDs[nv]
		scope.ids[nv.name] = ids[i]
	}
	for i, nv := range roots {
		got, err := g.peersOf(ctx, ids[i], scope, map[int]bool{})
		if err != nil {
			return err
		}
		if got.id != ids[i] {
			g.rootIDs[nv] = got.id
		}
	}
	return nil
}

func (g *denoGraphState) findPeer(e *denoEntry, scope *denoScope) (int, bool) {
	for _, name := range []string{e.key, e.name} {
		if id, ok := scope.get(name); ok {
			return id, true
		}
	}
	for _, name := range []string{e.key, e.name} {
		if id, ok := g.fallbacks[name]; ok {
			return id, true
		}
	}
	return 0, false
}

type denoKeyed struct {
	key string
	id  int
}

func (g *denoGraphState) peersOf(ctx context.Context, id int, above *denoScope, visiting map[int]bool) (*denoPeers, error) {
	if g.steps++; g.steps > denoMaxSteps {
		return nil, refuse("guget does not follow the peers of %s", g.resolved[id].nv.name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nv := g.resolved[id].nv
	if g.pure[nv] {
		return &denoPeers{id: id}, nil
	}
	entries := g.entries(nv)
	if visiting[id] {
		out := &denoPeers{resolved: map[string]int{}, missing: map[string]bool{}, id: id}
		for i := range entries {
			e := &entries[i]
			if e.kind == denoDep {
				continue
			}
			if peer, ok := g.findPeer(e, above); ok {
				out.resolved[e.key] = peer
			} else if e.kind == denoPeer {
				out.missing[e.key] = true
			}
		}
		return out, nil
	}
	if hit := g.cached(nv, above, map[denoNV]bool{}, map[denoNV]*denoPeers{}); hit != nil {
		return hit, nil
	}
	visiting[id] = true
	defer delete(visiting, id)

	kids := slices.Clone(g.nodes[id].kids)
	own := func(key string) bool { return slices.ContainsFunc(kids, func(k denoKid) bool { return k.key == key }) }
	scope := &denoScope{above: above, ids: map[string]int{nv.name: id}}
	for _, k := range kids {
		if r, ok := g.resolved[k.id]; ok {
			scope.ids[r.nv.name] = k.id
		}
		scope.ids[k.key] = k.id
	}

	var peers []denoKeyed // its own
	resolved, missing, optional := map[string]int{}, map[string]bool{}, map[string]bool{}
	for i := range entries {
		e := &entries[i]
		if e.kind == denoDep || e.name == nv.name {
			continue
		}
		if peer, ok := g.findPeer(e, above); ok {
			if _, ok := g.resolved[peer]; ok {
				peers = append(peers, denoKeyed{e.key, peer})
				resolved[e.key] = peer
			}
		} else if e.kind == denoPeer {
			missing[e.key] = true
		} else {
			optional[e.key] = true
		}
	}
	for _, p := range peers {
		scope.add(g.resolved[p.id].nv.name, p.id)
		scope.add(p.key, p.id)
	}
	below := make([]denoKeyed, 0, len(kids)+len(peers))
	for _, k := range kids {
		below = append(below, denoKeyed(k))
	}
	for _, p := range peers {
		if !own(p.key) {
			below = append(below, p)
		}
	}
	after := map[string]int{}
	for _, b := range below {
		got, err := g.peersOf(ctx, b.id, scope, visiting)
		if err != nil {
			return nil, err
		}
		after[b.key] = got.id
		maps.Copy(resolved, got.resolved)
		maps.Copy(missing, got.missing)
		maps.Copy(optional, got.optional)
	}
	ownPeer := map[string]bool{}
	for _, p := range peers {
		ownPeer[p.key] = true
		if to, ok := after[p.key]; ok {
			resolved[p.key] = to
		}
	}
	// Packages next to each other that are peers name each other's copies.
	copies := map[int]int{}
	for _, b := range below {
		if to := after[b.key]; to != b.id {
			copies[b.id] = to
		}
	}
	keys := slices.Sorted(maps.Keys(after))
	if len(copies) > 0 {
		for _, key := range keys {
			for _, k := range slices.Clone(g.nodes[after[key]].kids) {
				if to, ok := copies[k.id]; ok {
					if err := g.setKid(after[key], k.key, to); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	changed := false
	for _, key := range keys {
		i := slices.IndexFunc(kids, func(k denoKid) bool { return k.key == key })
		changed = changed || i < 0 || kids[i].id != after[key]
	}
	names := slices.Sorted(maps.Keys(resolved))
	through := slices.ContainsFunc(names, func(n string) bool { return !own(n) && !ownPeer[n] && n != nv.name })

	final := id
	if len(peers) > 0 || changed || through {
		next := denoResolved{nv: nv}
		seen := map[denoNV]bool{}
		add := func(p int) {
			if pnv := g.resolved[p].nv; !seen[pnv] {
				seen[pnv] = true
				next.peers = append(next.peers, p)
			}
		}
		for _, p := range peers {
			add(after[p.key])
		}
		for _, n := range names {
			if _, below := after[n]; !below && !ownPeer[n] && n != nv.name {
				add(resolved[n])
			}
		}
		var created bool
		final, created = g.nodeFor(next)
		for _, key := range keys {
			if err := g.setKid(final, key, after[key]); err != nil {
				return nil, err
			}
		}
		if created {
			g.nodes[final].noPeers = g.nodes[id].noPeers
		}
		if final != id {
			// What is below and names this package names its copy.
			for _, key := range keys {
				kid := after[key]
				for _, k := range slices.Clone(g.nodes[kid].kids) {
					if k.id == id {
						if err := g.setKid(kid, k.key, final); err != nil {
							return nil, err
						}
					}
				}
				if r, ok := g.resolved[kid]; ok && slices.Contains(r.peers, id) {
					r.peers = slices.Clone(r.peers)
					for i, p := range r.peers {
						if p == id {
							r.peers[i] = final
						}
					}
					g.setResolved(kid, r)
				}
			}
		}
	}

	provided := func(name string) bool { return own(name) || name == nv.name }
	maps.DeleteFunc(resolved, func(n string, _ int) bool { return provided(n) })
	maps.DeleteFunc(missing, func(n string, _ bool) bool { return provided(n) })
	maps.DeleteFunc(optional, func(n string, _ bool) bool { return provided(n) })
	out := &denoPeers{resolved: resolved, missing: missing, optional: optional, id: final}
	if len(resolved) == 0 && len(missing) == 0 && len(optional) == 0 {
		g.pure[nv] = true
	} else {
		g.cache[nv] = append(g.cache[nv], out)
	}
	return out, nil
}

// cached is an earlier outcome for nv whose peers are the same in scope.
func (g *denoGraphState) cached(nv denoNV, scope *denoScope, checking map[denoNV]bool, known map[denoNV]*denoPeers) *denoPeers {
	if hit, ok := known[nv]; ok {
		return hit
	}
	outs, ok := g.cache[nv]
	if !ok || checking[nv] {
		return nil
	}
	checking[nv] = true
	defer delete(checking, nv)
	find := func(name string) (int, bool) {
		if id, ok := scope.get(name); ok {
			return id, true
		}
		id, ok := g.fallbacks[name]
		return id, ok
	}
	same := func(out *denoPeers) bool {
		for _, name := range slices.Sorted(maps.Keys(out.resolved)) {
			was := out.resolved[name]
			now, ok := find(name)
			if !ok {
				return false
			}
			if now == was {
				continue
			}
			a, aOK := g.resolved[was]
			b, bOK := g.resolved[now]
			if aOK != bOK || a.nv != b.nv {
				return false
			}
			if aOK && !g.pure[a.nv] && g.cached(a.nv, scope, checking, known) == nil {
				return false
			}
		}
		for _, names := range []map[string]bool{out.missing, out.optional} {
			for name := range names {
				if _, ok := find(name); ok {
					return false
				}
			}
		}
		return true
	}
	for _, out := range outs {
		if same(out) {
			known[nv] = out
			return out
		}
	}
	known[nv] = nil
	return nil
}

// mergeCopies replaces each copy of a package by another that has all of
// its dependencies and peers, at the same versions.
func (g *denoGraphState) mergeCopies() error {
	byNV := map[denoNV][]int{}
	for _, id := range g.ids() {
		nv := g.resolved[id].nv
		byNV[nv] = append(byNV[nv], id)
	}
	var groups [][]int
	for _, nv := range slices.SortedFunc(maps.Keys(byNV), compareDenoNV) {
		if len(byNV[nv]) > 1 {
			groups = append(groups, byNV[nv])
		}
	}
	size := func(id int) int { return len(g.nodes[id].kids) + len(g.resolved[id].peers) }
	bySize := func(a, b int) int { return cmp.Compare(size(a), size(b)) }
	for len(groups) > 0 {
		to := map[int]int{}
		var left [][]int
		for _, group := range groups {
			group = slices.Clone(group)
			slices.SortStableFunc(group, bySize)
			var apart []int
			for len(group) > 0 {
				top := group[len(group)-1]
				group = group[:len(group)-1]
				var next []int
				for _, id := range slices.Backward(group) {
					if g.covers(top, id) {
						to[id] = top
					} else {
						next = append(next, id)
					}
				}
				if _, gone := to[top]; !gone && len(next) > 0 {
					apart = append(apart, top)
				}
				group = next
				slices.SortStableFunc(group, bySize)
			}
			if len(apart) > 1 {
				left = append(left, apart)
			}
		}
		if len(to) == 0 {
			return nil
		}
		if err := g.replace(to); err != nil {
			return err
		}
		if len(left) == len(groups) {
			return nil
		}
		groups = left
	}
	return nil
}

// covers reports whether a has every dependency and peer of b, at the same
// versions.
func (g *denoGraphState) covers(a, b int) bool {
	x, y := g.nodes[a], g.nodes[b]
	if len(x.kids)+len(g.resolved[a].peers) < len(y.kids)+len(g.resolved[b].peers) {
		return false
	}
	for _, k := range y.kids {
		kid, ok := x.kid(k.key)
		if !ok {
			return false
		}
		if kid == k.id {
			continue
		}
		p, pOK := g.resolved[kid]
		q, qOK := g.resolved[k.id]
		if pOK != qOK || p.nv != q.nv {
			return false
		}
	}
	ra, aOK := g.resolved[a]
	rb, bOK := g.resolved[b]
	if !aOK || !bOK {
		return false
	}
	for _, p := range rb.peers {
		q, ok := g.resolved[p]
		if ok && !slices.ContainsFunc(ra.peers, func(o int) bool { r, ok := g.resolved[o]; return ok && r.nv == q.nv }) {
			return false
		}
	}
	return true
}

func (g *denoGraphState) replace(to map[int]int) error {
	for id, n := range g.nodes {
		for i, k := range n.kids {
			if next, ok := to[k.id]; ok {
				if next == id {
					return refuse("deno does not resolve %s, which needs itself", g.resolved[id].nv)
				}
				n.kids[i].id = next
			}
		}
	}
	for nv, id := range g.rootIDs {
		if next, ok := to[id]; ok {
			g.rootIDs[nv] = next
		}
	}
	for id, r := range g.resolved {
		changed := false
		peers := slices.Clone(r.peers)
		for i, p := range peers {
			if next, ok := to[p]; ok {
				peers[i], changed = next, true
			}
		}
		if changed {
			g.resolved[id] = denoResolved{nv: r.nv, peers: peers}
		}
	}
	for id := range to {
		delete(g.resolved, id)
	}
	return nil
}

// result names every package the roots reach.
func (g *denoGraphState) result() (*denoResult, error) {
	names := g.names()
	out := &denoResult{packages: map[string]*denoPackageOut{}}
	var queue []int
	visit := func(id int) (*denoID, error) {
		name := names[id]
		if name == nil {
			return nil, fmt.Errorf("deno.lock: a package that was merged away is still needed")
		}
		if text := name.String(); out.packages[text] == nil {
			out.packages[text] = &denoPackageOut{id: name, deps: map[string]*denoID{}}
			queue = append(queue, id)
		}
		return name, nil
	}
	for _, nv := range g.sortedRoots() {
		if _, err := visit(g.rootIDs[nv]); err != nil {
			return nil, err
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		p := out.packages[names[id].String()]
		for _, k := range g.nodes[id].kids {
			dep, err := visit(k.id)
			if err != nil {
				return nil, err
			}
			p.deps[k.key] = dep
		}
	}
	for _, nv := range g.reqs {
		out.roots = append(out.roots, names[g.rootIDs[nv]])
	}
	return out, nil
}

// names gives each package its id: the peers it has, each once, with their
// own peers where the graph has the peer more than once and it does not
// lead back to the package.
func (g *denoGraphState) names() map[int]*denoID {
	peers := map[int][]int{}
	count := map[denoNV]int{}
	leads := map[denoNV]map[denoNV]bool{}
	for id, r := range g.resolved {
		count[r.nv]++
		if leads[r.nv] == nil {
			leads[r.nv] = map[denoNV]bool{}
		}
		seen := map[denoNV]bool{}
		for _, p := range r.peers {
			if q, ok := g.resolved[p]; ok && !seen[q.nv] {
				seen[q.nv] = true
				leads[r.nv][q.nv] = true
				peers[id] = append(peers[id], p)
			}
		}
	}
	cycle := denoCycles(leads)
	names := map[int]*denoID{}
	var name func(id int) *denoID
	name = func(id int) *denoID {
		if n := names[id]; n != nil {
			return n
		}
		nv := g.resolved[id].nv
		n := &denoID{nv: nv}
		for _, p := range peers[id] {
			pnv := g.resolved[p].nv
			if cycle[nv] == cycle[pnv] || count[pnv] <= 1 {
				n.peers = append(n.peers, &denoID{nv: pnv})
			} else {
				n.peers = append(n.peers, name(p))
			}
		}
		names[id] = n
		return n
	}
	for id := range g.resolved {
		name(id)
	}
	return names
}

// denoCycles numbers the packages so that those whose peers lead to each
// other have one number.
func denoCycles(leads map[denoNV]map[denoNV]bool) map[denoNV]int {
	index, low, group := map[denoNV]int{}, map[denoNV]int{}, map[denoNV]int{}
	var stack []denoNV
	var visit func(nv denoNV)
	visit = func(nv denoNV) {
		index[nv] = len(index) + 1
		low[nv] = index[nv]
		stack = append(stack, nv)
		for to := range leads[nv] {
			if index[to] == 0 {
				visit(to)
				low[nv] = min(low[nv], low[to])
			} else if group[to] == 0 {
				low[nv] = min(low[nv], index[to])
			}
		}
		if low[nv] == index[nv] {
			for {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				group[top] = index[nv]
				if top == nv {
					return
				}
			}
		}
	}
	for nv := range leads {
		if index[nv] == 0 {
			visit(nv)
		}
	}
	return group
}
