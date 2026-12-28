package cargo

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// wantedFor is the newest version r lists that spec matches and the
// package manager would pick: what u offers inside the spec.
func wantedFor(spec string, r ecosystem.Assessment) string {
	return ecosystem.NewestMatching(Versioning{}, spec, r.Versions)
}

// latestFor is the latest stable version of r: the newest listed one,
// never past r.Recommended.
func latestFor(r ecosystem.Assessment) string {
	return updates.Choose(updates.Input{V: Versioning{}, Versions: r.Versions, Recommended: r.Recommended}, updates.Stable).Latest
}

// offeredLatest is the latest stable version for dep: latestFor, with dep's
// version or spec as the floor, so that a prerelease follows prereleases.
func offeredLatest(dep ecosystem.Dependency, r ecosystem.Assessment) string {
	return updates.Choose(updates.Input{
		V:           Versioning{},
		Versions:    r.Versions,
		Floors:      []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned}},
		Recommended: r.Recommended,
	}, updates.Stable).Latest
}
