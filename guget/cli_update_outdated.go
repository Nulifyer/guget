package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/timing"
)

// nestedRun runs one verb inside the current command, with its result
// captured as JSON in document instead of written. Its diagnostics go to
// the same stderr. It returns the verb's exit code and failure message.
func (r *cliRuntime) nestedRun(ctx context.Context, verb string, argv []string, document any) (ExitCode, string) {
	spec := lookupCLIVerb(verb)
	var stdout bytes.Buffer
	sub := *r
	sub.stdout = &stdout
	inv, err := sub.prepareInvocation(spec, append(argv, "--format", "json"))
	if err != nil {
		return ExitUsage, err.Error()
	}
	code := spec.Run(&sub, ctx, inv)
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), document); err != nil && code == ExitSuccess {
			return ExitWrite, fmt.Sprintf("read the result of %s: %v", verb, err)
		}
	}
	return code, inv.failure
}

// passFlags copies the flags named in names from args, as argv.
func passFlags(args cliArgs, names ...string) []string {
	var argv []string
	for _, name := range names {
		if args.bools[name] {
			argv = append(argv, "--"+name)
		}
		for _, value := range args.values[name] {
			argv = append(argv, "--"+name, value)
		}
	}
	return argv
}

// outdatedPackage is one package update without PACKAGE moves, in one
// ecosystem, with the update settleEcoUpdate settled for it.
type outdatedPackage struct {
	ecosystem, name string
	up              ecoUpdate
}

