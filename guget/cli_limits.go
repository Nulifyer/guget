package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
)

// capReader answers updates.Input.Capped for one command: the workspace's project
// graph, built once, and each package's metadata for each project, looked
// up once. Nil without metadata.
type capReader struct {
	graph *nuget.ProjectGraph
	// limits is where the packages that may cap an update are read:
	// cliMetadata.limits, or the command's own metadata.
	limits cliMetadata
	info   map[[2]string]*feed.PackageInfo
	// bounded is whether any package reachable from a consumer bounds
	// an id from above at all, and capped each answer, by id, consumer
	// path and version: a chooser asks about many versions of many
	// packages, and few packages are bounded by anything.
	bounded map[[2]string]bool
	answers map[[3]string]bool
	// upper is graph.UpperBounded, nil until read: the packages anything
	// bounds from above at all.
	upper *nuget.UpperBounds
	// ceilings is graph.Ceilings, without prereleases and with, each nil
	// until read.
	ceilings *[2]*nuget.Ceilings
}

// beyondAll is past every upper bound a dependency can give: a version
// any bound caps.
var beyondAll = nugetversion.ParseSemVer("2147483647.0.0")

func newCapReader(snapshot *workspaceSnapshot, metadata cliMetadata) *capReader {
	if metadata.packages == nil {
		return nil
	}
	limits := metadata
	if metadata.limits != nil {
		limits = *metadata.limits
	}
	// One command asks for a reader once a package: the same snapshot and
	// metadata give the same one.
	key := reflect.ValueOf(limits.packages).Pointer()
	if c := snapshot.caps; c != nil && snapshot.capsFor == key {
		return c
	}
	c := &capReader{graph: nuget.NewProjectGraph(snapshot.ParsedProjects, nil), limits: limits, info: map[[2]string]*feed.PackageInfo{}, bounded: map[[2]string]bool{}, answers: map[[3]string]bool{}, ceilings: cmp.Or(limits.ceilings, new([2]*nuget.Ceilings))}
	snapshot.caps, snapshot.capsFor = c, key
	return c
}

// infoFor is id's metadata from the sources project may use.
func (c *capReader) infoFor(project *msbuild.ParsedProject, id string) *feed.PackageInfo {
	key := [2]string{strings.ToLower(id), project.FilePath}
	info, ok := c.info[key]
	if !ok {
		info = c.limits.forProject(id, project.FilePath).Info
		c.info[key] = info
	}
	return info
}

// capped is updates.Input.Capped for an update of packageID in
// consumers, as the TUI's rows ask the adapter (nuget.Adapter.Limits):
// whether an installed package caps moving any of them to a version, in
// a restore the move reaches (nuget.ProjectGraph.Limits), with no version
// of it that lifts the cap. Nil for a nil reader.
func (c *capReader) capped(consumers []*msbuild.ParsedProject, packageID string) func(string) bool {
	if c == nil || len(consumers) == 0 {
		return nil
	}
	id := strings.ToLower(packageID)
	return func(version string) bool {
		to := nugetversion.ParseSemVer(version)
		for _, consumer := range consumers {
			if c.cappedIn(consumer, id, version, to) {
				return true
			}
		}
		return false
	}
}

// limitsOn are what keeps an update of packageID in consumers under policy
// below a version: capped, and the references the update target keeps below
// what the version needs (updates.Input.Companion). None for a nil reader.
func (c *capReader) limitsOn(consumers []*msbuild.ParsedProject, packageID string, policy UpdateTarget) moveLimits {
	limits := moveLimits{capped: c.capped(consumers, packageID)}
	if limits.capped == nil || !policy.ChecksCompatibility() {
		return limits
	}
	ceilings := c.ceilingsFor(policy)
	if slices.ContainsFunc(consumers, func(p *msbuild.ParsedProject) bool { return ceilings.Reached(p, packageID) }) {
		limits.companion = func(version string) bool {
			to := nugetversion.ParseSemVer(version)
			return slices.ContainsFunc(consumers, func(p *msbuild.ParsedProject) bool { return len(ceilings.Limits(p, packageID, to)) > 0 })
		}
	}
	return limits
}

