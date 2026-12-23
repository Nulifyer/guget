package nuget

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// A PackageVersion that no project references still decides a version under
// CentralPackageTransitivePinningEnabled: every project using the file gets
// the package at that version when it gets it at all. Such a pin is a
// declaration of the central file, with those projects as its consumers.

// TakesCentralVersion reports whether a project of projects references
// packageID and takes its version from file: updating the reference moves
// the entry.
func TakesCentralVersion(projects []*msbuild.ParsedProject, file, packageID string) bool {
	return slices.ContainsFunc(projects, func(p *msbuild.ParsedProject) bool {
		return ReferencesPackage(p, packageID) && sameFile(p.SourceFileForPackage(packageID), file)
	})
}

// PinConsumers are the projects of projects that file's PackageVersion of
// packageID pins the package for without a reference, or none when a
// project takes the entry as its reference's version (TakesCentralVersion).
func PinConsumers(projects []*msbuild.ParsedProject, file, packageID string) []*msbuild.ParsedProject {
	var out []*msbuild.ParsedProject
	for _, p := range projects {
		if owner := PinOwner(p, packageID); owner != "" && sameFile(owner, file) {
			out = append(out, p)
		}
	}
	if len(out) > 0 && TakesCentralVersion(projects, file, packageID) {
		return nil
	}
	return out
}

// PinOwner is the central file whose PackageVersion pins packageID for p,
// which does not reference it, or "".
func PinOwner(p *msbuild.ParsedProject, packageID string) string {
	if !p.CentralTransitivePinning {
		return ""
	}
	pin, ok := p.CentralVersions[strings.ToLower(packageID)]
	if !ok || !pin.VersionKnown || pin.Conditional || pin.Global || ReferencesPackage(p, packageID) {
		return ""
	}
	return pin.Owner
}

// HasPins reports whether a project of projects has a central version that
// may pin a package it does not reference.
func HasPins(projects []*msbuild.ParsedProject) bool {
	return slices.ContainsFunc(projects, func(p *msbuild.ParsedProject) bool {
		if !p.CentralTransitivePinning {
			return false
		}
		for id := range p.CentralVersions {
			if PinOwner(p, id) != "" {
				return true
			}
		}
		return false
	})
}

// PinNeeds are what moving packageID, which consumer gets pinned from a
// central file, to to needs newer in consumer's restore. Each Need names
// its project: consumer for a reference of its own.
func (x *Indirect) PinNeeds(projects []*msbuild.ParsedProject, consumer *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []Need {
	needs := x.Needs(consumer, packageID, to)
	for i, need := range needs {
		if need.Project == "" {
			needs[i].Project = consumer.FilePath
		} else {
			needs[i].Project = PinnedIn(projects, need)
		}
	}
	return needs
}

// pinBlockers are Blockers for a pin of an imported file: what the restores
// of its consumers need, and what caps it there.
func (a *Adapter) pinBlockers(project ecosystem.Project, d ecosystem.Dependency, to string) []ecosystem.Blocker {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	workspace, graph, sources, err, gen := a.workspace, a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if p == nil || graph == nil || err != nil {
		return nil
	}
	want := nugetversion.ParseSemVer(to)
	consumers := a.sharers(graph, workspace, p, project, d)
	a.limitMu.Lock()
	x := a.indirectLocked(a.limitMemoLocked(graph, gen), sources)
	a.limitMu.Unlock()
	var out []ecosystem.Blocker
	at := map[string]int{}
	for _, consumer := range consumers {
		for _, need := range x.PinNeeds(workspace, consumer, d.Name, want) {
			key := OwnerKey(filepath.Clean(need.Project)) + "\x00" + strings.ToLower(need.Name)
			i, seen := at[key]
			if !seen {
				at[key] = len(out)
				out = append(out, ecosystem.Blocker{Dep: -1, Project: need.Project, Name: need.Name, Requested: need.Requested, Minimum: need.Minimum})
			} else if needMinimum(need).IsNewerThan(needMinimum(Need{Minimum: out[i].Minimum})) {
				out[i].Minimum = need.Minimum
			}
		}
	}
	return append(out, a.limitBlockers(project, d.Name, want, consumers, graph, gen, sources)...)
}
