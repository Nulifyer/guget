package main

import (
	"cmp"
	"context"
	"fmt"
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
	return &capReader{graph: nuget.NewProjectGraph(snapshot.ParsedProjects, nil), limits: limits, info: map[[2]string]*feed.PackageInfo{}, bounded: map[[2]string]bool{}, answers: map[[3]string]bool{}}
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

// cappedMoveNotes say, for each move of update --all that an installed
// package's dependency range keeps below the version the update target
// would take, which version was passed over and why, once per package
// and reason: "NSubstitute stops at 5.3.0 in SSO.Test.csproj and 23
// other projects, not 6.2.0: AutoFixture.AutoNSubstitute 4.18.1 allows
// NSubstitute < 6.0.0 only (Common.csproj)". Moves held back are left
// to settleNuGetBulk's notes.
func cappedMoveNotes(snapshot *workspaceSnapshot, metadata cliMetadata, policy UpdateTarget, moves []nugetBulkMove) []string {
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
	for _, move := range moves {
		id := strings.ToLower(move.name)
		if move.held != nil || !upper.Has(id) {
			continue
		}
		project := cmp.Or(move.view, move.project)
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
		for framework := range packageFrameworksForView(snapshot.ParsedProjects, project)[id] {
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
		for _, consumer := range versionConsumers(snapshot, project, move.name) {
			consumer = cmp.Or(afterOf[consumer.FilePath], consumer)
			for _, limit := range afterGraph.Limits(consumer, move.name, uncapped.SemVer, reader.infoFor) {
				if limit.Minimum == "" && limit.Limit != "" {
					reason = blockerConflict(model.Blocker{Name: limit.Name, Requested: limit.Requested, Limit: limit.Limit, Project: limit.Project})
					break
				}
			}
			if reason != "" {
				break
			}
		}
		if reason == "" {
			continue
		}
		key := move.name + "\x00" + move.to + "\x00" + uncapped.SemVer.String() + "\x00" + reason
		if _, ok := where[key]; !ok {
			order = append(order, key)
		}
		if !slices.Contains(where[key], move.project.FileName) {
			where[key] = append(where[key], move.project.FileName)
		}
	}
	var notes []string
	for _, key := range order {
		parts := strings.SplitN(key, "\x00", 4)
		at := where[key][0]
		if more := len(where[key]) - 1; more > 0 {
			at += fmt.Sprintf(" and %d other %s", more, map[bool]string{true: "project", false: "projects"}[more == 1])
		}
		notes = append(notes, fmt.Sprintf("%s stops at %s in %s, not %s: %s", parts[0], parts[1], at, parts[2], parts[3]))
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
