package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
)

// add, update, and remove take one path for every ecosystem:
//
//  1. routeMutation finds the ecosystem and the targets: --file projects for
//     add, the declarations of PACKAGE for update and remove.
//  2. A planner fills the plan document's rows and warnings and returns a
//     mutationPlan. For ecosystems behind an adapter, update chooses each
//     declaration's target with model.ChooseUpdate (and its pin rule) and
//     asks the adapter's UpdateVersion for the edit or the lockfile-only
//     move; add and remove ask the adapter's PackageManager.
//  3. applyMutation writes the plan as one internal/edit transaction, and
//     with --restore runs the restore, which brings the lockfiles along and
//     makes the moves inside declared specs. Without --restore it runs no
//     package manager: the lockfiles stay behind and the moves wait, and
//     the document's lockfilesBehind says so.
//
// NuGet still plans in its own branch (planNuGetMutation): see there.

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
	// plain: "Npgsql: linked projects share 8.0.9". Left out when none.
	Notes []string `json:"notes,omitempty"`
	// AlsoUpdates are the declarations of other packages that update
	// PACKAGE must move too: planned, made, or, when the command was
	// refused, what --include-needed makes. Left out when none.
	AlsoUpdates []alsoUpdateRow `json:"alsoUpdates,omitempty"`
	// RemovesFrom are the projects remove PACKAGE, given neither --file nor
	// --all, takes it from when they are several: what it asks about, or
	// what --all does. Left out otherwise.
	RemovesFrom []string `json:"removesFrom,omitempty"`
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
// update writes a property.
func planColumnsFor(rows []nuget.PlanRow) []cliColumn {
	columns := planColumns
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.Property != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"PROPERTY", "property"}, cliColumn{"ALSO SETS", "sharedWith"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.RaisedBy != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"RAISED BY", "raisedBy"})
	}
	if slices.ContainsFunc(rows, func(row nuget.PlanRow) bool { return row.ProjectPath != "" }) {
		columns = append(slices.Clone(columns), cliColumn{"PROJECT", "projectPath"})
	}
	return columns
}

