package model

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// UpdatePick is the version an update writes into one declaration, given
// the declaration's own row: empty leaves it alone, and loading reports
// that its assessment has not arrived.
type UpdatePick func(Row) (target string, loading bool)

// UpdateOptions says how ChooseUpdate treats the declarations it is given.
type UpdateOptions struct {
	// SkipPins leaves exact pins (Dependency.Pinned) where they are, and
	// keeps holds (Dependency.Held): a held declaration whose target is
	// past its hold moves to u's target inside it instead, or stays. An
	// update of every row or every project never crosses either.
	SkipPins bool
	// Exact reports that the pick names the one version the user asked
	// for (v, --version): each declaration takes it, whatever projects
	// linked to its own are at or can use, and under SkipPins a held one it
	// would carry past its hold stays, rather than moving to another
	// version inside.
	Exact bool
	// Policy is the update-target policy for projects that name none.
	Policy updates.Policy
	// Downgrade lets the pick name a version older than a declaration's
	// own: one the user chose (v, --version). Otherwise a declaration is
	// never moved down; it stays where it is.
	Downgrade bool
	// rows, when set, has the rows of single declarations already made.
	rows rowMemo
}

// rowMemo has the rows of single declarations, each made once: one of a
// package with hundreds of releases is what choosing versions spends its time
// on. A nil one makes them anew.
type rowMemo map[rowKey]*Row

type rowKey struct {
	ref    Ref
	policy updates.Policy
}

func (m rowMemo) of(ref Ref, policy updates.Policy) Row {
	if m == nil {
		return NewRow([]Ref{ref}, policy)
	}
	key := rowKey{ref, policy}
	row := m[key]
	if row == nil {
		made := NewRow([]Ref{ref}, policy)
		row, m[key] = &made, &made
	}
	return *row
}

// UpdateChoice is what an update of some declarations of one package
// does to each: the ones it moves and to which version, and why it leaves
// the others alone. It is chosen from the rows alone and reads no file;
// the adapter's UpdateVersion plans each move.
type UpdateChoice struct {
	// Edited are the declarations the update moves, Versions[i] being
	// Edited[i]'s target.
	Edited   []Ref
	Versions []string
	// Targets are the distinct versions written, in the order first
	// chosen.
	Targets []string
	// Linked are the versions written into projects linked by project
	// references that share one where a project's own would differ, in
	// the order first chosen (refTargets), when at least two projects of
	// a group end on it.
	Linked []string
	// Skipped declarations are already at or past their target, and
	// Unchanged lists them, with the version each is at.
	Skipped           int
	Unchanged         []Ref
	UnchangedVersions []string
	// Loading declarations have no assessment yet.
	Loading int
	// ReadOnly declarations cannot be edited; ReadOnlyReason is the
	// adapter's reason for the first one.
	ReadOnly       int
	ReadOnlyReason string
	// Pinned counts the exact pins SkipPins left behind their target, and
	// the holds it left with nothing newer inside them. Pins already at
	// their target are not counted.
	Pinned int
	// Capped are the declarations that stay where they are, or move no
	// further than Cap.To, because a project referencing theirs ends below
	// their target: a pin or a hold SkipPins keeps, a declaration guget
	// cannot edit, or one that stays (refTargets).
	Capped []Cap
	// Pins are every exact pin SkipPins left where it is, behind its
	// target or not, and every hold it left with nothing to move to inside
	// it, for a plan that lists each one (the CLI's "skip (pinned)" rows).
	Pins []Ref
}

