package main

import (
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
	"github.com/nulifyer/guget/internal/timing"
)

// add, update, and remove take one path for every ecosystem:
//
//  1. routeMutation finds the ecosystem and the targets: --file projects for
//     add, the declarations of PACKAGE for update and remove.
//  2. A planner fills the plan document's rows and warnings and returns a
//     mutationPlan. update chooses each declaration's target as the TUI's
//     keys do (updateOne) and asks the adapter's UpdateVersion for the edit
//     or the lockfile-only move. add and remove ask the adapter's
//     PackageManager.
//  3. applyMutation writes the plan as one internal/edit transaction, and
//     with --restore runs the restore, which brings the lockfiles along and
//     makes the moves inside declared specs. Without --restore it runs no
//     package manager: the lockfiles stay behind and the moves wait, and
//     the document's lockfilesBehind says so.

// sectionsRow is a project and the sections that have the package.
type sectionsRow struct {
	Path     string   `json:"path"`
	Sections []string `json:"sections"`
}

type planDocument struct {
	cliDocHeader
	Workspace string `json:"workspace"`
	DryRun    bool   `json:"dryRun"`
	// UpdateTarget is the update-target policy the version came from, or
	// null for --version.
	UpdateTarget *string         `json:"updateTarget"`
	Changes      []nuget.PlanRow `json:"changes"`
	Skipped      int             `json:"skipped"`
	Changed      []string        `json:"changed"`
	Restore      string          `json:"restore"`
	RolledBack   []string        `json:"rolledBack"`
	Conflicting  []string        `json:"conflicting"`
	Unrecovered  []string        `json:"unrecovered"`
	Warnings     []string        `json:"warnings"`
	// Notes say how the update chose its versions where that is not
	// plain: "Npgsql: linked projects share 8.0.9", and which old lockfile
	// entries it rebuilt (ecosystem.NoteRebuilt). Left out when none.
	Notes []string `json:"notes,omitempty"`
	// AlsoUpdates are the declarations of other packages that update
	// PACKAGE must move too: planned, made, or, when the command was
	// refused, what --include-needed makes. Left out when none.
	AlsoUpdates []alsoUpdateRow `json:"alsoUpdates,omitempty"`
	// CouldTake are the projects add PACKAGE was refused for, as several
	// could take it and nobody could say which: what --file takes. Left
	// out otherwise.
	CouldTake []string `json:"couldTake,omitempty"`
	// RemovesFrom are the projects remove PACKAGE, given neither --file nor
	// --all, takes it from when they are several: what it asks about, or
	// what --all does. Left out otherwise.
	RemovesFrom []string `json:"removesFrom,omitempty"`
	// RemovesFromSections are the projects that have the package in several
	// sections, which remove PACKAGE without --all and --kind asks about.
	// Left out otherwise.
	RemovesFromSections []sectionsRow `json:"removesFromSections,omitempty"`
	// LockfilesBehind are the projects whose lockfiles the command left
	// behind, with the moves inside declared specs that did not run.
	LockfilesBehind []lockfileBehindRow `json:"lockfilesBehind"`
	// Fixes are, for update of a package the projects resolve but do not
	// declare, every way to move it, best first; left out otherwise.
	Fixes []fixRow `json:"fixes,omitempty"`
}

var planColumns = []cliColumn{{"OPERATION", "operation"}, {"PACKAGE", "package"}, {"VERSION", "version"}, {"PATH", "path"}}

// planColumnsFor are the table columns of rows: planColumns, then the
// property an update writes and the other packages it also sets, when an
// update writes a property, and other fields some row has.
func planColumnsFor(rows []nuget.PlanRow) []cliColumn {
	columns := planColumns
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.Property != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"PROPERTY", "property"}, cliColumn{"ALSO SETS", "sharedWith"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.RaisedBy != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"RAISED BY", "raisedBy"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.NeededBy != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"NEEDED BY", "neededBy"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.ProjectPath != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"PROJECT", "projectPath"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.TargetFramework != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"FRAMEWORK", "targetFramework"})
	}
	return columns
}

// mutationPlan is a planned add, update, or remove in one ecosystem, as
// applyMutation writes it. The plan document already holds its rows and
// warnings.
type mutationPlan struct {
	// changes are the file changes, which become one transaction when
	// applied. They may be empty.
	changes []edit.Change
	// moves are the updates inside declared specs, which only the
	// lockfile takes (ecosystem.Update.Commands): --restore makes them as
	// part of the restore; otherwise they wait, and nothing runs.
	moves []pendingMove
	// projects are every loaded project.
	projects []*ecoProject
	// restore runs --restore once the write changed files or moves wait;
	// changed are the paths written. It plans from the manifests as
	// written, with the edited dependencies, as the TUI's r does after an
	// edit: Go's restore must go get a module an add declared and no code
	// imports yet, or go mod tidy drops it. Nil means there is nothing to
	// restore.
	restore func(ctx context.Context, changed []string) ([]restoreRow, ExitCode)
	// show is how the document names a written path; nil keeps it.
	show func(string) string
	// partial turns a success into ExitPartial: some metadata was missing.
	partial bool
	// items and columns, when set, are what a dry run lists in place of
	// the change rows: a transitive package's fix plan.
	items   any
	columns []cliColumn
}

