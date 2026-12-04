package main

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// Temporary aliases and wrappers for the NuGet version and framework
// packages, so the rest of package main compiles unchanged while the NuGet
// code moves out of it. Remove them once nothing in main uses them.

type (
	SemVer                 = nugetversion.SemVer
	VersionRange           = nugetversion.VersionRange
	TargetFramework        = framework.TargetFramework
	FrameworkCompatibility = framework.FrameworkCompatibility
	frameworkKey           = framework.FrameworkKey
)

const (
	FrameworkCompatible   = framework.FrameworkCompatible
	FrameworkFallback     = framework.FrameworkFallback
	FrameworkIncompatible = framework.FrameworkIncompatible
)

func ParseSemVer(s string) SemVer { return nugetversion.ParseSemVer(s) }

func ParseVersionRange(value string) (VersionRange, bool) {
	return nugetversion.ParseVersionRange(value)
}

func requestedVersion(expression string) SemVer { return nugetversion.RequestedVersion(expression) }

func requestNamesVersion(requested string, v SemVer) bool {
	return nugetversion.RequestNamesVersion(requested, v)
}

func ParseTargetFramework(raw string) TargetFramework { return framework.ParseTargetFramework(raw) }

func parsePackageFramework(raw string) TargetFramework { return framework.ParsePackageFramework(raw) }

func sameFramework(a, b TargetFramework) bool { return framework.SameFramework(a, b) }

// compatibilityFor is framework.CompatibilityFor over the version's declared
// frameworks.
func (v PackageVersion) compatibilityFor(targets set.Set[TargetFramework]) FrameworkCompatibility {
	return framework.CompatibilityFor(v.Frameworks, targets)
}

// resolveRequestedVersion returns the version restore would select for an
// expression from the given candidates, if any satisfies it.
func resolveRequestedVersion(expression string, versions []PackageVersion) (SemVer, bool) {
	r, ok := ParseVersionRange(expression)
	if !ok {
		return SemVer{}, false
	}
	candidates := make([]SemVer, 0, len(versions))
	for _, v := range versions {
		candidates = append(candidates, v.SemVer)
	}
	return r.FindBestMatch(candidates)
}
