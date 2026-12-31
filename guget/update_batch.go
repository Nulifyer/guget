package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// updateBatch is what the updates of a batch came to (writeUpdateBatch).
// Updates are named by index.
type updateBatch struct {
	// refused and failed say why updates were not made: refused planned
	// nothing, and a transaction of failed did not save, or was not reached
	// before the context ended.
	refused, failed map[int]string
	// kept are the updates with only the edits and moves that were saved, or
	// of a dry run would be, and lost the files each update was to write and
	// did not. One that failed in some projects can be saved in others.
	kept []ecoUpdate
	lost map[int][]string
	// transactions are what the batch wrote, or of a dry run would write,
	// in order, with those that failed.
	transactions []batchTransaction
	// changed are the files written; restoreChanged, those of them a
	// .NET restore reads; paths, the written files as the adapters named
	// them, which a file watcher may report rather than changed's resolved
	// paths. A dry run has none.
	changed, restoreChanged, paths []string
	touched                        []*ecoProject
	// moves are the moves inside declared specs, and moved the updates
	// whose only change they are.
	moves []pendingMove
	moved map[int]bool
	// locked are the lockfiles guget wrote with the edits, which are not
	// behind; lockNotes say what they could not move and why others were
	// left to restore.
	locked    []string
	lockNotes []lockNote
}

// lockNote is what an update says about one lockfile, and left is set when it
// left the lockfile to restore. rebuilt is set for the line that names the old
// entries a lockfile lost (ecoUpdate.rebuilt), which the log has already.
type lockNote struct {
	lockfile, text string
	left, rebuilt  bool
}

// saved reports whether any of the update was saved, or waits for a restore.
func (b *updateBatch) saved(item int) bool {
	up := b.kept[item]
	return len(up.changes)+len(up.lockRefs)+len(up.moves) > 0
}

// savedRefs are the declarations of the update whose edits and moves were
// saved: all it moves, unless it was refused or failed somewhere.
func (b *updateBatch) savedRefs(item int) []ecoRef {
	up := b.kept[item]
	_, refused := b.refused[item]
	_, failed := b.failed[item]
	if !refused && !failed {
		return up.edited
	}
	return slices.Concat(up.changeRefs, up.lockRefs, up.moved)
}

// batchTransaction is one transaction of a batch: the edits and lockfiles
// of the projects that share a file.
type batchTransaction struct {
	changes []edit.Change
	items   []int
	// rewritten are those of changes a tool rewrote with its lockfile
	// (filePlan.rewritten).
	rewritten []edit.Change
	// result is what the write did, empty in a dry run, and err why the
	// transaction could not be made or saved.
	result edit.Result
	err    error
}

