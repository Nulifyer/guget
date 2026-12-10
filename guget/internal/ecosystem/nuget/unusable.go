package nuget

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
)

// UnusableBy names the target frameworks of project that can use none of
// to's frameworks: net6.0 for a version built for net10.0 only. Empty when
// every one can, when the version declares no frameworks, or for a
// framework NuGet cannot parse.
func (a *Adapter) UnusableBy(project ecosystem.Project, to ecosystem.PublishedVersion) []string {
	if len(to.Platforms) == 0 {
		return nil
	}
	frameworks := make([]framework.TargetFramework, len(to.Platforms))
	for i, raw := range to.Platforms {
		frameworks[i] = framework.ParsePackageFramework(raw)
	}
	var out []string
	for _, raw := range project.Platforms {
		target := framework.ParseTargetFramework(raw)
		if !target.IsUnsupported() && target.CompatibilityWith(frameworks) == framework.FrameworkIncompatible {
			out = append(out, raw)
		}
	}
	return out
}