// ChooseUpdate picks each declaration's target with pick, from the
// declaration's own row, so one project's target is never written into
// another, except that projects linked by project references share the
// newest version they all can use (refTargets), unless opts.Exact. Every
// entry of a file moves, each once: a declaration that shares an entry with an earlier one
// moves with it.
func ChooseUpdate(refs []Ref, opts UpdateOptions, pick UpdatePick) UpdateChoice {
	var c UpdateChoice
	owners := make(map[string][]Ref)
	var plan refPlan
	if opts.Exact {
		plan = pickedTargets(refs, opts.Policy, pick, opts.rows)
	} else {
		plan = refTargets(refs, opts.Policy, pick, opts.SkipPins, opts.rows)
	}
	targets, loads, shared := plan.targets, plan.loading, plan.shared
	for i, by := range plan.capped {
		if by >= 0 {
			c.Capped = append(c.Capped, Cap{Ref: refs[i], By: refs[by], To: targets[i]})
		}
	}
	for i, ref := range refs {
		dep := ref.Dependency()
		if !dep.Edit.Supported {
			c.ReadOnly++
			if c.ReadOnlyReason == "" {
				c.ReadOnlyReason = dep.Edit.Reason
			}
			continue
		}
		row := opts.rows.of(ref, opts.Policy)
		target, loading := targets[i], loads[i]
		if opts.SkipPins && dep.Pinned {
			if target != "" && !loading {
				c.Pinned++
			}
			c.Pins = append(c.Pins, ref)
			continue
		}
		if loading {
			c.Loading++
			continue
		}
		if opts.SkipPins && target == "" && row.PastHold != "" {
			// Nothing newer inside the hold; u would offer past it.
			c.Pinned++
			c.Pins = append(c.Pins, ref)
			continue
		}
		if opts.SkipPins && target != "" {
			if crosses, _ := HoldCrossing(dep, row.Versioning(), target); crosses {
				// The newest version inside the hold, or nothing.
				target = ""
				if !opts.Exact {
					target = row.UpdateTo()
				}
				if crosses, _ := HoldCrossing(dep, row.Versioning(), target); crosses || target == "" {
					c.Pinned++
					c.Pins = append(c.Pins, ref)
					continue
				}
			}
		}
		if target != "" && !opts.Downgrade {
			if current := row.Current; current != "" && ecosystem.Newer(row.Versioning(), current, target) {
				// Never down, whatever the pick says.
				target = ""
			}
		}
		if target == "" {
			c.Skipped++
			c.Unchanged = append(c.Unchanged, ref)
			c.UnchangedVersions = append(c.UnchangedVersions, row.At())
			continue
		}
		written := owners[dep.VersionOwner]
		if slices.ContainsFunc(written, func(w Ref) bool { return sameEntry(w, ref) || ref.listsOver(w) }) {
			continue
		}
		owners[dep.VersionOwner] = append(written, ref)
		if !slices.Contains(c.Targets, target) {
			c.Targets = append(c.Targets, target)
		}
		c.Edited = append(c.Edited, ref)
		c.Versions = append(c.Versions, target)
		if shared[i] && !slices.Contains(c.Linked, target) && plan.sharedBy(refs, target) {
			c.Linked = append(c.Linked, target)
		}
	}
	return c
}

// listsOver reports whether r, a declaration of an imported file listed as
// a project of its own (Project.Imported), is one that w, a declaration of
// the same package in a project taking its version from the file, already
// moves.
func (r Ref) listsOver(w Ref) bool {
	return r.Project.Imported && !w.Project.Imported && r.Project.Ecosystem == w.Project.Ecosystem &&
		SamePackage(r.Project.Ecosystem, r.Dependency().Name, w.Dependency().Name)
}

// Cap is a declaration (Ref) kept where it is, or moved no further than
// To, by the declaration of a project that references its project (By),
// which ends lower than Ref's target.
type Cap struct {
	Ref, By Ref
	To      string
}

// At is the version the row is at as its list shows it: Current, or the
// spec when there is no version to compare.
func (r *Row) At() string {
	if r.Current != "" {
		return r.Current
	}
	return r.Dep.Spec
}

// sameEntry reports whether a and b, two declarations written in one file,
// take their version from the same place: one shared entry, or the same
// line.
func sameEntry(a, b Ref) bool {
	da, db := a.Dependency(), b.Dependency()
	if inherits(a, b) || inherits(b, a) {
		return true
	}
	if da.VersionRef != "" || db.VersionRef != "" {
		return da.Via == db.Via && da.VersionRef == db.VersionRef
	}
	if _, joint := a.Project.Adapter.(ecosystem.JointUpdater); joint {
		return true // its update of either writes every line of the file
	}
	// One project lists each line once: two npm dependency groups, two
	// Python extras. Another project lists the same file's lines over, as
	// two requirements files that include a third do.
	return a.Project.Manifest != b.Project.Manifest
}

// inherits reports whether a takes its version from b, the workspace's own
// declaration of the package, such as Cargo's [workspace.dependencies] entry.
func inherits(a, b Ref) bool {
	da, db := a.Dependency(), b.Dependency()
	return da.Via == ecosystem.ViaWorkspace && db.Role == ecosystem.RoleManaged && db.Via == "" &&
		da.VersionOwner == b.Project.Manifest && db.VersionOwner == b.Project.Manifest && da.EffectiveSpec == db.EffectiveSpec
}

// SamePackage reports whether two names of id's ecosystem are one
// package, by the key All Projects merges rows on.
func SamePackage(id ecosystem.ID, a, b string) bool {
	return nameKey(id, a) == nameKey(id, b)
}

// PackageKey identifies a package of the workspace: names SamePackage
// matches have one key.
func PackageKey(id ecosystem.ID, name string) string {
	return string(id) + "\x00" + nameKey(id, name)
}
