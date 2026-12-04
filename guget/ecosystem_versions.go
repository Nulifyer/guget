package main

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// ecoVersions is what guget offers for one dependency of an ecosystem other
// than NuGet. The TUI's rows and keys and the CLI's list and update read it
// from here, so both offer the same versions.
type ecoVersions struct {
	// current is the version the dependency is at: the installed version,
	// or the spec's own version when that is newer (the lockfile is behind).
	current string
	// update is what u (and update --latest) writes: the newest version the
	// spec allows, or for an exact version (LibMan) the latest; under the
	// stable update target, the latest. stable is what a (and update
	// --latest-stable) writes when newer still: the latest, outside the
	// spec's range.
	update, stable string
	// target is the first version offered: update, or the version the spec
	// allows when it is not newer than current.
	target string
	stale  bool // the lockfile resolves an older version than the spec asks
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

// computeEcoVersions works out dep's versions from its assessment (nil or
// failed: only current is known) under the update-target policy.
func computeEcoVersions(dep ecosystem.Dependency, a *ecosystem.Assessment, v ecosystem.Versioning, policy UpdateTarget) ecoVersions {
	var r ecoVersions
	versionNewer := func(a, b string) bool { return ecosystem.Newer(v, a, b) }
	floor := v.Floor(dep.EffectiveSpec)
	if dep.Role == ecosystem.RoleVendored {
		floor = dep.Resolved // the files are the version
	}
	r.current = dep.Resolved
	if requested, behind := lockfileBehind(dep, v); behind {
		r.stale, r.current = true, requested
	} else if floor != "" && r.current == "" {
		r.current = floor
	}
	if a == nil || a.Err != "" {
		return r
	}
	candidate := a.Wanted
	if candidate == "" && floor != "" {
		candidate = a.Latest // an exact version: LibMan, or npm without a range
	}
	if candidate != "" && (r.current == "" || !versionNewer(r.current, candidate)) {
		r.target = candidate
		if r.current != "" && versionNewer(candidate, r.current) {
			r.update = candidate
		}
	}
	best := r.current
	if r.target != "" && (best == "" || versionNewer(r.target, best)) {
		best = r.target
	}
	if a.Latest != "" && best != "" && versionNewer(a.Latest, best) {
		r.stable = a.Latest
	}
	// The stable update target moves past the declared range, as a does.
	// compatible and compatible-stable both stay within it: the range is
	// what the project declares it is compatible with.
	if policy == UpdateTargetStable && r.stable != "" {
		r.update, r.target, r.stable = r.stable, r.stable, ""
	}
	return r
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
