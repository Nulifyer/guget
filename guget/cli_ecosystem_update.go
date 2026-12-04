package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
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
	skipPins := !route.explicitFiles && !args.bools["include-pinned"]
	up := chooseEcoUpdate(refs, skipPins, func(row model.Row) (string, bool) {
		if !latest {
			return versionUnlessAt(row, version), false
		}
		return row.UpdateTo(useStable), false
	})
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
		doc.Changes = append(doc.Changes, planRow{Operation: "update version", Package: dep.Name, Version: up.changeVersions[i], Path: change.Path})
	}
	// A move inside the declared spec changes the lockfile alone; list it
	// once per lockfile and version.
	moveRows := make(map[planRow]bool)
	for i, ref := range up.moved {
		dep := ref.project.project.Dependencies[ref.index]
		row := planRow{Operation: lockfileMoveOperation, Package: dep.Name, Version: up.movedVersions[i], Path: ref.project.project.Lockfile}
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
		doc.Changes = append(doc.Changes, planRow{Operation: unchangedOperation, Package: dep.Name, Version: up.unchangedVersions[i], Path: dep.VersionOwner})
	}
	seenPins := make(map[string]bool)
	for _, ref := range up.pins {
		dep := ref.project.project.Dependencies[ref.index]
		if seenPins[dep.VersionOwner] {
			continue
		}
		seenPins[dep.VersionOwner] = true
		doc.Changes = append(doc.Changes, planRow{Operation: pinnedSkipOperation, Package: dep.Name, Version: dep.Spec, Path: dep.VersionOwner})
	}
	doc.Skipped = up.skipped + len(up.pins)
	touched := touchedByUpdate(up.changeRefs, projects, nil)
	steps := lockfileRefreshes(touched, nil)
	if len(steps) > 0 && !args.bools["restore"] && len(up.changes) > 0 {
		warnings = append(warnings, lockfileHint(doc.Workspace, steps, up.edited[0].project.project.Ecosystem))
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return r.ecoMutationPlan(up.changes, up.moves, steps, projects, partial), ExitSuccess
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

// ecoMutationPlan is a plan of an ecosystem other than NuGet: the file
// changes, the lockfile-only moves, and the lockfile updates --restore
// runs (steps) once the write changed files.
func (r *cliRuntime) ecoMutationPlan(changes []edit.Change, moves, steps []lockfileRefresh, projects []*ecoProject, partial bool) mutationPlan {
	plan := mutationPlan{changes: changes, moves: moves, projects: projects, partial: partial}
	if len(steps) > 0 {
		plan.restore = func(ctx context.Context, _ []string) ([]restoreRow, ExitCode) {
			return r.refreshLockfiles(ctx, steps, projects)
		}
	}
	return plan
}

// refreshLockfiles runs each lockfile update or lockfile-only move in
// turn through toolrun, continuing past failures, with the tools' output on
// stderr. Each command's time limit is the tool-timeout setting that ctx
// carries (toolrun.WithLimit, set by dispatch). It returns a restore row
// for each, and ExitRestore when any failed.
func (r *cliRuntime) refreshLockfiles(ctx context.Context, steps []lockfileRefresh, projects []*ecoProject) ([]restoreRow, ExitCode) {
	refresh := r.refresh
	if refresh == nil {
		refresh = func(ctx context.Context, step lockfileRefresh, output io.Writer) error {
			return runRefreshWith(ctx, step, refreshRun{output: output}).Err
		}
	}
	byManifest := map[string]*ecoProject{}
	for _, p := range projects {
		byManifest[p.project.Manifest] = p
	}
	rows := make([]restoreRow, 0, len(steps))
	code := ExitSuccess
	for _, step := range steps {
		if ctx.Err() != nil {
			return rows, ExitInterrupted
		}
		manifest := step.manifests[0]
		row := restoreRow{Project: filepath.Base(filepath.Dir(manifest)), ProjectPath: manifest, Status: "succeeded", Command: step.String(), Lockfile: stringPtr(step.lockfile)}
		if p := byManifest[manifest]; p != nil {
			row.Ecosystem = string(p.project.Ecosystem)
			row.Project = ecoProjectName(p)
			if p.project.Lockfile != "" {
				row.Lockfile = stringPtr(p.project.Lockfile)
			}
		}
		if step.restores {
			row.Lockfile = nil // LibMan restores library files; it has no lockfile
		}
		fmt.Fprintf(r.stderr, "guget: %s %s: %s\n", step.gerund(), step.lockfile, step.String())
		var output io.Writer = r.stderr
		if err := refresh(ctx, step, output); err != nil {
			row.Status = "failed"
			row.Error = stringPtr(logging.RedactCredentials(err.Error()))
			rows = append(rows, row)
			if ctx.Err() != nil {
				return rows, ExitInterrupted
			}
			fmt.Fprintf(r.stderr, "guget: %s %s failed: %v\n", step.gerund(), step.lockfile, logging.RedactCredentials(err.Error()))
			code = ExitRestore
			continue
		}
		rows = append(rows, row)
	}
	return rows, code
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
	nuget := scope.wants(ecosystem.NuGet) && (all && nugetDeclares || !all && len(rest) > 0)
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

// lockfileHint says which lockfiles an update leaves behind and how to bring
// them along: --restore now, or a restore command for later.
func lockfileHint(workspace string, steps []lockfileRefresh, id ecosystem.ID) string {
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
	verb := steps[0].verb()
	if len(steps) > 1 && !steps[0].restores {
		what = fmt.Sprintf("%d lockfiles (%s)", len(steps), what)
	}
	if steps[0].restores {
		// LibMan has no lockfile: restoring puts the library files the
		// manifest now names on disk.
		return fmt.Sprintf("Guget changes manifests only; restore %s with --restore, or later with %s", what, restore)
	}
	return fmt.Sprintf("Guget changes manifests only; %s %s with --restore, or later with %s", verb, what, restore)
}
