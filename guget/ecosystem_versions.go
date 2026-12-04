package main

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// ecoVersions is what guget offers for one dependency of an ecosystem other
// than NuGet. The TUI's rows and keys and the CLI's list and update read it
// from here, so both offer the same versions.
type ecoVersions struct {
	// current is the version the dependency is at: the installed version,
	// or the spec's own version when that is newer (the lockfile is behind).
	current string
	// update is what u (and update --latest) writes: updates.Choose's
	// update under the update-target policy, which stays within the spec
	// unless the ecosystem's specs name one exact version (LibMan, Maven).
	// stable is what a (and update --latest-stable) writes when newer
	// still: the latest stable version (npm: no newer than the latest
	// dist-tag), outside the spec's range or past what the project's
	// platforms can use.
	update, stable string
	// target is the first version offered: update, or the version the spec
	// allows when it is not newer than current.
	target string
	stale  bool // the lockfile resolves an older version than the spec asks
	// offer is updates.Choose's result the versions above come from; zero
	// until the first assessment answers.
	offer updates.Offer
}

// lockfileBehind reports whether dep's lockfile resolves an older version
// than its manifest now asks for, and that requested version: the one the
// next lockfile update installs at the least. An update guget wrote and an
// edit made elsewhere look the same here.
func lockfileBehind(dep ecosystem.Dependency, v ecosystem.Versioning) (requested string, behind bool) {
	if dep.Role == ecosystem.RoleVendored || dep.Resolved == "" {
		return "", false // vendored files are the version
	}
	floor := v.Floor(dep.EffectiveSpec)
	if floor == "" || !ecosystem.Newer(v, floor, dep.Resolved) {
		return "", false
	}
	return floor, true
}

// assessRequested asks adapter about projects, as adapter.Assess does, but
// describes the version each manifest asks for. NuGet's status follows the
// requested version before restore, and so does every other ecosystem's: a
// dependency whose lockfile is behind is assessed at the requested version,
// so its row is not called vulnerable for a version an update has already
// left. installed[i][j] holds the advisories of the version still in the
// lockfile for such a dependency, and is nil for every other.
//
// The requested version is assessed itself. An advisory of the installed
// version cannot be carried over by its fixed version: an advisory can have
// several vulnerable ranges, and one that only affects newer versions is
// not in the installed version's list at all.
func assessRequested(ctx context.Context, adapter ecosystem.Adapter, projects []ecosystem.Project) (assessments [][]ecosystem.Assessment, installed [][][]ecosystem.Advisory) {
	v := adapter.Versioning()
	asked := make([]ecosystem.Project, len(projects))
	var behindProjects []ecosystem.Project
	var behindAt [][2]int // each dependency of behindProjects, as project and index
	for i, project := range projects {
		asked[i] = project
		var behind []ecosystem.Dependency
		for j, dep := range project.Dependencies {
			requested, ok := lockfileBehind(dep, v)
			if !ok {
				continue
			}
			if behind == nil {
				asked[i].Dependencies = append([]ecosystem.Dependency(nil), project.Dependencies...)
			}
			asked[i].Dependencies[j].Resolved = requested
			behind = append(behind, dep)
			behindAt = append(behindAt, [2]int{i, j})
		}
		if behind != nil {
			only := project
			only.Dependencies = behind
			behindProjects = append(behindProjects, only)
		}
	}
	assessments = adapter.Assess(ctx, asked)
	if len(behindProjects) == 0 {
		return assessments, nil
	}
	installed = make([][][]ecosystem.Advisory, len(projects))
	for i, project := range projects {
		installed[i] = make([][]ecosystem.Advisory, len(project.Dependencies))
	}
	at := 0
	for _, result := range padAssessments(adapter.Assess(ctx, behindProjects), behindProjects) {
		for _, a := range result {
			i, j := behindAt[at][0], behindAt[at][1]
			at++
			if a.Err == "" && a.AdvisoryErr == "" {
				installed[i][j] = a.Advisories
			}
		}
	}
	return assessments, installed
}

// padAssessments gives every dependency of projects an assessment, empty
// where the adapter returned none.
func padAssessments(results [][]ecosystem.Assessment, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		if i < len(results) {
			copy(out[i], results[i])
		}
	}
	return out
}

