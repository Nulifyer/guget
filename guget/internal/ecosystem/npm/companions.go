package npm

import (
	"hash/maphash"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

var _ ecosystem.CompanionLimiter = (*Adapter)(nil)

// Companions are the declarations that moving project.Dependencies[dep] to
// to needs at a version u offers none of: @vitest/ui 5.1.2 asks for vitest
// 5.1.2 exactly, which needs a newer Node.js than the project's
// engines.node declares. @vitest/ui itself declares no engines, so without
// this u would offer a version that waits for a vitest that never comes.
//
// It counts what the needed versions need in turn (reach). A peer range no
// version lifts (Blocker.Limit) is not one of them: Blockers names it.
// Like Blockers, it reads only documents Assess fetched.
func (a *Adapter) Companions(project ecosystem.Project, dep int, to ecosystem.PublishedVersion, prereleases bool) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) {
		return nil
	}
	name := project.Dependencies[dep].Name
	memo := a.reachOf(project, prereleases)
	r := memo.pkgs[name]
	if r == nil {
		return nil
	}
	if i := slices.IndexFunc(r.versions, func(v reachVersion) bool { return v.raw == to.Version }); i >= 0 && !r.versions[i].gone {
		return nil
	}
	key := answerKey{dep, to.Version}
	a.reachMu.Lock()
	out, known := memo.answers[key]
	a.reachMu.Unlock()
	if known {
		return out
	}
	cfg := a.client.projectConfig(project)
	rules, lands := cfg.peers, landsOn(cfg, project, r.dep, r.doc, to.Version)
	for _, b := range a.Blockers(project, dep, to) {
		if b.Minimum == "" || b.Dep < 0 {
			continue // no version lifts it
		}
		partner := memo.pkgs[project.Dependencies[b.Dep].Name]
		if partner == nil {
			continue
		}
		b.Ceiling = partner.at
		if i := slices.IndexFunc(partner.versions, func(v reachVersion) bool { return !v.gone }); i >= 0 {
			b.Ceiling = partner.versions[i].raw
		}
		if b.Ceiling != "" && !(partner.worksWith(rules, r, to.Version) && partner.worksWith(rules, r, lands)) {
			out = append(out, b)
		}
	}
	a.reachMu.Lock()
	memo.answers[key] = out
	a.reachMu.Unlock()
	return out
}

// worksWith reports whether a version left of r and version of other take
// one another.
func (r *reach) worksWith(rules peerRules, other *reach, version string) bool {
	moved, err := npmsemver.Parse(version)
	if err != nil {
		return false
	}
	takes := func(parent string, ask peerAsk, peer string, v npmsemver.Version) bool {
		return !ask.asks || ask.want.Satisfies(v) || anySatisfies(rules.allowedFor(parent, ask.raw, peer), v)
	}
	var theirs peerAsk // what version asks of r
	if asks := other.doc.peerAsks(r.dep.Name); asks != nil {
		if i := slices.IndexFunc(asks, func(ask peerAsk) bool { return ask.raw == version }); i >= 0 {
			theirs = asks[i]
		}
	}
	ours, at := r.doc.peerAsks(other.dep.Name), 0
	for _, v := range r.versions {
		var ask peerAsk
		for ; at < len(ours); at++ { // both are newest first
			if ours[at].raw == v.raw {
				ask = ours[at]
				break
			}
		}
		if !v.gone && takes(other.dep.Name, theirs, r.dep.Name, v.version) && takes(r.dep.Name, ask, other.dep.Name, moved) {
			return true
		}
	}
	return false
}

// reach is what one of a project's packages can move to, as far as its
// peers let it.
type reach struct {
	doc *packument
	dep ecosystem.Dependency
	// at is the version installed, or the one an install takes.
	at string
	// versions are those u can take, newest first: past at, let through by
	// the release-age gate, not deprecated, and for the project's Node.js.
	versions []reachVersion
}

type reachVersion struct {
	indexedVersion
	// gone is set when a peer has no version left that works with it.
	gone bool
}

// reachMemo is a project's reach under one policy, and what it was worked
// out from.
type reachMemo struct {
	of   uint64
	docs int64
	pkgs map[string]*reach
	// answers are Companions' for the versions gone, guarded by reachMu.
	answers map[answerKey][]ecosystem.Blocker
}

