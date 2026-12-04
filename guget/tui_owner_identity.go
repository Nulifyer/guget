package main

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/set"
)

func snapshotPackageOwner(project *ParsedProject, packageID string) string {
	return nuget.PackageOwner(project, packageID)
}

func snapshotOwnerKey(path string) string { return nuget.OwnerKey(path) }

func snapshotAffectedProjects(projects, selected []*ParsedProject, packageID string) []*ParsedProject {
	return nuget.AffectedProjects(projects, selected, packageID)
}

// Build once per view refresh. Looking up a row must not rescan every project
// reference, which makes a large workspace's rebuild quadratic in package count.
func packageFrameworksForView(projects []*ParsedProject, selected *ParsedProject) map[string]set.Set[TargetFramework] {
	targets := make(map[string]set.Set[TargetFramework])
	owners := make(map[string]string)
	if selected != nil {
		for ref := range selected.Packages {
			id := strings.ToLower(ref.Name)
			owners[id] = snapshotPackageOwner(selected, id)
			targets[id] = set.New[TargetFramework]()
			for framework := range selected.TargetFrameworks {
				targets[id].Add(framework)
			}
		}
	}
	for _, project := range projects {
		for ref := range project.Packages {
			id := strings.ToLower(ref.Name)
			if selected != nil {
				owner, relevant := owners[id]
				if !relevant || owner != snapshotPackageOwner(project, id) {
					continue
				}
			}
			if targets[id] == nil {
				targets[id] = set.New[TargetFramework]()
			}
			for framework := range project.TargetFrameworks {
				targets[id].Add(framework)
			}
		}
	}
	return targets
}