func (r *cliRuntime) runMutation(ctx context.Context, verb string, inv *cliInvocation) ExitCode {
	ctx, sp := timing.Start(ctx, timing.Phase, "mutation", verb)
	defer sp.End()
	args := inv.args
	dryRun := args.bools["dry-run"]
	doc := &planDocument{
		cliDocHeader: newDocHeader(verb, "dry-run"), DryRun: dryRun,
		Changes: []nuget.PlanRow{}, Changed: []string{}, Restore: "not-requested",
		RolledBack: []string{}, Conflicting: []string{}, Unrecovered: []string{}, Warnings: []string{}, LockfilesBehind: []lockfileBehindRow{},
	}
	if !dryRun {
		doc.Status = "unchanged"
	}
	inv.document = doc
	if verb == "update" && len(args.positionals) == 0 {
		return r.runUpdateOutdated(ctx, inv, doc)
	}
	scope := newCLIEcosystemScope(args)
	if verb != "update" && !ecosystemEnabled(ecosystem.NuGet) && !scope.wantsOthers() {
		return inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, true, func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	route, code := r.routeMutation(ctx, verb, inv, doc, snapshot, scope)
	if code != ExitSuccess {
		return code
	}
	if verb == "remove" {
		if code := r.confirmRemoval(ctx, inv, doc, route); code != ExitSuccess {
			return code
		}
	}
	var plan mutationPlan
	switch {
	case verb == "add":
		plan, code = r.planEcoAddCommand(ctx, inv, doc, route)
	case verb == "remove":
		plan, code = r.planEcoRemoveCommand(ctx, inv, doc, route)
	case len(route.transitive) > 0:
		plan, code = r.planTransitiveFixCommand(ctx, inv, doc, route)
	default:
		plan, code = r.planEcoUpdateCommand(ctx, inv, doc, route)
	}
	if code != ExitSuccess {
		return code
	}
	plan.partial = plan.partial || len(route.mayHave) > 0
	if plan.show == nil {
		plan.show = newPathDisplay(snapshot).show
		for i := range doc.Changes {
			doc.Changes[i].Path, doc.Changes[i].FileOf = plan.show(doc.Changes[i].Path), plan.show(doc.Changes[i].FileOf)
		}
	}
	return r.applyMutation(ctx, inv, doc, verb, plan)
}

// applyMutation finishes add, update, or remove once doc holds the planned
// rows and warnings: a dry run emits the plan; otherwise the file changes
// are written as one transaction, rolled back on failure, and with
// --restore the restore runs, which makes the moves inside declared specs.
// Without it nothing else runs: a plan of moves alone changes nothing and
// exits 0, and lockfilesBehind lists them. A failed restore exits 6.
// plan.partial turns a success into ExitPartial.
func (r *cliRuntime) applyMutation(ctx context.Context, inv *cliInvocation, doc *planDocument, verb string, plan mutationPlan) ExitCode {
	ctx, sp := timing.Start(ctx, timing.Phase, "apply", verb)
	defer sp.End()
	args := inv.args
	if args.bools["dry-run"] {
		if args.bools["restore"] {
			doc.Restore = "skipped-dry-run"
		}
		result := cliResult{Document: doc, Items: doc.Changes, Columns: planColumnsFor(doc.Changes)}
		if plan.items != nil {
			result.Items, result.Columns = plan.items, plan.columns
		}
		code := inv.emit(result)
		if code == ExitSuccess && plan.partial {
			return ExitPartial
		}
		return code
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	showAll := func(paths []string) []string {
		if plan.show == nil {
			return paths
		}
		shown := make([]string, 0, len(paths))
		for _, path := range paths {
			shown = append(shown, plan.show(path))
		}
		return shown
	}
	applyResult := cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumnsFor(doc.Changes)}
	var edits edit.Plan
	if len(plan.changes) > 0 {
		var err error
		if edits, err = edit.NewPlan(plan.changes...); err != nil {
			return inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	result, err := edits.ApplyContext(ctx)
	if err != nil {
		doc.Status = "failed"
		doc.Changed = append(doc.Changed, showAll(result.Changed)...)
		code := inv.fail(ExitWrite, "apply failed: %v", err)
		message := logging.RedactCredentials(inv.failure)
		doc.Error = &message
		r.noteFailedWrite(doc, showAll(result.RolledBack), showAll(result.Conflicting), showAll(result.Unrecovered))
		inv.emitAfterWrite(applyResult)
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		return code
	}
	doc.Changed = append(doc.Changed, showAll(result.Changed)...)
	show := plan.show
	if show == nil {
		show = func(path string) string { return path }
	}
	for _, line := range writtenLines(plan.changes, result.Changed, show, func(folder string) string { return folderIn(doc.Workspace)(show(folder)) }) {
		fmt.Fprintf(r.stderr, "%s: %s\n", verb, line)
	}
	code := ExitSuccess
	restoring := args.bools["restore"] && plan.restore != nil && (len(doc.Changed) > 0 || len(plan.moves) > 0)
	if args.bools["restore"] {
		doc.Restore = "skipped"
		if restoring {
			var rows []restoreRow
			rows, code = plan.restore(ctx, result.Changed)
			doc.Restore = "succeeded"
			if code != ExitSuccess {
				doc.Restore = "failed"
				inv.failure = restoreFailure(rows)
				message := inv.failure
				doc.Error = &message
			}
			// The moves are made: their lockfiles changed with the
			// restore. One the package manager could not make is what
			// the command was asked for, so it fails.
			var missed []missedMove
			if code == ExitSuccess && len(plan.moves) > 0 {
				missed = missedMoves(ctx, doc.Workspace, plan.projects, plan.moves)
				noteMissed(doc, missed, plan.projects)
			}
			if len(missed) > 0 {
				code = ExitRestore
				inv.failure = missed[0].String()
				message := inv.failure
				doc.Error = &message
				fmt.Fprintln(r.stderr, "guget: "+message)
			}
			for _, move := range plan.moves {
				if code != ExitSuccess || slices.Contains(doc.Changed, move.lockfile) {
					continue
				}
				doc.Changed = append(doc.Changed, move.lockfile)
				fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, move.lockfile)
			}
		}
	}
	if len(doc.Changed) == 0 {
		if len(plan.moves) > 0 && !args.bools["restore"] {
			fmt.Fprintln(r.stderr, "no files changed: the update moves only lockfiles, which takes --restore")
		} else {
			fmt.Fprintln(r.stderr, "no changes needed")
		}
	} else {
		doc.Status = "changed"
	}
	if outputCode := inv.emitAfterWrite(applyResult); outputCode != ExitSuccess {
		fmt.Fprintln(r.stderr, "guget: package changes were applied; result output failed, inspect files before retrying")
		return outputCode
	}
	if code == ExitSuccess && plan.partial {
		return ExitPartial
	}
	return code
}

// noteFailedWrite lists in doc what a failed transaction did, and says which
// files to inspect.
func (r *cliRuntime) noteFailedWrite(doc *planDocument, rolledBack, conflicting, unrecovered []string) {
	doc.RolledBack = append(doc.RolledBack, rolledBack...)
	doc.Conflicting = append(doc.Conflicting, conflicting...)
	doc.Unrecovered = append(doc.Unrecovered, unrecovered...)
	if len(unrecovered) > 0 {
		fmt.Fprintf(r.stderr, "guget: inspect and recover these files before retrying: %s\n", strings.Join(unrecovered, ", "))
	}
	if len(conflicting) > 0 {
		fmt.Fprintf(r.stderr, "guget: external edits were preserved; inspect these conflicts before retrying: %s\n", strings.Join(conflicting, ", "))
	}
}

// referencesPackage reports whether the project declares packageID.
func referencesPackage(project *msbuild.ParsedProject, packageID string) bool {
	return nuget.ReferencesPackage(project, packageID) || slices.ContainsFunc(nuget.ConfigDependencies(project), func(dep ecosystem.Dependency) bool {
		return strings.EqualFold(dep.Name, packageID)
	})
}

// mutationTargets resolves --file paths to discovered projects. With --all it
// returns only the projects that reference packageID, as the TUI does, so an
// unrelated project that needs MSBuild evaluation cannot abort the plan. An
// empty packageID selects every project.
func mutationTargets(snapshot *workspaceSnapshot, root string, files []string, all bool, packageID string) ([]*msbuild.ParsedProject, error) {
	if all {
		if packageID == "" {
			return append([]*msbuild.ParsedProject(nil), snapshot.ParsedProjects...), nil
		}
		var targets []*msbuild.ParsedProject
		// Only the projects that declare packageID: an action on the
		// references shown must not evaluate unrelated projects with
		// MSBuild or let them block the edit.
		for _, project := range snapshot.ParsedProjects {
			if referencesPackage(project, packageID) {
				targets = append(targets, project)
			}
		}
		return targets, nil
	}
	byPath := make(map[string]*msbuild.ParsedProject, len(snapshot.ParsedProjects))
	for _, project := range snapshot.ParsedProjects {
		abs, err := filepath.Abs(project.FilePath)
		if err != nil {
			return nil, err
		}
		byPath[filepath.Clean(abs)] = project
	}
	var targets []*msbuild.ParsedProject
	seen := make(map[string]bool)
	for _, raw := range files {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		abs = filepath.Clean(abs)
		project, ok := byPath[abs]
		if !ok {
			return nil, fmt.Errorf("--file target is not a discovered project in this workspace: %s; guget detect lists them", raw)
		}
		if !seen[abs] {
			targets = append(targets, project)
			seen[abs] = true
		}
	}
	return targets, nil
}
