package npm

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Blockers are the declarations of project that must move before its
// declaration dep can move to to: to's peerDependencies ask for a version
// of a package the project declares that no version its declaration
// allows satisfies. npm 7 and later refuses to install such a tree
// (ERESOLVE), pnpm, yarn, and bun warn, and the package then runs against
// a peer it does not support: @vitest/coverage-v8 4.0.18 asks for vitest
// 4.0.18 exactly, so a project on vitest ^3.2.4 must update vitest first.
//
// Each Blocker's Minimum is the peer range as the version states it, such
// as "4.0.18" or "^4.0.0", not a ">=" bound: a declaration clears it when
// a version it moves to matches the range.
//
// The peer range counts under every package manager, whether it refuses
// the tree or only warns: it is the version's own statement of what it
// works with. What the project's configuration accepts does not block
// (peerRules): no peer under npm's legacy-peer-deps, and under pnpm the
// peers allowAny names and the versions allowedVersions names.
//
// A peer the version marks optional (peerDependenciesMeta) counts too: the
// project declares it, so it is installed, and npm refuses one that does not
// match like any other. A package the project only declares as a peer itself
// does not count (its consumer provides it), nor a declaration that is not a
// registry range. A
// declaration whose installed version satisfies the peer does not block,
// nor one whose range allows a published version that does, since an
// install inside the range can take it.
//
// The reverse counts too (peerLimits): a declaration whose installed
// version's peer range the move leaves.
//
// So does a package no project declares, where the tool's install fails over
// its peers (lockedBlockers).
//
// Without a lockfile an install takes the newest version the written range
// allows, not to (landsOn), so that version's peers count as well where the
// project is already past them: ^8.1.11 brings in
// @storybook/addon-essentials 8.6.14, which asks for storybook ^8.6.14, and
// the project is on storybook 11.
//
// It reads the package documents Assess fetched, from memory, with the
// configuration Assess read: a version or peer whose document is not
// cached has no blockers. It makes no request and runs no token helper.
func (a *Adapter) Blockers(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" {
		return nil
	}
	d := project.Dependencies[dep]
	if d.Source == "" {
		return nil
	}
	cfg := a.client.projectConfig(project)
	rules := cfg.peers
	if rules.legacy {
		return nil
	}
	out := a.peerBlockers(cfg, project, d, to.Version)
	out = append(out, a.peerLimits(cfg, project, dep, to.Version)...)
	return append(out, a.lockedBlockers(cfg, project, dep, to.Version)...)
}

var _ ecosystem.AddLimiter = (*Adapter)(nil)

// AddLimits are the Blockers of a new declaration of name at version, as
// AddDependency writes it: of the version an install takes for it, where no
// lockfile records version (landsOn). They are Tolerated under a tool that
// only warns of an unmet peer (peerRules.refused). It reads only documents
// Assess and Package fetched, and returns the declared peers it has none of.
// For a name the project declares, that declaration moves to version, and what
// may stand in its way is read (readPeers, readPeerDocs).
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, _ string, _ bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	cfg := a.client.projectConfig(project)
	spec := a.client.savePrefix(project) + version
	d := ecosystem.Dependency{Name: name, Spec: spec, EffectiveSpec: spec, Source: declaredRegistry(project, cfg, name)}
	at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
		return d.Name == name && d.Role != ecosystem.RolePeer && d.Source != ""
	})
	declared := at >= 0
	if declared {
		d = project.Dependencies[at]
	} else {
		at = len(project.Dependencies)
		project.Dependencies = append(slices.Clip(project.Dependencies), d)
	}
	doc := a.cachedDocFor(cfg, d.Source, name)
	if doc == nil {
		return nil, nil
	}
	lands := landsOn(cfg, project, d, doc, version)
	var failed []ecosystem.ReadFailure
	if declared && cfg.peers.refused && !cfg.peers.legacy {
		failed = a.readPeers(ctx, cfg, project, name, version, doc.Versions[lands].PeerDependencies.strings())
	}
	if a.failsOverLocked(cfg, project) {
		moved := a.declaredVersions(cfg, project)
		moved[name] = lands
		a.readPeerDocs(ctx, cfg, project, map[string]bool{}, moved)
	}
	out := a.Blockers(project, at, ecosystem.PublishedVersion{Version: lands})
	for i := range out {
		out[i].Tolerated = !cfg.peers.refused
	}
	if declared && !cfg.peers.refused {
		return out, nil // what is not read could only be tolerated
	}
	unread := failed
	peers := doc.Versions[lands].PeerDependencies.strings()
	for _, peer := range slices.Sorted(maps.Keys(peers)) {
		i := peerDeclaration(project, peer)
		known := slices.ContainsFunc(unread, func(f ecosystem.ReadFailure) bool { return f.Name == peer })
		if i >= 0 && !known && !cfg.peers.accepts(peer) && a.cachedDocFor(cfg, project.Dependencies[i].Source, peer) == nil {
			unread = append(unread, ecosystem.ReadFailure{Name: peer, Err: errNoDocument})
		}
	}
	return out, unread
}

