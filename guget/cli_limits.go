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

// nugetCapped is updates.Input.Capped for an update of packageID in
// consumers, as the TUI's rows ask the adapter (nuget.Adapter.Limits):
// whether an installed package caps moving any of them to a version, in
// a restore the move reaches (nuget.GraphLimits), with no version of it
// that lifts the cap. references are
// nuget.ProjectReferences(snapshot.ParsedProjects). Nil without metadata.
func nugetCapped(snapshot *workspaceSnapshot, metadata cliMetadata, references map[string][]string, consumers []*msbuild.ParsedProject, packageID string) func(string) bool {
	if metadata.packages == nil || len(consumers) == 0 {
		return nil
	}
	limits := metadata
	if metadata.limits != nil {
		limits = *metadata.limits
	}
	infoFor := func(project *msbuild.ParsedProject, id string) *feed.PackageInfo {
		return limits.forProject(id, project.FilePath).Info
	}
	return func(version string) bool {
		to := nugetversion.ParseSemVer(version)
		for _, consumer := range consumers {
			for _, limit := range nuget.GraphLimits(snapshot.ParsedProjects, references, consumer, packageID, to, infoFor) {
				if limit.Minimum == "" && limit.Limit != "" {
					return true
				}
			}
		}
		return false
	}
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
// every project whose restore the update reaches (nuget.GraphLimits).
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
	requests := limitRequests(snapshot, targets, packageIDs, metadata)
	if len(requests) == 0 || ctx.Err() != nil {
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
