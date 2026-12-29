package nuget

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/set"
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

// OverrideBelow: restore fails on a reference below what another package
// requires (NU1605, or NU1109 for a central pin), unless the project allows it.
func (a *Adapter) OverrideBelow(ecosystem.Project) ecosystem.LowOverride {
	return ecosystem.LowOverrideRefused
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
// project already references: that moves with update. With pending edits
// the project is evaluated from the files as they leave them.
func (a *Adapter) Override(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	if project.Imported {
		return nil, fmt.Errorf("%s is imported by projects and gets no packages of its own; fix %s in a project", filepath.Base(project.Manifest), name)
	}
	disk, parsed, err := readOn(pending, project)
	if err != nil {
		return nil, err
	}
	if _, ok := findReference(disk, name); ok {
		return nil, fmt.Errorf("%s already references %s; update its reference instead", parsed.FileName, name)
	}
	if reference, ok := findReference(parsed, name); ok {
		conditional, err := projectedit.ConditionalReferenceOn(pending, parsed.FilePath, name)
		if err != nil {
			return nil, err
		}
		if conditional {
			return nil, &ecosystem.PendingConflictError{File: parsed.FilePath, Place: name, Pending: reference.Requested + " in some target frameworks", Wanted: version}
		}
	}
	if problem := a.frameworkProblem(ctx, project, name, version, nil); problem != "" {
		return nil, errors.New(problem)
	}
	central := ProjectCPMTarget(parsed)
	if central != "" {
		if err := sharedCentralVersion(disk, parsed, name, version); err != nil {
			return nil, err
		}
	}
	if central == "" || !parsed.CentralTransitivePinning {
		kind := ""
		if places := a.AddPlaces(project); len(places) > 0 {
			kind = places[0].Kind
		}
		changes, err := a.AddDependency(ctx, pending, project, name, version, kind)
		if err != nil {
			return nil, err
		}
		if problem := a.versionSourceProblem(ctx, []*msbuild.ParsedProject{a.loaded(parsed)}, "", name, version); problem != "" {
			return nil, fmt.Errorf("%s", problem)
		}
		return changes, nil
	}
	return a.pinCentral(ctx, pending, disk, parsed, central, name, version)
}

// OverrideFrameworks plans a PackageReference of name for each group of
// target frameworks, under that group's condition, so each framework gets a
// version its own packages accept: one version for all of them would
// downgrade the package where a newer one is required (NU1605). Central
// package management keeps one version for every framework, so it refuses
// there.
func (a *Adapter) OverrideFrameworks(ctx context.Context, pending []edit.Change, project ecosystem.Project, name string, versions []ecosystem.FrameworkVersion) ([]edit.Change, error) {
	if project.Imported {
		return nil, fmt.Errorf("%s is imported by projects and gets no packages of its own; fix %s in a project", filepath.Base(project.Manifest), name)
	}
	disk, parsed, err := readOn(pending, project)
	if err != nil {
		return nil, err
	}
	if _, ok := findReference(disk, name); ok {
		return nil, fmt.Errorf("%s already references %s; update its reference instead", parsed.FileName, name)
	}
	if _, ok := findReference(parsed, name); ok && !sameFile(parsed.ReferenceFileForPackage(name), parsed.FilePath) {
		return nil, fmt.Errorf("%s already references %s", parsed.FileName, name)
	}
	if central := ProjectCPMTarget(parsed); central != "" {
		return nil, fmt.Errorf("%s needs a version of its own in some target frameworks of %s, and %s holds one for all; add a PackageReference with VersionOverride under a TargetFramework condition", name, parsed.FileName, filepath.Base(central))
	}
	references := make([]projectedit.FrameworkReference, 0, len(versions))
	for _, v := range versions {
		if problem := a.frameworkProblem(ctx, project, name, v.Version, v.Frameworks); problem != "" {
			return nil, errors.New(problem)
		}
		if problem := a.versionSourceProblem(ctx, []*msbuild.ParsedProject{a.loaded(parsed)}, "", name, v.Version); problem != "" {
			return nil, errors.New(problem)
		}
		references = append(references, projectedit.FrameworkReference{Frameworks: v.Frameworks, Version: v.Version})
	}
	change, err := projectedit.PlanAddFrameworkReferences(pending, parsed.FilePath, name, references)
	if err != nil {
		return nil, err
	}
	return append([]edit.Change{change}, a.guards(project, name)...), nil
}

// frameworkProblem says why version of name cannot be referenced in
// frameworks (the project's own when nil), or "": it supports none of one
// of them, which fails restore (NU1202). Unknown metadata is no problem.
func (a *Adapter) frameworkProblem(ctx context.Context, project ecosystem.Project, name, version string, frameworks []string) string {
	s, err := a.scopeOf(project)
	if err != nil {
		return ""
	}
	targets := s.frameworks
	if frameworks != nil {
		targets = set.New[framework.TargetFramework]()
		for _, f := range frameworks {
			targets.Add(framework.ParseTargetFramework(f))
		}
	}
	info := s.metadata(ctx, name).Info
	if info == nil {
		return ""
	}
	for _, v := range info.Versions {
		if v.SemVer.String() == version && v.CompatibilityFor(targets) == framework.FrameworkIncompatible {
			var names []string
			for target := range targets {
				names = append(names, target.String())
			}
			slices.Sort(names)
			return fmt.Sprintf("%s %s does not support %s", name, version, strings.Join(names, ", "))
		}
	}
	return ""
}

// sharedCentralVersion refuses a fix that would change the central
// version every project using it shares: the project's central file has
// an unconditional PackageVersion of name at another version, which a
// reference in this project would use, and which only an update of name
// where it is declared can raise (ecosystem.SharedVersionError). disk is the
// project without the pending edits: a version only they set is a
// *PendingConflictError.
func sharedCentralVersion(disk, parsed *msbuild.ParsedProject, name, version string) error {
	entry, ok := parsed.CentralVersions[strings.ToLower(name)]
	if !ok || entry.Conditional || !entry.VersionKnown || entry.Global || entry.Version == version {
		return nil
	}
	if was, ok := disk.CentralVersions[strings.ToLower(name)]; !ok || was.Version != entry.Version {
		return &ecosystem.PendingConflictError{File: entry.Owner, Place: name, Pending: entry.Version, Wanted: version}
	}
	return &ecosystem.SharedVersionError{
		Package: name, From: entry.Version, To: version, File: entry.Owner,
		Reason: centralVersionRefusal(name, entry.Version, version, entry.Owner),
	}
}

// pinCentral plans the central PackageVersion that pins name at version
// for every project using central with transitive pinning on. disk is the
// project without the pending edits.
func (a *Adapter) pinCentral(ctx context.Context, pending []edit.Change, disk, parsed *msbuild.ParsedProject, central, name, version string) ([]edit.Change, error) {
	addCentral, err := planCentralAdd(pending, parsed, central, name, version)
	if err != nil {
		return nil, err
	}
	if entry, ok := disk.CentralVersions[strings.ToLower(name)]; !addCentral && ok && entry.Version == version {
		return nil, fmt.Errorf("%s already pins %s at %s", filepath.Base(central), name, version)
	}
	if !supportedMutationOwner(central) {
		return nil, fmt.Errorf("unsupported central package file %s", central)
	}
	consumers := a.pinningConsumers(parsed, central)
	if problem := a.versionSourceProblem(ctx, consumers, central, name, version); problem != "" {
		return nil, fmt.Errorf("%s", problem)
	}
	if !addCentral {
		// pending already pins it.
		change, err := asPending(pending, parsed.CentralVersions[strings.ToLower(name)].Owner)
		if err != nil {
			return nil, err
		}
		return append([]edit.Change{change}, a.inputGuards(consumers)...), nil
	}
	plan, err := projectedit.BuildPlanOn(pending, projectedit.Operation{Kind: projectedit.AddVersion, Path: central, Package: name, Version: version})
	if err != nil {
		return nil, err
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

// withUnlisted is metadata with its unlisted versions counted as listed, for a
// version the user named.
func withUnlisted(metadata feed.PackageMetadata) feed.PackageMetadata {
	if metadata.Info == nil {
		return metadata
	}
	info := *metadata.Info
	info.Versions = slices.Clone(info.Versions)
	for i := range info.Versions {
		info.Versions[i].Unlisted = false
	}
	metadata.Info = &info
	return metadata
}

// versionSourceProblem says why version of name must not be written for
// consumers, or "": one of their NuGet sources does not list it. With
// several consumers sharing owner, as for update of a shared version, a
// consumer whose sources did not answer also refuses, since nothing
// shows the version is there for it; a single project's unanswered
// sources leave the check to its restore. An unlisted version counts as
// listed: guget itself chooses none.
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
		return withUnlisted(feed.IntersectScopedMetadata(scopes, a.scopedMetadata(ctx, services, sources.Mapping, name, scopes, nil)))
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
