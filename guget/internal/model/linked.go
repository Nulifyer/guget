package model

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// refTargets is what pick gives each of refs, the declarations of one
// package, when u moves them all: each reference's own version,
// except that projects linked by project references
// (ecosystem.Project.References) among refs share one. A group of linked
// projects takes the version pick gives their declarations together, the
// newest every one of them can use. When it gives none, each takes its own
// version, except a project that would then end newer than a project
// referencing it, which stays where it is: restore refuses that downgrade
// (NuGet's NU1605).
// A member that stays where it is counts as much as one that moves: the
// group's version is the newest all of them can use, whether or not it
// moves anyone, so a second update after the first changes nothing.
// A declaration guget cannot edit stays out of a group, and so do a pin
// and a hold with pinsStay (a bulk update, which never crosses a pin or a
// hold). Without pinsStay a pin moves on purpose (u after its question),
// and takes its group's version, and so does a hold that pick takes past
// it (u past it, after the question) when its form can follow: it
// is rewritten in its own form. A hold that stays inside itself stays out
// of the group. Whatever stays out caps the projects it references: none
// of them moves past the version it ends on.
// Declarations that take their version from one shared entry, such as a
// pnpm catalog's or a central package file's, end on one version, linked or
// not: writing it moves them all (entryTargets).
func refTargets(refs []Ref, policy updates.Policy, pick UpdatePick, pinsStay bool, rows rowMemo) refPlan {
	n := len(refs)
	p := ownTargets(refs, policy, pick, rows)
	if n < 2 {
		return p
	}
	targets := p.targets
	own := slices.Clone(targets)
	entries := entryGroups(refs)
	for _, members := range entries {
		entryTargets(refs, members, policy, pick, &p)
	}
	mine := slices.Clone(own)
	copy(own, targets)
	linkable := func(i int) bool {
		d := refs[i].Dependency()
		if d.Pinned {
			return d.Edit.Supported && !pinsStay
		}
		if d.Held && (pinsStay || own[i] == "") {
			return false
		}
		if d.Held {
			// Moved on purpose: past the hold, in a form that follows.
			crosses, spec := HoldCrossing(d, refs[i].Project.Adapter.Versioning(), own[i])
			if !crosses || spec == "" {
				return false
			}
		}
		return d.Edit.Supported && d.Role != ecosystem.RoleVendored
	}
	// references[i] are the indexes of the references whose projects
	// refs[i]'s project builds against.
	references := make([][]int, n)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	linked := false
	for i, a := range refs {
		for j, b := range refs {
			if i == j || a.Project == b.Project || !slices.Contains(a.Project.References, b.Project.Manifest) {
				continue
			}
			references[i] = append(references[i], j)
			if linkable(i) && linkable(j) {
				parent[find(i)] = find(j)
				linked = true
			}
		}
	}
	if linked {
		linkGroups(refs, policy, pick, find, references, own, &p)
	}
	// A levelled entry can leave a project below one it references, and a
	// capped project the others of its entry above it. Each only lowers.
	for lowered := true; lowered; {
		capByStayers(refs, policy, references, pinsStay, &p)
		lowered = false
		for _, members := range entries {
			lowered = levelEntry(refs, members, &p) || lowered
		}
	}
	for _, members := range entries {
		for _, i := range members {
			p.shared[i] = p.shared[i] || mine[i] != targets[i]
		}
	}
	return p
}

// ownTargets is what pick gives each of refs from its own row.
func ownTargets(refs []Ref, policy updates.Policy, pick UpdatePick, rows rowMemo) refPlan {
	n := len(refs)
	p := refPlan{targets: make([]string, n), loading: make([]bool, n), shared: make([]bool, n), capped: make([]int, n), group: make([]int, n)}
	for i, ref := range refs {
		p.targets[i], p.loading[i] = pick(rows.of(ref, policy))
		p.capped[i], p.group[i] = -1, -1
	}
	return p
}

// pickedTargets is refTargets for a pick of one version the user named
// (UpdateOptions.Exact): it goes into every declaration that is not at it.
// Writing an entry moves all that share it, those installed at the version
// already too.
func pickedTargets(refs []Ref, policy updates.Policy, pick UpdatePick, rows rowMemo) refPlan {
	p := ownTargets(refs, policy, pick, rows)
	for _, members := range entryGroups(refs) {
		at := slices.IndexFunc(members, func(i int) bool { return p.targets[i] != "" })
		if at < 0 {
			continue
		}
		for _, i := range members {
			p.targets[i] = p.targets[members[at]]
		}
	}
	return p
}

