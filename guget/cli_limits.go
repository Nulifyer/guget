package main

import (
	"context"
	"slices"
	"strings"

	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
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
	upper map[string]bool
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
	if !c.upper[id] {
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
func limitRequests(snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, packageIDs []string, have cliMetadata) []metadataRequest {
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
		if !slices.ContainsFunc(packageIDs, func(id string) bool { return referencesPackage(target, id) }) {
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
	if ctx.Err() != nil {
		return metadata
	}
	requests := limitRequests(snapshot, targets, packageIDs, metadata)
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
