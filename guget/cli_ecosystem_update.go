package main

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// planEcoUpdateCommand plans update for one ecosystem other than NuGet:
// the TUI's u (no selector or --latest), or an explicit --version, for each
// declaration in route.refs, with the TUI's planner (settleEcoPackage
// and the adapter's UpdateVersion). Without --include-pinned, exact pins
// are left where they are and listed with --all, and refused when named
// with --file, as NuGet's are; --include-pinned moves them, keeping their
// form.
//
// An update without PACKAGE nests it only for a central version no project
// references (centralEntries), with --version: the version is settled, so no
// other is chosen and nothing is asked here. The other ecosystems' packages go
// to updateTogether.
func (r *cliRuntime) planEcoUpdateCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	refs, projects, warnings := route.refs, route.projects, route.warnings
	packageID := args.positionals[0]
	version := args.value("version", "")
	latest := version == ""
	name := refs[0].project.adapter.Info().DisplayName

	if reason := readOnlyRefusal(packageID, refs); reason != "" {
		return mutationPlan{}, inv.fail(ExitRefused, "%s", reason)
	}
	if version != "" {
		if _, ok := refs[0].project.adapter.Versioning().Compare(version, version); !ok {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, name)
		}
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
			p.updateTarget = policy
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
	skipPins := (!route.explicitFiles || r.keepHolds) && !args.bools["include-pinned"]
	if !latest && r.collectMoves == nil {
		unchecked, ok := assessSharers(ctx, inv, packageID, version, projects, shares)
		if !ok {
			return mutationPlan{}, ExitInterrupted
		}
		warnings = append(warnings, unchecked...)
	}
	settle := func() ecoUpdate {
		if !latest {
			return settleEcoPackage(projects, refs, model.SettleRequest{Pick: exactPick(version), Options: model.UpdateOptions{SkipPins: skipPins, Exact: true, Downgrade: !r.keepHolds},
				Needs: model.IgnoreNeeds, EveryProject: !route.explicitFiles})
		}
		pick := func(row model.Row) (string, bool) {
			switch {
			case args.bools["include-pinned"]:
				// Past holds too, rewriting each in its form.
				return row.UpdatePastHolds(), false
			case !skipPins && row.UpdateTo() == "" && row.PastHold != "":
				// Nothing newer is inside the hold: u's version is past it,
				// which --file refuses below without --include-pinned.
				return row.PastHold, false
			}
			return row.UpdateTo(), false
		}
		return settleEcoPackage(projects, refs, model.SettleRequest{Pick: pick, Options: model.UpdateOptions{SkipPins: skipPins}, Needs: model.AddNeeded, EveryProject: !route.explicitFiles})
	}
	up := settle()
	if reader, ok := refs[0].project.adapter.(ecosystem.UpdateReader); ok && len(needScope) > 0 {
		// What the versions about to be written need in turn, through
		// packages nothing declares, may lower or widen the choice.
		readCtx, cancel := metadataContext(ctx, inv)
		failures := readNeeded(readCtx, reader, cliUpdateTarget(args).AlwaysPrerelease(), func() ecoUpdate {
			up = settle()
			return up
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
			warnings = append(warnings, unreadNeedWarning(failure.Name, failure.Err))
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
		return mutationPlan{}, neededRefusal(inv, assessed, packageID, up.stop, up.waiting)
	case len(up.edited) == 0 && len(up.stays) > 0:
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s %s", packageID, strings.Join(up.stays, "; "))
	}
	for _, note := range slices.Concat(up.stays, up.stops) {
		warnings = append(warnings, packageID+" "+note)
	}
	if refusal := pinRefusal(up, args.bools["include-pinned"]); refusal != "" {
		return mutationPlan{}, inv.fail(ExitRefused, "%s", refusal)
	}
	if latest && len(up.edited) > 0 {
		// As u: every other declaration that must move is asked about once.
		doc.AlsoUpdates = alsoUpdateRows(up, nil)
		if code := r.confirmNeeded(ctx, inv, doc, updateNamed(packageID, up.targets)); code != ExitSuccess {
			return mutationPlan{}, code
		}
		if unchecked := uncheckedWarning(needScope, packageID); unchecked != "" {
			warnings = append(warnings, unchecked)
		}
	}
	if r.collectMoves != nil {
		up.along, up.alongVersions, up.lacks = nil, nil, nil // the run settled what shares a version
	}
	warnings = append(warnings, slices.Concat(up.lacks, up.passed)...)
	if route.explicitFiles && r.collectMoves == nil {
		same := func(id ecosystem.ID, dep ecosystem.Dependency) bool { return samePackage(id, dep.Name, packageID) }
		if behind := behindNote(packageID, "update "+packageID+" --all updates", declarationsOf(projects, same), refs, up.edited, up.versions); behind != "" {
			warnings = append(warnings, packageID+": "+behind)
		}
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
	up.sharers = projects
	up.deferLocks = r.deferLocks != nil
	if err := up.makeChanges(ctx, &filePlan{}); err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	if r.deferLocks != nil {
		// The run writes the lockfiles at the end.
		r.deferLocks.planned(up.writes())
	}
	if note := readOnlyNote(up, packageID); note != "" {
		warnings = append(warnings, note)
	}
	if latest && len(up.edited)+len(up.pins) == 0 && up.skipped > 0 {
		// Name the version v would pick, as the TUI's status line does.
		for _, ref := range refs {
			row := newEcoPackageRow(ref.project, ref.index)
			if row.eco.Update == "" && row.eco.Stable != "" {
				where := ""
				if !route.explicitFiles {
					where = ecoProjectName(ref.project) + ": "
				}
				flags := "--version " + row.eco.Stable
				if dep := ref.project.project.Dependencies[ref.index]; dep.Held || dep.Pinned {
					flags = "--include-pinned " + flags
				}
				warnings = append(warnings, fmt.Sprintf("%snothing newer %s; %s updates %s anyway", where, row.eco.notOfferedWhy(), flags, packageID))
				break
			}
		}
	}
	doc.Changes, doc.Skipped = append(doc.Changes, updateRows(up, packageID)...), up.skipped+len(up.pins)
	pending := pendingChanges{}
	touched := up.touched(projects, pending.add)
	warnings = append(warnings, up.held...)
	warnings = append(warnings, lockNotesAt(doc.Workspace, up.lockLeft, up.lockLeftFiles)...)
	plan, notes := r.ecoMutationPlan(doc, args, up.writes(), up.moves, touched, projects, up.locked, pending, partial)
	warnings = append(warnings, notes...)
	if route.nuget != nil && !args.bools["restore"] {
		// The lock files of the projects the entries are for, as for a
		// reference's update.
		var behind []lockfileBehindRow
		for _, row := range doc.Changes {
			behind = mergeLockfilesBehind(behind, nugetLockfilesBehind(doc.Workspace, route.nuget.ParsedProjects, []nuget.PlanRow{row}, row.Package))
		}
		doc.LockfilesBehind = append(doc.LockfilesBehind, slices.DeleteFunc(behind, func(row lockfileBehindRow) bool { return slices.Contains(up.locked, row.Lockfile) })...)
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan, ExitSuccess
}

// readOnlyRefusal is why packageID cannot be updated when none of refs can be
// edited, or "".
func readOnlyRefusal(packageID string, refs []ecoRef) string {
	reason := ""
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if dep.Edit.Supported {
			return ""
		}
		reason = cmp.Or(reason, dep.Edit.Reason)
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

// pinRefusal is why up cannot go ahead for a pin or a hold, or "". Without
// includePinned, moving an exact pin or going past a hold is a choice the
// user makes on purpose, as for a NuGet pin.
func pinRefusal(up ecoUpdate, includePinned bool) string {
	if !includePinned {
		// Those moved along are in the question (confirmNeeded). An exact
		// pin is named before a hold.
		var refused *ecoRef
		for i, ref := range up.asks {
			if slices.Contains(up.with, ref) || slices.Contains(up.along, ref) {
				continue
			}
			if pinned := ref.project.project.Dependencies[ref.index].Pinned; refused == nil || pinned {
				if refused = &up.asks[i]; pinned {
					break
				}
			}
		}
		if refused != nil {
			dep := refused.project.project.Dependencies[refused.index]
			return fmt.Sprintf("edit refused: %s is pinned at %q in %s; pass --include-pinned to update it", dep.Name, dep.EffectiveSpec, cmp.Or(dep.VersionOwner, refused.project.project.Manifest))
		}
	}
	if refusal := up.holdRefusal(func(path string) string { return path }); refusal != "" {
		return "edit refused: " + refusal
	}
	return ""
}

// readOnlyNote says how many declarations up left because Guget cannot edit
// them, or is "".
func readOnlyNote(up ecoUpdate, packageID string) string {
	if up.readOnly == 0 {
		return ""
	}
	return fmt.Sprintf("%d read-only declaration(s) of %s left unchanged: %s", up.readOnly, packageID, strings.TrimSuffix(up.readOnlyReason, "."))
}

// updateRows are the plan rows of up, an update of packageID.
func updateRows(up ecoUpdate, packageID string) []nuget.PlanRow {
	var rows []nuget.PlanRow
	for i, change := range up.changes {
		if change.ReadOnly {
			continue // only checked, not written
		}
		dep := up.changeRefs[i].project.project.Dependencies[up.changeRefs[i].index]
		row := nuget.PlanRow{Operation: "update version", Package: dep.Name, Version: up.changeVersions[i], Path: change.Path}
		if slices.Contains(up.with, up.changeRefs[i]) {
			row.RaisedBy = packageID
		}
		// Two lines of one file moving to one version are one row.
		if !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
		for _, raised := range raisedRows(up.changeRefs[i].project.adapter, change, dep.Name) {
			if !slices.Contains(rows, raised) {
				rows = append(rows, raised)
			}
		}
	}
	// What else moves with an entry or a definition the update writes. A
	// user of the entry in a project asked for has its row above.
	for i, ref := range up.along {
		dep := ref.project.project.Dependencies[ref.index]
		row := nuget.PlanRow{Operation: "update version", Package: dep.Name, Version: up.alongVersions[i], Path: dep.VersionOwner}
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
	// what moves in them.
	moveRows := make(map[nuget.PlanRow]bool)
	for i, ref := range up.lockRefs {
		dep := ref.project.project.Dependencies[ref.index]
		row := nuget.PlanRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: up.lockVersions[i], Path: ref.project.project.Lockfile}
		if !moveRows[row] {
			moveRows[row] = true
			rows = append(rows, row)
		}
	}
	for i, ref := range up.moved {
		dep := ref.project.project.Dependencies[ref.index]
		row := nuget.PlanRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: up.movedVersions[i], Path: ref.project.project.Lockfile}
		if !moveRows[row] {
			moveRows[row] = true
			rows = append(rows, row)
		}
	}
	// Like NuGet's update, name each file left alone because nothing newer
	// qualifies, and each file whose exact pin --all passed over, once per
	// file.
	seen := make(map[string]bool)
	for i, ref := range up.unchanged {
		dep := ref.project.project.Dependencies[ref.index]
		if seen[dep.VersionOwner] {
			continue
		}
		seen[dep.VersionOwner] = true
		rows = append(rows, nuget.PlanRow{Operation: nuget.UnchangedOperation, Package: dep.Name, Version: up.unchangedVersions[i], Path: dep.VersionOwner})
	}
	seenPins := make(map[string]bool)
	for _, ref := range up.pins {
		dep := ref.project.project.Dependencies[ref.index]
		if seenPins[dep.VersionOwner] {
			continue
		}
		seenPins[dep.VersionOwner] = true
		rows = append(rows, nuget.PlanRow{Operation: nuget.PinnedSkipOperation, Package: dep.Name, Version: dep.Spec, Path: dep.VersionOwner})
	}
	return rows
}

// assessToolPicks asks the registries about the declarations an explicit
// --version could move in the lockfile alone, were the version the package
// manager's own pick (ecosystem.ToolPicker): npm update, poetry update,
// and pdm update take no version, so their adapters must know what the
// tool would pick, as u knows it from the TUI's assessment. Nothing else
// is assessed: no other plan depends on the registry, so --version asks
// none for it. A registry that fails or does not answer in time leaves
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

// lockfileMoveOperation marks a plan row for an update inside the declared
// spec that the package manager makes in the lockfile alone, leaving the
// manifest as it is. It runs only with --restore, as part of the restore;
// without it the move waits, and lockfilesBehind lists it.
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
	if len(targets) == 0 {
		return plan, nil
	}
	if steps := planEcoRestoreEdited(projects, targets, nil, pending, moves); len(steps) > 0 {
		root := doc.Workspace
		plan.restore = func(ctx context.Context, changed []string) ([]restoreRow, ExitCode) {
			all, reloaded := restoreAsWritten(root, projects, targets)
			return r.runRestorePlan(ctx, planEcoRestoreEdited(all, reloaded, changed, pending, moves), false)
		}
	}
	if args.bools["restore"] {
		return plan, nil
	}
	if r.collectMoves != nil && !args.bools["dry-run"] {
		*r.collectMoves = append(*r.collectMoves, moves...)
	}
	// The lockfiles guget wrote with the change are not behind.
	behind := slices.DeleteFunc(slices.Clone(touched), func(p *ecoProject) bool { return lockedIn(p, locked) })
	doc.LockfilesBehind = lockfilesBehind(doc.Workspace, behind, projects, moves, len(changes) > 0)
	if r.collectMoves != nil {
		// An update without PACKAGE says it once for the run.
		return plan, nil
	}
	warnings := lockfileWarnings(doc.Workspace, doc.LockfilesBehind, moves, len(changes) > 0)
	if hint := workspaceRestoreHint(doc.Workspace, changes, touched, projects, pending); hint != "" {
		warnings = append(warnings, hint)
	}
	return plan, warnings
}

// workspaceRestoreHint says which .NET projects an edit leaves to restore,
// those it touched and those reading a file it wrote, such as a central
// Directory.Packages.props, and how to restore them. It is "" when the
// edit touched no .NET project.
func workspaceRestoreHint(workspace string, changes []edit.Change, touched, projects []*ecoProject, pending pendingChanges) string {
	var targets []*ecoProject
	for _, p := range touched {
		if workspaceRestore(p) {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 || len(changes) == 0 {
		return ""
	}
	var written []string
	for _, c := range changes {
		if !c.ReadOnly {
			written = append(written, c.Path)
		}
	}
	steps := planEcoRestoreEdited(projects, targets, written, pending, nil)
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
	return fmt.Sprintf("Guget changes project files only; restore %s with --restore, or later with %s", strings.Join(names, ", "), restore)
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
	// Restore is the command that brings the lockfile up to date.
	Restore string `json:"restore"`
	// what names what the restore brings up to date, for warnings: the
	// lockfile, or LibMan's libraries for a project with no lockfile.
	what string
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
// a .NET project, which keeps its own restore flow, are left out.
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
			Lockfile: p.project.Lockfile, PendingMoves: []pendingMoveRow{}, Restore: "guget restore --file " + relOrAbs(workspace, p.project.Manifest), what: what})
		return &rows[len(rows)-1]
	}
	if edited {
		for _, p := range touched {
			if steps := restoreRefreshes([]*ecoProject{p}, nil, nil); len(steps) > 0 {
				row(p, steps[0].lockfile).Edited = true
			}
		}
	}
	for _, move := range moves {
		for _, p := range projects {
			if !slices.Contains(move.manifests, p.project.Manifest) {
				continue
			}
			r := row(p, relOrAbs(workspace, move.lockfile))
			if r.Lockfile == "" {
				r.Lockfile = move.lockfile
			}
			command := fmt.Sprintf("guget update %s --version %s --file %s --restore", move.name, move.version, relOrAbs(workspace, p.project.Manifest))
			r.PendingMoves = append(r.PendingMoves, pendingMoveRow{Package: move.name, Version: move.version, Command: command})
		}
	}
	return rows
}

// lockfileWarnings say what rows leave behind and how to bring it along:
// the lockfiles behind the edits, which a restore updates, and each move
// inside a declared spec, which nothing made and which only --restore on
// the same command makes, since a later restore does not know of it.
func lockfileWarnings(workspace string, rows []lockfileBehindRow, moves []pendingMove, edited bool) []string {
	var warnings []string
	var lockfiles, restore []string
	for _, row := range rows {
		if !row.Edited {
			continue
		}
		lockfiles = append(lockfiles, row.what)
		restore = append(restore, "--file "+relOrAbs(workspace, row.ProjectPath))
	}
	if edited && len(lockfiles) > 0 {
		command := "guget restore " + strings.Join(restore, " ")
		if len(restore) > 3 {
			command = "guget restore"
		}
		warnings = append(warnings, fmt.Sprintf("Guget runs no package manager; to bring %s up to date, pass --restore, or run %s later",
			strings.Join(lockfiles, ", "), command))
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

// mutationRoute is where add, update, or remove works: NuGet's pipeline
// (nugetFiles, the --file values it takes), or another ecosystem's targets
// (add) or declarations of PACKAGE (update, remove).
type mutationRoute struct {
	nugetFiles *[]string
	targets    []*ecoProject
	refs       []ecoRef
	// projects are every loaded project of the other ecosystems, for the
	// lockfiles an edit leaves behind.
	projects []*ecoProject
	// explicitFiles is true for --file, false for --all.
	explicitFiles bool
	warnings      []string
	// nuget is the workspace scan when refs are PackageVersion entries of
	// central files that no project references (centralEntries).
	nuget *workspaceSnapshot
	// transitive are the projects update looks for the package in their
	// resolved graphs, when no project in scope declares it.
	transitive []*ecoProject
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
func (r *cliRuntime) routeMutation(ctx context.Context, verb string, inv *cliInvocation, snapshot *workspaceSnapshot, workspace string, scope cliEcosystemScope) (mutationRoute, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	projects, loadWarnings := r.loadEcoProjects(snapshot, scope, cliUpdateTarget(args))
	if verb == "add" && len(args.values["file"]) == 0 {
		chosen, code := r.addTargets(ctx, inv, scope, projects, snapshot, workspace)
		if code != ExitSuccess {
			return mutationRoute{}, code
		}
		args.values["file"] = chosen
	}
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
	if code := resolveFileTargets(inv, scope, projects, snapshot.ParsedProjects, workspace, narrow); code != ExitSuccess {
		return mutationRoute{}, code
	}
	files, all := args.values["file"], args.bools["all"]
	matched, rest := ecoFileTargets(projects, workspace, files)
	for _, raw := range rest {
		if owner := readsFile(projects, workspace, raw); owner != nil {
			return mutationRoute{}, inv.fail(ExitUsage, "%s is not a project of its own; %s includes it, so pass --file %s", raw, filepath.Base(owner.project.Manifest), relOrAbs(workspace, owner.project.Manifest))
		}
	}
	warnings := append(scope.turnedOff(), loadWarnings...)
	if verb == "add" {
		return routeAdd(inv, projects, matched, rest, warnings)
	}
	var refs []ecoRef
	var undeclared []string
	if all {
		refs = ecoDeclarations(projects, packageID)
	} else {
		for _, raw := range files {
			if ps, ok := matched[raw]; ok {
				found := ecoDeclarations(ps, packageID)
				if len(found) == 0 {
					undeclared = append(undeclared, raw)
				}
				refs = append(refs, found...)
			}
		}
	}
	if verb == "update" && len(refs) == 0 && scope.wants(ecosystem.NuGet) && (all || len(rest) == len(files)) {
		// A central version no project references is an entry of its file.
		if entries, loaded := r.centralEntries(snapshot, workspace, packageID, args.value("version", ""), files, cliUpdateTarget(args)); len(entries) > 0 {
			return mutationRoute{refs: entries, projects: loaded, explicitFiles: !all, warnings: warnings, nuget: snapshot}, ExitSuccess
		}
	}
	nugetDeclares := false
	if all {
		for _, project := range snapshot.ParsedProjects {
			nugetDeclares = nugetDeclares || referencesPackage(project, packageID)
		}
	}
	// update with --file goes to NuGet's pipeline when a NuGet file
	// declares the package; NuGet files that only get it transitively
	// take the transitive fix below.
	var nugetFileTargets []*msbuild.ParsedProject
	nugetFilesDeclare := true
	if verb == "update" && !all && len(rest) > 0 && scope.wants(ecosystem.NuGet) {
		if targets, err := mutationTargets(snapshot, workspace, rest, false, packageID); err == nil {
			nugetFileTargets = targets
			nugetFilesDeclare = slices.ContainsFunc(targets, func(p *msbuild.ParsedProject) bool { return referencesPackage(p, packageID) })
			if !nugetFilesDeclare {
				undeclared = append(undeclared, rest...)
			}
		}
	}
	nuget := scope.wants(ecosystem.NuGet) && (all && nugetDeclares || !all && len(rest) > 0 && nugetFilesDeclare)
	ids := ecosystemsOf(refs)
	if nuget {
		ids = append([]string{string(ecosystem.NuGet)}, ids...)
	}
	if len(ids) > 1 {
		return mutationRoute{}, inv.fail(ExitRefused, "%s is declared in more than one ecosystem here (%s); choose one with --ecosystem", packageID, strings.Join(ids, ", "))
	}
	if !all && len(rest) > 0 && !scope.wants(ecosystem.NuGet) {
		if !ecosystemEnabled(ecosystem.NuGet) && verb != "update" {
			return mutationRoute{}, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		return mutationRoute{}, inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}
	if len(ids) == 1 && ids[0] != string(ecosystem.NuGet) {
		// update refuses a file that does not declare the package; remove,
		// as NuGet's does, leaves such a file alone.
		if len(undeclared) > 0 && verb == "update" {
			return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared in %s", packageID, undeclared[0])
		}
		return mutationRoute{refs: refs, projects: projects, explicitFiles: !all, warnings: warnings}, ExitSuccess
	}
	// update of a package no project in scope declares plans a fix for
	// it where the projects resolve it transitively.
	if verb == "update" && len(ids) == 0 && (all || len(rest) == 0 || !nugetFilesDeclare) {
		candidates := transitiveCandidates(projects, matched, files, all)
		loaded := projects
		if scope.wants(ecosystem.NuGet) && (all || !nugetFilesDeclare) {
			nugetProjects := r.loadCLINuGetProjects(snapshot, cliUpdateTarget(args))
			candidates = append(candidates, nugetTransitiveCandidates(nugetProjects, nugetFileTargets, all)...)
			loaded = append(slices.Clip(projects), nugetProjects...)
		}
		if len(candidates) > 0 {
			return mutationRoute{transitive: candidates, projects: loaded, explicitFiles: !all, warnings: warnings}, ExitSuccess
		}
	}
	if len(ids) == 0 && (!scope.wants(ecosystem.NuGet) || len(snapshot.ParsedProjects) == 0) {
		if len(undeclared) > 0 {
			return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared in %s", packageID, undeclared[0])
		}
		return mutationRoute{}, inv.fail(ExitRefused, "%s is not declared by any project in the selected scope", packageID)
	}
	if !ecosystemEnabled(ecosystem.NuGet) {
		return mutationRoute{}, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	return mutationRoute{nugetFiles: &rest}, ExitSuccess
}