// entryGroups are the references of refs, the declarations of one package,
// that share their version entry with another project's, by index.
func entryGroups(refs []Ref) [][]int {
	var groups [][]int
	seen := make([]bool, len(refs))
	for i, a := range refs {
		if seen[i] {
			continue
		}
		members := []int{i}
		for j := i + 1; j < len(refs); j++ {
			if !seen[j] && SharesEntry(a, refs[j]) {
				seen[j] = true
				members = append(members, j)
			}
		}
		if len(members) > 1 {
			groups = append(groups, members)
		}
	}
	return groups
}

// SharesEntry reports whether a and b, declarations of one package in two
// projects, take their version from one entry of one file. The workspace's
// own entry and a declaration that inherits it can be in one project.
func SharesEntry(a, b Ref) bool {
	da, db := a.Dependency(), b.Dependency()
	return a.Project.Ecosystem == b.Project.Ecosystem && (a.Project.Manifest != b.Project.Manifest || inherits(a, b) || inherits(b, a)) && da.VersionOwner != "" && da.VersionOwner == db.VersionOwner &&
		da.EffectiveSpec == db.EffectiveSpec && (da.Condition == db.Condition || da.Via == ecosystem.ViaWorkspace || db.Via == ecosystem.ViaWorkspace) && sameEntry(a, b)
}

// EntryTarget is what pick gives refs, the declarations sharing one version
// entry, together: the newest version every one of their projects can use,
// or none.
func EntryTarget(refs []Ref, policy updates.Policy, pick UpdatePick) (target string, loading bool) {
	// One whose assessment failed says nothing about what it can use.
	assessed := slices.DeleteFunc(slices.Clone(refs), func(ref Ref) bool {
		a := ref.Assessment()
		return a != nil && a.Err != ""
	})
	if len(assessed) == 0 {
		return "", false
	}
	row := newRow(assessed, policy, false)
	if row.Offer.NoCommonVersion {
		return "", false
	}
	return pick(row)
}

// entryTargets gives members, which share an entry, its version where their
// own differ.
func entryTargets(refs []Ref, members []int, policy updates.Policy, pick UpdatePick, p *refPlan) {
	if slices.ContainsFunc(members, func(i int) bool { return p.loading[i] }) {
		for _, i := range members {
			p.loading[i] = true
		}
		return
	}
	if !slices.ContainsFunc(members, func(i int) bool { return p.targets[i] != p.targets[members[0]] }) {
		return
	}
	group := make([]Ref, len(members))
	for k, i := range members {
		group[k] = refs[i]
	}
	target, loading := EntryTarget(group, policy, pick)
	for _, i := range members {
		p.targets[i], p.loading[i] = target, loading
	}
}

// levelEntry keeps members, which share an entry, on one version once
// linked projects have changed what some of them end on: the oldest. It
// reports whether that changed one.
func levelEntry(refs []Ref, members []int, p *refPlan) (lowered bool) {
	v := refs[members[0]].Project.Adapter.Versioning()
	at := func(i int) string { return versionOf(resolvedDependency(refs[i]), v).current }
	oldest := ""
	for _, i := range members {
		final := p.targets[i]
		if final == "" {
			final = at(i)
		}
		if final == "" || p.loading[i] {
			return false
		}
		if oldest == "" || ecosystem.Newer(v, oldest, final) {
			oldest = final
		}
	}
	for _, i := range members {
		if p.targets[i] != "" && p.targets[i] != oldest {
			p.targets[i], lowered = "", true
			if ecosystem.Newer(v, oldest, at(i)) {
				p.targets[i] = oldest
			}
		}
	}
	return lowered
}

// refPlan is refTargets' answer: targets[i] is what refs[i] moves to,
// empty where it stays; loading[i] reports that pick found its row
// loading; shared[i] that its version is its group's rather than its own;
// capped[i] is the index of the reference whose project, referencing
// refs[i]'s, keeps it where it is or at the version that project ends on
// (targets[i]), or -1; group[i] is
// the index of the first reference of refs[i]'s group of linked
// references, or -1 when it is in none.
type refPlan struct {
	targets         []string
	loading, shared []bool
	capped, group   []int
}

// sharedBy reports whether at least two references of one linked group
// end on version: what "linked projects share" says. A reference that
// stays ends where it is.
func (p refPlan) sharedBy(refs []Ref, version string) bool {
	if len(refs) == 0 {
		return false
	}
	v := refs[0].Project.Adapter.Versioning()
	count := map[int]int{}
	for i, g := range p.group {
		if g < 0 {
			continue
		}
		final := p.targets[i]
		if final == "" {
			final = versionOf(resolvedDependency(refs[i]), v).current
		}
		if final != "" && sameVersion(v, final, version) {
			count[g]++
			if count[g] >= 2 {
				return true
			}
		}
	}
	return false
}

