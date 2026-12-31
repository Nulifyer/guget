package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// togetherResult is what updateTogether did: how many packages it updated,
// the ecosystems it edited, the moves inside declared specs that wait for a
// restore, how many .NET projects need one besides those whose lockfiles
// are behind, and what it says of packages.config projects
// (packagesConfigWarning).
type togetherResult struct {
	updated int
	edited  []string
	moves   pendingMoves
	dotnet  int
	note    string
}

// updateTogether writes update without PACKAGE: it plans every package once,
// each on top of the ones before, and writes them as Ctrl+U does
// (writeUpdateBatch), or in a dry run plans the same. doc gets each package's
// rows, warnings, and lockfiles left behind, in the order of packages, of
// what was written. show names a path as the document does, and fail takes
// each package that was refused. After a failed write or an ended ctx the
// code is not ExitSuccess, and doc still holds what was written.
func (r *cliRuntime) updateTogether(ctx context.Context, inv *cliInvocation, doc *planDocument, packages []*outdatedPackage, projects []*ecoProject, show func(string) string, fail func(*outdatedPackage, ExitCode, string)) (togetherResult, ExitCode, string) {
	args := inv.args
	dryRun := args.bools["dry-run"]
	var done togetherResult
	if ctx.Err() != nil {
		return done, ExitInterrupted, ""
	}

	ups := make([]ecoUpdate, len(packages))
	warnings := make([][]string, len(packages))
	refused := make([]ExitCode, len(packages))
	reasons := make([]string, len(packages))
	refuse := func(i int, reason string) { refused[i], reasons[i] = ExitRefused, reason }
	for i, p := range packages {
		if refusal := p.up.holdRefusal(func(path string) string { return relOrAbs(doc.Workspace, show(path)) }); refusal != "" {
			refuse(i, refusal)
			continue
		}
		ups[i] = p.up
		ups[i].noRestore = !args.bools["restore"]
	}

	apply := func(ctx context.Context, plan edit.Plan) (edit.Result, error) {
		result, err := plan.ApplyContext(ctx)
		if err == nil {
			for _, line := range writtenLines(plan.Changes(), result.Changed, show, func(folder string) string { return folderIn(doc.Workspace)(show(folder)) }) {
				fmt.Fprintf(r.stderr, "update: %s\n", line)
			}
		}
		return result, err
	}
	if dryRun {
		apply = nil
	}
	batch := writeUpdateBatch(ctx, ups, projects, apply)

	for i, p := range packages {
		if reason, ok := batch.refused[i]; ok && refused[i] == ExitSuccess && !batch.saved(i) && ctx.Err() == nil {
			refuse(i, reason)
		}
		if refused[i] != ExitSuccess {
			fail(p, refused[i], reasons[i])
			continue
		}
		reason, failed := batch.failed[i]
		if !failed {
			// Refused once another group had failed, or as ctx ended.
			reason, failed = batch.refused[i]
		}
		if failed {
			where := ""
			if paths := batch.lost[i]; len(paths) > 0 {
				names := make([]string, len(paths))
				for k, path := range paths {
					names[k] = relOrAbs(doc.Workspace, path)
				}
				where = " in " + strings.Join(names, ", ")
				if len(names) > 3 {
					where = fmt.Sprintf(" in %d files", len(names))
				}
			}
			warnings[i] = append(warnings[i], fmt.Sprintf("%s (%s) not written%s: %s", p.name, p.ecosystem, where, reason))
		}
		warnings[i] = append(warnings[i], batch.kept[i].leftNotes()...)
		if !failed || batch.saved(i) {
			r.noteUpdated(doc, p, batch.kept[i], batch, projects)
			done.updated++
			if !slices.Contains(done.edited, p.ecosystem) && batch.saved(i) && leavesRestore(batch.kept[i].touched(projects, nil)) {
				done.edited = append(done.edited, p.ecosystem)
			}
		}
		// Several packages can say the same of one project.
		for _, warning := range warnings[i] {
			if !slices.Contains(doc.Warnings, logging.RedactCredentials(warning)) {
				doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
				r.emitWarnings([]string{warning})
			}
		}
	}
	if !dryRun {
		done.moves = batch.moves
	}
	r.noteLockfiles(doc, slices.DeleteFunc(batch.lockNotes, func(note lockNote) bool {
		// Of a lockfile whose edits were not saved there is nothing to say.
		return !slices.ContainsFunc(batch.kept, func(up ecoUpdate) bool {
			return slices.ContainsFunc(up.lockPlans, func(plan *lockPlan) bool { return plan.lockfile == note.lockfile })
		})
	}), projects)

	joinMoveCommands(doc, args)

	code, failure := ExitSuccess, ""
	var written []edit.Change
	for _, t := range batch.transactions {
		if t.err == nil {
			written = append(written, t.changes...)
		}
		for _, path := range t.result.Changed {
			if !slices.Contains(t.result.RolledBack, path) {
				doc.Changed = append(doc.Changed, show(path))
			}
		}
		if t.err != nil {
			r.noteFailedWrite(doc, shown(t.result.RolledBack, show), shown(t.result.Conflicting, show), shown(t.result.Unrecovered, show))
			if code == ExitSuccess {
				code = inv.fail(ExitWrite, "apply failed: %v", t.err)
				failure = inv.failure
			}
		}
	}
	done.note = packagesConfigWarning(batch.touched, written)
	done.dotnet = len(workspaceRestoreSteps(written, batch.touched, projects, nil, doc.LockfilesBehind))
	for i := range doc.Changes {
		doc.Changes[i].Path, doc.Changes[i].FileOf = show(doc.Changes[i].Path), show(doc.Changes[i].FileOf)
	}
	if ctx.Err() != nil {
		return done, ExitInterrupted, failure
	}
	return done, code, failure
}