// readPeers fetches the documents not read yet that say whether name can move
// to version: those of the declared packages among peers, which version asks
// for, and of the ones that ask for name. The lockfile says which do, and with
// what range; without one it is any declared package. It returns those whose
// registry gave none.
func (a *Adapter) readPeers(ctx context.Context, cfg *registryConfig, project ecosystem.Project, name, version string, peers map[string]string) []ecosystem.ReadFailure {
	asks, locked := lockedAsks(project, name, version)
	var names []string
	for _, d := range project.Dependencies {
		_, peer := peers[d.Name]
		if d.Name == name || d.Role == ecosystem.RolePeer || d.Source == "" || slices.Contains(names, d.Name) ||
			!(peer && !cfg.peers.accepts(d.Name)) && (locked && !asks[d.Name] || cfg.peers.accepts(name)) ||
			a.cachedDocFor(cfg, d.Source, d.Name) != nil {
			continue
		}
		names = append(names, d.Name)
	}
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, other := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = a.client.packument(ctx, cfg, declaredRegistry(project, cfg, other), other, false)
		}()
	}
	wg.Wait()
	var failed []ecosystem.ReadFailure
	for i, err := range errs {
		if err != nil && ctx.Err() == nil {
			failed = append(failed, ecosystem.ReadFailure{Name: names[i], Err: err})
		}
	}
	return failed
}

// lockedAsks are the packages of project's lockfile with a peer range for name
// that version does not match, or one the lockfile does not record. ok is
// false when there is no lockfile to tell.
func lockedAsks(project ecosystem.Project, name, version string) (asks map[string]bool, ok bool) {
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return nil, false
	}
	r, err := openLockGraph(data, project)
	if err != nil {
		return nil, false
	}
	direct, err := r.roots(project)
	if err != nil {
		return nil, false
	}
	r.needs = map[int][]need{}
	r.walk(direct)
	asks = map[string]bool{}
	for from, needs := range r.needs {
		for _, n := range needs {
			if n.peer && n.name == name && (n.spec == "" || !satisfiesRange(n.spec, version)) {
				asks[r.graph.Nodes[from].Name] = true
			}
		}
	}
	return asks, true
}

var errNoDocument = errors.New("its registry gave no answer")

// peerBlockers are Blockers' declarations whose version to's peers ask to
// move.
func (a *Adapter) peerBlockers(cfg *registryConfig, project ecosystem.Project, d ecosystem.Dependency, to string) []ecosystem.Blocker {
	rules := cfg.peers
	doc := a.cachedDocFor(cfg, d.Source, d.Name)
	if doc == nil {
		return nil
	}
	var out []ecosystem.Blocker
	// ask adds what version's peers ask for. For the version an install
	// lands on instead of to, that is only what the project is past.
	ask := func(raw string, landed bool) {
		version, ok := doc.Versions[raw]
		peers := version.PeerDependencies.strings()
		if !ok || len(peers) == 0 {
			return
		}
		for _, name := range slices.Sorted(maps.Keys(peers)) {
			if name == d.Name || rules.accepts(name) {
				continue
			}
			peer := peers[name]
			stated, err := npmsemver.ParseRangeLoose(peer)
			if err != nil {
				continue
			}
			want := append([]npmsemver.Range{stated}, rules.allowedFor(d.Name, raw, name)...)
			at := peerDeclaration(project, name)
			if at < 0 || slices.ContainsFunc(out, func(b ecosystem.Blocker) bool { return b.Dep == at }) {
				continue
			}
			decl := project.Dependencies[at]
			peerDoc := a.cachedDocFor(cfg, decl.Source, decl.Name)
			if peerDoc == nil {
				continue
			}
			installed := cfg.installs(peerDoc, decl)
			if v, err := npmsemver.Parse(installed); err == nil && anySatisfies(want, v) || allowsSatisfying(peerDoc, decl.EffectiveSpec, want) ||
				landed && !outgrown(peerDoc, installed, want) {
				continue
			}
			out = append(out, ecosystem.Blocker{Dep: at, Requested: decl.Spec, Minimum: peer})
		}
	}
	ask(to, false)
	if lands := landsOn(cfg, project, d, doc, to); lands != to {
		ask(lands, true)
	}
	return out
}

