package main

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/set"
)

// Build once per view refresh. Looking up a row must not rescan every project
// reference, which makes a large workspace's rebuild quadratic in package count.
func packageFrameworksForView(projects []*msbuild.ParsedProject, selected *msbuild.ParsedProject) map[string]set.Set[framework.TargetFramework] {
	targets := make(map[string]set.Set[framework.TargetFramework])
	owners := make(map[string]string)
	if selected != nil {
		for ref := range selected.Packages {
			id := strings.ToLower(ref.Name)
			owners[id] = nuget.PackageOwner(selected, id)
			targets[id] = set.New[framework.TargetFramework]()
			for tf := range selected.TargetFrameworks {
				targets[id].Add(tf)
			}
		}
	}
	for _, project := range projects {
		if selected != nil && project.FilePath == selected.FilePath {
			// The selected project counts as it is selected: a view of
			// only the frameworks reading one declaration has only those.
			continue
		}
		for ref := range project.Packages {
			id := strings.ToLower(ref.Name)
			if selected != nil {
				owner, relevant := owners[id]
				if !relevant || owner != nuget.PackageOwner(project, id) {
					continue
				}
			}
			if targets[id] == nil {
				targets[id] = set.New[framework.TargetFramework]()
			}
			for tf := range project.TargetFrameworks {
				targets[id].Add(tf)
			}
		}
	}
	return targets
}
