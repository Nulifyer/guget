package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/timing"
	"github.com/nulifyer/guget/internal/updates"
)

// chooseAddVersion is the version add writes without --version: the
// update target of a new reference (Choose with no floors) under policy,
// from the versions the NuGet sources of every target publish, and of
// every project that takes its version from the same central file, for
// the frameworks of all of them. Under the compatible policies it is never
// one an installed package's dependency range forbids in a restore the new
// reference reaches (nuget.ProjectGraph.Limits): it is the newest version
// the range allows, or none that needs a package the update target keeps
// back, and note says what it passed over and why.
func chooseAddVersion(inv *cliInvocation, snapshot *workspaceSnapshot, metadata cliMetadata, packageID string, targets []*msbuild.ParsedProject, owners []nuget.SharedOwner, policy UpdateTarget) (version, note string, code ExitCode) {
	projects, frameworks := addConsumers(targets, owners)
	if !slices.ContainsFunc(projects, func(project *msbuild.ParsedProject) bool {
		return metadata.forProject(packageID, project.FilePath).Info != nil
	}) {
		return "", "", inv.fail(ExitSource, "no source supplied metadata for %s", packageID)
	}
	info := addVersions(metadata, packageID, projects)
	if info == nil {
		return "", "", inv.fail(ExitRefused, "edit refused: no version of %s is available from the NuGet sources of every project it would be added for (%s); pass --version", packageID, projectNames(projects))
	}
	caps := newCapReader(snapshot, metadata)
	assessment := assessPackageCapped(info, nil, frameworks, policy, caps.limitsOn(projects, packageID, policy))
	target := assessment.Target
	// What the update target would be without the limit, and why it stops.
	reason, passed := "", ""
	if caps != nil && assessment.Limit == updates.LimitDependency {
		if uncapped := assessPackage(info, nil, frameworks, policy).Target; uncapped != nil {
			passed = uncapped.SemVer.String()
			for _, project := range projects {
				if reason = caps.limitReason(caps.graph, project, packageID, uncapped.SemVer, policy); reason != "" {
					break
				}
			}
		}
	}
	if target == nil {
		if reason != "" {
			return "", "", inv.fail(ExitRefused, "edit refused: no version of %s is allowed by the packages installed with it: %s; pass --version, or --latest-stable for the latest stable version", packageID, reason)
		}
		return "", "", inv.fail(ExitRefused, "edit refused: no version of %s qualifies under the %s update target for %s; pass --version, or --latest-stable for the latest stable version", packageID, policy, projectNames(projects))
	}
	if reason != "" {
		note = fmt.Sprintf("%s stops at %s, not %s: %s", packageID, target.SemVer.String(), passed, reason)
	}
	return target.SemVer.String(), note, ExitSuccess
}

// addConsumers are the projects a new reference in targets reaches: those,
// and every project taking its version from the same file (owners), with
// the frameworks of all of them.
func addConsumers(targets []*msbuild.ParsedProject, owners []nuget.SharedOwner) ([]*msbuild.ParsedProject, set.Set[framework.TargetFramework]) {
	projects := slices.Clone(targets)
	for _, owner := range owners {
		for _, consumer := range owner.Consumers {
			if !slices.Contains(projects, consumer) {
				projects = append(projects, consumer)
			}
		}
	}
	frameworks := set.New[framework.TargetFramework]()
	for _, project := range projects {
		for framework := range project.TargetFrameworks {
			frameworks.Add(framework)
		}
	}
	return projects, frameworks
}

// addVersions are the versions of packageID every one of projects gets from
// its own sources; nil when there are none.
func addVersions(metadata cliMetadata, packageID string, projects []*msbuild.ParsedProject) *feed.PackageInfo {
	paths := make([]string, len(projects))
	for i, project := range projects {
		paths[i] = project.FilePath
	}
	return feed.IntersectScopedMetadata(metadata.mapping.ScopesForPaths(paths...), metadata.packages[strings.ToLower(packageID)]).Info
}

func projectNames(projects []*msbuild.ParsedProject) string {
	names := make([]string, len(projects))
	for i, project := range projects {
		names[i] = project.FileName
	}
	return strings.Join(names, ", ")
}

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

// outdatedPackage is one package update without PACKAGE moves: in one
// ecosystem, and in the --file targets (absolute paths) that have it
// outdated.
type outdatedPackage struct {
	ecosystem, name string
	files           []string
	// narrowed is set when some projects keep the package where it is
	// (settleNuGetBulk): the update names the others with --file, even
	// under --all.
	narrowed bool
	// versions are, for a NuGet package, the version planned for each
	// file: a narrowed update writes these, so it writes what was settled.
	versions map[string]string
	// definitions are the versions planned for each definition of a file
	// that defines the package once per group of frameworks: a narrowed
	// update writes each its own, never one version over all of them.
	definitions []plannedDefinition
	// settled are, for another ecosystem's package, the versions planned
	// for its declarations (cliRuntime.settled).
	settled map[string]string
}

