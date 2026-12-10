package npm

import (
	"slices"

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
// A peer the version marks optional (peerDependenciesMeta) does not count,
// nor a package the project only declares as a peer itself (its consumer
// provides it), nor a declaration that is not a registry range. A
// declaration whose installed version satisfies the peer does not block,
// nor one whose range allows a published version that does, since an
// install inside the range can take it.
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
	doc := a.cachedDocFor(cfg, d.Source, d.Name)
	if doc == nil {
		return nil
	}
	version, ok := doc.Versions[to.Version]
	if !ok || len(version.PeerDependencies) == 0 {
		return nil
	}
	names := make([]string, 0, len(version.PeerDependencies))
	for name := range version.PeerDependencies {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []ecosystem.Blocker
	for _, name := range names {
		if name == d.Name || version.PeerDependenciesMeta[name].Optional || rules.accepts(name) {
			continue
		}
		peer := version.PeerDependencies[name]
		stated, err := npmsemver.ParseRangeLoose(peer)
		if err != nil {
			continue
		}
		want := append([]npmsemver.Range{stated}, rules.allowedFor(d.Name, to.Version, name)...)
		at := peerDeclaration(project, name)
		if at < 0 {
			continue
		}
		decl := project.Dependencies[at]
		if decl.Resolved != "" {
			if v, err := npmsemver.Parse(decl.Resolved); err == nil && anySatisfies(want, v) {
				continue
			}
		}
		peerDoc := a.cachedDocFor(cfg, decl.Source, decl.Name)
		if peerDoc == nil || allowsSatisfying(peerDoc, decl.EffectiveSpec, want) {
			continue
		}
		out = append(out, ecosystem.Blocker{Dep: at, Requested: decl.Spec, Minimum: peer})
	}
	return out
}

var _ ecosystem.UpdateBlockers = (*Adapter)(nil)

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
	for raw := range doc.Versions {
		v, err := npmsemver.Parse(raw)
		if err != nil || !anySatisfies(want, v) {
			continue
		}
		if m, ok := (Versioning{}).Matches(spec, raw); ok && m {
			return true
		}
	}
	return false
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
