package main

import (
	"context"
	"fmt"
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
// the TUI's u (no selector), a (--latest), or an explicit --version, for
// each declaration in route.refs, with the TUI's planner (model.ChooseUpdate
// and the adapter's UpdateVersion). With --all and without
// --include-pinned, exact pins are left where they are and listed, as
// NuGet's are; a pin named with --file moves, keeping its form, as u moves
// one inside a project.
func (r *cliRuntime) planEcoUpdateCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	refs, projects, warnings := route.refs, route.projects, route.warnings
	packageID := args.positionals[0]
	version := args.value("version", "")
	latest := version == ""
	useStable := args.bools["latest"] || args.bools["latest-stable"]
	name := refs[0].project.adapter.Info().DisplayName

	editable := 0
	readOnlyReason := ""
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if dep.Edit.Supported {
			editable++
		} else if readOnlyReason == "" {
			readOnlyReason = dep.Edit.Reason
		}
	}
	if editable == 0 {
		reason := strings.TrimSuffix(readOnlyReason, ".")
		if reason == "" {
			reason = "Guget cannot edit its version"
		}
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s is read-only here: %s", packageID, reason)
	}
	if version != "" {
		if _, ok := refs[0].project.adapter.Versioning().Compare(version, version); !ok {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, name)
		}
	}

	partial := false
	if latest {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		for _, p := range ecoProjectsIn(refs) {
			p.updateTarget = policy
		}
		metaCtx, cancel := metadataContext(ctx, inv)
		assessCLIEcoProjects(metaCtx, ecoProjectsIn(refs), func(id ecosystem.ID, dep ecosystem.Dependency) bool {
			return samePackage(id, dep.Name, packageID)
		})
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if timedOut {
			return mutationPlan{}, inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		failed, reason := 0, ""
		for _, ref := range refs {
			dep := ref.project.project.Dependencies[ref.index]
			if a := ref.project.assessments[ref.index]; dep.Edit.Supported && a.Err != "" {
				failed++
				if reason == "" {
					reason = strings.TrimPrefix(a.Err, dep.Name+": ")
				}
			}
		}
		switch {
		case failed > 0 && failed == editable:
			return mutationPlan{}, inv.fail(ExitSource, "no registry supplied metadata for %s: %s", packageID, logging.RedactCredentials(reason))
		case failed > 0:
			partial = true
			warnings = append(warnings, fmt.Sprintf("%d declaration(s) of %s left unchanged: %s", failed, packageID, reason))
		}
	}
	skipPins := (!route.explicitFiles || r.keepHolds) && !args.bools["include-pinned"]
	up := chooseEcoUpdate(refs, model.UpdateOptions{SkipPins: skipPins, Exact: !latest}, func(row model.Row) (string, bool) {
		switch {
		case !latest:
			return versionUnlessAt(row, version), false
		case !useStable && args.bools["include-pinned"]:
			// Past holds too, rewriting each in its form.
			return row.UpdatePastHolds(), false
		case !useStable && !skipPins && row.UpdateTo(false) == "" && row.PastHold != "":
			// Nothing newer is inside the hold: u's version is past it,
			// which --file refuses below without --include-pinned.
			return row.PastHold, false
		}
		return row.UpdateTo(useStable), false
	})
	rel := func(path string) string { return path }
	if crossed := up.crossedHolds(); len(crossed) > 0 && !args.bools["include-pinned"] {
		// --file names the declaration; going past its hold is a choice
		// the user makes on purpose, as for a NuGet pin.
		dep := crossed[0].ref.project.project.Dependencies[crossed[0].ref.index]
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s is pinned at %q in %s; pass --include-pinned to update it", dep.Name, dep.EffectiveSpec, rel(dep.VersionOwner))
	}
	if refusal := up.holdRefusal(rel); refusal != "" {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", refusal)
	}
	if !latest {
		pickWarnings, ok := assessToolPicks(ctx, inv, packageID, up)
		if !ok {
			return mutationPlan{}, ExitInterrupted
		}
		warnings = append(warnings, pickWarnings...)
	}
	if err := up.makeChanges(ctx); err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	if up.readOnly > 0 {
		warnings = append(warnings, fmt.Sprintf("%d read-only declaration(s) of %s left unchanged: %s", up.readOnly, packageID, strings.TrimSuffix(up.readOnlyReason, ".")))
	}
	if up.again > 0 {
		warnings = append(warnings, fmt.Sprintf("%d more declaration(s) of %s share a file this update writes; run the command again to update them", up.again, packageID))
	}
	if latest && len(up.edited) == 0 && up.skipped > 0 && !useStable && route.explicitFiles {
		// Say what a would do, as the TUI's status line does.
		for _, ref := range refs {
			row := newEcoPackageRow(ref.project, ref.index)
			if row.eco.Update == "" && row.eco.Stable != "" {
				warnings = append(warnings, fmt.Sprintf("nothing newer %s; --latest updates %s to %s", row.eco.notOfferedWhy(), packageID, row.eco.Stable))
				break
			}
		}
	}
	for i, change := range up.changes {
		dep := up.changeRefs[i].project.project.Dependencies[up.changeRefs[i].index]
		doc.Changes = append(doc.Changes, nuget.PlanRow{Operation: "update version", Package: dep.Name, Version: up.changeVersions[i], Path: change.Path})
	}
	// A move inside the declared spec changes the lockfile alone; list it
	// once per lockfile and version.
	moveRows := make(map[nuget.PlanRow]bool)
	for i, ref := range up.moved {
		dep := ref.project.project.Dependencies[ref.index]
		row := nuget.PlanRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: up.movedVersions[i], Path: ref.project.project.Lockfile}
		if !moveRows[row] {
			moveRows[row] = true
			doc.Changes = append(doc.Changes, row)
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
		doc.Changes = append(doc.Changes, nuget.PlanRow{Operation: nuget.UnchangedOperation, Package: dep.Name, Version: up.unchangedVersions[i], Path: dep.VersionOwner})
	}
	seenPins := make(map[string]bool)
	for _, ref := range up.pins {
		dep := ref.project.project.Dependencies[ref.index]
		if seenPins[dep.VersionOwner] {
			continue
		}
		seenPins[dep.VersionOwner] = true
		doc.Changes = append(doc.Changes, nuget.PlanRow{Operation: nuget.PinnedSkipOperation, Package: dep.Name, Version: dep.Spec, Path: dep.VersionOwner})
	}
	doc.Skipped = up.skipped + len(up.pins)
	pending := pendingChanges{}
	touched := touchedByUpdate(up.changeRefs, projects, pending.add)
	steps := planEcoRestore(projects, touched, nil)
	plan := r.ecoMutationPlan(up.changes, up.moves, steps, touched, projects, partial)
	written := ""
	if versions := slices.Compact(slices.Sorted(slices.Values(up.changeVersions))); len(versions) == 1 {
		written = versions[0]
	}
	refreshes := plan.bringLockfilesAlong(doc, args, touched, pending, packageID, written)
	if len(steps) > 0 && !args.bools["restore"] && len(up.changes) > 0 {
		warnings = append(warnings, lockfileHint(doc.Workspace, refreshesOf(steps), refreshes, up.edited[0].project.project.Ecosystem))
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan, ExitSuccess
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
// manifest as it is.
const lockfileMoveOperation = "update lockfile"

// lockfileRefreshOperation marks a plan row for the lockfile-only update
// that follows a manifest edit in another ecosystem, as the TUI runs it
// after an edit (editRefreshes): npm install --package-lock-only
// --ignore-scripts, cargo update --workspace, uv lock. It brings the
// lockfile in line with the edited manifests and installs nothing.
const lockfileRefreshOperation = "refresh lockfile"

// bringLockfilesAlong makes plan update the lockfiles of touched once its
// manifest edits are written, lockfile only and with no install scripts,
// as the TUI's edits do. It lists each lockfile in doc as a plan row for
// name, at version, the version the manifests now ask for (empty for a
// removal), and returns the lockfile updates as planned now, from the
// projects as loaded. They are planned again after the write, from the
// files as written (editRefreshesAsWritten), and a lockfile only that
// plan names gets its row then. --restore runs the full restore instead,
// and a plan that edits no manifest runs nothing: both return nil.
// pending names the dependencies the edits change, for the adapters.
func (plan *mutationPlan) bringLockfilesAlong(doc *planDocument, args cliArgs, touched []*ecoProject, pending pendingChanges, name, version string) []lockfileRefresh {
	if len(plan.changes) == 0 {
		return nil
	}
	if args.bools["restore"] {
		if plan.restoreAs != nil {
			plan.restoreAs.root, plan.restoreAs.pending = doc.Workspace, pending
		}
		return nil
	}
	plan.refreshRow = func(step lockfileRefresh) nuget.PlanRow {
		return nuget.PlanRow{Operation: lockfileRefreshOperation, Package: name, Version: version, Path: step.path}
	}
	refreshes := editRefreshes(touched, pending)
	for _, step := range refreshes {
		if row := plan.refreshRow(step); !slices.Contains(doc.Changes, row) {
			doc.Changes = append(doc.Changes, row)
		}
	}
	root, projects := doc.Workspace, plan.projects
	plan.refresh = func() []lockfileRefresh { return editRefreshesAsWritten(root, projects, touched, pending) }
	return refreshes
}

// ecoMutationPlan is a plan made through the ecosystem adapters: the file
// changes, the lockfile-only moves, and the restore --restore runs once the
// write changed files. steps are that restore as planned before the write;
// when there are any, the restore of the touched projects is planned again
// with the files the write changed, so NuGet also restores the projects
// reading them and regenerates their locked-mode lock files.
func (r *cliRuntime) ecoMutationPlan(changes []edit.Change, moves []lockfileRefresh, steps []cliRestoreStep, touched, projects []*ecoProject, partial bool) mutationPlan {
	plan := mutationPlan{changes: changes, moves: moves, projects: projects, partial: partial}
	if len(steps) > 0 {
		in := &restoreInputs{}
		plan.restoreAs = in
		plan.restore = func(ctx context.Context, changed []string) ([]restoreRow, ExitCode) {
			if in.root == "" {
				return r.runRestorePlan(ctx, planEcoRestore(projects, touched, changed), false)
			}
			all, targets := restoreAsWritten(in.root, projects, touched)
			return r.runRestorePlan(ctx, planEcoRestoreEdited(all, targets, changed, in.pending), false)
		}
	}
	return plan
}

// restoreInputs are what --restore needs to plan from the files as
// written: the workspace root and the dependencies the edits changed.
type restoreInputs struct {
	root    string
	pending pendingChanges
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

// refreshLockfiles runs lockfile-only moves (or other lockfile steps) as
// restore steps (runRestorePlan), each row named by the project of
// projects whose manifest the step brings up to date.
func (r *cliRuntime) refreshLockfiles(ctx context.Context, steps []lockfileRefresh, projects []*ecoProject) ([]restoreRow, ExitCode) {
	byManifest := map[string]*ecoProject{}
	for _, p := range projects {
		byManifest[p.project.Manifest] = p
	}
	plan := make([]cliRestoreStep, 0, len(steps))
	for _, step := range steps {
		if len(step.manifests) == 0 {
			continue
		}
		project := ecosystem.Project{Manifest: step.manifests[0]}
		if p := byManifest[project.Manifest]; p != nil {
			project = p.project
		}
		plan = append(plan, cliRestoreStep{
			RestoreStep: step.restoreStep(),
			project:     project,
		})
	}
	return r.runRestorePlan(ctx, plan, false)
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
	// transitive are the projects update looks for the package in their
	// resolved graphs, when no project in scope declares it.
	transitive []*ecoProject
}

// routeMutation decides which ecosystem add, update, or remove works on.
// add goes to the ecosystem of its --file targets. update and remove go to
// the one ecosystem that declares the package in scope, and are refused
// when several do and --ecosystem does not choose.
func (r *cliRuntime) routeMutation(verb string, inv *cliInvocation, snapshot *workspaceSnapshot, workspace string, scope cliEcosystemScope) (mutationRoute, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	files, all := args.values["file"], args.bools["all"]
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, cliUpdateTarget(args))
	matched, rest := ecoFileTargets(projects, workspace, files)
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

// lockfileHint says how to restore the projects an edit touched, whose
// restore steps are steps: --restore now, or a restore command for later.
// refreshes are the lockfile-only updates the edit runs itself
// (bringLockfilesAlong); without them, the edit leaves the lockfiles
// behind, and the hint names them.
func lockfileHint(workspace string, steps, refreshes []lockfileRefresh, id ecosystem.ID) string {
	var lockfiles []string
	restore := "guget restore --all --ecosystem " + string(id)
	if len(steps) <= 3 {
		restore = "guget restore"
	}
	for _, step := range steps {
		if !slices.Contains(lockfiles, step.lockfile) {
			lockfiles = append(lockfiles, step.lockfile)
		}
		if len(steps) <= 3 && len(step.manifests) > 0 {
			restore += " --file " + relOrAbs(workspace, step.manifests[0])
		}
	}
	what := strings.Join(lockfiles, ", ")
	if len(refreshes) > 0 {
		// The edit brings its lockfiles along; restoring installs.
		var updated []string
		for _, step := range refreshes {
			if !slices.Contains(updated, step.lockfile) {
				updated = append(updated, step.lockfile)
			}
		}
		return fmt.Sprintf("Guget brings %s along; to install, restore %s with --restore, or later with %s", strings.Join(updated, ", "), what, restore)
	}
	verb := steps[0].verb()
	if len(steps) > 1 && !steps[0].restores {
		what = fmt.Sprintf("%d lockfiles (%s)", len(steps), what)
	}
	if steps[0].restores {
		// An install brings the lockfile along and installs the packages;
		// LibMan has no lockfile: restoring puts the library files the
		// manifest now names on disk.
		return fmt.Sprintf("Guget changes manifests only; restore %s with --restore, or later with %s", what, restore)
	}
	return fmt.Sprintf("Guget changes manifests only; %s %s with --restore, or later with %s", verb, what, restore)
}
