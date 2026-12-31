package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/timing"
)

// filePlan plans updates, adds, removals and transitive fixes one on top of
// another: each reads the files as the ones before it leave them, so two
// edits of one file are planned together, or the second is refused. It is
// the only caller of the adapters' UpdateVersion for an update, and of their
// AddDependency and RemoveDependency.
type filePlan struct {
	// pending is what the steps planned come to: one change for each file
	// they write, from the file on disk to what the last step leaves, and
	// each guard once.
	pending []edit.Change
	// moves is what the whole update moves, by project and package.
	moves map[plannedMove]string
	// asked are the moves an adapter relied on (ecosystem.Project.Moved).
	asked map[plannedMove]bool
	// settled are the paths of the files settle rewrote.
	settled []string
	// stayed are the declarations whose adapter does not write their update
	// (ecosystem.ErrReadOnly), and those that stay for one of them.
	stayed []ecoRef
}

// plannedMove is a package an update moves in the project of manifest.
type plannedMove struct{ manifest, pkg string }

func plannedMoveOf(ref ecoRef) plannedMove {
	p := ref.project
	return plannedMove{p.project.Manifest, model.PackageKey(p.project.Ecosystem, p.project.Dependencies[ref.index].Name)}
}

// add records the moves of refs to versions, before the first is planned.
func (f *filePlan) add(refs []ecoRef, versions []string) {
	if f.moves == nil {
		f.moves, f.asked = map[plannedMove]string{}, map[plannedMove]bool{}
	}
	for i, ref := range refs {
		f.moves[plannedMoveOf(ref)] = versions[i]
	}
}

// drop forgets the moves of refs, which stay after all.
func (f *filePlan) drop(refs []ecoRef) {
	for _, ref := range refs {
		delete(f.moves, plannedMoveOf(ref))
	}
}

// stay is drop for refs that hold others back too (ecoUpdate.heldBy).
func (f *filePlan) stay(refs []ecoRef) {
	f.drop(refs)
	f.stayed = append(f.stayed, refs...)
}

// moved is project with what the update moves (ecosystem.Project.Moved).
func (f *filePlan) moved(project ecosystem.Project) ecosystem.Project {
	id := project.Ecosystem
	project.Moved = &ecosystem.Moves{To: func(manifest, name string) string {
		move := plannedMove{manifest, model.PackageKey(id, name)}
		to := f.moves[move]
		if to != "" {
			f.asked[move] = true
		}
		return to
	}}
	return project
}

// step plans moving refs[i] to versions[i] on top of the steps before it:
// one declaration, or several of one package that its adapter writes in one
// change (ecosystem.JointUpdater). The update's Changes are the step's own:
// an edit goes from the file as the steps before left it, and has the Path
// the file has in pending. A refused step leaves the plan as it was. picked
// is set for a version the user named (ecosystem.PickUpdater).
func (f *filePlan) step(ctx context.Context, refs []ecoRef, versions []string, picked bool) (ecosystem.Update, error) {
	var update ecosystem.Update
	own, err := f.plan(func(pending []edit.Change) (_ []edit.Change, err error) {
		update, err = planUpdate(ctx, pending, f.moved(refs[0].project.project), refs, versions, picked)
		return update.Changes, err
	})
	if err != nil {
		return ecosystem.Update{}, err
	}
	update.Changes = own
	return update, nil
}

// plan plans one step with planned, which an adapter plans on top of the
// pending edits it is given, and returns the step's own changes (step).
func (f *filePlan) plan(planned func(pending []edit.Change) ([]edit.Change, error)) ([]edit.Change, error) {
	changes, err := planned(f.pending)
	if err != nil {
		return nil, err
	}
	next := slices.Clone(f.pending)
	own := make([]edit.Change, 0, len(changes))
	for _, change := range changes {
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
		case change.Create && next[at].Create && len(change.Before) > 0 && bytes.Equal(change.Before, next[at].After):
			// Planned on top of the file a step creates: one creation.
			next[at].After = change.After
			change.Create, change.MakeFolders = false, false
		case change.Delete || next[at].Delete || next[at].Create:
			// Adapters edit no other file a step creates or deletes, and
			// delete none twice.
			if !change.Same(next[at]) {
				return nil, fmt.Errorf("%s: another edit not written yet creates or deletes it", change.Path)
			}
			continue
		default:
			change.Path = next[at].Path
			whole, of := change, change.Of
			if change, err = edit.NewChange(change.Path, next[at].After, change.After); err != nil {
				return nil, err
			}
			change.Of = of
			next[at] = whole
		}
		own = append(own, change)
	}
	f.pending = next
	return own, nil
}

// settle puts settled, a file as a tool rewrites it with its lockfile, in
// place of the steps' edits of it, and returns what it changes besides them.
func (f *filePlan) settle(settled edit.Change) ([]edit.Change, error) {
	own, err := f.plan(func([]edit.Change) ([]edit.Change, error) { return []edit.Change{settled}, nil })
	for _, change := range own {
		f.settled = append(f.settled, change.Path)
	}
	return own, err
}

// rewritten are the whole changes, from disk to their end, of the files
// settle rewrote.
func (f *filePlan) rewritten() []edit.Change {
	var out []edit.Change
	for _, c := range f.pending {
		if !c.ReadOnly && slices.Contains(f.settled, c.Path) {
			out = append(out, c)
		}
	}
	return out
}

// readAhead tells the adapters that can read ahead (ecosystem.AheadReader)
// every move the updates make in each project, before the first is planned. A
// project's only move has none to be read beside.
func readAhead(ctx context.Context, updates []ecoUpdate) {
	ctx, sp := timing.Start(ctx, timing.Phase, "plan.ahead", "")
	defer sp.End()
	type moves struct {
		deps     []int
		versions []string
	}
	var order []*ecoProject
	byProject := map[*ecoProject]*moves{}
	for _, up := range updates {
		for i, ref := range up.edited {
			m := byProject[ref.project]
			if m == nil {
				m = &moves{}
				byProject[ref.project], order = m, append(order, ref.project)
			}
			m.deps, m.versions = append(m.deps, ref.index), append(m.versions, up.versions[i])
		}
	}
	for _, p := range order {
		if reader, ok := p.adapter.(ecosystem.AheadReader); ok && len(byProject[p].deps) > 1 {
			reader.ReadAhead(ctx, p.project, byProject[p].deps, byProject[p].versions)
		}
	}
}

// planUpdate has the adapter plan refs' update of project (step).
func planUpdate(ctx context.Context, pending []edit.Change, project ecosystem.Project, refs []ecoRef, versions []string, picked bool) (ecosystem.Update, error) {
	first := refs[0].project
	if picker, ok := first.adapter.(ecosystem.PickUpdater); ok && picked && len(refs) == 1 {
		return picker.UpdatePicked(ctx, pending, project, refs[0].index, versions[0])
	}
	joint, ok := first.adapter.(ecosystem.JointUpdater)
	if !ok || len(refs) == 1 {
		return first.adapter.UpdateVersion(ctx, pending, project, refs[0].index, versions[0])
	}
	deps := make([]int, len(refs))
	for i, ref := range refs {
		deps[i] = ref.index
	}
	return joint.UpdateVersions(ctx, pending, project, deps, versions)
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
