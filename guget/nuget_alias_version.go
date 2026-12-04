package main

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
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
