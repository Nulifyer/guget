package main

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/projectedit"
)

// Temporary aliases and wrappers for the NuGet msbuild package, so the rest
// of package main compiles unchanged while the NuGet code moves out of it.
// Remove them once nothing in main uses them.

type (
	ParsedProject      = msbuild.ParsedProject
	PackageReference   = msbuild.PackageReference
	PackageDeclaration = msbuild.PackageDeclaration
	PackageDownload    = msbuild.PackageDownload
	LockSetting        = msbuild.LockSetting
	LockFileSettings   = msbuild.LockFileSettings
	AddTargetKind      = msbuild.AddTargetKind
	AddTarget          = msbuild.AddTarget
	Project            = msbuild.Project
	projectAudit       = msbuild.ProjectAudit
)

const (
	LockSettingFalse   = msbuild.LockSettingFalse
	LockSettingTrue    = msbuild.LockSettingTrue
	LockSettingUnknown = msbuild.LockSettingUnknown

	AddTargetProject       = msbuild.AddTargetProject
	AddTargetBuildProps    = msbuild.AddTargetBuildProps
	AddTargetCPM           = msbuild.AddTargetCPM
	AddTargetImportedProps = msbuild.AddTargetImportedProps
)

func ParseCsproj(filePath string) (*ParsedProject, error) { return msbuild.ParseCsproj(filePath) }

func ParsePropsAsProject(filePath string) (*ParsedProject, error) {
	return msbuild.ParsePropsAsProject(filePath)
}

func newProjectParser() func(string) (*ParsedProject, error) { return msbuild.NewProjectParser() }

func isExactLock(s string) bool { return msbuild.IsExactLock(s) }

func projectNeedsEvaluation(project Project) bool { return msbuild.ProjectNeedsEvaluation(project) }

func unmodeledMSBuildImports() string { return msbuild.UnmodeledMSBuildImports() }

func reportUnmodeledImports(reason string) { msbuild.ReportUnmodeledImports(reason) }

func auditSettings(projectPath string, evaluation *msbuild.Evaluation) projectAudit {
	return msbuild.AuditSettings(projectPath, evaluation)
}

func canonicalMutationPath(path string) (string, error) { return projectedit.CanonicalPath(path) }

func findDirectoryPackagesProps(startDir string) string {
	return msbuild.FindDirectoryPackagesProps(startDir)
}
