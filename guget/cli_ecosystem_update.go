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
)

// runEcoUpdate is update for one ecosystem other than NuGet: the TUI's u
// (no selector), a (--latest), or an explicit --version, written into
// each declaration in refs through the adapter, with the TUI's planner.
// projects are every loaded project, for the lockfiles --restore updates.
func (r *cliRuntime) runEcoUpdate(ctx context.Context, inv *cliInvocation, doc *planDocument, refs []ecoRef, projects []*ecoProject, explicitFiles bool, warnings []string) ExitCode {
	args := inv.args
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
		return inv.fail(ExitRefused, "edit refused: %s is read-only here: %s", packageID, reason)
	}
	if version != "" {
		if _, ok := refs[0].project.adapter.Versioning().Compare(version, version); !ok {
			return inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, name)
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
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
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
			return inv.fail(ExitSource, "no registry supplied metadata for %s: %s", packageID, logging.RedactCredentials(reason))
		case failed > 0:
			partial = true
			warnings = append(warnings, fmt.Sprintf("%d declaration(s) of %s left unchanged: %s", failed, packageID, reason))
		}
	}
	up, err := planEcoUpdate(ctx, refs, func(row packageRow) (string, bool) {
		if !latest {
			if current := row.eco.current; current != "" {
				if c, ok := row.eco.versioning().Compare(current, version); ok && c == 0 {
					return "", false
				}
			}
			return version, false
		}
		return ecoUpdateTarget(row.eco, useStable), false
	})
	if err != nil {
		return inv.fail(ExitRefused, "edit refused: %v", err)
	}
	if up.readOnly > 0 {
		warnings = append(warnings, fmt.Sprintf("%d read-only declaration(s) of %s left unchanged: %s", up.readOnly, packageID, strings.TrimSuffix(up.readOnlyReason, ".")))
	}
	if up.again > 0 {
		warnings = append(warnings, fmt.Sprintf("%d more declaration(s) of %s share a file this update writes; run the command again to update them", up.again, packageID))
	}
	if latest && len(up.edited) == 0 && up.skipped > 0 && !useStable && explicitFiles {
		// Say what a would do, as the TUI's status line does.
		for _, ref := range refs {
			row := newEcoPackageRow(ref.project, ref.index)
			if row.eco.update == "" && row.eco.stable != "" {
				warnings = append(warnings, fmt.Sprintf("nothing newer %s; --latest updates %s to %s", row.eco.notOfferedWhy(), packageID, row.eco.stable))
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
	// qualifies, once per file.
	seen := make(map[string]bool)
	for i, ref := range up.unchanged {
		dep := ref.project.project.Dependencies[ref.index]
		if seen[dep.VersionOwner] {
			continue
		}
		seen[dep.VersionOwner] = true
		doc.Changes = append(doc.Changes, planRow{Operation: unchangedOperation, Package: dep.Name, Version: up.unchangedVersions[i], Path: dep.VersionOwner})
	}
	doc.Skipped = up.skipped
	touched := touchedByUpdate(up.changeRefs, projects, nil)
	steps := lockfileRefreshes(touched, nil)
	if len(steps) > 0 && !args.bools["restore"] && len(up.changes) > 0 {
		warnings = append(warnings, lockfileHint(doc.Workspace, steps, up.edited[0].project.project.Ecosystem))
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return r.applyEcoChanges(ctx, inv, doc, "update", up.changes, up.moves, steps, projects, partial)
}

// lockfileMoveOperation marks a plan row for an update inside the declared
// spec that the package manager makes in the lockfile alone, leaving the
// manifest as it is.
const lockfileMoveOperation = "update lockfile"

// applyEcoChanges finishes add, update, or remove in an ecosystem other
// than NuGet once doc holds the planned rows and warnings: a dry run emits
// the plan; otherwise the changes are applied as one transaction, rolled
// back on failure, then an update's lockfile moves run, and with --restore
// the lockfiles in steps are updated. A failed move exits 6, as a failed
// lockfile update does. partial turns a success into ExitPartial.
func (r *cliRuntime) applyEcoChanges(ctx context.Context, inv *cliInvocation, doc *planDocument, verb string, changes []edit.Change, moves, steps []lockfileRefresh, projects []*ecoProject, partial bool) ExitCode {
	args := inv.args
	if args.bools["dry-run"] {
		if args.bools["restore"] {
			doc.Restore = "skipped-dry-run"
		}
		code := inv.emit(cliResult{Document: doc, Items: doc.Changes, Columns: planColumns})
		if code == ExitSuccess && partial {
			return ExitPartial
		}
		return code
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	applyResult := cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumns}
	var result edit.Result
	if len(changes) > 0 {
		plan, err := edit.NewPlan(changes...)
		if err != nil {
			return inv.fail(ExitRefused, "edit refused: %v", err)
		}
		result, err = plan.ApplyContext(ctx)
		if err != nil {
			doc.Status = "failed"
			doc.Changed = append(doc.Changed, result.Changed...)
			doc.RolledBack = append(doc.RolledBack, result.RolledBack...)
			doc.Conflicting = append(doc.Conflicting, result.Conflicting...)
			doc.Unrecovered = append(doc.Unrecovered, result.Unrecovered...)
			code := inv.fail(ExitWrite, "apply failed: %v", err)
			message := logging.RedactCredentials(inv.failure)
			doc.Error = &message
			if len(result.Unrecovered) > 0 {
				fmt.Fprintf(r.stderr, "guget: inspect and recover these files before retrying: %s\n", strings.Join(doc.Unrecovered, ", "))
			}
			if len(result.Conflicting) > 0 {
				fmt.Fprintf(r.stderr, "guget: external edits were preserved; inspect these conflicts before retrying: %s\n", strings.Join(doc.Conflicting, ", "))
			}
			inv.emitAfterWrite(applyResult)
			if ctx.Err() != nil {
				return ExitInterrupted
			}
			return code
		}
	}
	doc.Changed = append(doc.Changed, result.Changed...)
	for _, path := range doc.Changed {
		fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, path)
	}
	code := ExitSuccess
	if len(moves) > 0 {
		rows, moveCode := r.refreshLockfiles(ctx, moves, projects)
		for i, row := range rows {
			if row.Status == "succeeded" && !slices.Contains(doc.Changed, moves[i].path) {
				doc.Changed = append(doc.Changed, moves[i].path)
				fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, moves[i].path)
			}
		}
		if moveCode == ExitInterrupted {
			return moveCode
		}
		if moveCode != ExitSuccess {
			code = moveCode
			doc.Status = "failed"
			inv.failure = restoreFailure(rows)
			message := inv.failure
			doc.Error = &message
		}
	}
	if len(doc.Changed) == 0 {
		fmt.Fprintln(r.stderr, "no changes needed")
	} else if code == ExitSuccess {
		doc.Status = "changed"
	}
	if args.bools["restore"] {
		doc.Restore = "skipped"
		if code == ExitSuccess && len(doc.Changed) > 0 && len(steps) > 0 {
			rows, refreshCode := r.refreshLockfiles(ctx, steps, projects)
			code = refreshCode
			doc.Restore = "succeeded"
			if code != ExitSuccess {
				doc.Restore = "failed"
				inv.failure = restoreFailure(rows)
				message := inv.failure
				doc.Error = &message
			}
		}
	}
	if outputCode := inv.emitAfterWrite(applyResult); outputCode != ExitSuccess {
		fmt.Fprintln(r.stderr, "guget: package changes were applied; result output failed, inspect files before retrying")
		return outputCode
	}
	if code == ExitSuccess && partial {
		return ExitPartial
	}
	return code
}

// refreshLockfiles runs each lockfile update in turn, continuing past
// failures, with the tools' output on stderr. It returns a restore row for
// each, and ExitRestore when any failed.
func (r *cliRuntime) refreshLockfiles(ctx context.Context, steps []lockfileRefresh, projects []*ecoProject) ([]restoreRow, ExitCode) {
	refresh := r.refresh
	if refresh == nil {
		refresh = func(ctx context.Context, step lockfileRefresh, output io.Writer) error {
			return runRefreshWith(ctx, step, refreshRun{output: output, timeout: r.toolTimeout}).Err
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

// routeMutation decides which ecosystem add, update, or remove works on.
// add goes to the ecosystem of its --file targets. update and remove go to
// the one ecosystem that declares the package in scope, and are refused
// when several do and --ecosystem does not choose. It returns the --file
// values for NuGet's pipeline, or nil when the command ran here (code is
// then its result).
func (r *cliRuntime) routeMutation(ctx context.Context, verb string, inv *cliInvocation, doc *planDocument, snapshot *workspaceSnapshot, scope cliEcosystemScope) (*[]string, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	files, all := args.values["file"], args.bools["all"]
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, cliUpdateTarget(args))
	matched, rest := ecoFileTargets(projects, doc.Workspace, files)
	warnings := append(scope.turnedOff(), loadWarnings...)
	if verb == "add" {
		return r.routeAdd(ctx, inv, doc, projects, matched, rest, warnings)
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
		return nil, inv.fail(ExitRefused, "%s is declared in more than one ecosystem here (%s); choose one with --ecosystem", packageID, strings.Join(ids, ", "))
	}
	if !all && len(rest) > 0 && !scope.wants(ecosystem.NuGet) {
		if !ecosystemEnabled(ecosystem.NuGet) && verb != "update" {
			return nil, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		return nil, inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}
	if len(ids) == 1 && ids[0] != string(ecosystem.NuGet) {
		// update refuses a file that does not declare the package; remove,
		// as NuGet's does, leaves such a file alone.
		if len(undeclared) > 0 && verb == "update" {
			return nil, inv.fail(ExitRefused, "%s is not declared in %s", packageID, undeclared[0])
		}
		if verb == "remove" {
			return nil, r.runEcoRemove(ctx, inv, doc, refs, projects, warnings)
		}
		return nil, r.runEcoUpdate(ctx, inv, doc, refs, projects, !all, warnings)
	}
	if len(ids) == 0 && (!scope.wants(ecosystem.NuGet) || len(snapshot.ParsedProjects) == 0) {
		if len(undeclared) > 0 {
			return nil, inv.fail(ExitRefused, "%s is not declared in %s", packageID, undeclared[0])
		}
		return nil, inv.fail(ExitRefused, "%s is not declared by any project in the selected scope", packageID)
	}
	if !ecosystemEnabled(ecosystem.NuGet) {
		return nil, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	return &rest, ExitSuccess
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
