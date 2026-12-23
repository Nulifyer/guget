package npm

import (
	"cmp"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// landsOn is the version an install takes once an update has moved
// project's declaration d to to. A lockfile records to; without one it is
// the newest version the written range allows. A release-age gate can keep
// that one out, so with a gate it is to as well.
func landsOn(cfg *registryConfig, project ecosystem.Project, d ecosystem.Dependency, doc *packument, to string) string {
	if !landsPast(cfg, project, d.Name) {
		return to
	}
	return cmp.Or(doc.taken(writtenSpec(d, to)), to)
}

// landsPast reports whether an install can take a newer version of name
// than the one an update writes.
func landsPast(cfg *registryConfig, project ecosystem.Project, name string) bool {
	return project.Lockfile == "" && (!cfg.gate.active() || cfg.gate.exempt(name, ""))
}

// writtenSpec is what d asks for once an update has moved it to to. A
// project as an update leaves it (model.Together) has EffectiveSpec at the
// one version, and Spec still as declared.
func writtenSpec(d ecosystem.Dependency, to string) string {
	if d.Via == "" {
		if spec, ok := (Versioning{}).Rewrite(d.Spec, to); ok {
			return spec
		}
	}
	if spec, ok := (Versioning{}).Rewrite(d.EffectiveSpec, to); ok {
		return spec
	}
	return to
}

// outgrown reports whether a package at version at is past every version
// that satisfies want, so that no update of it brings one.
func outgrown(doc *packument, at string, want []npmsemver.Range) bool {
	current, err := npmsemver.Parse(at)
	if err != nil {
		return false
	}
	for _, v := range doc.newestFirst() {
		if anySatisfies(want, v.version) {
			return npmsemver.Compare(v.version, current) < 0
		}
	}
	return false
}

// landings are landsOn for each of r.versions, as indexes in the
// document's versions, newest first. Moving to an older version never lands
// on a newer one, but for the latest tag, so one pass finds them all.
func (r *reach) landings(cfg *registryConfig, project ecosystem.Project) []int {
	out := make([]int, len(r.versions))
	all := r.doc.newestFirst()
	past := landsPast(cfg, project, r.dep.Name)
	latest := -1
	for i, v := range all {
		if v.raw == r.doc.DistTags["latest"] {
			latest = i
		}
	}
	own, next := 0, 0
	for i, v := range r.versions {
		for all[own].raw != v.raw { // both are newest first
			own++
		}
		out[i] = own
		if !past {
			continue
		}
		takes, err := npmsemver.ParseRangeLoose(writtenSpec(r.dep, v.raw))
		if err != nil {
			continue
		}
		if latest >= 0 && takes.Satisfies(all[latest].version) {
			out[i] = latest
			continue
		}
		for next < own && !takes.Satisfies(all[next].version) {
			next++
		}
		out[i] = next
	}
	return out
}

// dropOvershooting takes out the versions of r whose range brings in a
// version that needs a peer the project is already past.
func (r *reach) dropOvershooting(rules peerRules, peer *reach, lands []int) {
	asks := r.doc.peerAsks(peer.dep.Name)
	past := map[int]bool{}
	for i := range r.versions {
		ask := asks[lands[i]]
		if !ask.asks || ask.raw == r.versions[i].raw {
			continue
		}
		out, known := past[lands[i]]
		if !known {
			want := append([]npmsemver.Range{ask.want}, rules.allowedFor(r.dep.Name, ask.raw, peer.dep.Name)...)
			out = outgrown(peer.doc, peer.at, want) && !allowsSatisfying(peer.doc, peer.dep.EffectiveSpec, want)
			past[lands[i]] = out
		}
		r.versions[i].gone = r.versions[i].gone || out
	}
}
