package npm

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// landsOn is the version an install takes once an update has moved
// project's declaration d to to. A lockfile records to; without one, or with
// one left behind, it is the newest version the written range allows.
func landsOn(cfg *registryConfig, project ecosystem.Project, d ecosystem.Dependency, doc *packument, to string) string {
	if lands := cfg.takes(doc, d.Name, writtenSpec(d, to)); lands != "" && lands != to && !recordsMoves(project) {
		return lands
	}
	return to
}

// recordsMoves reports whether project has a lockfile that an update can
// write its versions to. One that package.json has moved past was left to
// restore, and so is what comes next: the tool then resolves the ranges.
func recordsMoves(project ecosystem.Project) bool {
	return project.Lockfile != "" && !slices.ContainsFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
		return d.Role != ecosystem.RolePeer && d.Resolved != "" && behind(d)
	})
}

// behind reports whether the version locked for d is older than any its
// declaration allows.
func behind(d ecosystem.Dependency) bool {
	v := Versioning{}
	return ecosystem.Newer(v, v.Floor(d.EffectiveSpec), d.Resolved)
}

// takes is the version of doc, the document of name, that an install with
// no version locked takes for spec, past those a release-age gate keeps out.
func (cfg *registryConfig) takes(doc *packument, name, spec string) string {
	through := cfg.through(doc, name)
	if through == nil {
		return doc.taken(spec, "", nil)
	}
	gate := cfg.gateFor(name)
	return doc.taken(spec, gate.min.String()+" "+strings.Join(gate.exclude, " "), through)
}

// through reports which versions of doc, the document of name, a
// release-age gate lets an install take; nil when none holds any back.
func (cfg *registryConfig) through(doc *packument, name string) func(string) bool {
	gate := cfg.gateFor(name)
	if gate == nil {
		return nil
	}
	return gateFilter(doc, name, gate, timeNow())
}

// installs is the version of d an install takes now: the one locked, unless
// package.json has moved past it, or with none what the range brings in.
func (cfg *registryConfig) installs(doc *packument, d ecosystem.Dependency) string {
	if d.Resolved != "" && !behind(d) {
		return d.Resolved
	}
	return cmp.Or(cfg.takes(doc, d.Name, d.EffectiveSpec), d.Resolved)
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
	past := !recordsMoves(project)
	through := cfg.through(r.doc, r.dep.Name)
	if through == nil {
		through = func(string) bool { return true }
	}
	latest := -1
	for i, v := range all {
		if v.raw == r.doc.DistTags["latest"] && through(v.raw) {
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
		for next < own && !(takes.Satisfies(all[next].version) && through(all[next].raw)) {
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