// ceilingsFor is the graph's Ceilings under a compatible policy.
func (c *capReader) ceilingsFor(policy UpdateTarget) *nuget.Ceilings {
	at := 0
	if policy.AlwaysPrerelease() {
		at = 1
	}
	if c.ceilings[at] == nil {
		c.ceilings[at] = c.graph.Ceilings(policy.AlwaysPrerelease(), c.infoFor)
	}
	return c.ceilings[at]
}

// limitReason says what keeps an update of packageID in consumer below to
// under policy, or "": an installed package's range read from graph, or a
// reference the update target keeps below what to needs.
func (c *capReader) limitReason(graph *nuget.ProjectGraph, consumer *msbuild.ParsedProject, packageID string, to nugetversion.SemVer, policy UpdateTarget) string {
	var found []nuget.Need
	for _, limit := range graph.Limits(consumer, packageID, to, c.infoFor) {
		if limit.Minimum == "" && limit.Limit != "" {
			found = append(found, limit)
		}
	}
	if policy.ChecksCompatibility() {
		found = append(found, c.ceilingsFor(policy).Limits(consumer, packageID, to)...)
	}
	if len(found) == 0 {
		return ""
	}
	limit := found[0]
	return blockerConflict(model.Blocker{Name: limit.Name, Requested: limit.Requested, Minimum: limit.Minimum, Limit: limit.Limit, Ceiling: limit.Ceiling, Project: limit.Project})
}

// cappedIn is capped for one consumer, id lower-cased.
func (c *capReader) cappedIn(consumer *msbuild.ParsedProject, id, version string, to nugetversion.SemVer) bool {
	if c.upper == nil {
		c.upper = c.graph.UpperBounded(c.infoFor)
	}
	if !c.upper.Has(id) {
		return false
	}
	bound := [2]string{id, consumer.FilePath}
	bounded, ok := c.bounded[bound]
	if !ok {
		bounded = len(c.graph.Limits(consumer, id, beyondAll, c.infoFor)) > 0
		c.bounded[bound] = bounded
	}
	if !bounded {
		return false
	}
	key := [3]string{id, consumer.FilePath, version}
	answer, ok := c.answers[key]
	if !ok {
		for _, limit := range c.graph.Limits(consumer, id, to, c.infoFor) {
			if limit.Minimum == "" && limit.Limit != "" {
				answer = true
				break
			}
		}
		c.answers[key] = answer
	}
	return answer
}

// versionConsumers are the projects an update of packageID in project
// sets: project, as the caller sees it, and every project sharing its
// version entry (nuget.AffectedProjects).
func versionConsumers(snapshot *workspaceSnapshot, project *msbuild.ParsedProject, packageID string) []*msbuild.ParsedProject {
	out := []*msbuild.ParsedProject{project}
	for _, other := range nuget.AffectedProjects(snapshot.ParsedProjects, []*msbuild.ParsedProject{project}, packageID) {
		if other != project && !sameOwnerFile(other.FilePath, project.FilePath) {
			out = append(out, other)
		}
	}
	return out
}

