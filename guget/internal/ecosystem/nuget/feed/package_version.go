package feed

import (
	"slices"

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

// CompatibilityAt is the compatibility of p.Versions[i] with targets. It is
// Versions[i].CompatibilityFor, except FrameworkDropped for a version that
// dropped one of the targets.
func (p *PackageInfo) CompatibilityAt(i int, targets set.Set[framework.TargetFramework]) framework.FrameworkCompatibility {
	level := p.Versions[i].CompatibilityFor(targets)
	if level != framework.FrameworkCompatible && level != framework.FrameworkFallback {
		return level
	}
	for target := range targets {
		if !target.IsUnsupported() && p.dropped(i, target) {
			return framework.FrameworkDropped
		}
	}
	return level
}

// IncompatibleTargets are the targets that can use nothing of p.Versions[i],
// by name.
func (p *PackageInfo) IncompatibleTargets(i int, targets set.Set[framework.TargetFramework]) []string {
	frameworks := p.Versions[i].Frameworks
	if len(frameworks) == 0 {
		return nil
	}
	var out []string
	for target := range targets {
		if !target.IsUnsupported() && target.CompatibilityWith(frameworks) == framework.FrameworkIncompatible {
			out = append(out, target.String())
		}
	}
	slices.Sort(out)
	return out
}

// DroppedTargets are the targets p.Versions[i] dropped, by name.
func (p *PackageInfo) DroppedTargets(i int, targets set.Set[framework.TargetFramework]) []string {
	var out []string
	for target := range targets {
		if !target.IsUnsupported() && p.dropped(i, target) {
			out = append(out, target.String())
		}
	}
	slices.Sort(out)
	return out
}

// dropped reports whether Versions[i] builds for newer versions of target's
// framework only, while the nearest older stable version that does not was
// built for target itself. A package that never built for target, or went
// through .NET Standard alone in between, dropped nothing.
func (p *PackageInfo) dropped(i int, target framework.TargetFramework) bool {
	if own, newer := framework.BuildsFor(p.Versions[i].Frameworks, target); own || !newer {
		return false
	}
	for _, v := range p.Versions[i+1:] { // newest first
		if v.Unlisted || v.SemVer.IsPreRelease() {
			continue
		}
		if own, newer := framework.BuildsFor(v.Frameworks, target); own || !newer {
			return own
		}
	}
	return false
}

// IndexOf is the index of version in p.Versions, or -1.
func (p *PackageInfo) IndexOf(version nugetversion.SemVer) int {
	for i := range p.Versions {
		if p.Versions[i].SemVer.Equal(version) {
			return i
		}
	}
	return -1
}
