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
	// for (v, --version): under SkipPins a held declaration it would carry
	// past its hold stays, rather than moving to another version inside.
	Exact bool
	// Policy is the update-target policy for projects that name none.
	Policy updates.Policy
	// Joint writes every declaration of a project that shares one file,
	// each with its own version, when the adapter can write them in one
	// change (ecosystem.JointUpdater): a package defined once per group of
	// target frameworks. Otherwise the second of them is counted in Again.
	Joint bool
	// Downgrade lets the pick name a version older than a declaration's
	// own: one the user chose (v, --version). Otherwise a declaration is
	// never moved down; it stays where it is.
	Downgrade bool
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
	// Again declarations share a file another move already writes (two
	// named catalogs in one pnpm-workspace.yaml) and need another run.
	Again int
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
// newest version they all can use (refTargets). A file is written by one move only: a second entry in it is
// counted in Again, to be taken from the file as written on the next run.
func ChooseUpdate(refs []Ref, opts UpdateOptions, pick UpdatePick) UpdateChoice {
	var c UpdateChoice
	owners := make(map[string]Ref)
	plan := refTargets(refs, opts.Policy, pick, opts.SkipPins)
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
		row := NewRow([]Ref{ref}, opts.Policy)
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
					target = row.UpdateTo(false)
				}
				if crosses, _ := HoldCrossing(dep, row.Versioning(), target); crosses || target == "" {
					c.Pinned++
					c.Pins = append(c.Pins, ref)
					continue
				}
			}
		}
		if target != "" && !opts.Downgrade {
			if current := versionOf(resolvedDependency(ref), row.Versioning()).current; current != "" && ecosystem.Newer(row.Versioning(), current, target) {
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
		if first, written := owners[dep.VersionOwner]; written {
			if !SameEntry(dep, first.Dependency()) {
				if !opts.Joint || !jointly(first, ref) {
					c.Again++
					continue
				}
			} else {
				continue
			}
		} else {
			owners[dep.VersionOwner] = ref
		}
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

// jointly reports whether a and b, two declarations written in one file,
// can be written in one change: definitions of one package in one project
// for different target frameworks, by an ecosystem.JointUpdater.
func jointly(a, b Ref) bool {
	_, ok := a.Project.Adapter.(ecosystem.JointUpdater)
	return ok && a.Project == b.Project && a.Dependency().Condition != "" && b.Dependency().Condition != "" &&
		SamePackage(a.Project.Ecosystem, a.Dependency().Name, b.Dependency().Name)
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

// SameEntry reports whether two declarations take their version from the
// same place: one shared entry, or the same line.
func SameEntry(a, b ecosystem.Dependency) bool {
	if a.VersionOwner != b.VersionOwner {
		return false
	}
	if a.VersionRef != "" || b.VersionRef != "" {
		return a.Via == b.Via && a.VersionRef == b.VersionRef
	}
	// A file listed twice, as a workspace member and through its root.
	return true
}

// SamePackage reports whether two names of id's ecosystem are one
// package, by the key All Projects merges rows on.
func SamePackage(id ecosystem.ID, a, b string) bool {
	return nameKey(id, a) == nameKey(id, b)
}
