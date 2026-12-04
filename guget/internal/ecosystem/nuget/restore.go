package nuget

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

var _ ecosystem.Restorer = (*Adapter)(nil)

// Restore is PlanRestore over req: the requested projects, and every
// project in req.Projects that reads a changed file or references one that
// does, in dependency order, with --force-evaluate for an affected
// locked-mode lock file. A project's edited dependencies count as changes
// to the files that own their versions. Each step is one dotnet restore of
// a project file: a Files step labelled with the file's name.
//
// Lock-file existence comes from the last Load, as in PlanRestore. The TUI
// and CLI re-check it just before a step runs (RestoreStep.WithCurrentLockFile);
// ecosystem.RestoreStep does not carry that re-check yet.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	workspace := make([]*msbuild.ParsedProject, len(req.Projects))
	for i, project := range req.Projects {
		if parsed, err := a.parsedProject(project); err == nil {
			workspace[i] = parsed
		}
	}
	var requested []*msbuild.ParsedProject
	for _, i := range req.Requested {
		if i >= 0 && i < len(workspace) && workspace[i] != nil {
			requested = append(requested, workspace[i])
		}
	}
	changed := append([]string(nil), req.Changed...)
	for i, deps := range req.Edited {
		if i < 0 || i >= len(req.Projects) {
			continue
		}
		project := req.Projects[i]
		for _, dep := range deps {
			if dep < 0 || dep >= len(project.Dependencies) {
				continue
			}
			if owner := project.Dependencies[dep].VersionOwner; owner != "" {
				changed = append(changed, owner)
			}
		}
	}
	plan := PlanRestore(workspace, requested, changed)
	steps := make([]ecosystem.RestoreStep, len(plan))
	for i, step := range plan {
		steps[i] = ecosystem.RestoreStep{
			Commands:  []ecosystem.Command{{Argv: append([]string{"dotnet"}, step.Args...)}},
			Label:     step.Project.FileName,
			Manifests: []string{step.Project.FilePath},
			Reason:    step.Reason,
			Files:     true,
		}
	}
	return steps
}
