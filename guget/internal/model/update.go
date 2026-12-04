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
	// SkipPins leaves exact pins (Dependency.Pinned) where they are: an
	// update from All Projects, or one across every project, moves a pin
	// only from the pin's own project.
	SkipPins bool
	// Policy is the update-target policy for projects that name none.
	Policy updates.Policy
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
	// Pinned counts the exact pins SkipPins left behind their target.
	// Pins already at their target are not counted.
	Pinned int
	// Pins are every exact pin SkipPins left where it is, behind its
	// target or not, for a plan that lists each one (the CLI's
	// "skip (pinned)" rows).
	Pins []Ref
}

// ChooseUpdate picks each declaration's target with pick, from the
// declaration's own row, so one project's target is never written into
// another. A file is written by one move only: a second entry in it is
// counted in Again, to be taken from the file as written on the next run.
func ChooseUpdate(refs []Ref, opts UpdateOptions, pick UpdatePick) UpdateChoice {
	var c UpdateChoice
	owners := make(map[string]ecosystem.Dependency)
	for _, ref := range refs {
		dep := ref.Dependency()
		if !dep.Edit.Supported {
			c.ReadOnly++
			if c.ReadOnlyReason == "" {
				c.ReadOnlyReason = dep.Edit.Reason
			}
			continue
		}
		row := NewRow([]Ref{ref}, opts.Policy)
		target, loading := pick(row)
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
		if target == "" {
			c.Skipped++
			c.Unchanged = append(c.Unchanged, ref)
			c.UnchangedVersions = append(c.UnchangedVersions, row.At())
			continue
		}
		if first, written := owners[dep.VersionOwner]; written {
			if !SameEntry(dep, first) {
				c.Again++
			}
			continue
		}
		owners[dep.VersionOwner] = dep
		if !slices.Contains(c.Targets, target) {
			c.Targets = append(c.Targets, target)
		}
		c.Edited = append(c.Edited, ref)
		c.Versions = append(c.Versions, target)
	}
	return c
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