// mutationPlan is a planned add, update, or remove in one ecosystem, as
// applyMutation writes it. The plan document already holds its rows and
// warnings.
type mutationPlan struct {
	// edits is NuGet's transaction, built while planning because building
	// it checks ownership. Other ecosystems' file changes are in changes
	// and become a transaction when applied. Either may be empty.
	edits   edit.Plan
	changes []edit.Change
	// moves are the updates inside declared specs, which only the
	// lockfile takes (ecosystem.Update.Commands): --restore makes them as
	// part of the restore; otherwise they wait, and nothing runs.
	moves []pendingMove
	// projects are every loaded project of the other ecosystems.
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
	route, code := r.routeMutation(ctx, verb, inv, snapshot, doc.Workspace, scope)
	if code != ExitSuccess {
		return code
	}
	if verb == "remove" {
		if code := r.confirmRemoval(ctx, inv, doc, snapshot, route); code != ExitSuccess {
			return code
		}
	}
	var plan mutationPlan
	switch {
	case route.nugetFiles != nil:
		plan, code = r.planNuGetMutation(ctx, verb, inv, doc, snapshot, *route.nugetFiles)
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
	if plan.show == nil {
		plan.show = r.pathDisplay(snapshot).show
		for i := range doc.Changes {
			doc.Changes[i].Path = plan.show(doc.Changes[i].Path)
		}
	}
	if verb == "update" && r.collectMoves == nil {
		skipped := 0
		for _, row := range doc.Changes {
			if row.Operation == nuget.PinnedSkipOperation {
				skipped++
			}
		}
		if skipped > 0 {
			warning := fmt.Sprintf("%d pinned declaration(s) of %s left unchanged; pass --include-pinned to update them", skipped, args.positionals[0])
			doc.Warnings = append(doc.Warnings, warning)
			r.emitWarnings([]string{warning})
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
	edits := plan.edits
	if len(plan.changes) > 0 {
		var err error
		if edits, err = edit.NewPlan(plan.changes...); err != nil {
			return inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	if r.bulk != nil {
		r.bulk.wrotePlan(edits)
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
	for _, path := range doc.Changed {
		fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, path)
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
		if len(plan.moves) > 0 && r.collectMoves != nil {
			// An update without PACKAGE makes the moves at its end, or
			// says once that they wait.
		} else if len(plan.moves) > 0 && !args.bools["restore"] {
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

// planNuGetMutation plans add, update, or remove for .NET projects.
//
// NuGet branch: the CLI still plans NuGet through PlanPackageMutation over
// the workspace scan's projects, not through nuget.Adapter, because the
// adapter cannot yet express what the CLI promises:
//
//   - one transaction across every target, with MSBuild evaluation as the
//     authority on ownership before an SDK project's edit (the adapter's
//     UpdateVersion and RemoveDependency plan one declaration with static
//     ownership);
//   - the refusal of an exact pin named with --file, and the "skip
//     (pinned)" and "add central version" plan rows, with NuGet's
//     canonical paths;
//   - the check that a version written to a shared owner
//     (Directory.Packages.props, an imported props file) is available from
//     the sources of every project taking its version from there, and the
//     target chosen from their common versions;
//
// It goes once nuget.Adapter carries the CLI's evaluated mode, the shared
// owners, and the plan rows, and the CLI loads NuGet through it.
func (r *cliRuntime) planNuGetMutation(ctx context.Context, verb string, inv *cliInvocation, doc *planDocument, snapshot *workspaceSnapshot, nugetFiles []string) (mutationPlan, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	// latest: update chooses each declaration's version from the package
	// metadata (the update target).
	latest := verb == "update" && args.value("version", "") == ""
	if version := args.value("version", ""); version != "" {
		if err := projectedit.ValidateVersion(version); err != nil {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --version: %v", err)
		}
	}
	targets, err := mutationTargets(snapshot, doc.Workspace, nugetFiles, args.bools["all"], packageID)
	if err != nil {
		return mutationPlan{}, inv.fail(ExitUsage, "%v", err)
	}
	// An update the user names no version for, and every update of an
	// update without PACKAGE, never moves a declaration down.
	options := nuget.MutationOptions{Context: ctx, NoDowngrade: latest || r.keepHolds}
	if verb == "update" && !args.bools["include-pinned"] {
		options.SkipLocked = args.bools["all"]
		options.RefuseLocked = !args.bools["all"]
	}
	partialMetadata := false
	// A version written to a file other projects take it from too must be
	// available from the sources of each of them, not only the targets.
	var owners []nuget.SharedOwner
	switch verb {
	case "update":
		owners = nuget.SharedOwnersFor(snapshot.SourceMapping, snapshot.ParsedProjects, targets, packageID)
	case "add":
		owners = nuget.SharedAddOwners(snapshot.SourceMapping, targets, packageID)
	}
	explicitVersion := args.value("version", "")
	// add without --version writes the version the policy chooses for a new
	// reference, then checks it like an explicit one.
	chooseForAdd := verb == "add" && explicitVersion == ""
	checkShared := !latest && len(owners) > 0 && (chooseForAdd || projectedit.ValidateVersion(explicitVersion) == nil)
	var metadata cliMetadata
	if latest || checkShared || chooseForAdd {
		metaCtx, cancel := metadataContext(ctx, inv)
		request := metadataRequest{ID: packageID}
		for _, target := range targets {
			request.Projects = append(request.Projects, target.FilePath)
		}
		for _, owner := range owners {
			for _, path := range owner.ConsumerPaths() {
				if !slices.Contains(request.Projects, path) {
					request.Projects = append(request.Projects, path)
				}
			}
		}
		metadata = r.fetchCLIMetadata(metaCtx, snapshot, []metadataRequest{request})
		if latest {
			// The installed packages that may cap the update.
			users := slices.Clone(targets)
			for _, owner := range owners {
				users = append(users, owner.Consumers...)
			}
			metadata = r.withLimits(metaCtx, snapshot, users, []string{packageID}, metadata)
			metadata = r.withCompanions(metaCtx, snapshot, metadata, cliUpdateTarget(args), func(metadata cliMetadata) []companionMove {
				return plannedCompanionMoves(snapshot, metadata, targets, []string{packageID}, cliUpdateTarget(args), args.bools["include-pinned"])
			})
		}
		if chooseForAdd {
			// The installed packages that may cap the version add picks.
			users := slices.Clone(targets)
			for _, owner := range owners {
				users = append(users, owner.Consumers...)
			}
			metadata = r.withAddLimits(metaCtx, snapshot, users, packageID, metadata)
			metadata = r.withCompanions(metaCtx, snapshot, metadata, cliUpdateTarget(args), func(metadata cliMetadata) []companionMove {
				projects, frameworks := addConsumers(targets, owners)
				info := addVersions(metadata, packageID, projects)
				limits := newCapReader(snapshot, metadata).limitsOn(projects, packageID, cliUpdateTarget(args))
				target := assessPackageCapped(info, nil, frameworks, cliUpdateTarget(args), limits).Target
				if target == nil {
					return nil
				}
				var moves []companionMove
				for _, project := range projects {
					moves = append(moves, companionMove{project, packageID, target.SemVer.String()})
				}
				return moves
			})
		}
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if timedOut {
			return mutationPlan{}, metadataTimeout(inv, metaCtx)
		}
		doc.Warnings = redactAll(metadata.warnings)
		r.emitWarnings(metadata.warnings)
	}
	if chooseForAdd {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		version, note, code := chooseAddVersion(inv, snapshot, metadata, packageID, targets, owners, policy)
		if code != ExitSuccess {
			return mutationPlan{}, code
		}
		if note != "" {
			doc.Warnings = append(doc.Warnings, redactAll([]string{note})...)
			r.emitWarnings([]string{note})
		}
		explicitVersion = version
		partialMetadata = metadata.incomplete
	}
	if checkShared {
		for _, owner := range owners {
			problem, missing := nuget.SharedOwnerVersionProblem(owner, packageID, explicitVersion, func(project *msbuild.ParsedProject) feed.PackageMetadata {
				return metadata.forProject(packageID, project.FilePath)
			})
			switch {
			case problem == "":
			case missing:
				return mutationPlan{}, inv.fail(ExitSource, "%s", problem)
			default:
				return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", problem)
			}
		}
	}
	if chooseForAdd && !cliUpdateTarget(args).ChecksCompatibility() {
		moves := make([]nugetBulkMove, len(targets))
		for i, target := range targets {
			moves[i] = nugetBulkMove{project: target, name: packageID, to: explicitVersion}
		}
		if notes := nugetUnusableWarnings(snapshot.ParsedProjects, metadata, moves); len(notes) > 0 {
			doc.Warnings = append(doc.Warnings, redactAll(notes)...)
			r.emitWarnings(notes)
		}
	}
	var sharedWarnings []string
	if latest {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		// Each project updates from what its own NuGet configuration allows,
		// as restore and dotnet package update resolve each project alone.
		infos := make(map[*msbuild.ParsedProject]*feed.PackageInfo, len(targets))
		for _, target := range targets {
			info := metadata.forProject(packageID, target.FilePath).Info
			if info == nil && referencesPackage(target, packageID) {
				if len(targets) == 1 {
					return mutationPlan{}, inv.fail(ExitSource, "no source supplied metadata for %s", packageID)
				}
				return mutationPlan{}, inv.fail(ExitSource, "no source that %s may use supplied metadata for %s", target.FileName, packageID)
			}
			infos[target] = info
		}
		partialMetadata = metadata.incomplete
		var own versionSelector = latestVersionSelector(snapshot, metadata, func(project *msbuild.ParsedProject) *feed.PackageInfo {
			if info, ok := infos[project]; ok {
				return info
			}
			return metadata.forProject(packageID, project.FilePath).Info
		}, policy, args.bools["include-pinned"])
		// Projects linked by ProjectReference share one version.
		var linked, capped []string
		if r.definitionVersions == nil {
			own, linked, capped = linkedVersions(snapshot, metadata, targets, packageID, policy, !args.bools["include-pinned"], own)
		}
		for _, note := range linkedNotes(packageID, linked, capped) {
			doc.Notes = append(doc.Notes, note)
			fmt.Fprintln(r.stderr, "guget: "+note)
		}
		shared := make(map[string]nuget.SharedOwner, len(owners))
		for _, owner := range owners {
			shared[nuget.PackageOwner(owner.Consumers[0], packageID)] = owner
		}
		warn := func(format string, args ...any) {
			if warning := fmt.Sprintf(format, args...); !slices.Contains(sharedWarnings, warning) {
				sharedWarnings = append(sharedWarnings, warning)
			}
		}
		// A shared owner gets the target of the versions every project taking
		// its version from it can use; otherwise it is left unchanged.
		options.SelectVersion = func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
			owner, isShared := shared[nuget.PackageOwner(project, packageID)]
			if !isShared {
				return own(project, installed)
			}
			name := filepath.Base(owner.Path)
			combined := feed.IntersectScopedMetadata(owner.Scopes, metadata.packages[strings.ToLower(packageID)])
			if combined.Info == nil {
				var unknown []string
				for _, consumer := range owner.Consumers {
					if !nuget.MetadataAnswered(metadata.forProject(packageID, consumer.FilePath)) {
						unknown = append(unknown, consumer.FileName)
					}
				}
				if len(unknown) > 0 {
					partialMetadata = true
					warn("%s in %s left unchanged: %s takes its version from there too, and no source supplied its metadata", packageID, name, strings.Join(unknown, ", "))
				} else {
					warn("%s in %s left unchanged: no version is available from the NuGet sources of every project sharing it (%s)", packageID, name, owner.ConsumerNames())
				}
				return "", false
			}
			version, ok := latestVersionSelector(snapshot, metadata, func(*msbuild.ParsedProject) *feed.PackageInfo { return combined.Info }, policy, args.bools["include-pinned"])(project, installed)
			if !ok {
				if _, newer := own(project, installed); newer {
					warn("%s in %s left unchanged: no newer version is available from the NuGet sources of every project sharing it (%s)", packageID, name, owner.ConsumerNames())
				}
			}
			return version, ok
		}
		if planned := r.definitionVersions; planned != nil {
			// The run settled each definition's version: write those.
			options.SelectVersion = func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
				version := plannedVersionFor(planned, project, packageID)
				return version, version != ""
			}
		}
	}
	if latest && r.definitionVersions == nil && r.collectMoves == nil {
		// What a hold passes over, as the other ecosystems' update says.
		choose := options.SelectVersion
		pinsMove := args.bools["include-pinned"]
		assess := packageAssessor(snapshot, metadata, func(project *msbuild.ParsedProject) *feed.PackageInfo {
			return metadata.forProject(packageID, project.FilePath).Info
		}, cliUpdateTarget(args))
		options.SelectVersion = func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
			version, ok := choose(project, installed)
			if installed.Locked || !nugetversion.Held(installed.Requested) || ok && !pinsMove {
				return version, ok
			}
			past := assess(project, installed).Unheld
			if past == nil {
				return version, ok
			}
			to := past.SemVer.String()
			if !pinsMove {
				// Nothing newer is inside the hold: the version is past
				// it, which the plan skips with --all and refuses with
				// --file.
				return to, true
			}
			if _, rewritable := (nugetversion.Versioning{}).Rewrite(installed.Requested, to); !rewritable {
				warning := fmt.Sprintf("%s stays inside %s, a range Guget cannot rewrite; edit %s by hand to go to %s", packageID, installed.Requested, filepath.Base(nuget.PackageOwner(project, packageID)), to)
				if !slices.Contains(sharedWarnings, warning) {
					sharedWarnings = append(sharedWarnings, warning)
				}
			}
			return version, ok
		}
	}
	// The moves the plan writes, for the notes of the ones a limit stops.
	var written, stays []nugetBulkMove
	if latest && options.SelectVersion != nil {
		selectVersion := options.SelectVersion
		owners := make(map[string]*msbuild.ParsedProject, len(snapshot.ParsedProjects))
		for _, project := range snapshot.ParsedProjects {
			owners[nuget.OwnerKey(filepath.Clean(project.FilePath))] = project
		}
		options.SelectVersion = func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
			version, ok := selectVersion(project, installed)
			if owner := owners[nuget.OwnerKey(filepath.Clean(project.FilePath))]; ok && owner != nil && nugetversion.ParseSemVer(version).IsNewerThan(installed.Version) {
				move := nugetBulkMove{project: owner, view: project, name: installed.Name, to: version}
				if project != owner {
					// One definition of a file that defines the package
					// once per group of frameworks.
					for tf := range project.TargetFrameworks {
						move.frameworks = append(move.frameworks, tf.String())
					}
				}
				written = append(written, move)
			} else if owner != nil && project == owner {
				stays = append(stays, nugetBulkMove{project: owner, view: project, name: installed.Name, to: installed.Version.String()})
			}
			return version, ok
		}
	}
	plan, rows, skipped, err := nuget.PlanPackageMutation(verb, packageID, explicitVersion, mutationTargetsFor(targets), options)
	if err != nil {
		var pinned nuget.PinnedPackageError
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case errors.As(err, &pinned):
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v; pass --include-pinned to update it", err)
		default:
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	// neededRows are the rows of the other packages the update moves too.
	needsKnown := false
	neededRows := map[string][]nuget.PlanRow{}
	if latest && r.collectMoves == nil && r.definitionVersions == nil {
		// What the versions about to be written need in turn.
		code, known := ExitSuccess, len(metadata.warnings)
		if metadata, code = r.readIndirect(ctx, inv, snapshot, metadata, writtenMoves(written, rows), true); code != ExitSuccess {
			return mutationPlan{}, code
		}
		if notes := metadata.warnings[known:]; len(notes) > 0 {
			doc.Warnings = append(doc.Warnings, redactAll(notes)...)
			r.emitWarnings(notes)
		}
		partialMetadata = partialMetadata || metadata.incomplete
	}
	if latest && r.collectMoves == nil && r.definitionVersions == nil {
		needed, known, code := r.planNuGetNeeded(ctx, inv, snapshot, metadata, packageID, writtenMoves(written, rows))
		if code != ExitSuccess {
			return mutationPlan{}, code
		}
		needsKnown = known
		if len(needed.rows) > 0 {
			var versions []string
			for _, move := range writtenMoves(written, rows) {
				versions = append(versions, move.to)
			}
			doc.AlsoUpdates = needed.rows
			if code := r.confirmNeeded(ctx, inv, doc, updateNamed(packageID, versions)); code != ExitSuccess {
				return mutationPlan{}, code
			}
			merged, conflicts := edit.Merge(append(plan.Changes(), needed.changes...))
			if len(conflicts) > 0 {
				return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s and a package it needs share a version Guget cannot write together", packageID)
			}
			if plan, err = edit.NewPlan(merged...); err != nil {
				return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
			}
			neededRows = needed.planRows
		}
	}
	if len(sharedWarnings) > 0 {
		doc.Warnings = append(doc.Warnings, redactAll(sharedWarnings)...)
		r.emitWarnings(sharedWarnings)
	}
	if verb == "update" && !args.bools["all"] && r.collectMoves == nil {
		// update --file moves the projects named, as asked, and warns
		// about the ones linked to them it leaves lower.
		if warning := behindLinkedWarning(snapshot, metadata, packageID, rows); warning != "" {
			doc.Warnings = append(doc.Warnings, redactAll([]string{warning})...)
			r.emitWarnings([]string{warning})
		}
		if latest {
			// The same for what a linked project needs newer.
			if needs := linkedNeedsWarnings(snapshot, metadata, writtenMoves(written, rows), neededRows); len(needs) > 0 {
				doc.Warnings = append(doc.Warnings, redactAll(needs)...)
				r.emitWarnings(needs)
			}
		}
	}
	if verb == "update" && r.collectMoves == nil && !needsKnown {
		if needs := needsWarnings(snapshot, metadata, packageID, rows); len(needs) > 0 {
			doc.Warnings = append(doc.Warnings, redactAll(needs)...)
			r.emitWarnings(needs)
		}
	}
	if latest && r.collectMoves == nil && !cliUpdateTarget(args).ChecksCompatibility() {
		if notes := nugetUnusableWarnings(snapshot.ParsedProjects, metadata, writtenMoves(written, rows)); len(notes) > 0 {
			doc.Warnings = append(doc.Warnings, redactAll(notes)...)
			r.emitWarnings(notes)
		}
	}
	if r.collectMoves == nil && len(written)+len(stays) > 0 {
		// A move that stops below a limit says what it passed over, as
		// update without PACKAGE does for its moves (it says so for its
		// nested updates itself).
		if notes := cappedMoveNotes(snapshot, metadata, cliUpdateTarget(args), written, stays); len(notes) > 0 {
			doc.Warnings = append(doc.Warnings, redactAll(notes)...)
			r.emitWarnings(notes)
		}
	}
	if !args.bools["restore"] {
		// Without --restore the lock files of the projects the write
		// touches stay behind, as other ecosystems' lockfiles do.
		behind := nugetLockfilesBehind(doc.Workspace, snapshot.ParsedProjects, rows, packageID)
		for _, name := range slices.Sorted(maps.Keys(neededRows)) {
			behind = mergeLockfilesBehind(behind, nugetLockfilesBehind(doc.Workspace, snapshot.ParsedProjects, neededRows[name], name))
		}
		if r.deferLocks != nil {
			// An update without PACKAGE writes them once at the end.
			r.deferLocks.planned(plan.Changes())
		}
		// guget writes the lock files it can itself, as restore would.
		var locks []edit.Change
		var kept []lockfileBehindRow
		var left []string
		var err error
		if r.deferLocks != nil {
			kept = behind
		} else {
			locks, kept, left, err = writeNuGetLockfiles(ctx, snapshot, plan.Changes(), behind)
		}
		if err != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if len(locks) > 0 {
			if plan, err = plan.With(locks...); err != nil {
				return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
			}
		}
		doc.LockfilesBehind = kept
		if len(left) > 0 {
			// An update without PACKAGE's nested runs say it too: the
			// summary at the end counts the lockfiles, not why.
			doc.Warnings = append(doc.Warnings, redactAll(left)...)
			r.emitWarnings(left)
		}
		if r.collectMoves == nil {
			if warnings := lockfileWarnings(doc.Workspace, doc.LockfilesBehind, nil, true); len(warnings) > 0 {
				doc.Warnings = append(doc.Warnings, warnings...)
				r.emitWarnings(warnings)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(neededRows)) {
		rows = append(rows, neededRows[name]...)
	}
	paths := r.pathDisplay(snapshot)
	for i := range rows {
		rows[i].Path = paths.show(rows[i].Path)
	}
	doc.Changes, doc.Skipped = rows, skipped
	interactive := args.bools["interactive"]
	return mutationPlan{
		edits:   plan,
		show:    paths.show,
		partial: partialMetadata,
		restore: func(ctx context.Context, changed []string) ([]restoreRow, ExitCode) {
			return r.runRestorePlan(ctx, planNuGetRestore(snapshot, targets, changed), interactive)
		},
	}, ExitSuccess
}

// writtenMoves are the moves of written whose file rows says the plan
// writes: a pin the plan skips is none.
func writtenMoves(written []nugetBulkMove, rows []nuget.PlanRow) []nugetBulkMove {
	files := map[string]bool{}
	for _, row := range rows {
		if row.Operation == "update version" || row.Operation == "update property" {
			files[nuget.OwnerKey(outputPathIdentity(row.Path))] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(written), func(move nugetBulkMove) bool {
		return !files[nuget.OwnerKey(outputPathIdentity(cmp.Or(move.view, move.project).SourceFileForPackage(move.name)))]
	})
}

// referencesPackage reports whether the project declares packageID.
func referencesPackage(project *msbuild.ParsedProject, packageID string) bool {
	return nuget.ReferencesPackage(project, packageID)
}

func mutationTargetsFor(projects []*msbuild.ParsedProject) []nuget.MutationTarget {
	targets := make([]nuget.MutationTarget, 0, len(projects))
	for _, project := range projects {
		targets = append(targets, nuget.MutationTarget{Project: project})
	}
	return targets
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