// runUpdateOutdated is update without PACKAGE: every outdated package the
// projects of the scope declare, as Ctrl+U covers them. A package is
// outdated when it has an update target under the policy, as in guget list
// --outdated. The packages of every ecosystem settle together (settleOutdated),
// are planned on top of each other, and are written with one transaction for
// the projects that share a file (writeUpdateBatch). A package that is refused
// or not written is reported and the rest go on. A timeout or an interrupt
// stops the run, and a failed write ends it once the others are written.
func (r *cliRuntime) runUpdateOutdated(ctx context.Context, inv *cliInvocation, doc *planDocument) ExitCode {
	ctx, sp := timing.Start(ctx, timing.Phase, "update.all", "")
	defer sp.End()
	if fetch.MemoFrom(ctx) == nil {
		// What the registries answered stays for the run, so each is
		// asked once.
		ctx = fetch.WithMemo(ctx, fetch.NewMemo())
	}
	args := inv.args
	dryRun := args.bools["dry-run"]
	all := args.bools["all"]
	policy := cliUpdateTarget(args)
	doc.UpdateTarget = stringPtr(string(policy))
	scope := newCLIEcosystemScope(args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	projects, warnings := r.loadEcoProjects(snapshot, scope, policy)
	// A manifest Guget cannot read is not updated: the run is partial.
	unreadable := len(unreadableWarnings(warnings)) > 0
	if code := resolveFileTargets(inv, scope, projects, snapshot.ParsedProjects, doc.Workspace, everyManifest); code != ExitSuccess {
		return code
	}
	matched, rest := ecoFileTargets(projects, doc.Workspace, args.values["file"])
	var ecoTargets []*ecoProject
	if all {
		ecoTargets = projects
	} else {
		for _, raw := range args.values["file"] {
			for _, p := range matched[raw] {
				if !slices.Contains(ecoTargets, p) {
					ecoTargets = append(ecoTargets, p)
				}
			}
		}
	}
	if scope.wants(ecosystem.NuGet) && (all || len(rest) > 0) {
		targets, loaded, err := r.nugetTargets(snapshot, doc.Workspace, rest, all, policy)
		if err != nil {
			return inv.fail(ExitUsage, "%v", err)
		}
		if all {
			// The files projects import too: a central version of a package
			// none of them references is an entry of its file alone.
			targets = loaded
		}
		projects, ecoTargets = append(slices.Clip(projects), loaded...), append(slices.Clip(ecoTargets), targets...)
	} else if len(rest) > 0 {
		return inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}

	// Ask every source about every declared package of the scope at once.
	metaCtx, cancel := metadataContext(ctx, inv)
	assessCLIEcoProjects(metaCtx, ecoTargets, nil)
	if !all {
		// What restores with a target, or shares an entry or a definition
		// with it, decides its version too.
		read := withLinked(ecoTargets, projects)
		assessCLIEcoProjects(metaCtx, read[len(ecoTargets):], nil)
		users, keep := entryUsers(projects, read)
		assessCLIEcoProjects(metaCtx, users, keep)
	}
	settled, unread := settleOutdated(metaCtx, projects, ecoTargets, all, args.bools["include-pinned"], policy)
	timedOut := metadataTimedOut(ctx, metaCtx)
	cancel()
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	if timedOut {
		return metadataTimeout(inv, metaCtx)
	}
	// The packages an SDK adds are missing until the SDK is fetched. They
	// are read-only, so the update is not partial for them; still say so.
	warnings = append(warnings, nuget.SDKGapWarnings(snapshot.ParsedProjects)...)
	listed := slices.DeleteFunc(ecoListRows(ecoTargets, "", true), func(l ecoListed) bool {
		// An imported file's declarations are its projects' rows, but for
		// its pins.
		return l.declared.project.project.Imported && len(l.ref.Dependency().PinsFor) == 0
	})
	problems, partial := ecoAssessmentProblems(ecoTargets, listedRows(listed))
	warnings = append(warnings, problems...)
	for _, failure := range unread {
		warnings = append(warnings, unreadNeedWarning(failure.Name, failure.Err))
	}
	outdated := settleEcoUpdate(settled, projects, ecoTargets, listed, all, !policy.ChecksCompatibility())
	packages := outdated.packages
	warnings = append(warnings, outdated.warnings...)
	partial = partial || outdated.partial || unreadable || len(unread) > 0
	var notes []string
	for _, warning := range warnings {
		if !slices.Contains(notes, warning) {
			notes = append(notes, warning)
		}
	}
	if n := outdated.pinned; n > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated exact pin(s) left unchanged; pass --include-pinned to update them", n))
	}
	if n := outdated.held; n > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated pinned range(s) left unchanged: nothing newer is inside them; pass --include-pinned to update them", n))
	}
	if n := outdated.readOnly; n > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated read-only declaration(s) left unchanged: Guget cannot edit their version", n))
	}
	if names := outdated.unanswered; len(names) > 0 {
		notes = append(notes, fmt.Sprintf("%s left unchanged: a source failed for %s, so a newer version may be missing", strings.Join(names, ", "), map[bool]string{true: "it", false: "them"}[len(names) == 1]))
		partial = true
	}
	doc.Warnings = append(doc.Warnings, notes...)
	r.emitWarnings(notes)
	if len(packages) == 0 {
		if partial {
			// Not "none": some packages could not be checked.
			fmt.Fprintln(r.stderr, "nothing to update among the packages checked; see the warnings for the others")
		} else {
			fmt.Fprintln(r.stderr, "no outdated packages")
		}
	}

	for _, note := range outdated.notes {
		doc.Notes = append(doc.Notes, note)
		fmt.Fprintln(r.stderr, "guget: "+note)
	}

	failed := 0
	firstFailure, firstCode := "", ExitSuccess
	// noteBehind is one summary of what the run leaves behind.
	noteBehind := func() {
		notes := outdatedLockfileWarnings(doc.LockfilesBehind)
		for _, note := range notes {
			doc.Warnings = append(doc.Warnings, logging.RedactCredentials(note))
		}
		r.emitWarnings(notes)
	}
	stop := func(code ExitCode, failure string) ExitCode {
		noteBehind()
		doc.Status = "failed"
		inv.failure = failure
		message := logging.RedactCredentials(failure)
		doc.Error = &message
		inv.emitAfterWrite(cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumnsFor(doc.Changes)})
		return code
	}
	fail := func(p *outdatedPackage, code ExitCode, failure string) {
		failed++
		warning := fmt.Sprintf("%s (%s) left unchanged: %s", p.name, p.ecosystem, failure)
		doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
		if firstFailure == "" {
			firstFailure, firstCode = warning, code
		}
	}
	done, code, failure := r.updateTogether(ctx, inv, doc, packages, projects, newPathDisplay(snapshot).show, fail)
	if code != ExitSuccess {
		return stop(code, failure)
	}

	result := ExitSuccess
	switch {
	case failed > 0 && done.updated == 0:
		result = firstCode
		inv.failure = firstFailure
		message := logging.RedactCredentials(firstFailure)
		doc.Error = &message
	case failed > 0 || partial:
		result = ExitPartial
	}
	if !args.bools["restore"] {
		noteBehind() // dry run or not
	}
	if dryRun {
		if args.bools["restore"] {
			doc.Restore = "skipped-dry-run"
		}
		if result != ExitSuccess && result != ExitPartial {
			doc.Status = failureStatus(result)
		} else if result == ExitPartial && len(doc.Changed) == 0 && !slices.ContainsFunc(doc.Changes, plannedChange) {
			doc.Status = "partial"
		}
		if code := inv.emit(cliResult{Document: doc, Items: doc.Changes, Columns: planColumnsFor(doc.Changes)}); code != ExitSuccess {
			return code
		}
		return result
	}
	switch {
	case result != ExitSuccess && result != ExitPartial:
		doc.Status = failureStatus(result)
	case len(doc.Changed) > 0:
		doc.Status = "changed"
	case result == ExitPartial:
		doc.Status = "partial" // nothing changed, and some packages were not checked
	default:
		doc.Status = "unchanged"
	}
	if args.bools["restore"] {
		doc.Restore = "skipped"
		if len(done.edited) > 0 {
			restoreArgs := passFlags(args, "project", includeIgnoredFlag, "interactive")
			for _, id := range slices.Sorted(slices.Values(done.edited)) {
				restoreArgs = append(restoreArgs, "--ecosystem", id)
			}
			if all {
				restoreArgs = append(restoreArgs, "--all")
			} else {
				for _, file := range outdatedRestoreFiles(ecoTargets, done.edited, doc.LockfilesBehind) {
					restoreArgs = append(restoreArgs, "--file", file)
				}
			}
			// The restore is told what the updates wrote, so NuGet also
			// regenerates the locked-mode lock files they invalidated.
			restore := &restoreDocument{}
			restorer := *r
			restorer.restoreChanged = doc.Changed
			restorer.restoreMoves = done.moves
			var restored []string
			restorer.restored = &restored
			code, failure := restorer.nestedRun(ctx, "restore", restoreArgs, restore)
			doc.Restore = "succeeded"
			if code != ExitSuccess {
				doc.Restore = "failed"
				inv.failure = failure
				message := logging.RedactCredentials(failure)
				doc.Error = &message
				result = code
			}
			// Each restore that succeeded brought its lockfiles along
			// and made the moves the project's requirements allow.
			made := done.moves.covering(restored)
			missed := missedMoves(ctx, doc.Workspace, projects, made)
			r.emitWarnings(noteMissed(doc, missed, projects))
			for _, move := range made {
				stayed := slices.ContainsFunc(missed, func(m missedMove) bool {
					return m.lockfile == move.lockfile && m.name == move.name && m.version == move.version
				})
				if !stayed && !slices.Contains(doc.Changed, move.lockfile) {
					doc.Changed = append(doc.Changed, move.lockfile)
				}
			}
			doc.LockfilesBehind = slices.DeleteFunc(doc.LockfilesBehind, func(row lockfileBehindRow) bool {
				return slices.Contains(restored, row.ProjectPath)
			})
			if len(doc.Changed) > 0 && doc.Status == "unchanged" {
				doc.Status = "changed"
			}
		}
	}
	if code := inv.emitAfterWrite(cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumnsFor(doc.Changes)}); code != ExitSuccess {
		fmt.Fprintln(r.stderr, "guget: package changes were applied; result output failed, inspect files before retrying")
		return code
	}
	return result
}

