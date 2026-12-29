package main

import (
	"cmp"
	"slices"

	"github.com/nulifyer/guget/internal/model"
)

// withoutFollowers is s without the read-only declarations that move with the
// entry another move writes (follows), for what is said of those that stay.
func (s bulkSettlement) withoutFollowers() bulkSettlement {
	var moving []ecoRef
	for _, move := range s.Moves {
		if move.To != "" {
			moving = append(moving, s.ref(move))
		}
	}
	s.Moves = slices.DeleteFunc(slices.Clone(s.Moves), func(move model.SettledMove) bool {
		return move.Why == model.WhyReadOnly && follows(s.ref(move), moving)
	})
	return s
}

// follows reports whether ref, which writes no version of its own, takes it
// from the entry one of moving is: a Maven module's dependency without a
// version, managed by its parent's dependencyManagement.
func follows(ref ecoRef, moving []ecoRef) bool {
	dep := ref.project.project.Dependencies[ref.index]
	if dep.Edit.Supported || dep.Spec != "" || dep.EffectiveSpec == "" || dep.VersionOwner == "" {
		return false
	}
	return slices.ContainsFunc(moving, func(to ecoRef) bool {
		entry := to.project.project.Dependencies[to.index]
		return to.project.project.Ecosystem == ref.project.project.Ecosystem && samePackage(ref.project.project.Ecosystem, entry.Name, dep.Name) &&
			samePath(entry.VersionOwner, dep.VersionOwner) && entry.Via == dep.Via && entry.VersionRef == dep.VersionRef && entry.EffectiveSpec == dep.EffectiveSpec
	})
}

// withoutFollowers is up, an update of refs, not counting as left alone the
// read-only declarations that move with an entry it writes (follows).
func (up singleUpdate) withoutFollowers(refs []ecoRef) singleUpdate {
	left, reason := 0, ""
	for _, ref := range refs {
		if edit := ref.project.project.Dependencies[ref.index].Edit; !edit.Supported && !follows(ref, up.edited) {
			left, reason = left+1, cmp.Or(reason, edit.Reason)
		}
	}
	if left < up.readOnly {
		up.readOnly, up.readOnlyReason = left, reason
	}
	return up
}
