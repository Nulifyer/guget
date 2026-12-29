package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// capReader answers updates.Input.Capped for one command: the workspace's project
// graph, built once, and each package's metadata for each project, looked
// up once. Nil without metadata.
type capReader struct {
	graph    *nuget.ProjectGraph
	metadata cliMetadata
	info     map[[2]string]*feed.PackageInfo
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
	// One command asks for a reader once a package: the same snapshot and
	// metadata give the same one.
	key := reflect.ValueOf(metadata.packages).Pointer()
	if c := snapshot.caps; c != nil && snapshot.capsFor == key {
		return c
	}
	c := &capReader{graph: nuget.NewProjectGraph(snapshot.ParsedProjects, nil), metadata: metadata, info: map[[2]string]*feed.PackageInfo{}, bounded: map[[2]string]bool{}, answers: map[[3]string]bool{}, ceilings: new([2]*nuget.Ceilings)}
	snapshot.caps, snapshot.capsFor = c, key
	return c
}

// infoFor is id's metadata from the sources project may use.
func (c *capReader) infoFor(project *msbuild.ParsedProject, id string) *feed.PackageInfo {
	key := [2]string{strings.ToLower(id), project.FilePath}
	info, ok := c.info[key]
	if !ok {
		info = c.metadata.forProject(id, project.FilePath).Info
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

// unreadNeedWarning says that what the versions about to be written need of
// name was not checked.
func unreadNeedWarning(name string, err error) string {
	return fmt.Sprintf("could not read %s to check what the versions to write need: %v; restore may fail (NU1605)", name, err)
}