// writeUpdateBatch plans updates and writes them with apply, one call for
// each transaction. With a nil apply it is a dry run, which plans the same
// transactions and writes nothing. The updates are planned in order, each on
// top of the edits of those before it (filePlan); one that is refused, as when
// it sets a version another already sets to something else, is left out
// alone. Projects that share a written file (a catalog, a
// Directory.Packages.props) or a lockfile guget writes are one transaction;
// each other project is its own, so one project's failure leaves the others
// written. It runs no command: the moves inside declared specs come back to
// wait for a restore, and the lockfiles guget does not write stay behind.
func writeUpdateBatch(ctx context.Context, updates []ecoUpdate, projects []*ecoProject, apply func(context.Context, edit.Plan) (edit.Result, error)) updateBatch {
	batch := updateBatch{refused: map[int]string{}, failed: map[int]string{}, lost: map[int][]string{}, moved: map[int]bool{}}
	type planned struct {
		item    int
		change  edit.Change
		project *ecoProject
	}
	// plan adds item's update to files; ok is false when it is refused.
	plan := func(item int, up ecoUpdate, files *filePlan) (_ ecoUpdate, changes []planned, ok bool) {
		// The lockfiles are written below, once for every package of a
		// transaction.
		up.deferLocks = true
		up.sharers = projects
		if err := up.makeChanges(ctx, files); err != nil {
			batch.refused[item] = err.Error()
			return up, nil, false
		}
		for j, change := range up.changes {
			changes = append(changes, planned{item, change, up.changeRefs[j].project})
		}
		return up, changes, true
	}
	readAhead(ctx, updates)
	// An update planned because a refused one was to move too is planned again
	// without that one, and one that relied on a project left out too.
	var stayed []ecoRef // filePlan.stayed of every plan so far
	planAll := func(items []int, of func(item int) ecoUpdate) (*filePlan, map[int]ecoUpdate, []planned) {
		from := map[int]ecoUpdate{}
		for _, item := range items {
			from[item] = of(item)
		}
		for {
			files := &filePlan{stayed: stayed}
			for _, item := range items {
				files.add(from[item].edited, from[item].versions)
			}
			ups, changes := map[int]ecoUpdate{}, []planned(nil)
			var left []int
			again := false
			for _, item := range items {
				up, edits, ok := plan(item, from[item], files)
				again = again || slices.ContainsFunc(from[item].edited, func(ref ecoRef) bool {
					return files.asked[plannedMoveOf(ref)] && (!ok || !slices.Contains(up.edited, ref))
				})
				if !ok {
					files.drop(from[item].edited)
					continue
				}
				from[item] = up
				left, ups[item], changes = append(left, item), up, append(changes, edits...)
			}
			stayed = files.stayed
			// One planned before another turned out to stay may rest on it.
			for _, item := range left {
				up := ups[item]
				again = again || up.heldBack(files) != nil
			}
			if items = left; !again {
				return files, ups, changes
			}
		}
	}
	all := make([]int, len(updates))
	for i := range all {
		all[i] = i
	}
	files, made, changes := planAll(all, func(item int) ecoUpdate { return updates[item] })
	ups := make([]ecoUpdate, len(updates))
	for i, up := range made {
		ups[i] = up
	}
	// Projects joined by a file they both write are one transaction.
	parent := map[*ecoProject]*ecoProject{}
	var find func(p *ecoProject) *ecoProject
	find = func(p *ecoProject) *ecoProject {
		if q, ok := parent[p]; ok && q != p {
			root := find(q)
			parent[p] = root
			return root
		}
		parent[p] = p
		return p
	}
	byFile := map[string]*ecoProject{}
	join := func(path string, p *ecoProject) {
		path = filepath.Clean(path)
		if q, ok := byFile[path]; ok {
			parent[find(p)] = find(q)
		} else {
			byFile[path] = p
			find(p)
		}
	}
	written := map[string]bool{}
	for _, c := range changes {
		if !c.change.ReadOnly {
			written[filepath.Clean(c.change.Path)] = true
		}
	}
	for _, c := range changes {
		// A file only read (a NuGet.Config) joins no projects, unless the
		// batch writes it: its reader would find it changed.
		if !c.change.ReadOnly || written[filepath.Clean(c.change.Path)] {
			join(c.change.Path, c.project)
		}
	}
	// A lockfile guget writes joins the projects it locks too.
	type lockedItem struct {
		item int
		plan *lockPlan
	}
	for i := range ups {
		for _, plan := range ups[i].lockPlans {
			for _, e := range plan.entries {
				join(plan.lockfile, e.ref.project)
				if e.via.project != nil {
					// A sharer's or a dependent's lockfile follows the
					// edit's project.
					join(plan.lockfile, e.via.project)
				}
			}
		}
	}
	var order []*ecoProject
	groups := map[*ecoProject][]planned{}
	groupLocks := map[*ecoProject][]lockedItem{}
	for _, c := range changes {
		root := find(c.project)
		if _, seen := groups[root]; !seen {
			order = append(order, root)
		}
		groups[root] = append(groups[root], c)
	}
	for i := range ups {
		for _, plan := range ups[i].lockPlans {
			root := find(plan.entries[0].ref.project)
			if _, seen := groups[root]; !seen && !slices.Contains(order, root) {
				order = append(order, root)
			}
			groupLocks[root] = append(groupLocks[root], lockedItem{i, plan})
		}
	}
	// lost are the updates each transaction does not save.
	type part struct {
		item int
		root *ecoProject
	}
	lost := map[part]bool{}
	notDone := func(item int) bool {
		_, refused := batch.refused[item]
		_, failed := batch.failed[item]
		return !refused && !failed
	}
	for _, root := range order {
		group, groupFiles := groups[root], files
		var all []int
		for _, c := range group {
			all = append(all, c.item)
		}
		for _, l := range groupLocks[root] {
			all = append(all, l.item)
		}
		fail := func(items []int, err error) {
			for _, item := range items {
				lost[part{item, root}] = true
				if notDone(item) {
					batch.failed[item] = "save failed: " + logging.RedactCredentials(err.Error())
				}
			}
		}
		if slices.ContainsFunc(group, func(c planned) bool { return !notDone(c.item) }) {
			// A package an earlier transaction failed to save is left out
			// here too: the others are planned again without its edits.
			var others []int
			for _, c := range group {
				if notDone(c.item) && !slices.Contains(others, c.item) {
					others = append(others, c.item)
				}
			}
			var again map[int]ecoUpdate
			groupFiles, again, group = planAll(others, func(item int) ecoUpdate {
				elsewhere := map[int]*model.Blocker{}
				for j, ref := range updates[item].edited {
					if find(ref.project) != root {
						elsewhere[j] = nil
					}
				}
				return updates[item].without(elsewhere)
			})
			for item, up := range again {
				// What is said of it is what is written now.
				ups[item].replaceChanges(up, func(p *ecoProject) bool { return find(p) == root })
			}
		}
		for _, item := range all {
			lost[part{item, root}] = !notDone(item)
		}
		own := make([]edit.Change, len(group))
		for i, c := range group {
			own[i] = c.change
		}
		merged := groupFiles.writes(own)
		locks := slices.DeleteFunc(slices.Clone(groupLocks[root]), func(l lockedItem) bool { return !notDone(l.item) })
		if len(group) == 0 && len(locks) == 0 {
			continue
		}
		var groupItems []int
		restores := false
		for _, c := range group {
			if !slices.Contains(groupItems, c.item) {
				groupItems = append(groupItems, c.item)
			}
			restores = restores || workspaceRestore(c.project)
		}
		// Each lockfile of the transaction, written once after all its
		// edits, with every package's moves.
		var lockfiles []string
		for _, l := range locks {
			if !slices.Contains(lockfiles, l.plan.lockfile) {
				lockfiles = append(lockfiles, l.plan.lockfile)
			}
		}
		manifests := slices.Clone(merged)
		var stopped error
		var said []string // the lockNotes of lockedAt
		for _, lockfile := range lockfiles {
			var writer ecosystem.LockWriter
			var moves []ecosystem.LockMove
			var users []lockedItem
			for _, l := range locks {
				if l.plan.lockfile == lockfile {
					writer = l.plan.writer
					users = append(users, l)
					for _, e := range l.plan.entries {
						moves = append(moves, e.moves...)
					}
				}
			}
			change, held, rebuilt, left, err := writeLockfile(ctx, writer, lockfile, manifests, moves, func(settled ecosystem.Settled) error {
				own, err := groupFiles.settle(settled.Change)
				if err != nil {
					return err
				}
				for _, changes := range [][]edit.Change{manifests, merged} {
					for i, c := range changes {
						if !c.ReadOnly && c.Path == own[0].Path {
							changes[i] = groupFiles.writes(own)[0]
						}
					}
				}
				ups[users[0].item].addSettled(users[0].plan.entries[0].ref, own)
				return nil
			})
			if err != nil {
				stopped = err // the context ended
				break
			}
			for _, text := range held {
				batch.lockNotes = append(batch.lockNotes, lockNote{lockfile: lockfile, text: text})
			}
			if left != "" {
				// The tool's moves wait for the restore.
				batch.lockNotes = append(batch.lockNotes, lockNote{lockfile: lockfile, text: left, left: true})
				for _, l := range users {
					for _, e := range l.plan.entries {
						if len(e.commands) > 0 {
							ups[l.item].addMove(e.ref, e.version, e.commands)
						}
						// A dependent whose lockfile only followed the
						// edit is left to its restore too.
						if e.ref.index < 0 {
							up := &ups[l.item]
							if !slices.Contains(up.lockLeftDependents, e.ref.project) {
								up.lockLeftDependents = append(up.lockLeftDependents, e.ref.project)
							}
							if !slices.Contains(batch.touched, e.ref.project) {
								batch.touched = append(batch.touched, e.ref.project)
							}
						}
					}
				}
				continue
			}
			batch.locked = append(batch.locked, lockfile)
			if rebuilt != "" {
				batch.lockNotes = append(batch.lockNotes, lockNote{lockfile: lockfile, text: rebuilt, rebuilt: true})
			}
			if change.Path != "" {
				merged = append(merged, change)
			}
			for _, l := range users {
				if !slices.Contains(groupItems, l.item) {
					groupItems = append(groupItems, l.item)
				}
				for _, e := range l.plan.entries {
					if !slices.Contains(batch.touched, e.ref.project) {
						batch.touched = append(batch.touched, e.ref.project)
					}
					if e.ref.index < 0 {
						continue
					}
					version, note := e.lockedAt(lockfile, change)
					if text := lockfile + "\x00" + note; note != "" && !e.saidIn(held) && !slices.Contains(said, text) {
						said = append(said, text)
						batch.lockNotes = append(batch.lockNotes, lockNote{lockfile: lockfile, text: note})
					}
					if change.Path == "" || version == "" {
						continue // as it was: nothing of it moves
					}
					ups[l.item].lockRefs = append(ups[l.item].lockRefs, e.ref)
					ups[l.item].lockVersions = append(ups[l.item].lockVersions, version)
				}
			}
		}
		if stopped != nil {
			fail(all, stopped)
			continue
		}
		if len(merged) == 0 {
			continue
		}
		saved := batchTransaction{changes: merged, items: groupItems, rewritten: groupFiles.rewritten()}
		transaction, err := edit.NewPlan(merged...)
		if err == nil && apply != nil {
			saved.result, err = apply(ctx, transaction)
		}
		saved.err = err
		batch.transactions = append(batch.transactions, saved)
		result := saved.result
		if len(result.Unrecovered) > 0 {
			err = fmt.Errorf("%w; inspect unrecovered files before retrying: %s", err, strings.Join(result.Unrecovered, ", "))
		}
		if err != nil {
			fail(groupItems, err)
			continue
		}
		if apply == nil {
			continue
		}
		batch.changed = append(batch.changed, result.Changed...)
		for _, change := range merged {
			if !change.ReadOnly {
				batch.paths = append(batch.paths, change.Path)
			}
		}
		if restores {
			batch.restoreChanged = append(batch.restoreChanged, result.Changed...)
		}
	}
	batch.kept = make([]ecoUpdate, len(updates))
	for i := range updates {
		batch.kept[i], batch.lost[i] = ups[i].splitSaved(func(p *ecoProject) bool { return !lost[part{i, find(p)}] })
		kept := &batch.kept[i]
		for _, p := range touchedByUpdate(kept.changeRefs, projects, nil) {
			if !slices.Contains(batch.touched, p) {
				batch.touched = append(batch.touched, p)
			}
		}
		batch.moves = append(batch.moves, kept.moves...)
		if len(kept.moves) > 0 && len(ups[i].changes) == 0 {
			batch.moved[i] = true
		}
	}
	return batch
}