type answerKey struct {
	dep     int
	version string
}

type reachKey struct {
	manifest    string
	prereleases bool
}

var reachSeed = maphash.MakeSeed()

// reachOf is the reach of each package project installs from a registry.
// The answer is kept until the declarations or the documents change.
func (a *Adapter) reachOf(project ecosystem.Project, prereleases bool) *reachMemo {
	var h maphash.Hash
	h.SetSeed(reachSeed)
	add := func(s string) { h.WriteString(s); h.WriteByte(0) }
	add(project.Lockfile)
	for _, platform := range project.Platforms {
		add(platform)
	}
	for i := range project.Dependencies {
		d := &project.Dependencies[i]
		add(d.Name)
		add(d.Source)
		add(d.Resolved)
		add(d.EffectiveSpec)
		add(string(d.Role))
	}
	of, docs := h.Sum64(), a.client.fetched.Load()
	key := reachKey{project.Manifest, prereleases}
	a.reachMu.Lock()
	defer a.reachMu.Unlock()
	if kept, ok := a.reaches[key]; ok && kept.of == of && (kept.docs == docs || a.readsStill(project, kept)) {
		kept.docs = docs
		return kept
	}
	memo := &reachMemo{of, docs, a.workOutReach(project, prereleases), map[answerKey][]ecosystem.Blocker{}}
	if a.reaches == nil {
		a.reaches = map[reachKey]*reachMemo{}
	}
	a.reaches[key] = memo
	return memo
}

// readsStill reports whether the documents memo was worked out from are the
// ones to read now: the TUI fetches the full document of each package it
// shows, which changes nothing here.
func (a *Adapter) readsStill(project ecosystem.Project, memo *reachMemo) bool {
	cfg := a.client.projectConfig(project)
	for _, d := range project.Dependencies {
		if d.Role == ecosystem.RolePeer || d.Source == "" {
			continue
		}
		var read *packument
		if r := memo.pkgs[d.Name]; r != nil {
			if r.dep.Source != d.Source {
				continue
			}
			read = r.doc
		}
		if a.cachedDocFor(cfg, d.Source, d.Name) != read {
			return false
		}
	}
	return true
}

func (a *Adapter) workOutReach(project ecosystem.Project, prereleases bool) map[string]*reach {
	cfg := a.client.projectConfig(project)
	if cfg.peers.legacy {
		return nil
	}
	type engineAt struct{ oldest, engines string }
	engines := map[engineAt]bool{} // whether an engines field leaves that Node.js out
	pkgs := map[string]*reach{}
	for _, d := range project.Dependencies {
		if d.Role == ecosystem.RolePeer || d.Source == "" || pkgs[d.Name] != nil {
			continue
		}
		doc := a.cachedDocFor(cfg, d.Source, d.Name)
		if doc == nil {
			continue
		}
		r := &reach{doc: doc, dep: d, at: cfg.installs(doc, d)}
		at, err := npmsemver.Parse(r.at)
		pre := prereleases || err == nil && at.IsPrerelease()
		through := cfg.through(doc, d.Name)
		node := a.nodeFor(project, d)
		refuses := a.besideRefuses(project, d, doc)
		for _, v := range doc.newestFirst() {
			if err == nil && npmsemver.Compare(v.version, at) <= 0 {
				break
			}
			meta := doc.Versions[v.raw]
			if v.version.IsPrerelease() && !pre || meta.isDeprecated() || through != nil && !through(v.raw) || refuses != nil && refuses(v.raw) != "" {
				continue
			}
			if node != nil && len(meta.Engines) > 0 {
				key := engineAt{node.oldest.String(), string(meta.Engines)}
				out, known := engines[key]
				if !known {
					compat, _ := node.compat(v.raw, nodeEngine(meta.Engines))
					out = compat == ecosystem.Incompatible
					engines[key] = out
				}
				if out {
					continue
				}
			}
			r.versions = append(r.versions, reachVersion{indexedVersion: v})
		}
		pkgs[d.Name] = r
	}
	var arcs []*peerArc
	for _, parent := range pkgs {
		var lands []int
		for name, peer := range pkgs {
			if parent != peer && !cfg.peers.accepts(name) && peerDeclaration(project, name) >= 0 {
				if arc := newPeerArc(cfg.peers, parent, peer); arc != nil {
					arcs = append(arcs, arc)
					if lands == nil {
						lands = parent.landings(cfg, project)
					}
					parent.dropOvershooting(cfg.peers, peer, lands)
				}
			}
		}
	}
	// A version gone can leave another without a partner, until nothing
	// changes: versions only go, so it ends.
	for changed := true; changed; {
		changed = false
		for _, arc := range arcs {
			changed = arc.prune() || changed
		}
	}
	return pkgs
}

