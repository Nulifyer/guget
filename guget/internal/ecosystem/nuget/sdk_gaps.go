package nuget

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// SDKGapWarnings say which SDKs' packages are left out of projects, each
// once however many projects use the SDK: an SDK that comes as a NuGet
// package is read from the global packages folder, and before the first
// restore it is not there.
func SDKGapWarnings(projects []*msbuild.ParsedProject) []string {
	var warnings []string
	for _, project := range projects {
		for _, gap := range project.SDKGaps {
			if !slices.Contains(warnings, gap) {
				warnings = append(warnings, gap)
			}
		}
	}
	return warnings
}
