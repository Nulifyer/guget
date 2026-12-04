package main

import (
	"context"
	"io"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/releasenotes"
)

// Temporary aliases and wrappers for the NuGet feed and release-notes
// packages, so the rest of package main compiles unchanged while the NuGet
// code moves out of it. Remove them once nothing in main uses them.

type (
	NugetService         = feed.NugetService
	PackageInfo          = feed.PackageInfo
	PackageVersion       = feed.PackageVersion
	PackageVulnerability = feed.PackageVulnerability
	PackageDeprecation   = feed.PackageDeprecation
	SearchResult         = feed.SearchResult
	packageMetadata      = feed.PackageMetadata
	dependencyGroup      = feed.DependencyGroup
	packageDependency    = feed.PackageDependency
	GitHubRelease        = releasenotes.GitHubRelease
)

var (
	errPackageNotFound     = feed.ErrPackageNotFound
	errNoCommonVersion     = feed.ErrNoCommonVersion
	errNoVulnerabilityData = feed.ErrNoVulnerabilityData
)

func NewNugetService(source NugetSource) (*NugetService, error) { return feed.NewNugetService(source) }

func NewNugetServiceContext(ctx context.Context, source NugetSource) (*NugetService, error) {
	return feed.NewNugetServiceContext(ctx, source)
}

func newDeferredNugetService(source NugetSource, configured []NugetSource) (*NugetService, error) {
	return feed.NewDeferredNugetService(source, configured)
}

func DeduplicateADOUpstreams(services []*NugetService) { feed.DeduplicateADOUpstreams(services) }

func ExtractNuspecRepoURL(body string) string { return feed.ExtractNuspecRepoURL(body) }

func ExtractNuspecReleaseNotes(body string) string { return feed.ExtractNuspecReleaseNotes(body) }

func fetchPackageMetadata(ctx context.Context, services []*NugetService, mapping *PackageSourceMapping, packageID string) packageMetadata {
	return feed.FetchPackageMetadata(ctx, services, mapping, packageID)
}

func fetchScopedPackageMetadata(ctx context.Context, services []*NugetService, mapping *PackageSourceMapping, packageID string, scopes []int) map[int]packageMetadata {
	return feed.FetchScopedPackageMetadata(ctx, services, mapping, packageID, scopes)
}

func auditScopedMetadata(ctx context.Context, mapping *PackageSourceMapping, byScope map[int]packageMetadata) map[int]packageMetadata {
	return feed.AuditScopedMetadata(ctx, mapping, byScope)
}

func intersectScopedMetadata(scopes []int, byScope map[int]packageMetadata) packageMetadata {
	return feed.IntersectScopedMetadata(scopes, byScope)
}

func withKnownVulnerabilities(ctx context.Context, sources []vulnerabilitySource, metadata packageMetadata) packageMetadata {
	return feed.WithKnownVulnerabilities(ctx, sources, metadata)
}

func setInteractiveCredentials(on bool, prompt io.Writer) func() {
	return feed.SetInteractiveCredentials(on, prompt)
}

func interactiveCredentials() bool { return feed.InteractiveCredentials() }

func sortVersionsDesc(vs []PackageVersion) { feed.SortVersionsDesc(vs) }

func enrichFromNugetOrg(info, nugetInfo *PackageInfo) { feed.EnrichFromNugetOrg(info, nugetInfo) }

func resolveRequestedVersion(expression string, versions []PackageVersion) (SemVer, bool) {
	return feed.ResolveRequestedVersion(expression, versions)
}

func parseGitHubRepo(rawURL string) (owner, repo string) { return releasenotes.ParseGitHubRepo(rawURL) }

func FetchGitHubReleasesContext(ctx context.Context, owner, repo string, limit int) ([]GitHubRelease, error) {
	return releasenotes.FetchGitHubReleasesContext(ctx, owner, repo, limit)
}
