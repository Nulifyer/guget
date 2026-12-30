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
// a project file: a Files step labelled with the file's name. An imported
// .props file is not restored itself: asking for it restores the projects
// that use it.
//
// Lock-file existence comes from the last Load, as in PlanRestore. Each
// step's Recheck looks again just before it runs, so a lock file an earlier
// step created gets --force-evaluate too (RestoreStep.WithCurrentLockFile).
// A packages.config project has no step.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	workspace := make([]*msbuild.ParsedProject, 0, len(req.Projects))
	parsed := make([]*msbuild.ParsedProject, len(req.Projects))
	for i, project := range req.Projects {
		p, err := a.parsedProject(project)
		if err != nil {
			continue
		}
		if p.UsesPackagesConfig() {
			continue // dotnet restore leaves its packages out
		}
		parsed[i] = p
		if !project.Imported {
			workspace = append(workspace, p)
		}
	}
	var requested []*msbuild.ParsedProject
	for _, i := range req.Requested {
		if i < 0 || i >= len(parsed) || parsed[i] == nil {
			continue
		}
		if req.Projects[i].Imported {
			requested = append(requested, consumersOf(workspace, req.Projects[i].Manifest)...)
			continue
		}
		requested = append(requested, parsed[i])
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
	return RestoreSteps(PlanRestore(workspace, requested, changed))
}

// RestoreSteps is plan as the contract describes it, each step's Recheck
// looking again for its lock file just before it runs
// (RestoreStep.WithCurrentLockFile).
func RestoreSteps(plan []RestoreStep) []ecosystem.RestoreStep {
	steps := make([]ecosystem.RestoreStep, len(plan))
	for i, step := range plan {
		steps[i] = restoreStep(step)
		steps[i].Recheck = func() ecosystem.RestoreStep {
			return restoreStep(step.WithCurrentLockFile())
		}
	}
	return steps
}

// restoreStep is step as the contract describes it.
func restoreStep(step RestoreStep) ecosystem.RestoreStep {
	return ecosystem.RestoreStep{
		Commands:    []ecosystem.Command{{Argv: append([]string{"dotnet"}, step.Args...)}},
		Label:       step.Project.FileName,
		Manifests:   []string{step.Project.FilePath},
		Reason:      step.Reason,
		Files:       true,
		Regenerates: step.ForceEvaluate,
		Interactive: true,
	}
}
