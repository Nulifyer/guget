package nuget

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: NuGet restore takes the lowest version every requirement allows,
// so nothing moves a transitive package in packages.lock.json alone. A
// direct PackageReference wins over every transitive requirement, which
// is NuGet's documented way to raise one: under central package
// management it is a PackageVersion and a PackageReference, as add writes
// them, and a central PackageVersion alone pins it when the project turns
// on CentralPackageTransitivePinningEnabled.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// LockMove refuses: restore resolves the lowest applicable version, and a
// locked-mode lock file only records that resolution.
func (a *Adapter) LockMove(ecosystem.Project, string, string) ([]ecosystem.Command, error) {
	return nil, ecosystem.UnsupportedFix("NuGet restore takes the lowest version every requirement allows, so the lock file cannot hold a newer one; reference the package directly")
}

// Override plans raising name, a package project gets transitively, to
// version the way NuGet documents it:
//
//   - a PackageReference in the place add writes one (AddPlaces);
//   - under central package management, a PackageVersion in the central
//     file and a PackageReference in the project, as add writes them;
//   - under central package management with
//     CentralPackageTransitivePinningEnabled, the PackageVersion alone,
//     which pins the package for every project using that central file
//     that turns pinning on.
//
// The version must be available from the NuGet sources of every project
// the written file changes the package for; a file shared by projects
// with different sources refuses a version one of them cannot get, as
// update does (SharedOwnerVersionProblem). It refuses a package the
// project already references: that moves with update.
func (a *Adapter) Override(ctx context.Context, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	if project.Imported {
		return nil, fmt.Errorf("%s is imported by projects and gets no packages of its own; fix %s in a project", filepath.Base(project.Manifest), name)
	}
	parsed, err := a.readAgain(project)
	if err != nil {
		return nil, err
	}
	if _, ok := findReference(parsed, name); ok {
		return nil, fmt.Errorf("%s already references %s; update its reference instead", parsed.FileName, name)
	}
	central := ProjectCPMTarget(parsed)
	if central != "" {
		if err := sharedCentralVersion(parsed, name, version); err != nil {
			return nil, err
		}
	}
	if central == "" || !parsed.CentralTransitivePinning {
		kind := ""
		if places := a.AddPlaces(project); len(places) > 0 {
			kind = places[0].Kind
		}
		changes, err := a.AddDependency(ctx, project, name, version, kind)
		if err != nil {
			return nil, err
		}
		if problem := a.versionSourceProblem(ctx, []*msbuild.ParsedProject{a.loaded(parsed)}, "", name, version); problem != "" {
			return nil, fmt.Errorf("%s", problem)
		}
		return changes, nil
	}
	return a.pinCentral(ctx, parsed, central, name, version)
}

// sharedCentralVersion refuses a fix that would change the central
// version every project using it shares: the project's central file has
// an unconditional PackageVersion of name at another version, which a
// reference in this project would use, and which only an update of name
// where it is declared can raise (ecosystem.SharedVersionError).
func sharedCentralVersion(parsed *msbuild.ParsedProject, name, version string) error {
	entry, ok := parsed.CentralVersions[strings.ToLower(name)]
	if !ok || entry.Conditional || !entry.VersionKnown || entry.Global || entry.Version == version {
		return nil
	}
	return &ecosystem.SharedVersionError{
		Package: name, From: entry.Version, To: version, File: entry.Owner,
		Reason: centralVersionRefusal(name, entry.Version, version, entry.Owner),
	}
}

// pinCentral plans the central PackageVersion that pins name at version
// for every project using central with transitive pinning on.
func (a *Adapter) pinCentral(ctx context.Context, parsed *msbuild.ParsedProject, central, name, version string) ([]edit.Change, error) {
	if parsed.RequiresEvaluation {
		// As add does, MSBuild evaluation must agree that the central file
		// is the one the project uses.
		if _, err := evaluatedMutationProject(ctx, parsed, name, "add", a.runner()); err != nil {
			return nil, err
		}
	}
	addCentral, err := planCentralAdd(parsed, central, name, version)
	if err != nil {
		return nil, err
	}
	if !addCentral {
		return nil, fmt.Errorf("%s already pins %s at %s", filepath.Base(central), name, version)
	}
	if !supportedMutationOwner(central) {
		return nil, fmt.Errorf("unsupported central package file %s", central)
	}
	plan, err := projectedit.BuildPlan(projectedit.Operation{Kind: projectedit.AddVersion, Path: central, Package: name, Version: version})
	if err != nil {
		return nil, err
	}
	consumers := a.pinningConsumers(parsed, central)
	if problem := a.versionSourceProblem(ctx, consumers, central, name, version); problem != "" {
		return nil, fmt.Errorf("%s", problem)
	}
	changes, err := changesOf(plan, "pinning "+name)
	if err != nil {
		return nil, err
	}
	return append(changes, a.inputGuards(consumers)...), nil
}

// loaded is project as the last Load read it, when it read it; the guards
// and source checks use that view.
func (a *Adapter) loaded(project *msbuild.ParsedProject) *msbuild.ParsedProject {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.workspace {
		if sameFile(p.FilePath, project.FilePath) {
			return p
		}
	}
	return project
}

// pinningConsumers are the projects a PackageVersion added to central pins
// a package for: every project of the last Load whose central file it is
// and that turns on CentralPackageTransitivePinningEnabled, project first.
func (a *Adapter) pinningConsumers(project *msbuild.ParsedProject, central string) []*msbuild.ParsedProject {
	own := a.loaded(project)
	consumers := []*msbuild.ParsedProject{own}
	a.mu.Lock()
	workspace := a.workspace
	a.mu.Unlock()
	for _, p := range workspace {
		if p == own || !p.CentralTransitivePinning {
			continue
		}
		if target := ProjectCPMTarget(p); target != "" && sameFile(target, central) {
			consumers = append(consumers, p)
		}
	}
	return consumers
}

// versionSourceProblem says why version of name must not be written for
// consumers, or "": one of their NuGet sources does not list it. With
// several consumers sharing owner, as for update of a shared version, a
// consumer whose sources did not answer also refuses, since nothing
// shows the version is there for it; a single project's unanswered
// sources leave the check to its restore.
func (a *Adapter) versionSourceProblem(ctx context.Context, consumers []*msbuild.ParsedProject, owner, name, version string) string {
	a.mu.Lock()
	sources, err := a.sources, a.sourcesErr
	a.mu.Unlock()
	if err != nil || sources.Mapping == nil {
		return ""
	}
	services := a.servicesFor(sources.Sources)
	metadataFor := func(consumer *msbuild.ParsedProject) feed.PackageMetadata {
		scopes := sources.Mapping.ScopesForPaths(consumer.FilePath)
		return feed.IntersectScopedMetadata(scopes, a.scopedMetadata(ctx, services, sources.Mapping, name, scopes, nil))
	}
	if len(consumers) > 1 {
		problem, _ := SharedOwnerVersionProblem(SharedOwner{Path: owner, Consumers: consumers}, name, version, metadataFor)
		return problem
	}
	for _, consumer := range consumers {
		if metadata := metadataFor(consumer); MetadataAnswered(metadata) && !VersionListed(metadata.Info, version) {
			return fmt.Sprintf("%s %s is not available from the NuGet sources of %s", name, version, consumer.FileName)
		}
	}
	return ""
}
