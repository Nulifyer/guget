package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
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
//  3. applyMutation writes the plan as one internal/edit transaction, runs
//     the lockfile-only moves through internal/toolrun, and runs --restore.
//
// NuGet still plans in its own branch (planNuGetMutation): see there.

type planDocument struct {
	cliDocHeader
	Workspace string `json:"workspace"`
	DryRun    bool   `json:"dryRun"`
	// UpdateTarget is the update-target policy --latest used, or null.
	UpdateTarget *string         `json:"updateTarget"`
	Changes      []nuget.PlanRow `json:"changes"`
	Skipped      int             `json:"skipped"`
	Changed      []string        `json:"changed"`
	Restore      string          `json:"restore"`
	RolledBack   []string        `json:"rolledBack"`
	Conflicting  []string        `json:"conflicting"`
	Unrecovered  []string        `json:"unrecovered"`
	Warnings     []string        `json:"warnings"`
	// Fixes are, for update of a package the projects resolve but do not
	// declare, every way to move it, best first; left out otherwise.
	Fixes []fixRow `json:"fixes,omitempty"`
}

var planColumns = []cliColumn{{"OPERATION", "operation"}, {"PACKAGE", "package"}, {"VERSION", "version"}, {"PATH", "path"}}

// mutationPlan is a planned add, update, or remove in one ecosystem, as
// applyMutation writes it. The plan document already holds its rows and
// warnings.
type mutationPlan struct {
	// edits is NuGet's transaction, built while planning because building
	// it checks ownership. Other ecosystems' file changes are in changes
	// and become a transaction when applied. Either may be empty.
	edits   edit.Plan
	changes []edit.Change
	// moves are the lockfile-only updates (ecosystem.Update.Commands), run
	// in order after the edits are written.
	moves []lockfileRefresh
	// refresh plans, once the edits are written, the lockfile-only
	// updates they need, run after moves (bringLockfilesAlong); nil runs
	// none. refreshRow is the plan row of one.
	refresh    func() []lockfileRefresh
	refreshRow func(lockfileRefresh) nuget.PlanRow
	// projects are every loaded project of the other ecosystems, to name
	// the moves' restore rows.
	projects []*ecoProject
	// restore runs --restore once the write changed files; changed are the
	// paths written. Nil means there is nothing to restore.
	restore func(ctx context.Context, changed []string) ([]restoreRow, ExitCode)
	// restoreAs, when set, makes restore plan from the manifests as
	// written, with the edited dependencies, as the TUI's r does after an
	// edit: Go's restore must go get a module an add declared and no code
	// imports yet, or go mod tidy drops it.
	restoreAs *restoreInputs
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
	args := inv.args
	dryRun := args.bools["dry-run"]
	doc := &planDocument{
		cliDocHeader: newDocHeader(verb, "dry-run"), DryRun: dryRun,
		Changes: []nuget.PlanRow{}, Changed: []string{}, Restore: "not-requested",
		RolledBack: []string{}, Conflicting: []string{}, Unrecovered: []string{}, Warnings: []string{},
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
	route, code := r.routeMutation(verb, inv, snapshot, doc.Workspace, scope)
	if code != ExitSuccess {
		return code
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
	return r.applyMutation(ctx, inv, doc, verb, plan)
}

// applyMutation finishes add, update, or remove once doc holds the planned
// rows and warnings: a dry run emits the plan; otherwise the file changes
// are written as one transaction, rolled back on failure, then the
// lockfile-only moves run, and with --restore the restore runs. A failed
// move exits 6, as a failed lockfile update does. plan.partial turns a
// success into ExitPartial.
func (r *cliRuntime) applyMutation(ctx context.Context, inv *cliInvocation, doc *planDocument, verb string, plan mutationPlan) ExitCode {
	args := inv.args
	if args.bools["dry-run"] {
		if args.bools["restore"] {
			doc.Restore = "skipped-dry-run"
		}
		result := cliResult{Document: doc, Items: doc.Changes, Columns: planColumns}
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
	applyResult := cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumns}
	edits := plan.edits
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
		doc.RolledBack = append(doc.RolledBack, showAll(result.RolledBack)...)
		doc.Conflicting = append(doc.Conflicting, showAll(result.Conflicting)...)
		doc.Unrecovered = append(doc.Unrecovered, showAll(result.Unrecovered)...)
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
	doc.Changed = append(doc.Changed, showAll(result.Changed)...)
	for _, path := range doc.Changed {
		fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, path)
	}
	code := ExitSuccess
	if len(plan.moves) > 0 {
		rows, moveCode := r.refreshLockfiles(ctx, plan.moves, plan.projects)
		for i, row := range rows {
			if row.Status == "succeeded" && !slices.Contains(doc.Changed, plan.moves[i].path) {
				doc.Changed = append(doc.Changed, plan.moves[i].path)
				fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, plan.moves[i].path)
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
	if plan.refresh != nil && len(result.Changed) > 0 {
		// The edits bring their lockfiles along, planned from the files
		// as written.
		steps := plan.refresh()
		for _, step := range steps {
			if row := plan.refreshRow(step); !slices.Contains(doc.Changes, row) {
				doc.Changes = append(doc.Changes, row)
			}
		}
		rows, refreshCode := r.refreshLockfiles(ctx, steps, plan.projects)
		for i, row := range rows {
			if row.Status == "succeeded" && !slices.Contains(doc.Changed, steps[i].path) {
				doc.Changed = append(doc.Changed, steps[i].path)
				fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, steps[i].path)
			}
		}
		if refreshCode == ExitInterrupted {
			return refreshCode
		}
		if refreshCode != ExitSuccess {
			code = refreshCode
			doc.Status = "failed"
			inv.failure = lockfileBehindFailure(doc.Workspace, steps, rows)
			fmt.Fprintf(r.stderr, "guget: %s\n", inv.failure)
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
		if code == ExitSuccess && len(doc.Changed) > 0 && plan.restore != nil {
			var rows []restoreRow
			rows, code = plan.restore(ctx, result.Changed)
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
	if code == ExitSuccess && plan.partial {
		return ExitPartial
	}
	return code
}

// lockfileBehindFailure says which lockfiles an edit left behind when
// their lockfile-only update failed, rows being how steps ran, and how to
// bring them along: the edit stays.
func lockfileBehindFailure(workspace string, steps []lockfileRefresh, rows []restoreRow) string {
	var failed []lockfileRefresh
	for i, row := range rows {
		if row.Status == "failed" {
			failed = append(failed, steps[i])
		}
	}
	if len(failed) == 0 {
		return restoreFailure(rows)
	}
	var names []string
	restore := "guget restore"
	for _, step := range failed {
		names = append(names, relOrAbs(workspace, step.path))
		if len(step.manifests) > 0 {
			restore += " --file " + relOrAbs(workspace, step.manifests[0])
		}
	}
	if len(failed) == 1 {
		dir := relOrAbs(workspace, failed[0].commands[0].Dir)
		return fmt.Sprintf("the edit is saved, but %s is behind it: %s failed; run it again in %s, or restore with %s", names[0], failed[0].String(), dir, restore)
	}
	return fmt.Sprintf("the edit is saved, but %d lockfiles are behind it (%s): their updates failed; restore with %s", len(failed), strings.Join(names, ", "), restore)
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
	// metadata (the update target, or the latest stable version).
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
	options := nuget.MutationOptions{Context: ctx, Runner: r.runner}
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
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		if timedOut {
			return mutationPlan{}, inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		doc.Warnings = redactAll(metadata.warnings)
		r.emitWarnings(metadata.warnings)
	}
	if chooseForAdd {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		version, code := chooseAddVersion(inv, snapshot, metadata, packageID, targets, owners, policy)
		if code != ExitSuccess {
			return mutationPlan{}, code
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
		own := latestVersionSelector(snapshot, func(project *msbuild.ParsedProject) *feed.PackageInfo {
			if info, ok := infos[project]; ok {
				return info
			}
			return metadata.forProject(packageID, project.FilePath).Info
		}, policy)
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
			version, ok := latestVersionSelector(snapshot, func(*msbuild.ParsedProject) *feed.PackageInfo { return combined.Info }, policy)(project, installed)
			if !ok {
				if _, newer := own(project, installed); newer {
					warn("%s in %s left unchanged: no newer version is available from the NuGet sources of every project sharing it (%s)", packageID, name, owner.ConsumerNames())
				}
			}
			return version, ok
		}
	}
	plan, rows, skipped, err := nuget.PlanPackageMutation(verb, packageID, explicitVersion, mutationTargetsFor(targets), options)
	if err != nil {
		var evaluation nuget.EvaluationError
		var pinned nuget.PinnedPackageError
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case errors.As(err, &evaluation):
			return mutationPlan{}, inv.fail(ExitWorkspace, "%v", err)
		case errors.As(err, &pinned):
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v; pass --include-pinned to update it", err)
		default:
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	if len(sharedWarnings) > 0 {
		doc.Warnings = append(doc.Warnings, redactAll(sharedWarnings)...)
		r.emitWarnings(sharedWarnings)
	}
	paths := newPathDisplay(snapshot)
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
			return nil, fmt.Errorf("--file target is not a discovered project in this workspace: %s", raw)
		}
		if !seen[abs] {
			targets = append(targets, project)
			seen[abs] = true
		}
	}
	return targets, nil
}