// linkGroups gives each group of linked references (find) one version.
func linkGroups(refs []Ref, policy updates.Policy, pick UpdatePick, find func(int) int, references [][]int, own []string, p *refPlan) {
	targets, loading, shared := p.targets, p.loading, p.shared
	groups := map[int][]int{}
	var order []int
	for i := range refs {
		root := find(i)
		if _, seen := groups[root]; !seen {
			order = append(order, root)
		}
		groups[root] = append(groups[root], i)
	}
	v := refs[0].Project.Adapter.Versioning()
	at := func(i int) string { return versionOf(resolvedDependency(refs[i]), v).current }
	for _, root := range order {
		members := groups[root]
		if len(members) < 2 || slices.ContainsFunc(members, func(i int) bool { return loading[i] }) {
			continue
		}
		for _, i := range members {
			p.group[i] = members[0]
		}
		group := make([]Ref, len(members))
		for k, i := range members {
			group[k] = refs[i]
		}
		row := newRow(group, policy, false)
		together := ""
		if !row.Offer.NoCommonVersion {
			together, _ = pick(row)
			if together == "" {
				// The pick moves no one: the group is at or past the
				// newest version all of them can use, or a member is
				// past it. That version still limits the others, so a
				// member already there keeps the rest at it.
				together = row.Offer.Candidate
			}
		}
		if together != "" {
			for _, i := range members {
				targets[i] = ""
				if current := at(i); current == "" || ecosystem.Newer(v, together, current) {
					targets[i] = together
				}
				shared[i] = own[i] != targets[i]
			}
			continue
		}
		// No one version: each its own, none newer than what a project
		// referencing it ends on.
		final := func(i int) string {
			if targets[i] != "" {
				return targets[i]
			}
			return at(i)
		}
		for changed := true; changed; {
			changed = false
			for _, a := range members {
				for _, b := range references[a] {
					if find(b) != root || targets[b] == "" || final(a) == "" || !ecosystem.Newer(v, final(b), final(a)) {
						continue
					}
					// Any version b could take below final(a) is one a
					// could take too, so the group would share it: b stays.
					targets[b] = ""
					shared[b] = true
					changed = true
				}
			}
		}
	}
}

// canTake reports whether ref's project can move to version: a listed
// version, which under the compatible policies its platforms can use.
func canTake(ref Ref, policy updates.Policy, version string) bool {
	a := ref.Assessment()
	if a == nil || a.Err != "" {
		return false
	}
	pv, ok := findVersion(ref.Project.Adapter.Versioning(), a.Versions, version)
	if !ok || pv.Unlisted {
		return false
	}
	return !updates.PolicyOrDefault(string(policy)).ChecksCompatibility() || !pv.Compat.Disqualifies()
}

// capByStayers keeps each reference from moving past the version a
// project referencing it ends on, when that project stays out of the
// update's moves: a declaration guget cannot edit, one still loading, one
// with nothing to move to (a hold u stays inside), and with pinsStay a pin
// or a hold it would cross. Restore would refuse the result (NuGet's
// NU1605: the referencing project's own version is lower than the one it
// gets through the reference). A capped reference moves up to that version
// when it can take it, and otherwise stays where it is; in turn, the ones
// it references may be capped too.
func capByStayers(refs []Ref, policy updates.Policy, references [][]int, pinsStay bool, p *refPlan) {
	v := refs[0].Project.Adapter.Versioning()
	// moving is the version refs[i] moves to, or "".
	moving := func(i int) string {
		d := refs[i].Dependency()
		target := p.targets[i]
		switch {
		case target == "", !d.Edit.Supported, d.Role == ecosystem.RoleVendored, p.loading[i]:
			return ""
		case !pinsStay:
			// Pins and holds move to their targets, after the question.
			return target
		case d.Pinned:
			return ""
		case d.Held:
			if crosses, _ := HoldCrossing(d, v, target); crosses {
				// As ChooseUpdate keeps a hold: the newest inside it.
				row := NewRow([]Ref{refs[i]}, policy)
				target = row.UpdateTo()
				if crosses, _ := HoldCrossing(d, v, target); crosses {
					return ""
				}
			}
		}
		return target
	}
	final := func(i int) string {
		if target := moving(i); target != "" {
			return target
		}
		return versionOf(resolvedDependency(refs[i]), v).current
	}
	for changed := true; changed; {
		changed = false
		for a := range refs {
			for _, b := range references[a] {
				if moving(b) == "" || final(a) == "" || !ecosystem.Newer(v, final(b), final(a)) {
					continue
				}
				// b goes no further than a ends: up to there, when that
				// is a move it can make, else it stays.
				p.targets[b] = ""
				if limit, current := final(a), versionOf(resolvedDependency(refs[b]), v).current; (current == "" || ecosystem.Newer(v, limit, current)) && canTake(refs[b], policy, limit) {
					p.targets[b] = limit
				}
				p.capped[b] = a
				if p.capped[a] >= 0 {
					// Capped in turn: the reason is the one that started it.
					p.capped[b] = p.capped[a]
				}
				changed = true
			}
		}
	}
}
