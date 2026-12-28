package main

import (
	"context"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// filePlan plans updates one on top of another: each reads the files as the
// ones before it leave them, so two edits of one file are planned together,
// or the second is refused. It is the only caller of the adapters'
// UpdateVersion for an update.
type filePlan struct {
	// pending is what the steps planned come to: one change for each file
	// they write, from the file on disk to what the last step leaves, and
	// each guard once.
	pending []edit.Change
}

// step plans moving refs[i] to versions[i] on top of the steps before it:
// one declaration, or several of one package that its adapter writes in one
// change (ecosystem.JointUpdater). The update's Changes are the step's own:
// an edit goes from the file as the steps before left it, and has the Path
// the file has in pending. A refused step leaves the plan as it was.
func (f *filePlan) step(ctx context.Context, refs []ecoRef, versions []string) (ecosystem.Update, error) {
	first := refs[0]
	var update ecosystem.Update
	var err error
	if joint, ok := first.project.adapter.(ecosystem.JointUpdater); ok && len(refs) > 1 {
		deps := make([]int, len(refs))
		for i, ref := range refs {
			deps[i] = ref.index
		}
		update, err = joint.UpdateVersions(ctx, f.pending, first.project.project, deps, versions)
	} else {
		update, err = first.project.adapter.UpdateVersion(ctx, f.pending, first.project.project, first.index, versions[0])
	}
	if err != nil {
		return ecosystem.Update{}, err
	}
	next := slices.Clone(f.pending)
	own := make([]edit.Change, 0, len(update.Changes))
	for _, change := range update.Changes {
		change = change.Resolve()
		// The adapter planned from pending's Before (Adapter.UpdateVersion).
		at := slices.IndexFunc(next, func(c edit.Change) bool { return !c.ReadOnly && c.SameBefore(change) })
		switch {
		case change.ReadOnly:
			if !slices.ContainsFunc(next, func(c edit.Change) bool { return c.ReadOnly && c.Same(change) }) {
				next = append(next, change)
			}
		case at < 0:
			next = append(next, change)
		default:
			change.Path = next[at].Path
			whole := change
			if change, err = edit.NewChange(change.Path, next[at].After, change.After); err != nil {
				return ecosystem.Update{}, err
			}
			next[at] = whole
		}
		own = append(own, change)
	}
	f.pending, update.Changes = next, own
	return update, nil
}

// writes are the changes a transaction takes for steps' own changes: the
// whole change of each file they edit, with what other steps edit in it,
// and their guards, each once.
func (f *filePlan) writes(own []edit.Change) []edit.Change {
	var out []edit.Change
	for _, change := range own {
		if change.ReadOnly {
			if !slices.ContainsFunc(out, func(c edit.Change) bool { return c.ReadOnly && c.Same(change) }) {
				out = append(out, change)
			}
			continue
		}
		of := func(c edit.Change) bool { return !c.ReadOnly && c.Path == change.Path }
		if at := slices.IndexFunc(f.pending, of); at >= 0 && !slices.ContainsFunc(out, of) {
			out = append(out, f.pending[at])
		}
	}
	return out
}
