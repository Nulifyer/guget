package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// planEcoUpdateCommand plans update PACKAGE for one ecosystem: the TUI's u
// (no selector or --latest), or v with an explicit --version, for route.refs.
// updateOne decides for both, and the adapter's UpdateVersion
// plans the edits. What the TUI asks about, pins, other packages and failed
// sources, confirmUpdate asks too.
func (r *cliRuntime) planEcoUpdateCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	refs, projects, warnings := route.refs, route.projects, route.warnings
	packageID := args.positionals[0]
	version := args.value("version", "")
	// latest: this command chooses the version.
	latest := version == ""
	name := refs[0].project.adapter.Info().DisplayName

	if reason := readOnlyRefusal(doc.Workspace, packageID, version, refs); reason != "" {
		return mutationPlan{}, inv.fail(ExitRefused, "%s", reason)
	}
	if version != "" && !validAddVersion(refs[0].project, version) {
		return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, name)
	}

	partial := false
	// needScope are the projects read in full, whose other packages may
	// have to move too.
	var needScope []*ecoProject
	assessed := ecoProjectsIn(refs)
	shares := versionSharers(refs)
	if latest {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		metaCtx, cancel := metadataContext(ctx, inv)
		// What takes its version from the same place has a say in it.
		keep := func(id ecosystem.ID, dep ecosystem.Dependency) bool {
			return samePackage(id, dep.Name, packageID) || shares(id, dep)
		}
		// Every package that may have to move with it is read too.
		if scope := neededScope(refs, projects); len(scope) > 0 {
			assessed, needScope, keep = scope, scope, nil
		}
		for _, p := range declaring(projects, shares) {
			if !slices.Contains(assessed, p) {
				assessed = append(assessed, p)
			}
		}
		for _, p := range assessed {
			p.updateTarget, p.project.Prereleases = policy, policy.AlwaysPrerelease()
		}
		assessCLIEcoProjects(metaCtx, assessed, keep)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if timedOut {
			return mutationPlan{}, metadataTimeout(inv, metaCtx, ecoWaiting(assessed)...)
		}
		unread, code := unreadDeclarations(inv, packageID, refs)
		if code != ExitSuccess {
			return mutationPlan{}, code
		}
		if unread != "" {
			partial = true
			warnings = append(warnings, unread)
		}
		for _, ref := range slices.Concat(refs, declarationsOf(assessed, shares)) {
			if warning := unansweredWarning(ref.project.project.Dependencies[ref.index].Name, ref.project.assessments[ref.index].Unanswered); warning != "" && !slices.Contains(warnings, warning) {
				partial = true
				warnings = append(warnings, warning)
			}
		}
	}
	if !latest {
		unchecked, ok := assessSharers(ctx, inv, packageID, version, projects, shares)
		if !ok {
			return mutationPlan{}, ExitInterrupted
		}
		warnings = append(warnings, unchecked...)
		picked, ok := checkPicked(ctx, inv, refs, version)
		switch {
		case !ok:
			return mutationPlan{}, ExitInterrupted
		case len(picked.unpublished) > 0:
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", strings.Join(picked.unpublished, "; "))
		}
		partial = partial || picked.partial
		warnings = append(warnings, picked.warnings...)
	}
	request := singleRequest{refs: refs, version: version, everyProject: !route.explicitFiles, includePinned: args.bools["include-pinned"]}
	if latest {
		request.row = rowOf(refs)
	}
	var one singleUpdate
	settle := func() ecoUpdate {
		one = updateOne(projects, request, func(path string) string { return relOrAbs(doc.Workspace, path) }).withoutFollowers(refs)
		return one.ecoUpdate
	}
	up := settle()
	if len(needScope) > 0 {
		// What the versions about to be written need in turn, through
		// packages nothing declares, may lower or widen the choice.
		readCtx, cancel := metadataContext(ctx, inv)
		failures := readNeeded(readCtx, cliUpdateTarget(args).AlwaysPrerelease(), func() ecoUpdate {
			up = settle()
			return up.toRead()[0]
		})
		timedOut := metadataTimedOut(ctx, readCtx)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if timedOut {
			return mutationPlan{}, metadataTimeout(inv, readCtx)
		}
		for _, failure := range failures {
			partial = true
			warnings = append(warnings, unreadNeedWarning(ecosystem.NuGet, failure.Name, failure.Err))
		}
	}
	switch {
	case up.unanswered != "":
		others := ""
		if len(up.scope) > 1 {
			others = "; nothing changed, --file updates the other projects"
		}
		return mutationPlan{}, inv.fail(ExitSource, "no registry supplied metadata for %s: %s%s", packageID, logging.RedactCredentials(up.unanswered), others)
	case up.stop != nil || up.waiting != "":
		return mutationPlan{}, neededRefusal(inv, projects, packageID, up.stop, up.waiting)
	case one.refusal != "":
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", one.refusal)
	case len(up.edited) == 0 && len(up.stays) > up.sourceless:
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s %s", packageID, strings.Join(up.stays, "; "))
	}
	if !latest {
		needsCtx, cancel := metadataContext(ctx, inv)
		raised, refusal := up.raise(needsCtx, projects)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if refusal != "" {
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", refusal)
		}
		warnings = append(warnings, raised...)
	}
	for _, note := range slices.Concat(up.stays, up.stops) {
		warnings = append(warnings, packageID+" "+note)
	}
	// As u and v: what the user has to agree to is asked about once. A pin
	// that --include-pinned moves is a change like any other.
	doc.AlsoUpdates = slices.DeleteFunc(alsoUpdateRows(up, nil), func(row alsoUpdateRow) bool { return row.own && args.bools["include-pinned"] })
	if code := r.confirmUpdate(ctx, inv, doc, packageID, up.targets, one.failed); code != ExitSuccess {
		return mutationPlan{}, code
	}
	if latest && len(up.edited) > 0 {
		if unchecked := uncheckedWarning(needScope, packageID); unchecked != "" {
			warnings = append(warnings, unchecked)
		}
	}
	warnings = append(warnings, up.lacks...)
	for _, note := range up.passed {
		warnings = append(warnings, packageID+": "+note)
	}
	if route.explicitFiles {
		same := func(id ecosystem.ID, dep ecosystem.Dependency) bool { return samePackage(id, dep.Name, packageID) }
		again := "update " + packageID
		if version != "" {
			again += " --version " + version
		}
		if behind := behindNote(projects, packageID, again+" --all updates", declarationsOf(projects, same), refs, up.edited, up.versions, version != ""); behind != "" {
			warnings = append(warnings, packageID+": "+behind)
		}
	}
	if latest {
		warnings = append(warnings, updateLimitNotes(projects, up)...)
	}
	if latest && !cliUpdateTarget(args).ChecksCompatibility() {
		warnings = append(warnings, updateUnusableWarnings(up, refs, projects)...)
	}
	if !latest {
		pickWarnings, ok := assessToolPicks(ctx, inv, packageID, up)
		if !ok {
			return mutationPlan{}, ExitInterrupted
		}
		warnings = append(warnings, pickWarnings...)
	}
	if !latest {
		needsCtx, cancel := metadataContext(ctx, inv)
		warnings = append(warnings, up.unmet(needsCtx, projects)...)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
	}
	up.sharers, up.noRestore = projects, !args.bools["restore"]
	if err := up.makeChanges(ctx, &filePlan{}); err != nil {
		code := ExitRefused
		if errors.Is(err, ecosystem.ErrNoAnswer) {
			code = ExitSource
		}
		return mutationPlan{}, inv.fail(code, "edit refused: %v", err)
	}
	warnings = append(warnings, up.leftNotes()...)
	if note := readOnlyNote(up, packageID); note != "" {
		warnings = append(warnings, note)
	}
	if latest && len(up.edited)+len(up.pins) == 0 && up.skipped > 0 {
		// Name the version v would pick, as the TUI's status line does.
		if row := notWritten(refs); row != nil {
			where := ""
			if !route.explicitFiles {
				where = ecoProjectName(row.project()) + ": "
			}
			how := "--version " + row.Stable + " updates " + packageID + " anyway"
			if crosses, spec := model.HoldCrossing(row.Dep, row.Versioning(), row.Stable); crosses && spec == "" {
				how = "edit " + row.Dep.EffectiveSpec + " by hand to go past it"
			} else if row.Dep.Held || row.Dep.Pinned {
				how = "--include-pinned " + how
			}
			warnings = append(warnings, fmt.Sprintf("%snothing newer %s; %s", where, row.notOfferedWhy(), how))
		}
		for _, note := range unsureNotes(&request.row) {
			warnings = append(warnings, note.text(packageID))
		}
	}
	if latest && len(up.edited)+len(up.pins) == 0 && up.skipped > 0 {
		warnings = append(warnings, withheldNotes(refs)...)
	}
	rows := updateRows(up, packageID)
	if len(up.changeRefs) > 0 {
		rows = lastingRows(up.changeRefs[0].project.adapter, rows, up.files.rewritten())
	}
	doc.Changes, doc.Skipped = append(doc.Changes, rows...), up.skipped+len(up.pins)
	pending := pendingChanges{}
	touched := up.touched(projects, pending.add)
	r.emitNotes(doc, linkedNotes(packageID, up.linked, up.capped))
	r.emitRebuilt(doc, up.rebuilt)
	warnings = append(warnings, up.held...)
	warnings = append(warnings, lockNotesAt(doc.Workspace, up.lockLeft, up.lockLeftFiles)...)
	plan, notes := r.ecoMutationPlan(doc, args, up.writes(), up.moves, touched, projects, up.locked, pending, partial)
	up.noteKept(doc.LockfilesBehind, projects)
	warnings = append(warnings, notes...)
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan, ExitSuccess
}