// outdatedRestoreFiles are the --file values of the restore that ends an
// update without PACKAGE of some files: the targets guget can restore,
// among the ecosystems the run edited, and the projects whose manifests or
// lockfile an edit of them reached (behind). With nothing guget can restore,
// it is every target, and the restore says why not.
func outdatedRestoreFiles(targets []*ecoProject, edited []string, behind []lockfileBehindRow) []string {
	var files, refused []string
	for _, p := range targets {
		switch {
		case !slices.Contains(edited, string(p.project.Ecosystem)):
		case !workspaceRestore(p) && ecoRefreshRefusal(p) != "":
			refused = append(refused, p.project.Manifest)
		default:
			files = append(files, p.project.Manifest)
		}
	}
	for _, row := range behind {
		if !slices.Contains(files, row.ProjectPath) && !slices.Contains(refused, row.ProjectPath) {
			files = append(files, row.ProjectPath)
		}
	}
	if len(files) == 0 {
		return refused
	}
	return files
}

// mergeLockfilesBehind adds rows, a nested update's lockfiles behind, to
// all: one row per project, its moves joined.
func mergeLockfilesBehind(all, rows []lockfileBehindRow) []lockfileBehindRow {
	for _, row := range rows {
		i := slices.IndexFunc(all, func(r lockfileBehindRow) bool { return r.ProjectPath == row.ProjectPath })
		if i < 0 {
			all = append(all, row)
			continue
		}
		all[i].Edited = all[i].Edited || row.Edited
		all[i].PendingMoves = append(all[i].PendingMoves, row.PendingMoves...)
	}
	return all
}

