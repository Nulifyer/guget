package main

import (
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// Temporary aliases for the NuGet config package, so the rest of package
// main compiles unchanged while the NuGet code moves out of it. Remove them
// once nothing in main uses them.

type (
	// NugetSource is an enabled package source with its resolved credentials.
	NugetSource          = nugetconfig.Source
	PackageSourceMapping = nugetconfig.PackageSourceMapping
	workspaceSources     = nugetconfig.Workspace
	packageScopes        = nugetconfig.PackageScopes
	vulnerabilitySource  = nugetconfig.VulnerabilitySource
)

// workspaceScope is the scope index that stands for the workspace view.
const workspaceScope = nugetconfig.WorkspaceScope

// FilterServices returns services allowed for packageID by the mapping.
func FilterServices(services []*NugetService, mapping *PackageSourceMapping, packageID string) []*NugetService {
	return nugetconfig.FilterServices(services, mapping, packageID)
}
