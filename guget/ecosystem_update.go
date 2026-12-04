package main

import (
	"context"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// ecoUpdate is a planned version change of one package's declarations in an
// ecosystem other than NuGet. The TUI's u/a/U/A and the CLI's update plan it
// the same way.
type ecoUpdate struct {
	edited   []ecoRef // the declarations the update moves
	versions []string // versions[i] is the version edited[i] moves to
	// changes are the manifest edits makeChanges planned; changeRefs[i] is
	// the declaration changes[i] writes, to changeVersions[i].
	changes        []edit.Change
	changeRefs     []ecoRef
	changeVersions []string
	// moves are the lockfile commands of the declarations that move inside
	// their spec with no manifest edit (ecosystem.Update.Commands), each
	// command list once: workspace members that share a lockfile and a
	// locked version share one. moved[i] is such a declaration, moving to
	// movedVersions[i].
	moves         []lockfileRefresh
	moved         []ecoRef
	movedVersions []string
	// targets are the distinct versions written.
	targets map[string]bool
	// skipped declarations are already at or past their target; loading
	// ones have no assessment yet; again ones share a file another change
	// already writes and need another run; readOnly ones cannot be edited.
	skipped, loading, again, readOnly int
	// pinned are exact pins a bulk TUI update left out (withoutPins).
	pinned int
	// readOnlyReason is the adapter's reason for the first read-only one.
	readOnlyReason string
	// unchanged are the skipped declarations, with the version each is at.
	unchanged         []ecoRef
	unchangedVersions []string
}

// planEcoUpdate plans moving each declaration in refs to the version pick
// returns for its row: empty leaves it alone, and loading reports that its
// assessment has not arrived. Each declaration moves to its own target, so
// one project's target is never written into another. A file is written by
// one change only; a second entry in it (two named catalogs in one
// pnpm-workspace.yaml) is counted in again, to be taken from the file as
// written on the next run.
func planEcoUpdate(ctx context.Context, refs []ecoRef, pick func(packageRow) (target string, loading bool)) (ecoUpdate, error) {
	up := chooseEcoUpdate(refs, pick)
	return up, up.makeChanges(ctx)
}

// chooseEcoUpdate is the first half of planEcoUpdate: it picks each
// declaration's target from the rows alone, reading no file, so the TUI can
// run it on the event loop.
func chooseEcoUpdate(refs []ecoRef, pick func(packageRow) (target string, loading bool)) ecoUpdate {
	up := ecoUpdate{targets: make(map[string]bool)}
	owners := make(map[string]ecosystem.Dependency)
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if !dep.Edit.Supported {
			up.readOnly++
			if up.readOnlyReason == "" {
				up.readOnlyReason = dep.Edit.Reason
			}
			continue
		}
		target, loading := pick(newEcoPackageRow(ref.project, ref.index))
		if loading {
			up.loading++
			continue
		}
		if target == "" {
			up.skipped++
			up.unchanged = append(up.unchanged, ref)
			up.unchangedVersions = append(up.unchangedVersions, ecoCurrentVersion(ref))
			continue
		}
		if first, written := owners[dep.VersionOwner]; written {
			if !sameEntry(dep, first) {
				up.again++
			}
			continue
		}
		owners[dep.VersionOwner] = dep
		up.targets[target] = true
		up.edited = append(up.edited, ref)
		up.versions = append(up.versions, target)
	}
	return up
}

// makeChanges is the second half of planEcoUpdate: the adapters plan each
// chosen version, as a manifest edit or, inside the declared spec, as the
// package manager's own lockfile move. They read the files, and some ask a
// registry (LibMan for a version's file list, npm and Python for the
// version their tool would pick), so the TUI runs it off the event loop.
// It runs no command.
func (up *ecoUpdate) makeChanges(ctx context.Context) error {
	up.changes, up.changeRefs, up.changeVersions = nil, nil, nil
	up.moves, up.moved, up.movedVersions = nil, nil, nil
	moveAt := make(map[string]int)
	for i, ref := range up.edited {
		update, err := ref.project.adapter.UpdateVersion(ctx, ref.project.project, ref.index, up.versions[i])
		if err != nil {
			return err
		}
		for _, change := range update.Changes {
			up.changes = append(up.changes, change)
			up.changeRefs = append(up.changeRefs, ref)
			up.changeVersions = append(up.changeVersions, up.versions[i])
		}
		if len(update.Commands) == 0 || len(update.Commands[0].Argv) == 0 {
			continue
		}
		up.moved = append(up.moved, ref)
		up.movedVersions = append(up.movedVersions, up.versions[i])
		key := ecosystem.CommandsKey(update.Commands)
		if at, seen := moveAt[key]; seen {
			if manifest := ref.project.project.Manifest; !slices.Contains(up.moves[at].manifests, manifest) {
				up.moves[at].manifests = append(up.moves[at].manifests, manifest)
			}
			continue
		}
		moveAt[key] = len(up.moves)
		up.moves = append(up.moves, lockfileStep(ref.project, update.Commands))
	}
	return nil
}

// touchedByUpdate returns the projects whose lockfiles an update changes:
// each edited declaration's project, and every project using a shared
// catalog entry or property an edit changed. mark, when not nil, receives
// each declaration the update changes.
func touchedByUpdate(edited []ecoRef, projects []*ecoProject, mark func(*ecoProject, int)) []*ecoProject {
	var touched []*ecoProject
	for _, ref := range edited {
		dep := ref.project.project.Dependencies[ref.index]
		for _, p := range projects {
			for i, other := range p.project.Dependencies {
				sameEntry := dep.VersionRef != "" && other.Via == dep.Via && other.VersionRef == dep.VersionRef && other.VersionOwner == dep.VersionOwner
				if sameEntry || (p == ref.project && i == ref.index) {
					if mark != nil {
						mark(p, i)
					}
					if !slices.Contains(touched, p) {
						touched = append(touched, p)
					}
				}
			}
		}
	}
	return touched
}

// sameEntry reports whether two declarations take their version from the
// same place: one shared entry, or the same line.
func sameEntry(a, b ecosystem.Dependency) bool {
	if a.VersionOwner != b.VersionOwner {
		return false
	}
	if a.VersionRef != "" || b.VersionRef != "" {
		return a.Via == b.Via && a.VersionRef == b.VersionRef
	}
	// A file listed twice, as a workspace member and through its root.
	return true
}

// ecoCurrentVersion is the version a declaration is at, as its row shows it:
// the installed version, or the spec's when the lockfile is behind.
func ecoCurrentVersion(ref ecoRef) string {
	row := newEcoPackageRow(ref.project, ref.index)
	if row.eco.Current != "" {
		return row.eco.Current
	}
	return row.eco.Dep.Spec
}
