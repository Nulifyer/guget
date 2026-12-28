package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// togetherResult is what updateTogether did: how many packages it updated,
// whether some data was missing, and the ecosystems it edited.
type togetherResult struct {
	updated int
	partial bool
	edited  []string
}

// updateTogether is the part of update without PACKAGE for the ecosystems
// other than NuGet: it plans every package once, each on top of the ones
// before, and writes them as Ctrl+U does (writeUpdateBatch), or in a dry run
// plans the same. doc gets each package's rows, warnings, and lockfiles left
// behind, in the order of packages, of what was written. fail takes each
// package that was refused. After a failed write or an ended ctx the code is
// not ExitSuccess, and doc still holds what was written.
func (r *cliRuntime) updateTogether(ctx context.Context, inv *cliInvocation, doc *planDocument, packages []*outdatedPackage, projects []*ecoProject, fail func(*outdatedPackage, ExitCode, string)) (togetherResult, ExitCode, string) {
	args := inv.args
	dryRun, pinned := args.bools["dry-run"], args.bools["include-pinned"]
	var done togetherResult
	refs := make([][]ecoRef, len(packages))
	taken := map[ecoRef]bool{}
	var indirect []ecoRef
	for i, p := range packages {
		in := slices.DeleteFunc(slices.Clone(projects), func(e *ecoProject) bool {
			return string(e.project.Ecosystem) != p.ecosystem || (!args.bools["all"] || p.narrowed) && !slices.Contains(p.files, e.project.Manifest)
		})
		for _, ref := range ecoDeclarations(in, p.name) {
			// Python names one package in several spellings.
			if taken[ref] {
				continue
			}
			taken[ref] = true
			refs[i] = append(refs[i], ref)
			if ref.project.project.Dependencies[ref.index].Role == ecosystem.RoleIndirect {
				indirect = append(indirect, ref)
			}
		}
	}
	if len(indirect) > 0 {
		metaCtx, cancel := metadataContext(ctx, inv)
		assessAlso(metaCtx, indirect)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if timedOut {
			return done, metadataTimeout(inv, metaCtx), inv.failure
		}
	}
	if ctx.Err() != nil {
		return done, ExitInterrupted, ""
	}

	// A package's own failure is not the run's.
	own := *inv
	ups := make([]ecoUpdate, len(packages))
	warnings := make([][]string, len(packages))
	refused := make([]ExitCode, len(packages))
	reasons := make([]string, len(packages))
	refuse := func(i int, code ExitCode) { refused[i], reasons[i] = code, own.failure }
	for i, p := range packages {
		if len(refs[i]) == 0 {
			continue
		}
		if reason := readOnlyRefusal(p.name, refs[i]); reason != "" {
			refuse(i, own.fail(ExitRefused, "%s", reason))
			continue
		}
		unread, code := unreadDeclarations(&own, p.name, refs[i])
		if code != ExitSuccess {
			refuse(i, code)
			continue
		}
		if unread != "" {
			done.partial = true
			warnings[i] = append(warnings[i], unread)
		}
		up := chooseEcoUpdate(refs[i], model.UpdateOptions{SkipPins: !pinned}, func(row model.Row) (string, bool) {
			switch version := p.settled[settledKey(row.Refs[0])]; {
			case version != "":
				return versionUnlessAt(row, version), false
			case pinned:
				// Past holds too, rewriting each in its form.
				return row.UpdatePastHolds(), false
			}
			return row.UpdateTo(), false
		})
		if refusal := pinRefusal(up, pinned); refusal != "" {
			refuse(i, own.fail(ExitRefused, "%s", refusal))
			continue
		}
		ups[i] = up
	}

	apply := func(ctx context.Context, plan edit.Plan) (edit.Result, error) {
		result, err := plan.ApplyContext(ctx)
		if err == nil {
			for _, path := range result.Changed {
				fmt.Fprintf(r.stderr, "update: changed %s\n", path)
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
			refuse(i, own.fail(ExitRefused, "edit refused: %s", reason))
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
		if !failed || batch.saved(i) {
			r.noteUpdated(doc, p, ups[i], batch.kept[i], batch, projects, args.bools["restore"])
			if note := readOnlyNote(ups[i], p.name); note != "" {
				warnings[i] = append(warnings[i], note)
			}
			done.updated++
			if !slices.Contains(done.edited, p.ecosystem) && batch.saved(i) {
				done.edited = append(done.edited, p.ecosystem)
			}
		}
		for _, warning := range warnings[i] {
			if !slices.Contains(doc.Warnings, logging.RedactCredentials(warning)) {
				doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
			}
		}
		r.emitWarnings(warnings[i])
	}
	if !dryRun {
		*r.collectMoves = append(*r.collectMoves, batch.moves...)
	}
	r.noteLockfiles(doc, slices.DeleteFunc(batch.lockNotes, func(note lockNote) bool {
		// Of a lockfile whose edits were not saved there is nothing to say.
		return !slices.ContainsFunc(batch.kept, func(up ecoUpdate) bool {
			return slices.ContainsFunc(up.lockPlans, func(plan *lockPlan) bool { return plan.lockfile == note.lockfile })
		})
	}), projects)

	code, failure := ExitSuccess, ""
	for _, t := range batch.transactions {
		for _, path := range t.result.Changed {
			if !slices.Contains(t.result.RolledBack, path) {
				doc.Changed = append(doc.Changed, path)
			}
		}
		if t.err != nil {
			r.noteFailedWrite(doc, t.result.RolledBack, t.result.Conflicting, t.result.Unrecovered)
			if code == ExitSuccess {
				code = inv.fail(ExitWrite, "apply failed: %v", t.err)
				failure = inv.failure
			}
		}
	}
	if ctx.Err() != nil {
		return done, ExitInterrupted, failure
	}
	return done, code, failure
}

// assessAlso asks the registries about refs, whose projects are assessed
// already, and leaves their other assessments as they are.
func assessAlso(ctx context.Context, refs []ecoRef) {
	projects := ecoProjectsIn(refs)
	copies := make([]*ecoProject, len(projects))
	for i, p := range projects {
		c := *p
		copies[i] = &c
	}
	assessCLIEcoProjects(ctx, copies, func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return slices.ContainsFunc(refs, func(ref ecoRef) bool {
			return ref.project.project.Ecosystem == id && ref.project.project.Dependencies[ref.index].Name == dep.Name
		})
	})
	for _, ref := range refs {
		ref.project.assessments[ref.index] = copies[slices.Index(projects, ref.project)].assessments[ref.index]
	}
}

// noteUpdated adds to doc the rows and the lockfiles left behind of up, the
// update of p, as far as kept says it was written.
func (r *cliRuntime) noteUpdated(doc *planDocument, p *outdatedPackage, up, kept ecoUpdate, batch updateBatch, projects []*ecoProject, restore bool) {
	touched := kept.touched(projects, nil)
	rows := kept
	if !restore {
		// The run lists the moves inside declared specs, and not every
		// lockfile an edited version reaches.
		rows.lockRefs, rows.lockVersions = nil, nil
		for _, plan := range kept.lockPlans {
			for _, e := range plan.entries {
				if len(e.commands) > 0 {
					rows.moved, rows.movedVersions = append(rows.moved, e.ref), append(rows.movedVersions, e.version)
				}
			}
		}
	}
	doc.Changes = append(doc.Changes, writtenRows(rows, p.name, batch.transactions)...)
	doc.Skipped += up.skipped + len(up.pins)
	behind := slices.DeleteFunc(touched, func(p *ecoProject) bool { return lockedIn(p, batch.locked) })
	doc.LockfilesBehind = mergeLockfilesBehind(doc.LockfilesBehind, lockfilesBehind(doc.Workspace, behind, projects, kept.moves, true))
}

// writtenRows are updateRows of up, one of the updates transactions wrote. An
// update can raise a package another has an update for (ecosystem.Raiser):
// the package is listed once, at the version its file ends with, with the
// update that brought it there.
func writtenRows(up ecoUpdate, name string, transactions []batchTransaction) []nuget.PlanRow {
	ends := map[[2]string]string{} // by path and package
	rows := up
	rows.changes, rows.changeRefs, rows.changeVersions = nil, nil, nil
	for i, change := range up.changes {
		if raiser, ok := up.changeRefs[i].project.adapter.(ecosystem.Raiser); ok && !change.ReadOnly {
			if bytes.Equal(change.Before, change.After) {
				continue // an update before it went as far
			}
			for _, t := range transactions {
				for _, whole := range t.changes {
					if whole.ReadOnly || whole.Path != change.Path {
						continue
					}
					for _, raised := range raiser.Raised(whole, "") {
						ends[[2]string{whole.Path, raised.Name}] = raised.Version
					}
				}
			}
		}
		rows.changes, rows.changeRefs = append(rows.changes, change), append(rows.changeRefs, up.changeRefs[i])
		rows.changeVersions = append(rows.changeVersions, up.changeVersions[i])
	}
	return slices.DeleteFunc(updateRows(rows, name), func(row nuget.PlanRow) bool {
		end := ends[[2]string{row.Path, row.Package}]
		return end != "" && end != row.Version
	})
}

// noteLockfiles warns of what a batch could not do in the lockfiles, and
// lists each one it left to restore as behind.
func (r *cliRuntime) noteLockfiles(doc *planDocument, notes []lockNote, projects []*ecoProject) {
	var warnings []string
	for _, note := range notes {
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
