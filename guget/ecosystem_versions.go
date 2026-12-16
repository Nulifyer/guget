package main

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// assessRequested asks adapter about projects, as ecosystem.AssessAll does, but
// describes the version each manifest asks for. NuGet's status follows the
// requested version before restore, and so does every other ecosystem's: a
// dependency whose lockfile is behind is assessed at the requested version,
// so its row is not called vulnerable for a version an update has already
// left. installed[i][j] holds the advisories of the version still in the
// lockfile for such a dependency, and is nil for every other.
//
// The requested version is assessed itself. An advisory of the installed
// version cannot be carried over by its fixed version: an advisory can have
// several vulnerable ranges, and one that only affects newer versions is
// not in the installed version's list at all.
func assessRequested(ctx context.Context, adapter ecosystem.Adapter, projects []ecosystem.Project) (assessments [][]ecosystem.Assessment, installed [][][]ecosystem.Advisory) {
	v := adapter.Versioning()
	asked := make([]ecosystem.Project, len(projects))
	var behindProjects []ecosystem.Project
	var behindAt [][2]int // each dependency of behindProjects, as project and index
	for i, project := range projects {
		asked[i] = project
		var behind []ecosystem.Dependency
		for j, dep := range project.Dependencies {
			requested, ok := model.LockBehind(dep, v)
			if !ok {
				continue
			}
			if behind == nil {
				asked[i].Dependencies = append([]ecosystem.Dependency(nil), project.Dependencies...)
			}
			asked[i].Dependencies[j].Resolved = requested
			behind = append(behind, dep)
			behindAt = append(behindAt, [2]int{i, j})
		}
		if behind != nil {
			only := project
			only.Dependencies = behind
			behindProjects = append(behindProjects, only)
		}
	}
	assessments = ecosystem.AssessAll(ctx, adapter, asked)
	if len(behindProjects) == 0 {
		return assessments, nil
	}
	installed = make([][][]ecosystem.Advisory, len(projects))
	for i, project := range projects {
		installed[i] = make([][]ecosystem.Advisory, len(project.Dependencies))
	}
	at := 0
	for _, result := range ecosystem.AssessAll(ecosystem.WithAdvisoriesOnly(ctx), adapter, behindProjects) {
		for _, a := range result {
			i, j := behindAt[at][0], behindAt[at][1]
			at++
			if a.Err == "" && a.AdvisoryErr == "" {
				installed[i][j] = a.Advisories
			}
		}
	}
	return assessments, installed
}
