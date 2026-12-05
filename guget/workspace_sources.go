package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// resolveWorkspaceSources resolves the sources restore uses for each project
// (see nugetconfig.ResolveWorkspace).
func resolveWorkspaceSources(projects []*msbuild.ParsedProject) (nugetconfig.Workspace, error) {
	inputs := make([]nugetconfig.Project, 0, len(projects))
	for _, project := range projects {
		inputs = append(inputs, nugetconfig.Project{
			Path:                            project.FilePath,
			RestoreSources:                  project.RestoreSources,
			RestoreAdditionalProjectSources: project.RestoreAdditionalProjectSources,
			ConsumedFiles:                   consumedFiles(project),
		})
	}
	result, err := nugetconfig.ResolveWorkspace(inputs)
	if changed, ok := err.(*nugetconfig.InputChangedError); ok {
		return nugetconfig.Workspace{}, fmt.Errorf("%w: source configuration %s", errWorkspaceInputsChanged, changed.Path)
	}
	return result, err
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

// sameRestoreProperties reports whether two parses of a project carry the
// same MSBuild source overrides, so its resolved sources cannot differ.
func sameRestoreProperties(a, b *msbuild.ParsedProject) bool {
	if (a.RestoreSources == nil) != (b.RestoreSources == nil) || a.RestoreAdditionalProjectSources != b.RestoreAdditionalProjectSources {
		return false
	}
	return a.RestoreSources == nil || *a.RestoreSources == *b.RestoreSources
}

// packageScopesFor returns a lookup of the scopes that reference each
// package (see PackageSourceMapping.PackageScopesFor).
func packageScopesFor(m *nugetconfig.PackageSourceMapping, projects, props []*msbuild.ParsedProject) func(packageID string) nugetconfig.PackageScopes {
	collect := func(sources []*msbuild.ParsedProject) map[string][]string {
		paths := make(map[string][]string)
		for _, project := range sources {
			for ref := range project.Packages {
				name := strings.ToLower(ref.Name)
				paths[name] = append(paths[name], project.FilePath)
			}
		}
		return paths
	}
	return m.PackageScopesFor(collect(projects), collect(props))
}
