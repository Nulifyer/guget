package model

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// VersionDefinition identifies the definition dep takes its version from
// when other packages can take theirs from it too: a property, or a
// version of a Gradle catalog. It is empty for every other declaration.
func VersionDefinition(id ecosystem.ID, dep ecosystem.Dependency) string {
	if dep.VersionRef == "" || dep.VersionOwner == "" || dep.Via != ecosystem.ViaProperty && dep.Via != ecosystem.ViaCatalog {
		return ""
	}
	ref := dep.VersionRef
	if id == ecosystem.NuGet {
		ref = strings.ToLower(ref) // MSBuild property names ignore case
	}
	return string(id) + "\x00" + dep.VersionOwner + "\x00" + string(dep.Via) + "\x00" + ref
}

// SharedMove is what becomes of one move of a bulk update whose package
// takes its version from a definition other packages use.
type SharedMove struct {
	// To is the version the definition gets, and With the package that
	// keeps it below the move's own version; With is empty when the move
	// goes where it was going.
	To, With string
	// Held is why the move stays, or nil.
	Held *Blocker
}

// SettleShared gives the moves of refs[i] to to[i] that write one version
// definition, such as a Maven property, one version: the newest that every
// package taking its version from it in ws has released and its project can
// use, by pick, and none past what a move was going to. With none, or when
// one of the packages could not be checked, those moves stay.
func SettleShared(ws *Workspace, refs []Ref, to []string, policy updates.Policy, pick UpdatePick) []SharedMove {
	moves := make([]SharedMove, len(refs))
	groups := map[string][]int{}
	var order []string
	for i, ref := range refs {
		moves[i].To = to[i]
		key := VersionDefinition(ref.Project.Ecosystem, ref.Dependency())
		if key == "" {
			continue
		}
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	if len(order) == 0 {
		return moves
	}
	users := map[string][]Ref{}
	for _, p := range ws.Projects {
		for i, dep := range p.Dependencies {
			key := VersionDefinition(p.Ecosystem, dep)
			if groups[key] != nil && FromRegistry(dep) && dep.Role != ecosystem.RoleVendored && dep.Role != ecosystem.RoleIndirect {
				users[key] = append(users[key], Ref{Project: p, Dep: i})
			}
		}
	}
	for _, key := range order {
		settleDefinition(refs, groups[key], users[key], to, policy, pick, moves)
	}
	return moves
}

// WithSharers is refs[i] to to[i] and, after them, the declarations of
// other packages in ws that take their version from a definition one of
// refs does, each to that one's version: writing the definition moves them
// too, so what they need counts, whether or not the run chose them.
func WithSharers(ws *Workspace, refs []Ref, to []string) ([]Ref, []string) {
	moves := map[string][]int{}
	for i, ref := range refs {
		if key := VersionDefinition(ref.Project.Ecosystem, ref.Dependency()); key != "" {
			moves[key] = append(moves[key], i)
		}
	}
	if len(moves) == 0 {
		return refs, to
	}
	allRefs, allTo := slices.Clone(refs), slices.Clone(to)
	for _, p := range ws.Projects {
		for i, dep := range p.Dependencies {
			members := moves[VersionDefinition(p.Ecosystem, dep)]
			if len(members) == 0 || !FromRegistry(dep) || dep.Role == ecosystem.RoleVendored || dep.Role == ecosystem.RoleIndirect ||
				slices.ContainsFunc(members, func(m int) bool { return SamePackage(p.Ecosystem, refs[m].Dependency().Name, dep.Name) }) {
				continue
			}
			allRefs, allTo = append(allRefs, Ref{Project: p, Dep: i}), append(allTo, to[members[0]])
		}
	}
	return allRefs, allTo
}

// settleDefinition settles members, the moves writing one definition, with
// users, every declaration taking its version from it.
func settleDefinition(refs []Ref, members []int, users []Ref, to []string, policy updates.Policy, pick UpdatePick, moves []SharedMove) {
	first := refs[members[0]]
	id, v := first.Project.Ecosystem, first.Project.Adapter.Versioning()
	name := func(ref Ref) string { return ref.Dependency().Name }
	if !slices.ContainsFunc(users, func(u Ref) bool { return !SamePackage(id, name(u), name(first)) }) {
		return // one package: ChooseUpdate gave it one version
	}
	// oldest is the least any of the moves goes to.
	oldest := to[members[0]]
	for _, i := range members {
		if ecosystem.Newer(v, oldest, to[i]) {
			oldest = to[i]
		}
	}
	usable := func(u Ref, version string) bool {
		return spells(u, version) && canTake(u, cmp.Or(u.Project.Policy, policy), version)
	}
	takes := func(version string) bool {
		return !slices.ContainsFunc(users, func(u Ref) bool { return !usable(u, version) })
	}
	target := ""
	if takes(oldest) {
		target = oldest
	} else if !slices.ContainsFunc(users, func(u Ref) bool { a := u.Assessment(); return a == nil || a.Err != "" }) {
		// The moves first: the row's own values are its first reference's.
		group := make([]Ref, 0, len(members)+len(users))
		for _, i := range members {
			group = append(group, refs[i])
		}
		target, _ = EntryTarget(spelledAlike(append(group, users...)), policy, pick)
		if target != "" && ecosystem.Newer(v, target, oldest) {
			target = ""
		}
	}
	for _, i := range members {
		if target != "" && target == to[i] {
			continue
		}
		// The package that lacks this move's version, or else any other.
		with := ""
		for _, u := range users {
			if SamePackage(id, name(u), name(refs[i])) {
				continue
			}
			if !usable(u, to[i]) {
				with = name(u)
				break
			}
			if with == "" {
				with = name(u)
			}
		}
		if target == "" {
			moves[i].Held = &Blocker{Name: with, Project: refs[i].Project.Manifest, Shares: true}
			continue
		}
		moves[i].To, moves[i].With = target, with
	}
}

// spells reports whether ref's package has a release spelled version.
// Different packages need the one spelling the definition holds: to Maven
// 2.23 and 2.23.0 are equal, but a repository has only the one published.
func spells(ref Ref, version string) bool {
	a := ref.Assessment()
	return a != nil && slices.ContainsFunc(a.Versions, func(pv ecosystem.PublishedVersion) bool { return pv.Version == version })
}

// spelledAlike is refs, each knowing only the versions that the packages of
// all of them spell alike.
func spelledAlike(refs []Ref) []Ref {
	counts := map[string]int{}
	for _, ref := range refs {
		seen := map[string]bool{}
		for _, pv := range ref.Assessment().Versions {
			if !seen[pv.Version] {
				seen[pv.Version] = true
				counts[pv.Version]++
			}
		}
	}
	out := make([]Ref, len(refs))
	for i, ref := range refs {
		project := *ref.Project
		project.Assessments = slices.Clone(project.Assessments)
		a := &project.Assessments[ref.Dep]
		a.Versions = slices.DeleteFunc(slices.Clone(a.Versions), func(pv ecosystem.PublishedVersion) bool { return counts[pv.Version] < len(refs) })
		if counts[a.Recommended] < len(refs) {
			a.Recommended = ""
		}
		out[i] = Ref{Project: &project, Dep: ref.Dep}
	}
	return out
}

// sharedNeeds makes the moves that write one version definition go
// together: when one stays, writing the others would move it all the same.
func sharedNeeds(refs []Ref, moves []BulkMove) {
	groups := map[string][]int{}
	for i, ref := range refs {
		if key := VersionDefinition(ref.Project.Ecosystem, ref.Dependency()); key != "" {
			groups[key] = append(groups[key], i)
		}
	}
	for _, members := range groups {
		for _, i := range members {
			for _, j := range members {
				if SamePackage(moves[i].Ecosystem, moves[i].Package, moves[j].Package) {
					continue
				}
				need := Blocker{Name: moves[j].Package, Requested: moves[j].At, Minimum: ">=" + moves[j].To, Project: refs[j].Project.Manifest}
				if !slices.Contains(moves[i].Needs, need) {
					moves[i].Needs = append(moves[i].Needs, need)
				}
			}
		}
	}
}