// updateLimitNotes are the ecoLimitNotes of up, an update of one package: what
// keeps a declaration it moves below the version its project takes otherwise.
func updateLimitNotes(projects []*ecoProject, up ecoUpdate) []string {
	var moving []ecoListed
	for i, ref := range up.edited {
		if slices.Contains(up.with, ref) {
			continue
		}
		for _, l := range ecoListRows([]*ecoProject{ref.project}, ref.project.project.Dependencies[ref.index].Name, true) {
			if l.declared == ref && l.model != nil {
				row := *l.model
				row.Update, row.Limits, row.Offer.Capped = up.versions[i], up.settled[ref].Limits, up.settled[ref].Over
				l.model = &row
				moving = append(moving, l)
			}
		}
	}
	notes := ecoLimitNotes(projects, moving, moving, make([]*model.Blocker, len(moving)))
	for i, note := range notes {
		// The command names the package: its ecosystem is no news.
		notes[i] = strings.Replace(note, " ("+moving[0].row.Ecosystem+")", "", 1)
	}
	return notes
}

// referenceFiles are the imported files of loaded that a PackageReference or
// GlobalPackageReference of refs comes from.
func referenceFiles(loaded []*ecoProject, refs []ecoRef) []*ecoProject {
	return slices.DeleteFunc(slices.Clone(loaded), func(p *ecoProject) bool {
		return !p.project.Imported || !slices.ContainsFunc(refs, func(ref ecoRef) bool {
			dep := ref.project.project.Dependencies[ref.index]
			return dep.ReferenceOwner != "" && samePath(dep.ReferenceOwner, p.project.Manifest)
		})
	})
}

// readOnlyRefusal is why packageID cannot be updated when none of refs can be
// edited, or "". For a copy that u offers to add to the manifest (adoptEco), it
// is the command that does so, at version or the one its files show.
func readOnlyRefusal(workspace, packageID, version string, refs []ecoRef) string {
	reason := ""
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if dep.Edit.Supported {
			return ""
		}
		reason = cmp.Or(reason, dep.Edit.Reason)
	}
	if ref, _, offer, n := adoptTarget(packageRow{eco: &ecoRow{Row: rowOf(refs), refs: refs}}); n > 0 {
		name, manifest := ref.project.project.Dependencies[ref.index].Name, ownManifest(ref.project)
		command, what := "guget add "+name, strings.TrimSpace(name+" "+cmp.Or(version, offer.Version))
		if version != "" || offer.Version == "" {
			command += " --version " + cmp.Or(version, "VERSION")
		}
		copies := ""
		if n > 1 {
			copies = fmt.Sprintf(" (one of %d copies)", n)
		}
		return fmt.Sprintf("edit refused: %s is read-only here; %s --ecosystem %s --file %s adds %s to %s, and the files stay as they are%s", packageID,
			command, ref.project.project.Ecosystem, relOrAbs(workspace, manifest), what, filepath.Base(manifest), copies)
	}
	return fmt.Sprintf("edit refused: %s is read-only here: %s", packageID, cmp.Or(strings.TrimSuffix(reason, "."), "Guget cannot edit its version"))
}

