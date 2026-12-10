package nuget

import (
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// ProjectReferences are, for each of projects by FilePath, the projects
// among them it builds against through ProjectReference, directly or
// through another one, by FilePath. A reference to a project outside
// projects is followed no further.
func ProjectReferences(projects []*msbuild.ParsedProject) map[string][]string {
	byKey := make(map[string]*msbuild.ParsedProject, len(projects))
	for _, project := range projects {
		byKey[OwnerKey(filepath.Clean(project.FilePath))] = project
	}
	out := make(map[string][]string, len(projects))
	for _, project := range projects {
		var reached []string
		seen := map[*msbuild.ParsedProject]bool{project: true}
		queue := []*msbuild.ParsedProject{project}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			for _, path := range next.ProjectReferences {
				target := byKey[OwnerKey(filepath.Clean(path))]
				if target == nil || seen[target] {
					continue
				}
				seen[target] = true
				reached = append(reached, target.FilePath)
				queue = append(queue, target)
			}
		}
		slices.Sort(reached)
		out[project.FilePath] = reached
	}
	return out
}