// outdatedLockfileWarnings sum up what an update without PACKAGE left
// behind: how many lockfiles, and the moves inside declared specs, which
// only the same command with --restore makes.
func outdatedLockfileWarnings(rows []lockfileBehindRow) []string {
	if len(rows) == 0 {
		return nil
	}
	var moves []string
	for _, row := range rows {
		for _, move := range row.PendingMoves {
			moves = append(moves, move.Package+" "+move.Version)
		}
	}
	// Workspace members share their workspace's lockfile. LibMan keeps
	// none, and a project may not have one yet.
	var lockfiles []string
	without := 0
	for _, row := range rows {
		if row.Lockfile == "" {
			without++
		} else if !slices.Contains(lockfiles, row.Lockfile) {
			lockfiles = append(lockfiles, row.Lockfile)
		}
	}
	number := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	var waits []string
	if n := len(lockfiles); n > 0 {
		waits = append(waits, plural(n, "lockfile")+number(n, " is", " are")+" behind")
	}
	if without > 0 {
		waits = append(waits, plural(without, "project")+" without a lockfile"+number(without, " needs", " need")+" a restore")
	}
	notes := []string{fmt.Sprintf("Guget runs no package manager: %s; pass --restore, or run guget restore later", strings.Join(waits, " and "))}
	if len(moves) > 0 {
		notes = append(notes, fmt.Sprintf("%s inside the declared range move only the lockfile and did not change: %s; run the command again with --restore to make them", plural(len(moves), "update"), strings.Join(moves, ", ")))
	}
	return notes
}

// nugetBulkMove is one NuGet declaration update without PACKAGE moves: the
// reference to name in project, to version to. held is the need that keeps
// it where it is, or nil.
type nugetBulkMove struct {
	project *msbuild.ParsedProject
	// view is project as the definition's frameworks see it, and
	// frameworks those frameworks when the file defines the package once
	// per group of them (nuget.DeclarationViews); nil otherwise.
	view       *msbuild.ParsedProject
	frameworks []string
	name, to   string
	held       *model.Blocker
	// lowered is set when the move goes less far than its own target, and
	// needs are the moves it goes with, for a version it shares
	// (settleSharedProperties).
	lowered bool
	needs   []model.Blocker
	// pins are the projects the move is for when it moves a central
	// version none of them references (nuget.PinConsumers); project is
	// then the central file.
	pins []*msbuild.ParsedProject
}

// pinMove is the bulk move of a pin's row (loadCLINuGetPins), to the
// version its update takes. ok is false when it moves nowhere.
func pinMove(snapshot *workspaceSnapshot, l ecoListed, pastHolds bool) (_ nugetBulkMove, ok bool) {
	if l.model == nil || l.ref.Project == nil {
		return nugetBulkMove{}, false
	}
	to := l.model.UpdateTo()
	if pastHolds {
		to = l.model.UpdatePastHolds()
	}
	if to == "" {
		to = l.model.PastHold // counted, not moved, without --include-pinned
	}
	file, err := msbuild.ParsePropsAsProject(l.ref.Project.Manifest)
	if to == "" || err != nil {
		return nugetBulkMove{}, false
	}
	move := nugetBulkMove{project: file, name: l.row.Package, to: to}
	for _, p := range snapshot.ParsedProjects {
		if slices.Contains(l.ref.Dependency().PinsFor, p.FilePath) {
			move.pins = append(move.pins, p)
		}
	}
	return move, len(move.pins) > 0
}