// declarationsOf are the declarations of projects that keep selects.
func declarationsOf(projects []*ecoProject, keep func(ecosystem.ID, ecosystem.Dependency) bool) []ecoRef {
	var refs []ecoRef
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if keep(p.project.Ecosystem, dep) {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

// declaring are the projects with a declaration keep selects.
func declaring(projects []*ecoProject, keep func(ecosystem.ID, ecosystem.Dependency) bool) []*ecoProject {
	return ecoProjectsIn(declarationsOf(projects, keep))
}

// assessSharers asks the registries about the packages other than packageID
// that take their version from the definition --version writes, to warn of
// one that has no such version. It warns of those it could not read; ok is
// false when ctx ended.
func assessSharers(ctx context.Context, inv *cliInvocation, packageID, version string, projects []*ecoProject, shares func(ecosystem.ID, ecosystem.Dependency) bool) (warnings []string, ok bool) {
	others := func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return shares(id, dep) && !samePackage(id, dep.Name, packageID) && model.FromRegistry(dep)
	}
	users := declaring(projects, others)
	if len(users) == 0 {
		return nil, true
	}
	metaCtx, cancel := metadataContext(ctx, inv)
	assessCLIEcoProjects(metaCtx, users, others)
	timedOut := metadataTimedOut(ctx, metaCtx)
	cancel()
	if ctx.Err() != nil {
		return nil, false
	}
	for _, ref := range declarationsOf(users, others) {
		if ref.index < len(ref.project.assessments) && ref.project.assessments[ref.index].Err == "" && !timedOut {
			continue
		}
		if warning := fmt.Sprintf("could not check that %s has %s", ref.project.project.Dependencies[ref.index].Name, version); !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	return warnings, true
}

// unreadDeclarations is the warning for the editable declarations of refs
// no registry answered for, or "". When that is all of them, it fails.
func unreadDeclarations(inv *cliInvocation, packageID string, refs []ecoRef) (warning string, code ExitCode) {
	editable, failed, reason := 0, 0, ""
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if !dep.Edit.Supported {
			continue
		}
		editable++
		if a := ref.project.assessments[ref.index]; a.Err != "" {
			failed++
			reason = cmp.Or(reason, strings.TrimPrefix(a.Err, dep.Name+": "))
		}
	}
	switch {
	case failed == 0:
		return "", ExitSuccess
	case failed == editable:
		return "", inv.fail(ExitSource, "no registry supplied metadata for %s: %s", packageID, logging.RedactCredentials(reason))
	}
	return fmt.Sprintf("%d declaration(s) of %s left unchanged: %s", failed, packageID, reason), ExitSuccess
}

// readOnlyNote says how many declarations up left because Guget cannot edit
// them, or is "".
func readOnlyNote(up ecoUpdate, packageID string) string {
	if up.readOnly == 0 {
		return ""
	}
	return fmt.Sprintf("%d read-only declaration(s) of %s left unchanged: %s", up.readOnly, packageID, strings.TrimSuffix(up.readOnlyReason, "."))
}

// frameworkOf names the target frameworks ref gives a version to, when its
// package has a version for each: "net8.0", or "".
func frameworkOf(ref ecoRef) string {
	adapter, ok := ref.project.adapter.(*nuget.Adapter)
	if !ok {
		return ""
	}
	return strings.Join(adapter.DefinedFor(ref.project.project, ref.project.project.Dependencies[ref.index]), ", ")
}

// updateVersionRow is the plan row of ref moving to version in path. A version a
// property holds is written there: the row names the property and the other
// packages that take theirs from it.
func updateVersionRow(up ecoUpdate, ref ecoRef, version, path string) nuget.PlanRow {
	id, dep := ref.project.project.Ecosystem, ref.project.project.Dependencies[ref.index]
	row := nuget.PlanRow{Operation: "update version", Package: dep.Name, Version: version, Path: path, TargetFramework: frameworkOf(ref)}
	if dep.Via != ecosystem.ViaProperty || dep.VersionRef == "" || !samePath(path, dep.VersionOwner) {
		return row
	}
	row.Operation = "update property"
	row.Property, _, _ = strings.Cut(dep.VersionRef, " #") // which of several definitions
	definition := model.VersionDefinition(id, dep)
	var others []string
	for _, user := range declarationsOf(up.sharers, func(other ecosystem.ID, dep ecosystem.Dependency) bool {
		return model.VersionDefinition(other, dep) == definition
	}) {
		name := user.project.project.Dependencies[user.index].Name
		if !samePackage(id, name, dep.Name) && !slices.ContainsFunc(others, func(seen string) bool { return samePackage(id, seen, name) }) {
			others = append(others, name)
		}
	}
	slices.SortFunc(others, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	row.SharedWith = strings.Join(others, ", ")
	return row
}

// updateRows are the plan rows of up, an update of packageID.
func updateRows(up ecoUpdate, packageID string) []nuget.PlanRow {
	var rows []nuget.PlanRow
	for i, change := range up.changes {
		if change.ReadOnly {
			continue // only checked, not written
		}
		dep := up.changeRefs[i].project.project.Dependencies[up.changeRefs[i].index]
		if change.Of.Name != "" {
			row := fileRow(change)
			if slices.Contains(up.with, up.changeRefs[i]) || !strings.EqualFold(change.Of.Name, dep.Name) {
				row.RaisedBy = packageID
			}
			if !slices.Contains(rows, row) {
				rows = append(rows, row)
			}
			continue
		}
		refs, versions := up.writtenWith(up.changeRefs[i], up.changeVersions[i])
		if up.changeVersions[i] == "" {
			refs = nil // what a tool rewrites with its lockfile (settle)
		}
		for k, ref := range refs {
			if up.keeps(i, ref, versions[k]) {
				continue
			}
			row := updateVersionRow(up, ref, versions[k], change.Path)
			if change.Create {
				row.Operation = "create file" // a config file its first package writes
			}
			if slices.Contains(up.with, ref) {
				row.RaisedBy = packageID
			}
			// Two lines of one file moving to one version are one row.
			if !slices.Contains(rows, row) {
				rows = append(rows, row)
			}
		}
		for _, raised := range raisedRows(up.changeRefs[i].project.adapter, change, dep.Name) {
			if up.changeVersions[i] == "" && (up.deferLocks || raised.Package == dep.Name) {
				raised.RaisedBy = "" // the lockfile's, of several updates, or its own
			}
			if !slices.Contains(rows, raised) {
				rows = append(rows, raised)
			}
		}
	}
	// What else moves with an entry or a definition the update writes. A
	// user of the entry in a project asked for has its row above.
	for i, ref := range up.along {
		dep := ref.project.project.Dependencies[ref.index]
		row := updateVersionRow(up, ref, up.alongVersions[i], dep.VersionOwner)
		if !samePackage(ref.project.project.Ecosystem, dep.Name, packageID) {
			row.RaisedBy = packageID
		}
		if !slices.Contains(up.scope, ref.project) {
			row.ProjectPath = ref.project.project.Manifest
		}
		if !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	// A move inside the declared spec changes the lockfile alone; list it
	// once per lockfile and version, as the lockfiles guget writes list
	// what moves in them. One left to the package manager moves with
	// --restore only.
	moveRows := make(map[nuget.PlanRow]bool)
	for i, ref := range up.lockRefs {
		dep := ref.project.project.Dependencies[ref.index]
		_, versions := up.writtenWith(ref, up.lockVersions[i])
		for _, version := range versions {
			row := nuget.PlanRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: version, Path: ref.project.project.Lockfile}
			if !moveRows[row] {
				moveRows[row] = true
				rows = append(rows, row)
			}
		}
	}
	for i, ref := range up.moved {
		if up.noRestore {
			break
		}
		dep := ref.project.project.Dependencies[ref.index]
		row := nuget.PlanRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: up.movedVersions[i], Path: ref.project.project.Lockfile}
		if !moveRows[row] {
			moveRows[row] = true
			rows = append(rows, row)
		}
	}
	// Name each file left alone because nothing newer
	// qualifies, and each file whose exact pin --all passed over, once per
	// file, or once for each framework's version in it.
	type place struct{ owner, framework string }
	seen := make(map[place]bool)
	for i, ref := range up.unchanged {
		dep := ref.project.project.Dependencies[ref.index]
		at := place{dep.VersionOwner, frameworkOf(ref)}
		if seen[at] {
			continue
		}
		seen[at] = true
		rows = append(rows, nuget.PlanRow{Operation: nuget.UnchangedOperation, Package: dep.Name, Version: up.unchangedVersions[i], Path: dep.VersionOwner, TargetFramework: at.framework})
	}
	seenPins := make(map[place]bool)
	for _, ref := range up.pins {
		dep := ref.project.project.Dependencies[ref.index]
		at := place{dep.VersionOwner, frameworkOf(ref)}
		if seenPins[at] {
			continue
		}
		seenPins[at] = true
		rows = append(rows, nuget.PlanRow{Operation: nuget.PinnedSkipOperation, Package: dep.Name, Version: dep.Spec, Path: dep.VersionOwner, TargetFramework: at.framework})
	}
	return rows
}

// assessToolPicks asks the registries about the declarations an explicit
// --version could move in the lockfile alone, were the version the package
// manager's own pick (ecosystem.ToolPicker): npm update, poetry update,
// and pdm update take no version, so their adapters must know what the
// tool would pick, as u knows it from the TUI's assessment. A registry that
// fails or does not answer in time leaves
// the manifest edit, which reaches the same version, with a warning. ok is
// false when ctx ended.
func assessToolPicks(ctx context.Context, inv *cliInvocation, packageID string, up ecoUpdate) (warnings []string, ok bool) {
	var need []ecoRef
	for i, ref := range up.edited {
		if picker, isPicker := ref.project.adapter.(ecosystem.ToolPicker); isPicker && picker.NeedsPick(ref.project.project, ref.index, up.versions[i]) {
			need = append(need, ref)
		}
	}
	if len(need) == 0 {
		return nil, true
	}
	metaCtx, cancel := metadataContext(ctx, inv)
	assessCLIEcoProjects(metaCtx, ecoProjectsIn(need), func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return samePackage(id, dep.Name, packageID)
	})
	timedOut := metadataTimedOut(ctx, metaCtx)
	cancel()
	if ctx.Err() != nil {
		return nil, false
	}
	if timedOut {
		return []string{fmt.Sprintf("timed out after %s asking the registry whether the package manager's own update of %s reaches the version; the manifest is edited instead", defaultMetadataTimeout, packageID)}, true
	}
	for _, ref := range need {
		if a := ref.project.assessments[ref.index]; a.Err != "" {
			reason := strings.TrimPrefix(a.Err, ref.project.project.Dependencies[ref.index].Name+": ")
			warnings = append(warnings, fmt.Sprintf("could not ask the registry whether %s's own update of %s reaches the version: %s; the manifest is edited instead", ref.project.project.Tool, packageID, reason))
			break
		}
	}
	return warnings, true
}