// computeEcoVersions works out dep's versions under the update-target
// policy from updates.Choose over its assessments: one for a project's row,
// or one per project for an All Projects row that merges the same
// declaration (same spec, resolved version, and source) in several
// projects. Only current is known while the first assessment is missing or
// failed; later ones that are missing or failed are left out.
func computeEcoVersions(dep ecosystem.Dependency, assessments []*ecosystem.Assessment, v ecosystem.Versioning, info ecosystem.Info, policy UpdateTarget) ecoVersions {
	var r ecoVersions
	versionNewer := func(a, b string) bool { return ecosystem.Newer(v, a, b) }
	floor := updates.Floor{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned}
	if dep.Role == ecosystem.RoleVendored {
		// The files are the version, and no spec limits a move.
		floor.Spec = ""
	}
	r.current = dep.Resolved
	if requested, behind := lockfileBehind(dep, v); behind {
		r.stale, r.current = true, requested
	} else if r.current == "" && dep.Role != ecosystem.RoleVendored {
		r.current = v.Floor(dep.EffectiveSpec)
	}
	floor.Version = r.current
	if len(assessments) == 0 || assessments[0] == nil || assessments[0].Err != "" {
		return r
	}
	in := updates.Input{
		V:           v,
		Versions:    commonVersions(v, assessments),
		Floors:      []updates.Floor{floor},
		PastSpec:    info.UpdatePastSpec,
		Recommended: recommendedOf(v, assessments),
	}
	o := updates.Choose(in, policy)
	r.offer = o
	if r.current == "" && floor.Spec == "" {
		// Nothing to compare: vendored files that name no version, or a
		// declaration whose version comes from elsewhere (a BOM).
		return r
	}
	if o.Candidate != "" && (r.current == "" || !versionNewer(r.current, o.Candidate)) {
		r.target = o.Candidate
	}
	if r.current != "" {
		// A spec with no version of its own ("*") has nothing to be newer
		// than.
		r.update = o.Update
	}
	best := r.current
	if r.target != "" && (best == "" || versionNewer(r.target, best)) {
		best = r.target
	}
	// a writes the latest when it is newer still: outside the spec's
	// range, or past what the project's platforms can use. Under the
	// stable policy u already writes it.
	if o.LatestUpdate != "" && best != "" && versionNewer(o.LatestUpdate, best) {
		r.stable = o.LatestUpdate
	}
	return r
}

// commonVersions is the version list Choose works over for a row's
// assessments, newest first: the one list, or for several the versions
// every list has, Unlisted when any list says so and with the worst
// compatibility of any project. Missing and failed assessments are left
// out.
func commonVersions(v ecosystem.Versioning, assessments []*ecosystem.Assessment) []ecosystem.PublishedVersion {
	var lists [][]ecosystem.PublishedVersion
	for _, a := range assessments {
		if a == nil || a.Err != "" {
			continue
		}
		if len(lists) > 0 && sameList(lists[0], a.Versions) {
			continue // adapters share one list between projects
		}
		lists = append(lists, a.Versions)
	}
	if len(lists) <= 1 {
		if len(lists) == 0 {
			return nil
		}
		return lists[0]
	}
	out := make([]ecosystem.PublishedVersion, 0, len(lists[0]))
	for _, pv := range lists[0] {
		keep := true
		for _, other := range lists[1:] {
			match, ok := findVersion(v, other, pv.Version)
			if !ok {
				keep = false
				break
			}
			pv.Unlisted = pv.Unlisted || match.Unlisted
			pv.Compat = worseCompat(pv.Compat, match.Compat)
		}
		if keep {
			out = append(out, pv)
		}
	}
	return out
}

func sameList(a, b []ecosystem.PublishedVersion) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// findVersion finds version in list, by the ecosystem's equality where it
// can compare them and by spelling otherwise.
func findVersion(v ecosystem.Versioning, list []ecosystem.PublishedVersion, version string) (ecosystem.PublishedVersion, bool) {
	for _, pv := range list {
		if pv.Version == version {
			return pv, true
		}
	}
	for _, pv := range list {
		if c, ok := v.Compare(pv.Version, version); ok && c == 0 {
			return pv, true
		}
	}
	return ecosystem.PublishedVersion{}, false
}

// worseCompat is the less usable of two compatibilities; unknown counts as
// compatible.
func worseCompat(a, b ecosystem.Compatibility) ecosystem.Compatibility {
	rank := func(c ecosystem.Compatibility) int {
		switch c {
		case ecosystem.Incompatible:
			return 3
		case ecosystem.Fallback:
			return 2
		case ecosystem.Compatible:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// recommendedOf is the oldest of the assessments' Recommended pointers, so
// a merged row's latest is one every project's registry recommends.
func recommendedOf(v ecosystem.Versioning, assessments []*ecosystem.Assessment) string {
	out := ""
	for _, a := range assessments {
		if a == nil || a.Err != "" || a.Recommended == "" {
			continue
		}
		if out == "" || ecosystem.Newer(v, out, a.Recommended) {
			out = a.Recommended
		}
	}
	return out
}

// ecoUpdateTarget is what u writes for one row, the newest version its spec
// allows, or with useStable (a) the latest when that is newer still. It is
// empty when the target is not newer than what the row is at.
func ecoUpdateTarget(r *ecoRow, useStable bool) string {
	target := r.update
	if useStable && r.stable != "" {
		target = r.stable
	}
	if target == "" || (r.current != "" && !ecosystem.Newer(r.versioning(), target, r.current)) {
		return ""
	}
	return target
}