// settleNuGetBulk sets held on the moves that need another package of their
// project at a version the run does not write, as Ctrl+U settles its
// own (model.SettleBulk): each move sets its project and every project
// sharing its version entry, and needs what the version's dependency groups
// ask of each of them (nuget.Needs), itself or through packages no project
// declares, as far as withIndirect read those. A move held back also holds back the
// moves of its package in the projects its project builds against, where
// they would end newer (NU1605). It returns a warning for each move held
// back. everyProject is an update of all of them, where a move also needs
// what the projects that restore with its own must have
// (nuget.Indirect.LinkedNeeds).
func settleNuGetBulk(projects []*msbuild.ParsedProject, metadata cliMetadata, moves []nugetBulkMove, everyProject bool) []string {
	// One note per package and reason: the projects of a shared version
	// entry are held back by the same need.
	var order []string
	held := map[string][]string{}
	for i, need := range model.SettleBulk(nugetBulkMoves(projects, metadata, moves, everyProject)) {
		if need == nil {
			continue
		}
		moves[i].held = need
		key := moves[i].name + "\x00" + blockerConflict(*need)
		if _, ok := held[key]; !ok {
			order = append(order, key)
		}
		if !slices.Contains(held[key], moves[i].project.FileName) {
			held[key] = append(held[key], moves[i].project.FileName)
		}
	}
	var notes []string
	for _, key := range order {
		name, reason, _ := strings.Cut(key, "\x00")
		where := held[key][0]
		if more := len(held[key]) - 1; more > 0 {
			where += fmt.Sprintf(" and %d other %s", more, map[bool]string{true: "project", false: "projects"}[more == 1])
		}
		notes = append(notes, fmt.Sprintf("%s left unchanged in %s: %s", name, where, reason))
	}
	return notes
}

// nugetBulkMoves are moves as model.SettleBulk reads them.
func nugetBulkMoves(projects []*msbuild.ParsedProject, metadata cliMetadata, moves []nugetBulkMove, everyProject bool) []model.BulkMove {
	bulk := make([]model.BulkMove, len(moves))
	graph := nuget.NewProjectGraph(projects, nil)
	indirect := metadata.indirect()
	infoFor := func(project *msbuild.ParsedProject, id string) *feed.PackageInfo {
		return metadata.forProject(id, project.FilePath).Info
	}
	// Only a package something bounds from above can be capped, and the
	// projects of a shared version entry ask the same question once per move.
	upper := graph.UpperBounded(infoFor)
	limits := map[[3]string][]nuget.Need{}
	references := nuget.ProjectReferences(projects)
	// referenced[j] are the owner keys of the projects projects[j] builds
	// against, keyed once for every move.
	referenced := make([]map[string]bool, len(projects))
	for j, project := range projects {
		if refs := references[project.FilePath]; len(refs) > 0 {
			referenced[j] = make(map[string]bool, len(refs))
			for _, path := range refs {
				referenced[j][nuget.OwnerKey(filepath.Clean(path))] = true
			}
		}
	}
	for i, move := range moves {
		consumers := move.consumers(projects)
		b := model.BulkMove{Ecosystem: ecosystem.NuGet, Versioning: nugetversion.Versioning{}, Package: move.name, To: move.to, Needs: slices.Clone(move.needs)}
		if move.held != nil {
			b.Needs = append(b.Needs, *move.held)
		}
		if len(move.pins) > 0 {
			b.Projects = append(b.Projects, move.project.FilePath)
		}
		// Where the move's project stays if it is held back, and the
		// projects it then keeps below that version (NU1605).
		for ref := range cmp.Or(move.view, move.project).Packages {
			if strings.EqualFold(ref.Name, move.name) {
				if at := rowVersion(ref, infoFor(move.project, move.name)); at.IsValid() && at.String() != "" {
					b.At = at.String()
				}
				break
			}
		}
		consumerKeys := make([]string, len(consumers))
		for k, c := range consumers {
			consumerKeys[k] = nuget.OwnerKey(filepath.Clean(c.FilePath))
		}
		for j, project := range projects {
			if referenced[j] != nil && slices.ContainsFunc(consumerKeys, func(key string) bool { return referenced[j][key] }) {
				b.Referencing = append(b.Referencing, project.FilePath)
			}
		}
		want := nugetversion.ParseSemVer(move.to)
		for _, consumer := range consumers {
			b.Projects = append(b.Projects, consumer.FilePath)
			if everyProject {
				for _, need := range indirect.LinkedNeeds(graph, consumer, move.name, want) {
					b.Needs = append(b.Needs, model.Blocker{Name: need.Name, Requested: need.Requested, Minimum: need.Minimum, Project: need.Project})
				}
			}
			info := metadata.forProject(move.name, consumer.FilePath).Info
			if info == nil {
				info = metadata.forProject(move.name, move.project.FilePath).Info
			}
			if info == nil {
				continue
			}
			for _, version := range info.Versions {
				if !version.SemVer.Equal(want) {
					continue
				}
				for _, need := range nuget.MergeNeeds(nuget.Needs(consumer, move.name, version.DependencyGroups), indirect.Needs(consumer, move.name, want)) {
					at := consumer.FilePath
					if need.Project != "" {
						at = nuget.PinnedIn(projects, need)
					}
					b.Needs = append(b.Needs, model.Blocker{Name: need.Name, Requested: need.Requested, Minimum: need.Minimum, Project: at})
				}
				break
			}
			// The installed packages whose own dependencies cap the move,
			// in every restore it reaches.
			if !upper.Has(strings.ToLower(move.name)) {
				continue
			}
			key := [3]string{consumer.FilePath, strings.ToLower(move.name), move.to}
			found, known := limits[key]
			if !known {
				found = graph.Limits(consumer, move.name, want, infoFor)
				limits[key] = found
			}
			for _, limit := range found {
				need := model.Blocker{Name: limit.Name, Requested: limit.Requested, Minimum: limit.Minimum, Limit: limit.Limit, Project: limit.Project}
				if !slices.Contains(b.Needs, need) {
					b.Needs = append(b.Needs, need)
				}
			}
		}
		bulk[i] = b
	}
	return bulk
}

