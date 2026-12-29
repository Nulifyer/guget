package model

import (
	"cmp"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Settled is r as an update leaves it that writes to[i] into Refs[i], empty
// where nothing is written: Update is what is written, and Stable the newest
// stable version past that. It reports false, and r as it is, when the row
// shows those versions already. A row's own target (UpdateTo) is what it could
// take alone; Settle can stop below it. needs are the row's Blockers then
// (BlockersOf).
func (r *Row) Settled(to []string, needs []Blocker) (Row, bool) {
	if len(to) != len(r.Refs) || r.Update == "" && r.PastHold == "" {
		return *r, false
	}
	v := r.Versioning()
	own := r.RefUpdates
	if own == nil {
		own = []string{cmp.Or(r.Update, r.PastHold)}
	}
	lowest, newest := spread(v, to)
	if low, high := spread(v, own); sameVersion(v, low, lowest) && sameVersion(v, high, newest) {
		return *r, false
	}
	s := *r
	s.Blockers = needs
	current := r.Current
	if r.Diverged {
		current = r.Newest
	}
	switch {
	case newest == "":
		s.Update, s.RefUpdates, s.PastHold, s.Target = "", nil, "", current
		s.UpdateChange, s.PastHoldChange, s.UpdateCompat = ecosystem.ChangeUnknown, ecosystem.ChangeUnknown, ecosystem.CompatUnknown
		s.HeldBack = true
	case r.Update == "":
		s.PastHold, s.PastHoldChange = newest, ecosystem.UpdateType(v, r.Current, newest)
	default:
		s.Update, s.Target, s.RefUpdates = newest, newest, nil
		s.UpdateChange, s.UpdateCompat = ecosystem.ChangeUnknown, ecosystem.CompatUnknown
		each := !sameVersion(v, lowest, newest)
		for i, ref := range r.Refs {
			if to[i] == "" {
				each = each || r.RefUpdate(i) != "" && ref.Dependency().Edit.Supported
				continue
			}
			s.UpdateChange = max(s.UpdateChange, ecosystem.UpdateType(v, CurrentVersion(ref), to[i]))
			s.UpdateCompat = worseCompat(s.UpdateCompat, publishedAs(ref, to[i]).Compat)
		}
		if each {
			s.RefUpdates = to
		}
	}
	var versions []ecosystem.PublishedVersion
	if r.Assessment != nil {
		versions = r.Assessment.Versions
	}
	if l := r.Offer.LatestUpdate; r.Stable == "" && l != "" && (s.Target == "" || ecosystem.Newer(v, l, s.Target)) {
		s.Stable = l
		if pv, ok := findVersion(v, versions, l); ok && pv.Compat.NotOffered() {
			s.StableReason = pv.Reason
		}
	}
	if s.HeldBack && s.Stable == "" {
		_, s.Stable = spread(v, own) // a prerelease, or one project's own
	}
	if shown := cmp.Or(s.Stable, s.Target); shown != "" {
		s.TargetPublished = publishedOf(v, versions, shown)
	}
	return s, true
}

// spread is the oldest and the newest of versions, leaving out empty ones.
func spread(v ecosystem.Versioning, versions []string) (lowest, newest string) {
	for _, version := range versions {
		if version == "" || version == lowest || version == newest {
			continue
		}
		if lowest == "" || ecosystem.Newer(v, lowest, version) {
			lowest = version
		}
		if newest == "" || ecosystem.Newer(v, version, newest) {
			newest = version
		}
	}
	return lowest, newest
}

// BlockersOf is what must change for r's update in ws (Row.Blockers), as
// Build finds it: all for a row of All Projects.
func BlockersOf(ws *Workspace, r *Row, all bool) []Blocker {
	return slices.Clip(blockersOf(r, newSharers(ws), all))
}