// peerArc is one package of a project asking for another as a peer.
type peerArc struct {
	parent, peer *reach
	// asks are the parent's versions by what they ask of the peer.
	asks []*peerGroup
	// free are the peer's versions that the parent needs no move for, or
	// that no version of it works with at all (Blocker.Limit).
	free []bool
}

// peerGroup are parent versions that ask for the same.
type peerGroup struct {
	members []int // in parent.versions
	fits    []int // the peer's versions that do, in peer.versions
	// met is set when the peer need not move: any version will do, or the
	// one installed, or one its range allows.
	met bool
}

func newPeerArc(rules peerRules, parent, peer *reach) *peerArc {
	name := peer.dep.Name
	asks := parent.doc.peerAsks(name)
	if asks == nil {
		return nil
	}
	want := func(ask peerAsk) []npmsemver.Range {
		if !ask.asks {
			return nil
		}
		return append([]npmsemver.Range{ask.want}, rules.allowedFor(parent.dep.Name, ask.raw, name)...)
	}
	// What the parent's version in use, or one its range allows, works
	// with moves without it.
	arc := &peerArc{parent: parent, peer: peer, free: make([]bool, len(peer.versions))}
	inRange, rangeErr := npmsemver.ParseRangeLoose(parent.dep.EffectiveSpec)
	at, _ := npmsemver.Parse(peer.at)
	byRaw := make(map[string]int, len(parent.versions))
	for i, v := range parent.versions {
		byRaw[v.raw] = i
	}
	groups := map[string]*peerGroup{}
	any := make([]bool, len(peer.versions)) // some version of the parent works with it
	for _, ask := range asks {
		stays := ask.raw == parent.at || rangeErr == nil && inRange.Satisfies(ask.version)
		i, moves := byRaw[ask.raw]
		if !stays && !moves {
			continue
		}
		key := ask.stated
		if len(rules.allowed) > 0 {
			key += "\x00" + ask.raw // a rule can name one version
		}
		g := groups[key]
		if g == nil {
			g = &peerGroup{}
			groups[key] = g
			ranges := want(ask)
			g.met = !ask.asks || peer.at != "" && anySatisfies(ranges, at) || allowsSatisfying(peer.doc, peer.dep.EffectiveSpec, ranges)
			for j, v := range peer.versions {
				if !ask.asks || anySatisfies(ranges, v.version) {
					g.fits = append(g.fits, j)
				}
			}
			arc.asks = append(arc.asks, g)
		}
		if moves {
			g.members = append(g.members, i)
		}
		for _, j := range g.fits {
			any[j] = true
			arc.free[j] = arc.free[j] || stays
		}
	}
	for j := range arc.free {
		arc.free[j] = arc.free[j] || !any[j]
	}
	return arc
}

// prune takes out the versions of either package that no version left of
// the other works with, and reports whether there were any.
func (arc *peerArc) prune() bool {
	changed := false
	held := make([]bool, len(arc.peer.versions))
	for _, g := range arc.asks {
		if !g.met && !slices.ContainsFunc(g.fits, func(j int) bool { return !arc.peer.versions[j].gone }) {
			for _, i := range g.members {
				if v := &arc.parent.versions[i]; !v.gone {
					v.gone, changed = true, true
				}
			}
		}
		if slices.ContainsFunc(g.members, func(i int) bool { return !arc.parent.versions[i].gone }) {
			for _, j := range g.fits {
				held[j] = true
			}
		}
	}
	for j := range arc.peer.versions {
		if v := &arc.peer.versions[j]; !v.gone && !arc.free[j] && !held[j] {
			v.gone, changed = true, true
		}
	}
	return changed
}