// shown are paths as show names them.
func shown(paths []string, show func(string) string) []string {
	out := make([]string, len(paths))
	for i, path := range paths {
		out[i] = show(path)
	}
	return out
}

// noteUpdated adds to doc the rows and the lockfiles left behind of kept, the
// update of p as far as it was written.
func (r *cliRuntime) noteUpdated(doc *planDocument, p *outdatedPackage, kept ecoUpdate, batch updateBatch, projects []*ecoProject) {
	touched := kept.touched(projects, nil)
	for _, row := range writtenRows(kept, p.name, batch.transactions) {
		// Two updates that write one definition both move its users in the
		// lockfile.
		if row.Operation != lockfileMoveOperation || !slices.Contains(doc.Changes, row) {
			doc.Changes = append(doc.Changes, row)
		}
	}
	behind := slices.DeleteFunc(touched, func(p *ecoProject) bool { return lockedIn(p, batch.locked) })
	rows := lockfilesBehind(doc.Workspace, behind, projects, kept.moves, true)
	kept.noteKept(rows, projects)
	doc.LockfilesBehind = mergeLockfilesBehind(doc.LockfilesBehind, rows)
}

// writtenRows are updateRows of up, one of the updates transactions wrote. An
// update can raise a package another has an update for (ecosystem.Raiser):
// the package is listed once, at the version its file ends with, with the
// update that brought it there.
func writtenRows(up ecoUpdate, name string, transactions []batchTransaction) []nuget.PlanRow {
	ends := map[[2]string]string{} // by path and package
	readEnds := func(raiser ecosystem.Raiser, path string) {
		for _, t := range transactions {
			for _, whole := range t.changes {
				if whole.ReadOnly || whole.Path != path {
					continue
				}
				for _, raised := range raiser.Raised(whole, "") {
					ends[[2]string{path, raised.Name}] = raised.Version
				}
			}
		}
	}
	rows := up
	rows.changes, rows.changeRefs, rows.changeVersions = nil, nil, nil
	for i, change := range up.changes {
		if raiser, ok := up.changeRefs[i].project.adapter.(ecosystem.Raiser); ok && !change.ReadOnly {
			if up.changeRefs[i].project.project.Ecosystem != ecosystem.NuGet && bytes.Equal(change.Before, change.After) {
				continue // an update before it went as far
			}
			readEnds(raiser, change.Path)
		}
		rows.changes, rows.changeRefs = append(rows.changes, change), append(rows.changeRefs, up.changeRefs[i])
		rows.changeVersions = append(rows.changeVersions, up.changeVersions[i])
	}
	// The lockfile has the version the manifest ends with.
	rows.lockVersions = slices.Clone(up.lockVersions)
	for i, ref := range up.lockRefs {
		if raiser, ok := ref.project.adapter.(ecosystem.Raiser); ok {
			dep := ref.project.project.Dependencies[ref.index]
			readEnds(raiser, dep.VersionOwner)
			if end := ends[[2]string{dep.VersionOwner, dep.Name}]; end != "" {
				rows.lockVersions[i] = end
			}
		}
	}
	written := slices.DeleteFunc(updateRows(rows, name), func(row nuget.PlanRow) bool {
		end := ends[[2]string{row.Path, row.Package}]
		return end != "" && end != row.Version
	})
	if len(up.changeRefs) == 0 {
		return written
	}
	var rewritten []edit.Change
	for _, t := range transactions {
		rewritten = append(rewritten, t.rewritten...)
	}
	written = lastingRows(up.changeRefs[0].project.adapter, written, rewritten)
	// A lockfile that others move has no row for what its manifest drops.
	return slices.DeleteFunc(written, func(row nuget.PlanRow) bool {
		return row.Operation == lockfileMoveOperation && slices.ContainsFunc(rewritten, func(c edit.Change) bool {
			return filepath.Dir(c.Path) == filepath.Dir(row.Path) && dropsAmongOthers(up.changeRefs[0].project.adapter, c, row.Package)
		})
	})
}

// dropsAmongOthers reports whether change, a manifest a tool rewrote, drops
// name and moves or adds something else.
func dropsAmongOthers(adapter ecosystem.Adapter, change edit.Change, name string) bool {
	raiser, ok := adapter.(ecosystem.Raiser)
	if !ok {
		return false
	}
	ends := raiser.Raised(change, "")
	return slices.ContainsFunc(ends, func(r ecosystem.Raise) bool { return r.Dropped && r.Name == name }) &&
		slices.ContainsFunc(ends, func(r ecosystem.Raise) bool { return !r.Dropped })
}

// noteLockfiles notes the old entries a batch rebuilt in the lockfiles, warns
// of what it could not do in them, and lists each one it left to restore as
// behind.
func (r *cliRuntime) noteLockfiles(doc *planDocument, notes []lockNote, projects []*ecoProject) {
	var warnings []string
	for _, note := range notes {
		if note.rebuilt {
			r.emitRebuilt(doc, []lockNote{note})
			continue
		}
		text := lockNotesAt(doc.Workspace, []string{note.text}, []string{note.lockfile})[0]
		if !slices.Contains(warnings, text) {
			warnings = append(warnings, text)
		}
		if !note.left || slices.ContainsFunc(doc.LockfilesBehind, func(row lockfileBehindRow) bool { return row.Lockfile == note.lockfile }) {
			continue
		}
		if at := slices.IndexFunc(projects, func(p *ecoProject) bool { return p.project.Lockfile == note.lockfile }); at >= 0 {
			doc.LockfilesBehind = mergeLockfilesBehind(doc.LockfilesBehind, lockfilesBehind(doc.Workspace, []*ecoProject{projects[at]}, projects, nil, true))
		}
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
}