// lockfileMoveOperation marks a plan row for a package that moves in a
// lockfile guget writes, or, inside the declared spec, in one the package
// manager writes. The latter runs only with --restore, as part of the
// restore; without it the move waits, and lockfilesBehind lists it.
const lockfileMoveOperation = "update lockfile"

// ecoMutationPlan is a plan made through the ecosystem adapters: the file
// changes, and the restore --restore runs once the write changed files or
// moves wait. The restore covers the projects the changes touched and
// those whose lockfiles the moves change, planned from the files as
// written, with the edited dependencies (pending) and the moves, which
// each project's restore makes as part of it. Without --restore nothing
// runs a tool: doc lists the lockfiles left behind (lockfilesBehind), and
// the returned warnings say how to bring them along. locked are the
// lockfiles the changes write themselves, which are not behind.
func (r *cliRuntime) ecoMutationPlan(doc *planDocument, args cliArgs, changes []edit.Change, moves []pendingMove, touched, projects []*ecoProject, locked []string, pending pendingChanges, partial bool) (mutationPlan, []string) {
	plan := mutationPlan{changes: changes, moves: moves, projects: projects, partial: partial}
	targets := slices.Clone(touched)
	for _, p := range projects {
		if len(pendingMoves(moves).covering([]string{p.project.Manifest})) > 0 && !slices.Contains(targets, p) {
			targets = append(targets, p)
		}
	}
	var notes []string
	if note := packagesConfigWarning(targets, changes); note != "" {
		notes = append(notes, note)
	}
	targets = slices.DeleteFunc(targets, func(p *ecoProject) bool { return restoreRefusal(p) != "" })
	if len(targets) == 0 {
		return plan, notes
	}
	if steps := planEcoRestoreEdited(projects, targets, nil, pending, moves); len(steps) > 0 {
		root := doc.Workspace
		plan.restore = func(ctx context.Context, changed []string) ([]restoreRow, ExitCode) {
			all, reloaded := restoreAsWritten(root, projects, targets)
			return r.runRestorePlan(ctx, planEcoRestoreEdited(all, reloaded, changed, pending, moves), args.bools["interactive"])
		}
	}
	if args.bools["restore"] {
		return plan, notes
	}
	// The lockfiles guget wrote with the change are not behind.
	behind := slices.DeleteFunc(slices.Clone(touched), func(p *ecoProject) bool { return lockedIn(p, locked) })
	doc.LockfilesBehind = lockfilesBehind(doc.Workspace, behind, projects, moves, len(changes) > 0)
	joinMoveCommands(doc, args)
	for i := range doc.LockfilesBehind {
		row := &doc.LockfilesBehind[i]
		if row.unimported = unimportedAdd(row.ProjectPath, doc.Changes, changes, touched); row.unimported != "" {
			row.Restore = ""
		}
	}
	warnings := lockfileWarnings(doc.Workspace, doc.LockfilesBehind, moves, len(changes) > 0)
	if hint := workspaceRestoreHint(doc.Workspace, changes, touched, projects, locked, pending, doc.LockfilesBehind); hint != "" {
		warnings = append(warnings, hint)
	}
	return plan, append(warnings, notes...)
}

