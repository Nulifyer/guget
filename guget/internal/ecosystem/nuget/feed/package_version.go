package feed

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// CompatibilityFor is framework.CompatibilityFor over the version's declared
// frameworks.
func (v PackageVersion) CompatibilityFor(targets set.Set[framework.TargetFramework]) framework.FrameworkCompatibility {
	return framework.CompatibilityFor(v.Frameworks, targets)
}

// ResolveRequestedVersion returns the version restore would select for an
// expression from the given candidates, if any satisfies it.
func ResolveRequestedVersion(expression string, versions []PackageVersion) (nugetversion.SemVer, bool) {
	r, ok := nugetversion.ParseVersionRange(expression)
	if !ok {
		return nugetversion.SemVer{}, false
	}
	candidates := make([]nugetversion.SemVer, 0, len(versions))
	for _, v := range versions {
		candidates = append(candidates, v.SemVer)
	}
	return r.FindBestMatch(candidates)
}
