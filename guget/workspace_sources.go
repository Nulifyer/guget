package main

import (
	"fmt"
	"path/filepath"
	"slices"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// resolveWorkspaceSources resolves the sources restore uses for each project
// (see nugetconfig.ResolveWorkspace).
func resolveWorkspaceSources(projects []*msbuild.ParsedProject) (nugetconfig.Workspace, error) {
	return resolveWorkspaceSourcesReading(projects, nil)
}

// resolveWorkspaceSourcesReading is resolveWorkspaceSources reading the
// configuration files through read; nil reads the file system.
func resolveWorkspaceSourcesReading(projects []*msbuild.ParsedProject, read func(string) ([]byte, error)) (nugetconfig.Workspace, error) {
	inputs := make([]nugetconfig.Project, 0, len(projects))
	for _, project := range projects {
		inputs = append(inputs, nugetconfig.Project{
			Path:                            project.FilePath,
			RestoreSources:                  project.RestoreSources,
			RestoreAdditionalProjectSources: project.RestoreAdditionalProjectSources,
			ConsumedFiles:                   consumedFiles(project),
		})
	}
	result, err := nugetconfig.ResolveWorkspaceReading(inputs, read)
	if changed, ok := err.(*nugetconfig.InputChangedError); ok {
		return nugetconfig.Workspace{}, fmt.Errorf("%w: source configuration %s", errWorkspaceInputsChanged, changed.Path)
	}
	return result, err
}

// nugetSources is the source configuration the scan resolved for its
// ParsedProjects, for the NuGet adapter to use instead of resolving it again.
func (s *workspaceSnapshot) nugetSources() *nugetconfig.Workspace {
	return &nugetconfig.Workspace{Sources: s.Sources, Mapping: s.SourceMapping, InputRevisions: s.InputRevisions}
}

// consumedFiles lists the files besides the project file whose declarations
// the project uses: its imports and its package version owners.
func consumedFiles(project *msbuild.ParsedProject) []string {
	var files []string
	for path := range project.InputRevisions {
		files = append(files, filepath.Clean(path))
	}
	for _, path := range project.PackageSources {
		files = append(files, filepath.Clean(path))
	}
	slices.Sort(files)
	return slices.Compact(files)
}