// limitRequests ask for the metadata of every package that may cap an
// update of packageID in targets and is not in have: the packages of
// every project whose restore the update reaches (nuget.ProjectGraph.Limits).
// With adding, the targets are where add writes a new reference, which
// none of them has yet.
func limitRequests(snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, packageIDs []string, have cliMetadata, adding bool) []metadataRequest {
	references := nuget.ProjectReferences(snapshot.ParsedProjects)
	byKey := make(map[string]*msbuild.ParsedProject, len(snapshot.ParsedProjects))
	for _, project := range snapshot.ParsedProjects {
		byKey[nuget.OwnerKey(filepath.Clean(project.FilePath))] = project
	}
	reached := map[*msbuild.ParsedProject]bool{}
	reach := func(project *msbuild.ParsedProject) {
		reached[project] = true
		for _, path := range references[project.FilePath] {
			if other := byKey[nuget.OwnerKey(filepath.Clean(path))]; other != nil {
				reached[other] = true
			}
		}
	}
	for _, target := range targets {
		if !adding && !slices.ContainsFunc(packageIDs, func(id string) bool { return referencesPackage(target, id) }) {
			continue
		}
		reach(target)
		for _, project := range snapshot.ParsedProjects {
			if slices.ContainsFunc(references[project.FilePath], func(path string) bool { return sameOwnerFile(path, target.FilePath) }) {
				reach(project)
			}
		}
	}
	var requests []metadataRequest
	index := map[string]int{}
	for _, project := range snapshot.ParsedProjects {
		if !reached[project] {
			continue
		}
		for ref := range project.Packages {
			key := strings.ToLower(ref.Name)
			if _, known := have.packages[key]; known || slices.ContainsFunc(packageIDs, func(id string) bool { return strings.EqualFold(id, ref.Name) }) {
				continue
			}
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
	slices.SortFunc(requests, func(a, b metadataRequest) int { return strings.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	return requests
}

// withLimits is metadata with the packages that may cap an update of
// packageIDs in targets read from limits when set, as an update without
// PACKAGE hands them to its nested updates, or else fetched: from have
// and those limitRequests asks for. A package that fails is left out
// without a warning: it caps nothing.
func (r *cliRuntime) withLimits(ctx context.Context, snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, packageIDs []string, metadata cliMetadata) cliMetadata {
	if r.limitMetadata != nil {
		metadata.limits = r.limitMetadata
		return metadata
	}
	return r.fetchLimits(ctx, snapshot, targets, packageIDs, metadata, false)
}

// withAddLimits is withLimits for add, which writes packageID as a new
// reference of targets.
func (r *cliRuntime) withAddLimits(ctx context.Context, snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, packageID string, metadata cliMetadata) cliMetadata {
	return r.fetchLimits(ctx, snapshot, targets, []string{packageID}, metadata, true)
}

func (r *cliRuntime) fetchLimits(ctx context.Context, snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, packageIDs []string, metadata cliMetadata, adding bool) cliMetadata {
	if ctx.Err() != nil {
		return metadata
	}
	requests := limitRequests(snapshot, targets, packageIDs, metadata, adding)
	if len(requests) == 0 {
		// metadata already holds every package that may cap the update.
		// Say so, so that an update without PACKAGE hands it to its
		// nested updates instead of each fetching them again.
		limits := metadata
		limits.limits = nil
		metadata.limits = &limits
		return metadata
	}
	fetched := r.fetchCLIMetadata(ctx, snapshot, requests)
	limits := metadata
	limits.limits = nil
	limits.packages = make(map[string]map[int]feed.PackageMetadata, len(metadata.packages)+len(fetched.packages))
	for _, packages := range []map[string]map[int]feed.PackageMetadata{metadata.packages, fetched.packages} {
		for id, byScope := range packages {
			limits.packages[id] = byScope
		}
	}
	metadata.limits = &limits
	return metadata
}

// companionMove is a version the compatible update target chose for id in
// project, before it is written.
type companionMove struct {
	project *msbuild.ParsedProject
	id, to  string
}

// withCompanions is metadata with what it takes to follow the dependencies
// of the versions planned chooses from it, in restores with a reference the
// update target keeps back (nuget.Ceilings): read a level at a time, until
// the versions chosen, which what is read may lower, need nothing more.
// Only an update about to be written asks for it, as it asks the sources
// for packages no project references. A package that fails is left out.
func (r *cliRuntime) withCompanions(ctx context.Context, snapshot *workspaceSnapshot, metadata cliMetadata, policy UpdateTarget, planned func(cliMetadata) []companionMove) cliMetadata {
	if !policy.ChecksCompatibility() || r.limitMetadata != nil {
		return metadata // a nested update writes what its run settled
	}
	return r.readDependencies(ctx, snapshot, metadata, func(metadata cliMetadata) (map[string][]string, func(string) string) {
		reader := newCapReader(snapshot, metadata)
		if reader == nil || !reader.ceilingsFor(policy).Any() {
			return nil, nil
		}
		ceilings := reader.ceilingsFor(policy)
		unread := map[string][]string{}
		for _, move := range planned(metadata) {
			for _, consumer := range versionConsumers(snapshot, move.project, move.id) {
				for id, roots := range ceilings.Unread(consumer, move.id, nugetversion.ParseSemVer(move.to)) {
					for _, root := range roots {
						unread[id] = append(unread[id], root.FilePath)
					}
				}
			}
		}
		return unread, ceilings.Name
	})
}

// readDependencies is metadata with the packages unread names, asked again
// after each level until it names nothing new: lower-cased IDs, each with
// the projects that restore it, and how to write an ID.
func (r *cliRuntime) readDependencies(ctx context.Context, snapshot *workspaceSnapshot, metadata cliMetadata, unread func(cliMetadata) (map[string][]string, func(string) string)) cliMetadata {
	if r.companionsAsked == nil {
		r.companionsAsked = map[[2]string]bool{}
	}
	for ctx.Err() == nil {
		byID, name := unread(metadata)
		var requests []metadataRequest
		for _, id := range slices.Sorted(maps.Keys(byID)) {
			request := metadataRequest{ID: id, Unaudited: true}
			for _, path := range byID[id] {
				if key := [2]string{id, path}; !r.companionsAsked[key] {
					r.companionsAsked[key] = true
					request.Projects = append(request.Projects, path)
				}
			}
			if len(request.Projects) > 0 {
				requests = append(requests, request)
			}
		}
		if len(requests) == 0 {
			return metadata
		}
		limits := metadata
		if metadata.limits != nil {
			limits = *metadata.limits
		}
		limits.packages = maps.Clone(limits.packages)
		fetched := r.fetchCLIMetadata(ctx, snapshot, requests)
		for id, byScope := range fetched.packages {
			merged := maps.Clone(byScope)
			maps.Copy(merged, limits.packages[id])
			limits.packages[id] = merged
		}
		metadata.limits = &limits
		if ctx.Err() != nil {
			continue // the caller reports the time limit
		}
		// The update goes ahead without what no source supplied, so
		// say so, and the run is not complete.
		for _, request := range requests {
			if err := unreadError(fetched.packages[request.ID]); err != nil {
				metadata.warnings = append(metadata.warnings, unreadNeedWarning(name(request.ID), err))
				metadata.incomplete = true
			}
		}
	}
	return metadata
}

// unreadNeedWarning says that what the versions about to be written need of
// name was not checked.
func unreadNeedWarning(name string, err error) string {
	return fmt.Sprintf("could not read %s to check what the versions to write need: %v; restore may fail (NU1605)", name, err)
}

// withIndirect is metadata with what it takes to follow the dependencies of
// moves, the versions about to be written, to the references they need
// newer through packages no project declares (nuget.Indirect), with
// everyProject also in the restores of other projects.
func (r *cliRuntime) withIndirect(ctx context.Context, snapshot *workspaceSnapshot, metadata cliMetadata, moves []nugetBulkMove, everyProject bool) cliMetadata {
	if metadata.packages == nil {
		return metadata
	}
	graph := nuget.NewProjectGraph(snapshot.ParsedProjects, nil)
	planned := nuget.PlannedVersions{}
	for _, move := range moves {
		for _, consumer := range move.consumers(snapshot.ParsedProjects) {
			planned.Add(consumer, move.name, nugetversion.ParseSemVer(move.to))
		}
	}
	return r.readDependencies(ctx, snapshot, metadata, func(metadata cliMetadata) (map[string][]string, func(string) string) {
		indirect := metadata.indirect()
		unread := map[string][]string{}
		for _, move := range moves {
			for _, consumer := range move.consumers(snapshot.ParsedProjects) {
				for _, id := range indirect.Unread(consumer, move.name, nugetversion.ParseSemVer(move.to), planned.Of(consumer)) {
					if !slices.Contains(unread[id], consumer.FilePath) {
						unread[id] = append(unread[id], consumer.FilePath)
					}
				}
				if !everyProject {
					continue
				}
				for id, roots := range indirect.LinkedUnread(graph, consumer, move.name, nugetversion.ParseSemVer(move.to), planned.Of) {
					for _, root := range roots {
						if !slices.Contains(unread[id], root.FilePath) {
							unread[id] = append(unread[id], root.FilePath)
						}
					}
				}
			}
		}
		return unread, indirect.Name
	})
}

// readIndirect is withIndirect within the command's time limit.
func (r *cliRuntime) readIndirect(ctx context.Context, inv *cliInvocation, snapshot *workspaceSnapshot, metadata cliMetadata, moves []nugetBulkMove, everyProject bool) (cliMetadata, ExitCode) {
	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	metadata = r.withIndirect(metaCtx, snapshot, metadata, moves, everyProject)
	switch {
	case ctx.Err() != nil:
		return metadata, ExitInterrupted
	case metadataTimedOut(ctx, metaCtx):
		return metadata, metadataTimeout(inv, metaCtx)
	}
	return metadata, ExitSuccess
}

// indirect follows dependencies through the packages read so far.
func (m cliMetadata) indirect() *nuget.Indirect {
	limits := m
	if m.limits != nil {
		limits = *m.limits
	}
	return nuget.NewIndirect(func(project *msbuild.ParsedProject, id string) *feed.PackageInfo {
		return limits.forProject(id, project.FilePath).Info
	})
}

// consumers are the projects of projects whose version of the package the
// move sets: its own, as the frameworks the move is for see it, and those
// sharing its version entry. For a pin they are the projects it is for.
func (move nugetBulkMove) consumers(projects []*msbuild.ParsedProject) []*msbuild.ParsedProject {
	if len(move.pins) > 0 {
		return move.pins
	}
	consumers := []*msbuild.ParsedProject{cmp.Or(move.view, move.project)}
	for _, other := range nuget.AffectedProjects(projects, []*msbuild.ParsedProject{move.project}, move.name) {
		if other != move.project && !sameOwnerFile(other.FilePath, move.project.FilePath) && !slices.Contains(consumers, other) {
			consumers = append(consumers, other)
		}
	}
	return consumers
}

// unreadError is why no source supplied a package read for its
// dependencies in one of its scopes, or nil when every scope has it.
func unreadError(byScope map[int]feed.PackageMetadata) error {
	if len(byScope) == 0 {
		return errors.New("no source supplied it")
	}
	for _, scope := range slices.Sorted(maps.Keys(byScope)) {
		if metadata := byScope[scope]; metadata.Info == nil {
			return cmp.Or(metadata.Err, errors.New("no source supplied it"))
		}
	}
	return nil
}

// plannedCompanionMoves are the versions an update of packageIDs in targets
// chooses under policy, where a restore it reaches has a reference the
// update target keeps back.
func plannedCompanionMoves(snapshot *workspaceSnapshot, metadata cliMetadata, targets []*msbuild.ParsedProject, packageIDs []string, policy UpdateTarget, includePinned bool) []companionMove {
	reader := newCapReader(snapshot, metadata)
	if reader == nil {
		return nil
	}
	var out []companionMove
	for _, id := range packageIDs {
		var choose versionSelector
		for _, project := range targets {
			for ref := range project.Packages {
				if !strings.EqualFold(ref.Name, id) || reader.limitsOn(versionConsumers(snapshot, project, id), id, policy).companion == nil {
					continue
				}
				if choose == nil {
					own := latestVersionSelector(snapshot, metadata, func(project *msbuild.ParsedProject) *feed.PackageInfo {
						return metadata.forProject(id, project.FilePath).Info
					}, policy, includePinned)
					choose, _, _ = linkedVersions(snapshot, metadata, targets, id, policy, !includePinned, own)
				}
				for _, view := range nuget.DeclarationViews(project, ref) {
					if to, newer := choose(view.Project, view.Ref); newer {
						out = append(out, companionMove{view.Project, id, to})
					}
				}
			}
		}
	}
	return out
}

// cappedMoveNotes say, for each move of update --all that an installed
// package's dependency range keeps below the version the update target
// would take, which version was passed over and why, once per package
// and reason: "NSubstitute stops at 5.3.0 in SSO.Test.csproj and 23
// other projects, not 6.2.0: AutoFixture.AutoNSubstitute 4.18.1 allows
// NSubstitute < 6.0.0 only (Common.csproj)". stays are references at
// their own version, to that version, which a limit keeps from moving at
// all: "Lib.Top stays at 1.0.0 in App.csproj, not 2.0.0: …". Moves held
// back are left to settleNuGetBulk's notes, and pins to ecoLimitNotes.
func cappedMoveNotes(snapshot *workspaceSnapshot, metadata cliMetadata, policy UpdateTarget, moves, stays []nugetBulkMove) []string {
	reader := newCapReader(snapshot, metadata)
	if reader == nil {
		return nil
	}
	upper := reader.graph.UpperBounded(reader.infoFor)
	// The limit a note names is the one that holds after the run: a
	// limiting package the run moves too is read at its new version.
	after := projectedProjects(snapshot.ParsedProjects, moves)
	afterGraph := nuget.NewProjectGraph(after, nil)
	afterOf := make(map[string]*msbuild.ParsedProject, len(after))
	for _, project := range after {
		afterOf[project.FilePath] = project
	}
	var order []string
	where := map[string][]string{}
	for i, move := range append(slices.Clone(moves), stays...) {
		verb := "stops at"
		if i >= len(moves) {
			verb = "stays at"
		}
		id := strings.ToLower(move.name)
		if move.held != nil || len(move.pins) > 0 {
			continue
		}
		project := cmp.Or(move.view, move.project)
		consumers := versionConsumers(snapshot, project, move.name)
		if !upper.Has(id) && reader.limitsOn(consumers, move.name, policy).companion == nil {
			continue
		}
		var installed msbuild.PackageReference
		found := false
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, move.name) {
				installed, found = ref, true
				break
			}
		}
		info := metadata.forProject(move.name, project.FilePath).Info
		if !found || info == nil {
			continue
		}
		frameworks := set.New[framework.TargetFramework]()
		for framework := range snapshot.frameworksFor(project)[id] {
			frameworks.Add(framework)
		}
		for framework := range project.TargetFrameworks {
			frameworks.Add(framework)
		}
		uncapped := assessPackage(info, []msbuild.PackageReference{installed}, frameworks, policy).Target
		if uncapped == nil || !uncapped.SemVer.IsNewerThan(nugetversion.ParseSemVer(move.to)) {
			continue
		}
		reason := ""
		for _, consumer := range consumers {
			if reason = reader.limitReason(afterGraph, cmp.Or(afterOf[consumer.FilePath], consumer), move.name, uncapped.SemVer, policy); reason != "" {
				break
			}
		}
		if reason == "" {
			continue
		}
		key := move.name + "\x00" + verb + "\x00" + move.to + "\x00" + uncapped.SemVer.String() + "\x00" + reason
		if _, ok := where[key]; !ok {
			order = append(order, key)
		}
		if !slices.Contains(where[key], move.project.FileName) {
			where[key] = append(where[key], move.project.FileName)
		}
	}
	var notes []string
	for _, key := range order {
		parts := strings.SplitN(key, "\x00", 5)
		at := where[key][0]
		if more := len(where[key]) - 1; more > 0 {
			at += fmt.Sprintf(" and %d other %s", more, map[bool]string{true: "project", false: "projects"}[more == 1])
		}
		notes = append(notes, fmt.Sprintf("%s %s %s in %s, not %s: %s", parts[0], parts[1], parts[2], at, parts[3], parts[4]))
	}
	return notes
}

// projectedProjects are projects as moves leave them: each reference a
// move that is not held writes takes the move's version. A project no
// move changes is returned as it is; the others are copies. A move of
// one per-framework definition is left out: the copy cannot say which
// definition it is.
func projectedProjects(projects []*msbuild.ParsedProject, moves []nugetBulkMove) []*msbuild.ParsedProject {
	to := map[[2]string]string{}
	for _, move := range moves {
		if move.held == nil && move.frameworks == nil {
			to[[2]string{move.project.FilePath, strings.ToLower(move.name)}] = move.to
		}
	}
	out := make([]*msbuild.ParsedProject, len(projects))
	for i, project := range projects {
		out[i] = project
		moved := false
		for ref := range project.Packages {
			if _, ok := to[[2]string{project.FilePath, strings.ToLower(ref.Name)}]; ok {
				moved = true
				break
			}
		}
		if !moved {
			continue
		}
		copied := *project
		copied.Packages = set.New[msbuild.PackageReference]()
		for ref := range project.Packages {
			if version, ok := to[[2]string{project.FilePath, strings.ToLower(ref.Name)}]; ok {
				ref.Version, ref.Requested = nugetversion.ParseSemVer(version), version
			}
			copied.Packages.Add(ref)
		}
		out[i] = &copied
	}
	return out
}