// unimportedAdd is the module rows add to the go.mod at manifest, one of
// changes, that no code imports yet, or "".
func unimportedAdd(manifest string, rows []nuget.PlanRow, changes []edit.Change, touched []*ecoProject) string {
	for _, p := range touched {
		adapter, ok := p.adapter.(*gomod.Adapter)
		if !ok || p.project.Manifest != manifest {
			continue
		}
		for _, row := range rows {
			if row.Operation != addOperation || row.RaisedBy != "" || row.Path != manifest {
				continue
			}
			for _, c := range changes {
				if c.Path == manifest && adapter.Unimported(manifest, c.After, row.Package) {
					return row.Package
				}
			}
		}
	}
	return ""
}

// workspaceRestoreSteps restore the .NET projects an edit leaves to restore,
// those it touched and those reading a file it wrote, such as a central
// Directory.Packages.props, but for those whose lock files behind names
// already.
func workspaceRestoreSteps(changes []edit.Change, touched, projects []*ecoProject, pending pendingChanges, behind []lockfileBehindRow) []cliRestoreStep {
	var targets []*ecoProject
	for _, p := range touched {
		if restoresWithDotnet(p) {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 || len(changes) == 0 {
		return nil
	}
	var written []string
	for _, c := range changes {
		if !c.ReadOnly {
			written = append(written, c.Path)
		}
	}
	return slices.DeleteFunc(planEcoRestoreEdited(projects, targets, written, pending, nil), func(step cliRestoreStep) bool {
		return !slices.ContainsFunc(step.Manifests, func(manifest string) bool {
			return !slices.ContainsFunc(behind, func(row lockfileBehindRow) bool { return samePath(row.ProjectPath, manifest) })
		})
	})
}

// workspaceRestoreHint says which .NET projects an edit leaves to restore
// (workspaceRestoreSteps), and how to restore them, or is "". locked are the
// lockfiles guget wrote itself, which it names when changes has them.
func workspaceRestoreHint(workspace string, changes []edit.Change, touched, projects []*ecoProject, locked []string, pending pendingChanges, behind []lockfileBehindRow) string {
	steps := workspaceRestoreSteps(changes, touched, projects, pending, behind)
	if len(steps) == 0 {
		return ""
	}
	var names []string
	restore := "guget restore"
	for _, step := range steps {
		if !slices.Contains(names, step.Label) {
			names = append(names, step.Label)
		}
		if len(steps) <= 3 && len(step.Manifests) > 0 {
			restore += " --file " + relOrAbs(workspace, step.Manifests[0])
		}
	}
	if len(steps) > 3 {
		restore = "guget restore --ecosystem nuget"
	}
	if len(names) > 3 {
		names = []string{plural(len(names), "project")}
	}
	var written []string
	for _, c := range changes {
		if !c.ReadOnly && slices.Contains(locked, c.Path) {
			written = append(written, relOrAbs(workspace, c.Path))
		}
	}
	what := "project files"
	switch len(written) {
	case 0:
	case 1:
		what += " and " + written[0]
	default:
		what += " and " + plural(len(written), "lockfile")
	}
	return fmt.Sprintf("Guget changes %s only; restore %s with --restore, or later with %s", what, strings.Join(names, ", "), restore)
}

// lockfileBehindRow is one project whose lockfile an add, update, or
// remove left behind: its manifests changed, or a move inside a declared
// spec waits for a restore.
type lockfileBehindRow struct {
	Ecosystem   string `json:"ecosystem"`
	Project     string `json:"project"`
	ProjectPath string `json:"projectPath"`
	Lockfile    string `json:"lockfile"`
	// Edited is set when the command edited the project's manifests.
	Edited bool `json:"edited"`
	// PendingMoves are the moves inside declared specs that wait for a
	// restore, which only --restore on the same command makes.
	PendingMoves []pendingMoveRow `json:"pendingMoves"`
	// Restore is the command that brings the lockfile up to date, or ""
	// when it would drop the module the edit adds (unimported).
	Restore string `json:"restore"`
	// what names what the restore brings up to date, for warnings: the
	// lockfile, or LibMan's libraries for a project with no lockfile.
	what string
	// unimported is a Go module the edit adds that no code imports, which
	// the restore's go mod tidy would drop (unimportedAdd).
	unimported string
}

// pendingMoveRow is one move inside a declared spec that did not run, and
// the command that makes it.
type pendingMoveRow struct {
	Package string `json:"package"`
	Version string `json:"version"`
	Command string `json:"command"`
}

// lockfilesBehind lists, per project, the lockfiles a write leaves behind:
// those of the projects whose manifests it edits (touched, when edited),
// and those moves wait to change. A project with nothing to restore, and
// a .NET project with no lock file, are left out.
func lockfilesBehind(workspace string, touched, projects []*ecoProject, moves []pendingMove, edited bool) []lockfileBehindRow {
	rows := []lockfileBehindRow{}
	at := map[string]int{}
	row := func(p *ecoProject, what string) *lockfileBehindRow {
		if i, ok := at[p.project.Manifest]; ok {
			return &rows[i]
		}
		at[p.project.Manifest] = len(rows)
		name := p.project.Name
		if name == "" {
			name = filepath.Base(filepath.Dir(p.project.Manifest))
		}
		if p.project.Lockfile != "" {
			what = relOrAbs(workspace, p.project.Lockfile)
		}
		rows = append(rows, lockfileBehindRow{Ecosystem: string(p.project.Ecosystem), Project: name, ProjectPath: p.project.Manifest,
			Lockfile: p.project.Lockfile, PendingMoves: []pendingMoveRow{}, Restore: "guget restore --file " + relOrAbs(workspace, lockfileProject(p, projects).project.Manifest), what: what})
		return &rows[len(rows)-1]
	}
	if edited {
		for _, p := range touched {
			if workspaceRestore(p) {
				if p.project.Lockfile != "" && !p.project.Imported {
					row(p, "").Edited = true
				}
				continue
			}
			if steps := restoreRefreshes([]*ecoProject{p}, nil, nil); len(steps) > 0 {
				row(p, steps[0].lockfile).Edited = true
			}
		}
	}
	for _, move := range moves {
		if move.edited {
			continue // its edit has the row
		}
		for _, p := range projects {
			if !slices.Contains(move.manifests, p.project.Manifest) {
				continue
			}
			r := row(p, relOrAbs(workspace, move.lockfile))
			if r.Lockfile == "" {
				r.Lockfile = move.lockfile
			}
			version := " --version " + move.version
			if _, raises := p.adapter.(ecosystem.PickUpdater); raises && !move.transitive {
				version = "" // named, it would raise the declaration too
			}
			command := fmt.Sprintf("guget update %s%s --file %s --restore", move.name, version, relOrAbs(workspace, p.project.Manifest))
			r.PendingMoves = append(r.PendingMoves, pendingMoveRow{Package: move.name, Version: move.version, Command: command})
		}
	}
	return rows
}

// lockfileProject is the project of projects to restore for p's lockfile,
// which the members of a workspace share: the one beside it, or without one
// that guget can restore, the first.
func lockfileProject(p *ecoProject, projects []*ecoProject) *ecoProject {
	lockfile := p.project.Lockfile
	beside := func(q *ecoProject) bool { return samePath(filepath.Dir(q.project.Manifest), filepath.Dir(lockfile)) }
	if lockfile == "" || beside(p) {
		return p
	}
	var first *ecoProject
	for _, q := range projects {
		if q.project.Lockfile != lockfile || q.project.Ecosystem != p.project.Ecosystem || q.project.Imported || !canRestore(q) {
			continue
		}
		if beside(q) {
			return q
		}
		first = cmp.Or(first, q)
	}
	return cmp.Or(first, p)
}

// joinMoveCommands gives the moves doc leaves waiting in one lockfile, when
// they are of several packages, one command that makes them all: this one,
// with --restore. They were settled together, and a tool that keeps the other
// locked versions, as pdm update NAME does, refuses one alone that needs
// another.
func joinMoveCommands(doc *planDocument, args cliArgs) {
	packages, files := map[string][]string{}, map[string][]string{}
	for _, row := range doc.LockfilesBehind {
		for _, move := range row.PendingMoves {
			if !slices.Contains(packages[row.Lockfile], move.Package) {
				packages[row.Lockfile] = append(packages[row.Lockfile], move.Package)
			}
			if file := "--file " + relOrAbs(doc.Workspace, row.ProjectPath); !slices.Contains(files[row.Lockfile], file) {
				files[row.Lockfile] = append(files[row.Lockfile], file)
			}
		}
	}
	for _, row := range doc.LockfilesBehind {
		if len(packages[row.Lockfile]) < 2 {
			continue
		}
		command := append([]string{"guget", "update"}, args.positionals...)
		command = append(command, passFlags(args, "version", "update-target", "latest-compatible", "include-pinned")...)
		if len(args.positionals) > 0 && len(doc.Fixes) == 0 {
			command = append(command, "--"+includeNeededFlag)
		}
		command = append(append(command, files[row.Lockfile]...), "--restore")
		for i := range row.PendingMoves {
			row.PendingMoves[i].Command = strings.Join(command, " ")
		}
	}
}

// lockfileWarnings say what rows leave behind and how to bring it along:
// the lockfiles behind the edits, which a restore updates, and each move
// inside a declared spec, which nothing made and which only --restore on
// the same command makes, since a later restore does not know of it. For a
// picked version whose declaration was edited, they name the tool's command
// that locks exactly it.
func lockfileWarnings(workspace string, rows []lockfileBehindRow, moves []pendingMove, edited bool) []string {
	var warnings []string
	var lockfiles, restore []string
	for _, row := range rows {
		if !row.Edited {
			continue
		}
		if row.unimported != "" {
			warnings = append(warnings, fmt.Sprintf("%s is behind: import %s, then run guget restore --file %s, which drops a module no package needs; add --restore keeps it", row.what, row.unimported, relOrAbs(workspace, row.ProjectPath)))
			continue
		}
		if !slices.Contains(lockfiles, row.what) { // members share their workspace's
			lockfiles = append(lockfiles, row.what)
		}
		if file := strings.TrimPrefix(row.Restore, "guget restore "); !slices.Contains(restore, file) {
			restore = append(restore, file)
		}
	}
	if edited && len(lockfiles) > 0 {
		command := "guget restore " + strings.Join(restore, " ")
		if len(restore) > 3 {
			command = "guget restore"
		}
		warnings = append(warnings, fmt.Sprintf("Guget runs no package manager; to bring %s up to date, pass --restore, or run %s later",
			strings.Join(lockfiles, ", "), command))
	}
	for _, move := range moves {
		if move.edited && len(move.commands) > 0 {
			where := ""
			if dir := relOrAbs(workspace, filepath.Dir(move.lockfile)); dir != "." {
				where = " in " + dir
			}
			warnings = append(warnings, fmt.Sprintf("restore alone may lock another %s than %s; to lock %s, run%s: %s", move.name, move.version, move.version, where, lockfileRefresh{commands: move.commands}))
		}
	}
	for _, row := range rows {
		for _, move := range row.PendingMoves {
			warnings = append(warnings, fmt.Sprintf("%s %s is inside the declared range, so only %s moves; Guget runs the package manager only with --restore, so nothing changed for it. Make the move with: %s",
				move.Package, move.Version, row.what, move.Command))
		}
	}
	return warnings
}

// restoreAsWritten is projects with touched loaded again as written
// (asWritten), and those reloaded touched projects.
func restoreAsWritten(root string, projects, touched []*ecoProject) (all, targets []*ecoProject) {
	targets = asWritten(root, projects, touched)
	all = slices.Clone(projects)
	for i, p := range touched {
		if at := slices.Index(all, p); at >= 0 {
			all[at] = targets[i]
		} else {
			all = append(all, targets[i])
		}
	}
	return all, targets
}

// onlyNuGet reports whether --ecosystem names NuGet alone.
func onlyNuGet(args cliArgs) bool {
	values := args.values["ecosystem"]
	if len(values) == 0 {
		return false
	}
	for _, id := range values {
		if id != string(ecosystem.NuGet) {
			return false
		}
	}
	return true
}

// mutationRoute is where add, update, or remove works: targets (add) or
// declarations of PACKAGE (update, remove).
type mutationRoute struct {
	targets []*ecoProject
	refs    []ecoRef
	// projects are every loaded project, for the lockfiles an edit leaves
	// behind.
	projects []*ecoProject
	// explicitFiles is true for --file, false for --all.
	explicitFiles bool
	warnings      []string
	// transitive are the projects update looks for the package in their
	// resolved graphs, when no project in scope declares it.
	transitive []*ecoProject
	// mayHave are the manifests in scope that could not be read and may have
	// the package update or remove is about, so that the result is partial.
	mayHave []unreadManifest
}

// centralEntries are the PackageVersion entries of packageID that no
// project references, in the central files the --file values name, or in
// every one with none, and the NuGet projects and files they were loaded
// with. An entry counts when it pins the package for a project that gets it
// from others (CentralPackageTransitivePinningEnabled), or when version
// asks for one it is not at. Without --file values there are none when a
// project references the package: the references move then.
func (r *cliRuntime) centralEntries(snapshot *workspaceSnapshot, workspace, packageID, version string, files []string, policy UpdateTarget) ([]ecoRef, []*ecoProject) {
	id, listed := strings.ToLower(packageID), false
	for _, p := range snapshot.ParsedProjects {
		if len(files) == 0 && referencesPackage(p, packageID) {
			return nil, nil
		}
		_, central := p.CentralVersions[id]
		listed = listed || central
	}
	if !listed {
		return nil, nil
	}
	named := make([]string, len(files))
	for i, raw := range files {
		named[i] = raw
		if !filepath.IsAbs(raw) {
			named[i] = filepath.Join(workspace, raw)
		}
	}
	projects := r.loadCLINuGetFiles(snapshot, policy)
	var refs []ecoRef
	found := map[string]bool{}
	for _, p := range projects {
		if !p.project.Imported {
			continue
		}
		at := slices.IndexFunc(named, func(path string) bool { return sameOwnerFile(path, p.project.Manifest) })
		if len(files) > 0 && at < 0 {
			continue
		}
		for i, dep := range p.project.Dependencies {
			if !strings.EqualFold(dep.Name, packageID) || dep.Kind != centralVersionKind || nuget.TakesCentralVersion(snapshot.ParsedProjects, p.project.Manifest, packageID) {
				continue
			}
			if len(dep.PinsFor) > 0 || version != "" && dep.Spec != version {
				refs = append(refs, ecoRef{p, i})
				if at >= 0 {
					found[named[at]] = true
				}
			}
		}
	}
	if len(found) < len(files) {
		return nil, nil // one of the files is not such a file
	}
	return refs, projects
}

// routeMutation decides which ecosystem add, update, or remove works on.
// add goes to the ecosystem of its --file targets. update and remove go to
// the one ecosystem that declares the package in scope, and are refused
// when several do and --ecosystem does not choose.
func (r *cliRuntime) routeMutation(ctx context.Context, verb string, inv *cliInvocation, doc *planDocument, snapshot *workspaceSnapshot, scope cliEcosystemScope) (route mutationRoute, code ExitCode) {
	args, workspace := inv.args, doc.Workspace
	packageID := args.positionals[0]
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, cliUpdateTarget(args))
	unread := unreadManifests(snapshot, projects, loadWarnings)
	var mayHave []unreadManifest
	defer func() { route.mayHave = mayHave }()
	warnings := append(scope.turnedOff(), loadWarnings...)
	if verb == "add" && len(args.values["file"]) == 0 {
		chosen, code := r.addTargets(ctx, inv, doc, scope, projects, snapshot, unread, warnings)
		if code != ExitSuccess {
			return mutationRoute{}, code
		}
		args.values["file"] = chosen
	}
	asked := unreadAsked(inv, workspace, unread)
	// Among several projects in one folder, the one meant is the one the
	// command can change.
	narrow := func(manifests []string) []string {
		if verb == "add" {
			return mainManifests(those(manifests, addManifests(scope, projects, snapshot.ParsedProjects)))
		}
		var declaring []string
		for _, ref := range ecoDeclarations(projects, packageID) {
			declaring = append(declaring, ownManifest(ref.project))
		}
		for _, p := range snapshot.ParsedProjects {
			if referencesPackage(p, packageID) {
				declaring = append(declaring, p.FilePath)
			}
		}
		return those(manifests, declaring)
	}
	if code := resolveFileTargets(inv, scope, projects, snapshot.ParsedProjects, workspace, unread, narrow); code != ExitSuccess {
		return mutationRoute{}, code
	}
	files, all := args.values["file"], args.bools["all"]
	matched, rest := ecoFileTargets(projects, workspace, files)
	for _, raw := range rest {
		if owner := readsFile(projects, workspace, raw); owner != nil {
			return mutationRoute{}, inv.fail(ExitUsage, "%s is not a project of its own; %s includes it, so pass --file %s", raw, filepath.Base(owner.project.Manifest), relOrAbs(workspace, owner.project.Manifest))
		}
	}
	if verb == "add" {
		return r.routeAdd(inv, snapshot, workspace, projects, matched, rest, warnings)
	}
	mayHave = thatTake(asked, queryEcosystem(packageID))
	// declarations are the package's in projects, in the --kind sections.
	kinds := args.values["kind"]
	var anywhere []ecoRef
	declarations := func(projects []*ecoProject) []ecoRef {
		found := ecoDeclarations(projects, packageID)
		anywhere = append(anywhere, found...)
		return inSections(found, kinds)
	}
	var refs []ecoRef
	var undeclared []string
	if all {
		refs = declarations(projects)
	} else {
		for _, raw := range files {
			if ps, ok := matched[raw]; ok {
				found := declarations(ps)
				if len(found) == 0 {
					undeclared = append(undeclared, raw)
				}
				refs = append(refs, found...)
			}
		}
	}
	// nugetProjects are the .NET projects in scope.
	var nugetProjects []*ecoProject
	if scope.wants(ecosystem.NuGet) && (all || len(rest) > 0) {
		if verb == "update" && len(refs) == 0 && len(kinds) == 0 && len(rest) == len(files) {
			// A central version no project references is an entry of its file.
			if entries, loaded := r.centralEntries(snapshot, workspace, packageID, args.value("version", ""), files, cliUpdateTarget(args)); len(entries) > 0 {
				return mutationRoute{refs: entries, projects: loaded, explicitFiles: !all, warnings: warnings}, ExitSuccess
			}
		}
		targets, loaded, err := r.nugetTargets(snapshot, workspace, rest, all, cliUpdateTarget(args))
		if err != nil {
			return mutationRoute{}, inv.fail(ExitUsage, "%v", err)
		}
		for _, p := range targets {
			found := declarations([]*ecoProject{p})
			if len(found) == 0 && !all {
				undeclared = append(undeclared, relOrAbs(workspace, p.project.Manifest))
			}
			refs = append(refs, found...)
		}
		if verb == "remove" && all {
			// A reference projects get from a file they import is removed
			// there, for all of them, as d does in All Projects.
			refs = append(refs, declarations(referenceFiles(loaded, refs))...)
		}
		nugetProjects = targets
		projects = append(slices.Clip(projects), loaded...)
	}
	for _, kind := range kinds {
		if len(inSections(refs, []string{kind})) > 0 {
			continue
		}
		if len(anywhere) == 0 && len(mayHave) > 0 {
			return mutationRoute{}, r.failUnread(inv, &doc.Warnings, warnings, mayHave[0].warning)
		}
		where := ""
		if has := sectionsOf(anywhere); len(has) > 0 {
			where = "; it is in " + strings.Join(has, ", ")
		}
		return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared in %s%s", packageID, kind, where)
	}
	ids := ecosystemsOf(refs)
	if len(ids) > 1 {
		return mutationRoute{}, inv.fail(ExitRefused, "%s is declared in more than one ecosystem here (%s); choose one with --ecosystem", packageID, strings.Join(ids, ", "))
	}
	if !all && len(rest) > 0 && !scope.wants(ecosystem.NuGet) {
		if !ecosystemEnabled(ecosystem.NuGet) && verb != "update" {
			return mutationRoute{}, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		return mutationRoute{}, inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}
	if len(ids) == 1 {
		// update refuses a file that does not declare the package; remove
		// leaves such a file alone.
		if len(undeclared) > 0 && verb == "update" {
			return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared in %s", packageID, strings.Join(append(undeclared[:1], kinds...), ": "))
		}
		return mutationRoute{refs: refs, projects: projects, explicitFiles: !all, warnings: warnings}, ExitSuccess
	}
	// update of a package no project in scope declares plans a fix for
	// it where the projects resolve it transitively. A file they import has
	// no graph of its own.
	if verb == "update" {
		others := slices.DeleteFunc(slices.Clone(projects), func(p *ecoProject) bool { return p.project.Ecosystem == ecosystem.NuGet })
		if candidates := append(transitiveCandidates(others, matched, files, all), nugetProjects...); len(candidates) > 0 {
			graphs := slices.DeleteFunc(slices.Clone(projects), func(p *ecoProject) bool { return p.project.Imported })
			return mutationRoute{transitive: candidates, projects: graphs, explicitFiles: !all, warnings: warnings}, ExitSuccess
		}
	}
	if len(undeclared) > 0 {
		return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared in %s", packageID, undeclared[0])
	}
	if len(mayHave) > 0 {
		return mutationRoute{}, r.failUnread(inv, &doc.Warnings, warnings, mayHave[0].warning)
	}
	return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared by any project in the selected scope", packageID)
}
