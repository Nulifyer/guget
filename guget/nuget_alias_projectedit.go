package main

import (
	"context"
	"io"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	editplan "github.com/nulifyer/guget/internal/edit"
)

// Temporary aliases and wrappers for NuGet edit and restore planning (the
// nuget and nuget/projectedit packages), so the rest of package main
// compiles unchanged while the NuGet code moves out of it. Remove them once
// nothing in main uses them.

func RemovePackageReference(filePath, pkgName string) error {
	return projectedit.RemovePackageReference(filePath, pkgName)
}

func UpdatePackageVersion(filePath, pkgName, newVersion string) error {
	return projectedit.UpdatePackageVersion(filePath, pkgName, newVersion)
}

func AddPackageReference(filePath, pkgName, version string) error {
	return projectedit.AddPackageReference(filePath, pkgName, version)
}

func AddPackageVersion(filePath, pkgName, version string) error {
	return projectedit.AddPackageVersion(filePath, pkgName, version)
}

func canonicalMutationPath(path string) (string, error) { return projectedit.CanonicalPath(path) }

func mutationInputKey(path string) string { return projectedit.InputKey(path) }

func fileDefinesPackage(path, id string) (bool, error) { return projectedit.DefinesPackage(path, id) }

type (
	planRow            = nuget.PlanRow
	evaluationError    = nuget.EvaluationError
	pinnedPackageError = nuget.PinnedPackageError
	restoreStep        = nuget.RestoreStep
)

const (
	pinnedSkipOperation = nuget.PinnedSkipOperation
	unchangedOperation  = nuget.UnchangedOperation
)

// mutationTarget is nuget.MutationTarget with main's field names.
type mutationTarget struct {
	project   *ParsedProject
	addTarget *AddTarget
}

// mutationOptions is nuget.MutationOptions with main's field names.
type mutationOptions struct {
	ctx             context.Context
	skipLocked      bool
	refuseLocked    bool
	removeInherited bool
	staticOwnership bool
	runner          msbuild.ProcessRunner
	selectVersion   func(project *ParsedProject, installed PackageReference) (version string, ok bool)
}

func planPackageMutation(verb, packageID, version string, targets []mutationTarget, options mutationOptions) (editplan.Plan, []planRow, int, error) {
	converted := make([]nuget.MutationTarget, len(targets))
	for i, target := range targets {
		converted[i] = nuget.MutationTarget{Project: target.project, AddTarget: target.addTarget}
	}
	return nuget.PlanPackageMutation(verb, packageID, version, converted, nuget.MutationOptions{
		Context:         options.ctx,
		SkipLocked:      options.skipLocked,
		RefuseLocked:    options.refuseLocked,
		RemoveInherited: options.removeInherited,
		StaticOwnership: options.staticOwnership,
		Runner:          options.runner,
		SelectVersion:   options.selectVersion,
	})
}

func buildMutationPlan(verb, packageID, version string, projects []*ParsedProject) (editplan.Plan, []planRow, error) {
	return nuget.BuildMutationPlan(verb, packageID, version, projects)
}

func projectCPMTarget(project *ParsedProject) string { return nuget.ProjectCPMTarget(project) }

func quoteShellArg(value string) string { return nuget.QuoteShellArg(value) }

func canEditLiteralDeclaration(project *ParsedProject, packageID string) bool {
	return nuget.CanEditLiteralDeclaration(project, packageID)
}

func planRestore(workspace, requested []*ParsedProject, changed []string) []restoreStep {
	return nuget.PlanRestore(workspace, requested, changed)
}

func describeRestorePlan(w io.Writer, steps []restoreStep) { nuget.DescribeRestorePlan(w, steps) }

type sharedOwner = nuget.SharedOwner

func sharedOwnersFor(mapping *PackageSourceMapping, projects, targets []*ParsedProject, packageID string) []sharedOwner {
	return nuget.SharedOwnersFor(mapping, projects, targets, packageID)
}

func sharedAddOwners(mapping *PackageSourceMapping, targets []*ParsedProject, packageID string) []sharedOwner {
	return nuget.SharedAddOwners(mapping, targets, packageID)
}

func versionListed(info *PackageInfo, expression string) bool {
	return nuget.VersionListed(info, expression)
}

func metadataAnswered(metadata packageMetadata) bool { return nuget.MetadataAnswered(metadata) }

func sharedOwnerVersionProblem(owner sharedOwner, packageID, version string, metadataFor func(*ParsedProject) packageMetadata) (problem string, missing bool) {
	return nuget.SharedOwnerVersionProblem(owner, packageID, version, metadataFor)
}

// declaredPackageTargets are the projects that declare packageID, as
// mutation targets: an action on the references shown must not evaluate
// unrelated projects with MSBuild or let them block the edit. The CLI's
// update and remove use it.
func declaredPackageTargets(projects []*ParsedProject, packageID string) []mutationTarget {
	targets := make([]mutationTarget, 0, len(projects))
	for _, project := range projects {
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				targets = append(targets, mutationTarget{project: project})
				break
			}
		}
	}
	return targets
}