// settledKey tells the declarations of one package apart: a project can
// have several, each with a version of its own.
func settledKey(ref model.Ref) string {
	return ref.Project.Manifest + "\x00" + ref.Dependency().EffectiveSpec
}

// settledDefinition tells the declarations that take their version from one
// definition apart from others, or is empty: another package's update may
// have changed the definition, and with it settledKey, before this one's.
func settledDefinition(ref model.Ref) string {
	key := model.VersionDefinition(ref.Project.Ecosystem, ref.Dependency())
	if key == "" {
		return ""
	}
	return ref.Project.Manifest + "\x00" + key
}

// settledFor is the version the run settled for ref, or empty.
func (r *cliRuntime) settledFor(ref model.Ref) string {
	return cmp.Or(r.settled[settledKey(ref)], r.settled[settledDefinition(ref)])
}

// runUpdateOutdated is update without PACKAGE: every outdated direct
// package of the scope, each updated as update PACKAGE would. A package is
// outdated when it has an update target under the policy, as in guget list
// --outdated. Each package is its own plan and write; a failure of one is
// reported and the rest go on, except a failed write, a timeout, or an
// interrupt, which stop the run.
func (r *cliRuntime) runUpdateOutdated(ctx context.Context, inv *cliInvocation, doc *planDocument) ExitCode {
	ctx, sp := timing.Start(ctx, timing.Phase, "update.all", "")
	defer sp.End()
	if fetch.MemoFrom(ctx) == nil {
		// What the registries answered stays for the run, so each is
		// asked once.
		ctx = fetch.WithMemo(ctx, fetch.NewMemo())
	}
	if r.bulk == nil {
		// The nested updates share the scan while no input changes, the
		// adapters, and the NuGet metadata (bulkShare).
		r.bulk = &bulkShare{}
		defer func() { r.bulk = nil }()
	}
	if r.warned == nil {
		// The nested runs copy r and share this set.
		r.warned = map[string]bool{}
		defer func() { r.warned = nil }()
	}
	args := inv.args
	dryRun := args.bools["dry-run"]
	all := args.bools["all"]
	// The nested runs keep holds for --file too: many packages at once
	// never cross one.
	r.keepHolds = true
	defer func() { r.keepHolds = false }()
	// The nested updates leave their moves inside declared specs here,
	// for the restore at the end, and the lockfile warnings to the run.
	var moves pendingMoves
	r.collectMoves = &moves
	defer func() { r.collectMoves = nil }()
	// Without --restore the nested updates leave their lockfiles to the
	// end, which writes each once (writeDeferredLocks): a later update
	// guget cannot write a lockfile for never leaves it half updated.
	var deferred *deferredLocks
	if !args.bools["restore"] {
		deferred = &deferredLocks{}
		r.deferLocks = deferred
		defer func() { r.deferLocks = nil }()
	}
	stable := args.bools["latest-stable"]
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
	var targets []*msbuild.ParsedProject
	if scope.wants(ecosystem.NuGet) && (all || len(rest) > 0) {
		var err error
		if targets, err = mutationTargets(snapshot, doc.Workspace, rest, all, ""); err != nil {
			return inv.fail(ExitUsage, "%v", err)
		}
	} else if len(rest) > 0 {
		return inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}

	// Ask every source about every direct package of the scope at once,
	// NuGet's while the other ecosystems' registries answer.
	type nugetCandidate struct {
		project *msbuild.ParsedProject
		ref     msbuild.PackageReference
	}
	var candidates []nugetCandidate
	var requests []metadataRequest
	index := map[string]int{}
	for _, project := range targets {
		for ref := range project.Packages {
			candidates = append(candidates, nugetCandidate{project, ref})
			key := strings.ToLower(ref.Name)
			i, seen := index[key]
			if !seen {
				i = len(requests)
				index[key] = i
				requests = append(requests, metadataRequest{ID: ref.Name})
			}
			if !slices.Contains(requests[i].Projects, project.FilePath) {
				requests[i].Projects = append(requests[i].Projects, project.FilePath)
			}
		}
	}
	slices.SortFunc(candidates, func(a, b nugetCandidate) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.ref.Name), strings.ToLower(b.ref.Name)), strings.Compare(a.project.FilePath, b.project.FilePath))
	})
	// The central versions that pin packages no project references move
	// with the references.
	var pins []*ecoProject
	if all && scope.wants(ecosystem.NuGet) {
		pins = r.loadCLINuGetPins(snapshot, policy)
	}
	for _, p := range pins {
		for _, dep := range p.project.Dependencies {
			key := strings.ToLower(dep.Name)
			i, seen := index[key]
			if !seen {
				i = len(requests)
				index[key] = i
				requests = append(requests, metadataRequest{ID: dep.Name})
			}
			for _, file := range dep.PinsFor {
				if !slices.Contains(requests[i].Projects, file) {
					requests[i].Projects = append(requests[i].Projects, file)
				}
			}
		}
	}
	if !all {
		leaveOut(projects, ecoTargets)
	}
	metaCtx, cancel := metadataContext(ctx, inv)
	var ecoDone sync.WaitGroup
	ecoDone.Add(1)
	go func() {
		defer ecoDone.Done()
		assessCLIEcoProjects(metaCtx, slices.Concat(ecoTargets, pins), func(_ ecosystem.ID, dep ecosystem.Dependency) bool { return dep.Role != ecosystem.RoleIndirect })
		if !all {
			// What shares a definition with a target decides its version too.
			users, keep := definitionUsers(projects, ecoTargets)
			assessCLIEcoProjects(metaCtx, users, keep)
		}
	}()
	asked := requests
	if !all {
		// What shares a property with a target decides its version too.
		asked = withPropertyUsers(snapshot.ParsedProjects, targets, requests)
	}
	metadata := r.fetchCLIMetadata(metaCtx, snapshot, asked)
	ids := make([]string, len(requests))
	for i, request := range requests {
		ids[i] = request.ID
	}
	// The installed packages that may cap an update, for this run and
	// the updates it runs.
	metadata = r.withLimits(metaCtx, snapshot, targets, ids, metadata)
	metadata = r.withCompanions(metaCtx, snapshot, metadata, policy, func(metadata cliMetadata) []companionMove {
		return plannedCompanionMoves(snapshot, metadata, targets, ids, policy, args.bools["include-pinned"])
	})
	ecoDone.Wait()
	timedOut := metadataTimedOut(ctx, metaCtx)
	cancel()
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	if timedOut {
		return metadataTimeout(inv, metaCtx)
	}
	warnings = append(warnings, metadata.warnings...)
	// The packages an SDK adds are missing until the SDK is fetched. They
	// are read-only, so the update is not partial for them; still say so.
	warnings = append(warnings, nuget.SDKGapWarnings(snapshot.ParsedProjects)...)
	partial := metadata.failed > 0 || metadata.incomplete || unreadable

	var packages []*outdatedPackage
	byKey := map[string]*outdatedPackage{}
	pinned, held, readOnly := 0, 0, 0
	add := func(id, name, file string) {
		key := id + "\x00" + strings.ToLower(name)
		p := byKey[key]
		if p == nil {
			p = &outdatedPackage{ecosystem: id, name: name}
			byKey[key] = p
			packages = append(packages, p)
		}
		if !slices.Contains(p.files, file) {
			p.files = append(p.files, file)
		}
	}
	var nugetMoves []nugetBulkMove
	// stays are the references nothing moves, for the notes of those a
	// limit keeps where they are.
	var stays []nugetBulkMove
	// Each package's targets as its update picks them, linked projects
	// sharing one version.
	selectors := map[string]versionSelector{}
	// pastHold is each package's update past its holds, which a hold with
	// nothing newer inside is counted by when --include-pinned is not
	// given.
	pastHold := map[string]versionSelector{}
	assessors := map[string]func(*msbuild.ParsedProject, msbuild.PackageReference) PackageAssessment{}
	bounded := 0
	// What each package's update says about linked projects, for the
	// packages the run writes file by file: the others' nested updates
	// say it themselves.
	linkNotes := map[string][]string{}
	// unanswered are the packages left alone because a source failed for
	// them, so a newer version may be missing: as Ctrl+U skips them.
	var unanswered []string
	skipUnanswered := func(name string) {
		if !slices.ContainsFunc(unanswered, func(n string) bool { return strings.EqualFold(n, name) }) {
			unanswered = append(unanswered, name)
		}
	}
	for _, c := range candidates {
		if len(metadata.forProject(c.ref.Name, c.project.FilePath).Failures) > 0 {
			skipUnanswered(c.ref.Name)
			continue
		}
		key := strings.ToLower(c.ref.Name)
		target, ok := selectors[key]
		if !ok {
			infoFor := func(project *msbuild.ParsedProject) *feed.PackageInfo {
				return metadata.forProject(c.ref.Name, project.FilePath).Info
			}
			own := latestVersionSelector(snapshot, metadata, infoFor, policy, args.bools["include-pinned"])
			pastHold[key] = latestVersionSelector(snapshot, metadata, infoFor, policy, true)
			assessors[key] = packageAssessor(snapshot, metadata, infoFor, policy)
			var linked, capped []string
			target, linked, capped = linkedVersions(snapshot, metadata, targets, c.ref.Name, policy, !args.bools["include-pinned"], own)
			selectors[key] = target
			linkNotes[key] = linkedNotes(c.ref.Name, linked, capped)
		}
		// A file that defines the package once per group of frameworks
		// moves each definition to its own frameworks' target, as the
		// update writes it, and never down.
		views := nuget.DeclarationViews(c.project, c.ref)
		var moves []nugetBulkMove
		locked, stuck, kept := false, false, false
		for _, view := range views {
			to, newer := target(view.Project, view.Ref)
			if !newer && !args.bools["include-pinned"] && !view.Ref.Locked && nugetversion.Held(view.Ref.Requested) {
				// Nothing newer inside the hold, and a version past it.
				_, past := pastHold[key](view.Project, view.Ref)
				stuck = stuck || past
			}
			if args.bools["include-pinned"] && !view.Ref.Locked && nugetversion.Held(view.Ref.Requested) {
				// A version past a range the editor cannot move.
				if past := assessors[key](view.Project, view.Ref).Unheld; past != nil {
					_, rewritable := (nugetversion.Versioning{}).Rewrite(view.Ref.Requested, past.SemVer.String())
					kept = kept || !rewritable
				}
			}
			if !newer || len(views) > 1 && !nugetversion.ParseSemVer(to).IsNewerThan(view.Ref.Version) {
				continue
			}
			if view.Ref.Locked && !args.bools["include-pinned"] {
				locked = true
				continue
			}
			move := nugetBulkMove{project: c.project, view: view.Project, name: c.ref.Name, to: to}
			if len(views) > 1 {
				move.frameworks = slices.Clone(view.Frameworks)
			}
			moves = append(moves, move)
		}
		if len(moves) > 0 && !nuget.UpdateSupport(c.project, c.ref.Name).Supported {
			// An SDK adds it, or sets its version: read-only, as the
			// other ecosystems' rows guget cannot edit.
			readOnly++
			continue
		}
		if kept {
			bounded++
		}
		if locked {
			pinned++
		} else if stuck && len(moves) == 0 {
			held++
		} else if len(moves) == 0 && len(views) == 1 {
			stays = append(stays, nugetBulkMove{project: c.project, view: views[0].Project, name: c.ref.Name, to: views[0].Ref.Version.String()})
		}
		nugetMoves = append(nugetMoves, moves...)
	}
	// rowMoves reports whether the run moves an adapter's row, and counts
	// why it does not.
	rowMoves := func(l ecoListed) bool {
		row := l.row
		// A hold with nothing newer inside it is no outdated row, but u
		// has a version past it, so it is counted, or moved with
		// --include-pinned.
		pastHold := l.model != nil && l.model.PastHold != ""
		if !row.Direct || !l.matches(model.Filter{Outdated: true}) && !pastHold {
			return false
		}
		if !row.EditSupported {
			readOnly++
			return false
		}
		if l.model != nil && len(l.model.Unanswered) > 0 {
			skipUnanswered(row.Package)
			return false
		}
		if !args.bools["include-pinned"] && l.stays(stable) {
			if l.pinned {
				pinned++
			} else {
				held++
			}
			return false
		}
		return true
	}
	usePackages(pins, metadata)
	listedPins := ecoListRows(pins, "", true)
	var pinMoves []ecoListed
	for _, l := range listedPins {
		if move, ok := pinMove(snapshot, l, stable, args.bools["include-pinned"]); ok && rowMoves(l) {
			nugetMoves, pinMoves = append(nugetMoves, move), append(pinMoves, l)
		}
	}
	// Packages one property sets the version of go to one version.
	warnings = append(warnings, settleSharedProperties(snapshot, metadata, !stable && policy.ChecksCompatibility(), nugetMoves, stays)...)
	// What the versions about to be written need in turn.
	known := len(metadata.warnings)
	if metadata, code = r.readIndirect(ctx, inv, snapshot, metadata, nugetMoves, all); code != ExitSuccess {
		return code
	}
	warnings = append(warnings, metadata.warnings[known:]...)
	partial = partial || metadata.incomplete
	if stable {
		// The latest stable versions are written as asked, also where
		// they do not work together.
		// Packages sharing a property are the exception: no file can
		// give each its own.
		var going []nugetBulkMove
		for _, move := range nugetMoves {
			if move.held == nil {
				going = append(going, move)
				continue
			}
			warnings = append(warnings, fmt.Sprintf("%s left unchanged in %s: %s", move.name, move.project.FileName, blockerConflict(*move.held)))
		}
		warnings = append(warnings, unmetWarnings(nugetBulkMoves(snapshot.ParsedProjects, metadata, going, all), nil)...)
	} else {
		// As Ctrl+U: a move that needs another package of its project
		// first goes ahead only when the run moves that one far enough.
		warnings = append(warnings, settleNuGetBulk(snapshot.ParsedProjects, metadata, nugetMoves, all)...)
	}
	if !policy.ChecksCompatibility() {
		warnings = append(warnings, nugetUnusableWarnings(snapshot.ParsedProjects, metadata, nugetMoves)...)
	}
	// A move that stops below a limit says what it passed over, as the
	// TUI's detail panel does.
	warnings = append(warnings, cappedMoveNotes(snapshot, metadata, policy, nugetMoves, stays)...)
	if !all {
		warnings = append(warnings, behindLinkedBulkWarnings(snapshot, metadata, targets, nugetMoves)...)
	}
	if !stable && len(listedPins) > 0 {
		pinHeld := make([]*model.Blocker, 0, len(pinMoves))
		for _, move := range nugetMoves[len(nugetMoves)-len(pinMoves):] {
			pinHeld = append(pinHeld, move.held)
		}
		warnings = append(warnings, ecoLimitNotes(listedPins, pinMoves, pinHeld)...)
	}
	narrowed := map[string]bool{}
	for _, move := range nugetMoves {
		if (move.held != nil || move.lowered) && len(move.pins) == 0 {
			narrowed[strings.ToLower(move.name)] = true
		}
	}
	for _, move := range nugetMoves {
		if move.held == nil && len(move.pins) > 0 {
			// Its own update, of the central file alone.
			packages = append(packages, &outdatedPackage{ecosystem: string(ecosystem.NuGet), name: move.name, files: []string{move.project.FilePath},
				narrowed: true, versions: map[string]string{move.project.FilePath: move.to}})
			continue
		}
		if move.held == nil {
			add(string(ecosystem.NuGet), move.name, move.project.FilePath)
			p := byKey[string(ecosystem.NuGet)+"\x00"+strings.ToLower(move.name)]
			p.narrowed = narrowed[strings.ToLower(move.name)]
			if move.frameworks != nil {
				p.definitions = append(p.definitions, plannedDefinition{file: move.project.FilePath, name: move.name, frameworks: move.frameworks, version: move.to})
				continue
			}
			if p.versions == nil {
				p.versions = map[string]string{}
			}
			p.versions[move.project.FilePath] = move.to
		}
	}
	listed := ecoListRows(ecoTargets, "", true)
	ecoWarnings, ecoPartial := ecoAssessmentProblems(ecoTargets, listedRows(listed))
	warnings = append(warnings, ecoWarnings...)
	partial = partial || ecoPartial
	var ecoMoves []ecoListed
	for _, l := range listed {
		if rowMoves(l) {
			ecoMoves = append(ecoMoves, l)
		}
	}
	if !stable {
		var notes []string
		ecoMoves, notes = settleEntries(listed, ecoMoves, policy, args.bools["include-pinned"])
		warnings = append(warnings, notes...)
	}
	{
		var notes []string
		ecoMoves, notes = lowerSharedVersions(projects, listed, ecoMoves, policy, stable, args.bools["include-pinned"])
		warnings = append(warnings, notes...)
	}
	ecoHeld := make([]*model.Blocker, len(ecoMoves))
	if stable {
		warnings = append(warnings, unmetEcoWarnings(projects, listed, ecoMoves, all)...)
	} else {
		// As Ctrl+U: a move that needs another package of its project
		// first, such as an npm peer, goes ahead only when the run moves
		// that one far enough.
		var notes []string
		ecoHeld, notes = settleEcoBulk(listed, ecoMoves, all, args.bools["include-pinned"])
		warnings = append(warnings, notes...)
		warnings = append(warnings, ecoLimitNotes(listed, ecoMoves, ecoHeld)...)
	}
	if !policy.ChecksCompatibility() {
		var refs []model.Ref
		var to []string
		for i, l := range ecoMoves {
			version := settledVersion(l, args.bools["include-pinned"])
			if stable && l.model != nil {
				version = cmp.Or(l.entry, l.model.UpdateTo(true))
			}
			if ecoHeld[i] == nil && l.ref.Project != nil && version != "" {
				refs, to = append(refs, l.ref), append(to, version)
			}
		}
		warnings = append(warnings, unusableWarnings(refs, to, ecoManifests(projects))...)
	}
	ecoNarrowed := map[string]bool{}
	for i, l := range ecoMoves {
		if ecoHeld[i] != nil {
			ecoNarrowed[l.row.Ecosystem+"\x00"+strings.ToLower(l.row.Package)] = true
		}
	}
	for i, l := range ecoMoves {
		if ecoHeld[i] != nil {
			continue
		}
		add(l.row.Ecosystem, l.row.Package, l.row.ProjectPath)
		key := l.row.Ecosystem + "\x00" + strings.ToLower(l.row.Package)
		if ecoNarrowed[key] {
			byKey[key].narrowed = true
		}
		if version := settledVersion(l, args.bools["include-pinned"]); version != "" && (!stable || l.entry != "") {
			p := byKey[key]
			if p.settled == nil {
				p.settled = map[string]string{}
			}
			p.settled[settledKey(l.ref)] = version
			if key := settledDefinition(l.ref); key != "" {
				p.settled[key] = version
			}
		}
	}
	notes := warnings
	if pinned > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated exact pin(s) left unchanged; pass --include-pinned to update them", pinned))
	}
	if held > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated pinned range(s) left unchanged: nothing newer is inside them; pass --include-pinned to update them", held))
	}
	if bounded > 0 {
		notes = append(notes, fmt.Sprintf("%d pinned range(s) kept: Guget cannot rewrite a range with an upper bound; edit them by hand to go past it", bounded))
	}
	if readOnly > 0 {
		notes = append(notes, fmt.Sprintf("%d outdated read-only declaration(s) left unchanged: Guget cannot edit their version", readOnly))
	}
	if len(unanswered) > 0 {
		notes = append(notes, fmt.Sprintf("%s left unchanged: a source failed for %s, so a newer version may be missing", strings.Join(unanswered, ", "), map[bool]string{true: "it", false: "them"}[len(unanswered) == 1]))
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

	if metadata.limits != nil {
		if reader := newCapReader(snapshot, metadata); reader != nil {
			metadata.limits.ceilings = reader.ceilings
		}
		r.limitMetadata = metadata.limits
		defer func() { r.limitMetadata = nil }()
	}
	common := passFlags(args, "project", includeIgnoredFlag, "interactive", "timeout")
	selector := passFlags(args, "latest", "latest-stable", "latest-compatible", "update-target", "include-pinned", "dry-run")
	updated, failed := 0, 0
	firstFailure, firstCode := "", ExitSuccess
	edited := map[string]bool{}
	// run is one nested update; it adds what the update did to doc.
	pinnedFlags := passFlags(args, "include-pinned", "dry-run")
	runOnce := func(p *outdatedPackage, version string, files ...string) (ExitCode, string) {
		argv := []string{p.name, "--ecosystem", p.ecosystem}
		if len(files) == 0 {
			argv = append(argv, "--all")
		}
		for _, file := range files {
			argv = append(argv, "--file", file)
		}
		if version != "" {
			argv = append(append(argv, "--version", version), pinnedFlags...)
		} else {
			argv = append(argv, selector...)
		}
		argv = append(argv, common...)
		sub := &planDocument{}
		r.settled = p.settled
		defer func() { r.settled = nil }()
		code, failure := r.nestedRun(ctx, "update", argv, sub)
		if deferred != nil {
			deferred.commit(p.name, code == ExitSuccess || code == ExitPartial)
		}
		doc.Changes = append(doc.Changes, sub.Changes...)
		doc.Skipped += sub.Skipped
		doc.Changed = append(doc.Changed, sub.Changed...)
		doc.RolledBack = append(doc.RolledBack, sub.RolledBack...)
		doc.Conflicting = append(doc.Conflicting, sub.Conflicting...)
		doc.Unrecovered = append(doc.Unrecovered, sub.Unrecovered...)
		for _, warning := range sub.Warnings {
			if !slices.Contains(doc.Warnings, warning) {
				doc.Warnings = append(doc.Warnings, warning)
			}
		}
		doc.Notes = append(doc.Notes, sub.Notes...)
		if len(sub.Changed) > 0 || slices.ContainsFunc(sub.LockfilesBehind, func(row lockfileBehindRow) bool { return len(row.PendingMoves) > 0 }) {
			edited[p.ecosystem] = true
		}
		doc.LockfilesBehind = mergeLockfilesBehind(doc.LockfilesBehind, sub.LockfilesBehind)
		return code, failure
	}
	// run updates files, or with none every project; files with planned
	// versions get them, one update per version.
	run := func(p *outdatedPackage, files ...string) (ExitCode, string) {
		if len(files) == 0 || p.versions == nil && p.definitions == nil {
			return runOnce(p, "", files...)
		}
		var order []string
		byVersion := map[string][]string{}
		var defined []string
		for _, file := range files {
			if slices.ContainsFunc(p.definitions, func(d plannedDefinition) bool { return d.file == file }) {
				defined = append(defined, file)
				continue
			}
			version := p.versions[file]
			if _, seen := byVersion[version]; !seen {
				order = append(order, version)
			}
			byVersion[version] = append(byVersion[version], file)
		}
		code, failure := ExitSuccess, ""
		runs := make([]func() (ExitCode, string), 0, len(order)+1)
		for _, version := range order {
			runs = append(runs, func() (ExitCode, string) { return runOnce(p, version, byVersion[version]...) })
		}
		if len(defined) > 0 {
			// Each definition gets its own settled version.
			runs = append(runs, func() (ExitCode, string) {
				r.definitionVersions = p.definitions
				defer func() { r.definitionVersions = nil }()
				return runOnce(p, "", defined...)
			})
		}
		for _, each := range runs {
			c, f := each()
			if c != ExitSuccess && (code == ExitSuccess || code == ExitPartial) {
				code, failure = c, f
			}
			if c == ExitWrite || c == ExitTimeout || c == ExitInterrupted {
				break
			}
		}
		return code, failure
	}
	// writeLocks writes the lockfiles the finished updates deferred, once.
	writeLocks := func() error {
		d := deferred
		deferred, r.deferLocks = nil, nil
		lockWarnings, err := r.writeDeferredLocks(ctx, doc, d, projects, snapshot, dryRun)
		if err != nil {
			return err
		}
		for _, warning := range lockWarnings {
			if !slices.Contains(doc.Warnings, warning) {
				doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
			}
		}
		r.emitWarnings(lockWarnings)
		return nil
	}
	// noteBehind is one summary of what the run leaves behind.
	noteBehind := func() {
		notes := outdatedLockfileWarnings(doc.LockfilesBehind)
		for _, note := range notes {
			doc.Warnings = append(doc.Warnings, logging.RedactCredentials(note))
		}
		r.emitWarnings(notes)
	}
	stop := func(code ExitCode, failure string) ExitCode {
		// The updates that finished keep their lockfiles, unless ctx ended
		// the run: a write would outlast the interrupt or --timeout, so
		// those lockfiles are only reported behind. No restore follows.
		if deferred != nil && ctx.Err() == nil {
			if err := writeLocks(); err != nil {
				warning := logging.RedactCredentials(err.Error())
				doc.Warnings = append(doc.Warnings, warning)
				r.emitWarnings([]string{warning})
			}
		}
		noteBehind()
		doc.Status = "failed"
		inv.failure = failure
		message := logging.RedactCredentials(failure)
		doc.Error = &message
		inv.emitAfterWrite(cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumnsFor(doc.Changes)})
		return code
	}
	for _, p := range packages {
		var files []string
		if !all || p.narrowed {
			files = p.files
			if p.ecosystem == string(ecosystem.NuGet) {
				for _, note := range linkNotes[strings.ToLower(p.name)] {
					doc.Notes = append(doc.Notes, note)
					fmt.Fprintln(r.stderr, "guget: "+note)
				}
			}
		}
		code, failure := run(p, files...)
		if code == ExitRefused && p.ecosystem == string(ecosystem.NuGet) && (len(files) == 0 || len(files) > 1) && strings.Contains(failure, "is read-only") {
			// One project's reference is read-only: update the others, as
			// Ctrl+U does, each on its own.
			moved := false
			for _, file := range p.files {
				code, failure := run(p, file)
				switch code {
				case ExitSuccess, ExitPartial:
					moved = true
					partial = partial || code == ExitPartial
					continue
				case ExitWrite, ExitTimeout, ExitInterrupted:
					return stop(code, failure)
				}
				warning := fmt.Sprintf("%s (%s) left unchanged in %s: %s", p.name, p.ecosystem, relOrAbs(doc.Workspace, file), failure)
				doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
			}
			if moved {
				updated++
				continue
			}
		}
		switch code {
		case ExitSuccess:
			updated++
			continue
		case ExitPartial:
			updated++
			partial = true
			continue
		case ExitWrite, ExitTimeout, ExitInterrupted:
			return stop(code, failure)
		}
		failed++
		warning := fmt.Sprintf("%s (%s) left unchanged: %s", p.name, p.ecosystem, failure)
		doc.Warnings = append(doc.Warnings, logging.RedactCredentials(warning))
		if firstFailure == "" {
			firstFailure, firstCode = warning, code
		}
	}

	result := ExitSuccess
	switch {
	case failed > 0 && updated == 0:
		result = firstCode
		inv.failure = firstFailure
		message := logging.RedactCredentials(firstFailure)
		doc.Error = &message
	case failed > 0 || partial:
		result = ExitPartial
	}
	if deferred != nil {
		if err := writeLocks(); err != nil {
			if ctx.Err() != nil {
				return stop(ExitInterrupted, err.Error())
			}
			return stop(ExitWrite, err.Error())
		}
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
		if len(edited) > 0 {
			restoreArgs := passFlags(args, "project", includeIgnoredFlag, "interactive")
			for _, id := range slices.Sorted(maps.Keys(edited)) {
				restoreArgs = append(restoreArgs, "--ecosystem", id)
			}
			if all {
				restoreArgs = append(restoreArgs, "--all")
			} else {
				for _, file := range outdatedRestoreFiles(ecoTargets, rest, edited, doc.LockfilesBehind) {
					restoreArgs = append(restoreArgs, "--file", file)
				}
			}
			// The restore is told what the updates wrote, so NuGet also
			// regenerates the locked-mode lock files they invalidated.
			restore := &restoreDocument{}
			restorer := *r
			restorer.bulk = nil
			restorer.restoreChanged = doc.Changed
			restorer.restoreMoves = moves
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
			done := moves.covering(restored)
			missed := missedMoves(ctx, doc.Workspace, projects, done)
			r.emitWarnings(noteMissed(doc, missed, projects))
			for _, move := range done {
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
// lockfile an edit of them reached (behind). nugetFiles are the --file
// values NuGet took; its own plan adds the projects an edit affects. With
// nothing guget can restore, it is every target, and the restore says why
// not.
func outdatedRestoreFiles(targets []*ecoProject, nugetFiles []string, edited map[string]bool, behind []lockfileBehindRow) []string {
	var files, refused []string
	if edited[string(ecosystem.NuGet)] {
		files = append(files, nugetFiles...)
	}
	for _, p := range targets {
		switch {
		case !edited[string(p.project.Ecosystem)]:
		case ecoRefreshRefusal(p) != "":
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
func pinMove(snapshot *workspaceSnapshot, l ecoListed, stable, pastHolds bool) (_ nugetBulkMove, ok bool) {
	if l.model == nil || l.ref.Project == nil {
		return nugetBulkMove{}, false
	}
	to := l.model.UpdateTo(stable)
	if pastHolds && !stable {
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
// project at a version the run does not write, as Ctrl+U and Ctrl+A settle
// theirs (model.SettleBulk): each move sets its project and every project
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

// settleEcoBulk settles the moves of the other ecosystems' rows as
// settleNuGetBulk settles NuGet's (model.SettleBulk): each row moves to
// its update target, or past its hold with --include-pinned, and needs
// what the adapter's UpdateBlockers report, such as an npm peer. It
// returns the need that holds back each move, or nil, and a warning for
// each move held back. listed are the rows of every project of the run: one
// that does not move can share a version entry with one that does.
func settleEcoBulk(listed, moves []ecoListed, everyProject, pastHolds bool) ([]*model.Blocker, []string) {
	held := make([]*model.Blocker, len(moves))
	ws := &model.Workspace{}
	for _, l := range listed {
		if l.ref.Project != nil && !slices.Contains(ws.Projects, l.ref.Project) {
			ws.Projects = append(ws.Projects, l.ref.Project)
		}
	}
	var refs []model.Ref
	var to []string
	var at []int
	for i, l := range moves {
		version := settledVersion(l, pastHolds)
		if version == "" {
			continue
		}
		refs = append(refs, l.ref)
		to = append(to, version)
		at = append(at, i)
	}
	if len(refs) == 0 {
		return held, nil
	}
	var notes []string
	for k, need := range model.SettleBulk(model.BulkMovesOf(ws, refs, to, everyProject)) {
		if need == nil {
			continue
		}
		i := at[k]
		held[i] = need
		notes = append(notes, fmt.Sprintf("%s (%s) left unchanged in %s: %s", moves[i].row.Package, moves[i].row.Ecosystem, moves[i].row.Project, blockerConflict(*need)))
	}
	return held, notes
}

// settledVersion is the version the run plans for l: its entry's
// (settleEntries), or its update target, or with pastHolds
// (--include-pinned) the one past its hold. It is empty when there is none.
func settledVersion(l ecoListed, pastHolds bool) string {
	if l.model == nil || l.ref.Project == nil {
		return ""
	}
	return cmp.Or(l.entry, rowSettles(l.model, pastHolds))
}

func rowSettles(row *model.Row, pastHolds bool) string {
	if pastHolds && row.UpdatePastHolds() != "" {
		return row.UpdatePastHolds()
	}
	return cmp.Or(row.Update, row.PastHold)
}

// settleEntries gives the moves that write one shared version entry, such
// as a pnpm catalog's, the newest version every project of listed that uses
// it can take (model.EntryTarget), as All Projects does, and leaves out
// those with none. It returns the moves left, and a warning for each that
// goes less far than its own project could.
func settleEntries(listed, moves []ecoListed, policy UpdateTarget, pastHolds bool) (left []ecoListed, notes []string) {
	for _, l := range moves {
		own := settledVersion(l, pastHolds)
		if own == "" || l.ref.Dependency().VersionOwner == "" {
			left = append(left, l)
			continue
		}
		refs := []model.Ref{l.ref}
		differs, other := false, ""
		for _, o := range listed {
			if o.model == nil || o.ref.Project == nil || !samePackage(l.ref.Project.Ecosystem, o.row.Package, l.row.Package) || !model.SharesEntry(l.ref, o.ref) {
				continue
			}
			refs = append(refs, o.ref)
			if version := settledVersion(o, pastHolds); version != own {
				differs = true
				if other == "" && (version == "" || ecosystem.Newer(l.model.Versioning(), own, version)) {
					other = o.row.Project
				}
			}
		}
		if !differs {
			left = append(left, l)
			continue
		}
		version, _ := model.EntryTarget(refs, policy, func(row model.Row) (string, bool) { return rowSettles(&row, pastHolds), false })
		if version != own && other != "" {
			does := "left unchanged in " + l.row.Project
			if version != "" {
				does = "stops at " + version + " in " + l.row.Project
			}
			notes = append(notes, fmt.Sprintf("%s (%s) %s, not %s: it shares its version with %s", l.row.Package, l.row.Ecosystem, does, own, other))
		}
		if version != "" {
			l.entry = version
			left = append(left, l)
		}
	}
	return left, notes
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
		if !l.row.Direct || !l.row.EditSupported || l.model == nil || l.model.Offer.Capped == "" || len(l.model.Limits) == 0 {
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

// plannedDefinition is the version an update without PACKAGE settled for
// one definition of a package in a file that defines it once per group of
// target frameworks (nuget.DeclarationViews).
type plannedDefinition struct {
	file, name string
	// frameworks are the definition's frameworks, sorted.
	frameworks []string
	version    string
}

// plannedVersionFor is the version planned holds for the definition of
// packageID that project, as the planner limits it to one definition's
// frameworks, reads; empty when there is none.
func plannedVersionFor(planned []plannedDefinition, project *msbuild.ParsedProject, packageID string) string {
	var frameworks []string
	for tf := range project.TargetFrameworks {
		frameworks = append(frameworks, tf.String())
	}
	key := frameworkKey(frameworks)
	for _, p := range planned {
		if strings.EqualFold(p.name, packageID) && sameOwnerFile(p.file, project.FilePath) && frameworkKey(p.frameworks) == key {
			return p.version
		}
	}
	return ""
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