// ecoLimitNotes say, for each declaration of listed that another package
// keeps below the version the update target would take (model.Row.Limits),
// which version was passed over and why, as cappedMoveNotes do for NuGet.
// moves are the rows the run moves, and held what holds each back.
func ecoLimitNotes(listed, moves []ecoListed, held []*model.Blocker) []string {
	// The projects of a workspace often share a limit: one line names them.
	type note struct {
		format   string // with the projects as its one argument
		projects []string
	}
	var notes []*note
	for _, l := range listed {
		if !l.row.EditSupported || l.model == nil || l.model.Offer.Capped == "" || len(l.model.Limits) == 0 {
			continue
		}
		at := slices.IndexFunc(moves, func(m ecoListed) bool { return m.model == l.model })
		if at >= 0 && held[at] != nil {
			continue // the run says what holds it back
		}
		verbatim := func(s string) string { return strings.ReplaceAll(s, "%", "%%") }
		what, reason := verbatim(l.row.Package+" ("+l.row.Ecosystem+")"), verbatim(blockerConflict(l.model.Limits[0]))
		format := what + " left unchanged in %s: " + reason
		if at >= 0 && l.model.Update != "" {
			format = what + " stops at " + verbatim(l.model.Update) + " in %s, not " + verbatim(l.model.Offer.Capped) + ": " + reason
		}
		n := slices.IndexFunc(notes, func(n *note) bool { return n.format == format })
		if n < 0 {
			notes, n = append(notes, &note{format: format}), len(notes)
		}
		if !slices.Contains(notes[n].projects, l.row.Project) {
			notes[n].projects = append(notes[n].projects, l.row.Project)
		}
	}
	out := make([]string, len(notes))
	for i, n := range notes {
		where := strings.Join(n.projects, ", ")
		if len(n.projects) > 3 {
			where = fmt.Sprintf("%d projects", len(n.projects))
		}
		out[i] = fmt.Sprintf(n.format, where)
	}
	return out
}

// plannedDefinition is the version an update without PACKAGE settled for a
// package in file, or for the definition of it that frameworks read when the
// file has one per group of target frameworks (nuget.DeclarationViews).
type plannedDefinition struct {
	file       string
	frameworks []string
	version    string
}

// settledPick is what a nested update writes: the version settled holds for
// each declaration, and nothing where it has none.
func settledPick(settled []plannedDefinition) model.UpdatePick {
	return func(row model.Row) (string, bool) {
		ref := row.Refs[0]
		for _, p := range settled {
			if sameOwnerFile(p.file, ref.Project.Manifest) && readBy(ref.Dependency(), p.frameworks) {
				return versionUnlessAt(row, p.version), false
			}
		}
		return "", false
	}
}

// frameworkKey compares framework lists as sets of frameworks.
func frameworkKey(frameworks []string) string {
	lower := make([]string, len(frameworks))
	for i, name := range frameworks {
		lower[i] = strings.ToLower(framework.ParseTargetFramework(name).String())
	}
	slices.Sort(lower)
	return strings.Join(lower, ";")
}

// plannedChange reports whether a dry run's row would change a file.
func plannedChange(row nuget.PlanRow) bool {
	return row.Operation != "unchanged" && !strings.HasPrefix(row.Operation, "skip")
}