// replaceChanges puts the edits of again in place of up's in the projects in
// accepts.
func (up *ecoUpdate) replaceChanges(again ecoUpdate, in func(*ecoProject) bool) {
	changes, refs, versions := again.changes, again.changeRefs, again.changeVersions
	for i, ref := range up.changeRefs {
		if !in(ref.project) {
			changes, refs, versions = append(changes, up.changes[i]), append(refs, ref), append(versions, up.changeVersions[i])
		}
	}
	up.changes, up.changeRefs, up.changeVersions = changes, refs, versions
	for _, warning := range again.undone {
		if !slices.Contains(up.undone, warning) {
			up.undone = append(up.undone, warning)
		}
	}
	for _, left := range again.left {
		if !slices.ContainsFunc(up.left, func(l leftProject) bool { return l.ref.project == left.ref.project }) {
			up.left = append(up.left, left)
		}
	}
}

// splitSaved is up with only the edits and moves in the projects saved
// accepts, and the files its others were to write.
func (up ecoUpdate) splitSaved(saved func(*ecoProject) bool) (kept ecoUpdate, lost []string) {
	kept = up
	lose := func(path string) {
		if path != "" && !slices.Contains(lost, path) {
			lost = append(lost, path)
		}
	}
	kept.changes, kept.changeRefs, kept.changeVersions = nil, nil, nil
	for i, ref := range up.changeRefs {
		if saved(ref.project) {
			kept.changes, kept.changeRefs = append(kept.changes, up.changes[i]), append(kept.changeRefs, ref)
			kept.changeVersions = append(kept.changeVersions, up.changeVersions[i])
		} else if !up.changes[i].ReadOnly {
			lose(up.changes[i].Path)
		}
	}
	kept.lockRefs, kept.lockVersions = nil, nil
	for i, ref := range up.lockRefs {
		if saved(ref.project) {
			kept.lockRefs, kept.lockVersions = append(kept.lockRefs, ref), append(kept.lockVersions, up.lockVersions[i])
		}
	}
	kept.lockPlans = nil
	for _, plan := range up.lockPlans {
		if saved(plan.entries[0].ref.project) {
			kept.lockPlans = append(kept.lockPlans, plan)
		} else {
			lose(plan.lockfile)
		}
	}
	kept.moved, kept.movedVersions = nil, nil
	manifests := map[string]bool{}
	for i, ref := range up.moved {
		if saved(ref.project) {
			kept.moved, kept.movedVersions = append(kept.moved, ref), append(kept.movedVersions, up.movedVersions[i])
			manifests[ref.project.project.Manifest] = true
		}
	}
	kept.moves = nil
	for _, move := range up.moves {
		move.manifests = slices.DeleteFunc(slices.Clone(move.manifests), func(m string) bool { return !manifests[m] })
		if len(move.manifests) > 0 {
			kept.moves = append(kept.moves, move)
		} else {
			lose(move.lockfile)
		}
	}
	kept.lockLeftDependents = slices.DeleteFunc(slices.Clone(up.lockLeftDependents), func(p *ecoProject) bool { return !saved(p) })
	return kept, lost
}