// peerLimits are the declarations of project whose installed version, or
// the version an install takes where no lockfile has one, caps
// a move of its declaration dep to to: the installed version's peer range
// for the package, which to does not match ("vitest": "^3.2.0" in
// @vitest/ui 3.2.4 caps vitest at 3.x). npm refuses that tree too.
//
// Each comes with the oldest newer version of the declaration whose peer
// range to matches, as Minimum (">=4.0.18"), or with Limit, the peer
// range, when no published version has one. The rules of Blockers apply:
// a peer the configuration accepts, a declaration without a cached
// document, and one whose range allows a published version that lifts the
// cap do not block.
func (a *Adapter) peerLimits(cfg *registryConfig, project ecosystem.Project, dep int, to string) []ecosystem.Blocker {
	name := project.Dependencies[dep].Name
	target, err := npmsemver.Parse(to)
	if err != nil || cfg.peers.accepts(name) {
		return nil
	}
	// admits reports whether a version of parent works with target.
	admits := func(parent string, ask peerAsk) bool {
		return !ask.asks || ask.want.Satisfies(target) || anySatisfies(cfg.peers.allowedFor(parent, ask.raw, name), target)
	}
	var out []ecosystem.Blocker
	seen := map[string]bool{name: true}
	for i, other := range project.Dependencies {
		if seen[other.Name] || other.Role == ecosystem.RolePeer || other.Source == "" {
			continue
		}
		seen[other.Name] = true
		doc := a.cachedDocFor(cfg, other.Source, other.Name)
		if doc == nil {
			continue
		}
		asks := doc.peerAsks(name)
		if asks == nil {
			continue
		}
		at := cfg.installs(doc, other)
		now := slices.IndexFunc(asks, func(ask peerAsk) bool { return ask.raw == at })
		if now < 0 || admits(other.Name, asks[now]) {
			continue
		}
		installed := asks[now].version
		var lifts []npmsemver.Version // newest first
		for _, ask := range asks {
			if npmsemver.Compare(ask.version, installed) <= 0 {
				break
			}
			if ask.version.IsPrerelease() && !installed.IsPrerelease() || !admits(other.Name, ask) {
				continue
			}
			lifts = append(lifts, ask.version)
		}
		if spec, err := npmsemver.ParseRangeLoose(other.EffectiveSpec); err == nil && slices.ContainsFunc(lifts, spec.Satisfies) {
			continue // an install inside the range can take it
		}
		b := ecosystem.Blocker{Dep: i, Requested: other.Spec, Limit: name + " " + asks[now].stated}
		if len(lifts) > 0 {
			b.Minimum, b.Limit = ">="+lifts[len(lifts)-1].String(), ""
		}
		out = append(out, b)
	}
	return out
}

// newestIn is the version of doc an install takes for spec: the latest
// dist-tag when spec allows it, else the newest it allows, of those through
// lets by when it is set.
func newestIn(doc *packument, spec string, through func(string) bool) string {
	r, err := npmsemver.ParseRangeLoose(spec)
	if err != nil {
		return doc.DistTags[spec]
	}
	if latest, err := npmsemver.Parse(doc.DistTags["latest"]); err == nil && r.Satisfies(latest) && (through == nil || through(doc.DistTags["latest"])) {
		return doc.DistTags["latest"]
	}
	for _, v := range doc.newestFirst() {
		if r.Satisfies(v.version) && (through == nil || through(v.raw)) {
			return v.raw
		}
	}
	return ""
}

var _ ecosystem.PeerBlockers = (*Adapter)(nil)

// BlockersArePeers marks Blockers as what packages state of one another
// (ecosystem.PeerBlockers).
func (*Adapter) BlockersArePeers() {}

// peerDeclaration is the index of project's one declaration of name that
// installs it from a registry range: not a peer of its own, and not a
// workspace link, alias, or other spec Matches cannot read. -1 when there
// is none, or several that ask for different ranges.
func peerDeclaration(project ecosystem.Project, name string) int {
	at := -1
	for i, d := range project.Dependencies {
		if d.Name != name || d.Role == ecosystem.RolePeer || d.Source == "" {
			continue
		}
		if _, err := npmsemver.ParseRangeLoose(d.EffectiveSpec); err != nil {
			continue
		}
		if at >= 0 && project.Dependencies[at].EffectiveSpec != d.EffectiveSpec {
			return -1
		}
		if at < 0 {
			at = i
		}
	}
	return at
}

// anySatisfies reports whether v matches one of ranges.
func anySatisfies(ranges []npmsemver.Range, v npmsemver.Version) bool {
	for _, r := range ranges {
		if r.Satisfies(v) {
			return true
		}
	}
	return false
}

// allowsSatisfying reports whether a published version of doc's package
// matches both spec, a declaration's range, and one of want, the ranges
// of a peer that count as matching.
func allowsSatisfying(doc *packument, spec string, want []npmsemver.Range) bool {
	r, err := npmsemver.ParseRangeLoose(spec)
	return err == nil && slices.ContainsFunc(doc.newestFirst(), func(v indexedVersion) bool {
		return anySatisfies(want, v.version) && r.Satisfies(v.version)
	})
}

// cachedDocFor is the document Assess fetched for name from registry,
// with the credential cfg gives it, or nil. It does not run a token
// helper that has not run yet: a document fetched with one was fetched
// after it ran.
func (a *Adapter) cachedDocFor(cfg *registryConfig, registry, name string) *packument {
	static, helper := cfg.credential(registry, name)
	auth := static
	if helper != nil {
		helper.mu.Lock()
		done, result := helper.done, helper.result
		helper.mu.Unlock()
		if !done {
			return nil
		}
		auth = result
	}
	return a.client.cachedDoc(registry, auth, name)
}
