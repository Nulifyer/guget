package feed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
)

// SourceFailure is one source's failure to answer a metadata request. A
// source that answers "not found" has not failed.
type SourceFailure struct {
	Source string
	Err    error
}

// PackageMetadata is the merged metadata for one package across every source
// its package source mapping allows.
type PackageMetadata struct {
	Info *PackageInfo
	// Source names the source the package-level metadata came from: the one
	// providing the newest listed stable version (as SearchExact chooses).
	Source string
	// Failures lists sources that failed while others may have answered, so
	// Info can lack versions those sources have.
	Failures []SourceFailure
	// Err is set when no source supplied the package.
	Err error
	// AuditFailures lists sources whose vulnerability data
	// (VulnerabilityInfo) was unavailable, so Info can lack vulnerabilities
	// they know of.
	AuditFailures []SourceFailure
	// Unserved are the newer versions a public upstream of the source has
	// and the source does not list, newest first (AddUnserved).
	Unserved []UnservedVersion
}

// FetchPackageMetadata asks every allowed source for packageID in parallel
// and merges the listed versions, as NuGet does when it looks for the latest
// version (PackageUpdateIO.GetLatestVersionAsync queries each mapped source
// and takes the highest). A failing source is reported, not fatal, while
// another source answers. Cancelling ctx stops every request.
//
// The services are filtered by the workspace view of the mapping, which lets
// a source serve a package when any project may use it. Decisions for a
// project use FetchScopedPackageMetadata.
func FetchPackageMetadata(ctx context.Context, services []*NugetService, mapping *nugetconfig.PackageSourceMapping, packageID string) PackageMetadata {
	return fetchMetadataFrom(ctx, nugetconfig.FilterServices(services, mapping, packageID), noEligibleSource(services, mapping.IsConfigured(), packageID), packageID)
}

// noEligibleSource is the error for a package no available source may supply.
func noEligibleSource(services []*NugetService, mapped bool, packageID string) error {
	if len(services) == 0 || !mapped {
		return noSourceError(fmt.Sprintf("no metadata-capable NuGet source is available for %q", packageID))
	}
	return noSourceError(fmt.Sprintf("package source mapping allows no available source for %q", packageID))
}

// ErrNoSource reports that no source could be asked for a package: none is
// an HTTP source, or package source mapping allows none that is.
var ErrNoSource = errors.New("no NuGet source to ask")

type noSourceError string

func (e noSourceError) Error() string        { return string(e) }
func (e noSourceError) Is(target error) bool { return target == ErrNoSource }

// FetchScopedPackageMetadata returns packageID's metadata for each scope
// index, each from only the sources that scope may use for the package.
// Scopes that may use the same sources share one fetch, so a workspace with
// one source configuration asks each source once per package.
// AuditScopedMetadata adds the vulnerability data of each scope's audit
// sources.
func FetchScopedPackageMetadata(ctx context.Context, services []*NugetService, mapping *nugetconfig.PackageSourceMapping, packageID string, scopes []int) map[int]PackageMetadata {
	positions := make(map[*NugetService]int, len(services))
	for i, service := range services {
		positions[service] = i
	}
	result := make(map[int]PackageMetadata, len(scopes))
	fetched := make(map[string]PackageMetadata)
	for _, scope := range scopes {
		eligible := nugetconfig.EligibleServices(mapping, services, scope, packageID)
		empty := noEligibleSource(services, mapping.ScopeMapped(scope), packageID)
		var key strings.Builder
		for _, service := range eligible {
			fmt.Fprintf(&key, "%d,", positions[service])
		}
		if len(eligible) == 0 {
			key.WriteString(empty.Error())
		}
		metadata, ok := fetched[key.String()]
		if !ok {
			metadata = fetchMetadataFrom(ctx, eligible, empty, packageID)
			fetched[key.String()] = metadata
		}
		result[scope] = metadata
	}
	return result
}

// AuditScopedMetadata returns byScope with the vulnerabilities each scope's
// audit sources (or package sources) list in their VulnerabilityInfo added
// to its versions. Scopes that share metadata and vulnerability sources
// share the result, so IntersectScopedMetadata still sees one part.
func AuditScopedMetadata(ctx context.Context, mapping *nugetconfig.PackageSourceMapping, byScope map[int]PackageMetadata) map[int]PackageMetadata {
	type shared struct {
		info    *PackageInfo
		sources string
	}
	audited := make(map[shared]PackageMetadata)
	result := make(map[int]PackageMetadata, len(byScope))
	for scope, metadata := range byScope {
		sources := mapping.VulnerabilitySources(scope)
		if len(sources) == 0 || metadata.Info == nil {
			result[scope] = metadata
			continue
		}
		var key strings.Builder
		for _, source := range sources {
			fmt.Fprintf(&key, "%s\x00%s\x00%v\x01", source.Source.Name, source.Source.URL, source.Audit)
		}
		id := shared{metadata.Info, key.String()}
		annotated, ok := audited[id]
		if !ok {
			annotated = WithKnownVulnerabilities(ctx, sources, metadata)
			audited[id] = annotated
		}
		result[scope] = annotated
	}
	return result
}

// ErrNoCommonVersion reports a package whose referencing projects use
// different sources that have no version in common.
var ErrNoCommonVersion = errors.New("no version is available from the sources of every project that references it")

// IntersectScopedMetadata combines one package's metadata from several
// scopes into what every one of them can use: only the versions (by NuGet
// version equality) each scope has, unlisted when any scope lists it so.
// Package-level fields come from a scope that supplies the newest common
// version, chosen as mergePackageInfos chooses. A version's vulnerabilities
// are those any scope knows of, since restore reports an advisory for the
// project whose audit sources list it. A scope without metadata leaves
// nothing every scope can use, so its error is the result.
func IntersectScopedMetadata(scopes []int, byScope map[int]PackageMetadata) PackageMetadata {
	var parts []PackageMetadata
	var failures, auditFailures []SourceFailure
	seen := make(map[*PackageInfo]bool)
	for _, scope := range scopes {
		metadata := byScope[scope]
		for _, failure := range metadata.Failures {
			if !slices.ContainsFunc(failures, func(f SourceFailure) bool { return f.Source == failure.Source }) {
				failures = append(failures, failure)
			}
		}
		for _, failure := range metadata.AuditFailures {
			if !slices.ContainsFunc(auditFailures, func(f SourceFailure) bool { return f.Source == failure.Source }) {
				auditFailures = append(auditFailures, failure)
			}
		}
		if metadata.Err != nil || metadata.Info == nil {
			if metadata.Err == nil {
				metadata.Err = ErrPackageNotFound
			}
			metadata.Failures = failures
			metadata.AuditFailures = auditFailures
			return metadata
		}
		if !seen[metadata.Info] {
			seen[metadata.Info] = true
			parts = append(parts, metadata)
		}
	}
	if len(parts) == 0 {
		return PackageMetadata{Err: ErrPackageNotFound, AuditFailures: auditFailures}
	}
	// The versions common to all lack one any of them lacks.
	var unserved []UnservedVersion
	for _, part := range parts {
		if unserved == nil {
			unserved = part.Unserved
		}
	}
	if len(parts) == 1 {
		parts[0].Failures = failures
		parts[0].AuditFailures = auditFailures
		return parts[0]
	}
	type presence struct {
		count           int
		unlisted        bool
		vulnerabilities []PackageVulnerability
	}
	versions := make(map[string]*presence)
	for _, part := range parts {
		counted := make(map[string]bool)
		for _, v := range part.Info.Versions {
			key := v.SemVer.VersionKey()
			if counted[key] {
				continue
			}
			counted[key] = true
			p := versions[key]
			if p == nil {
				p = &presence{}
				versions[key] = p
			}
			p.count++
			p.unlisted = p.unlisted || v.Unlisted
			p.vulnerabilities = mergeVulnerabilities(p.vulnerabilities, v.Vulnerabilities)
		}
	}
	common := func(part PackageMetadata) []PackageVersion {
		var kept []PackageVersion
		for _, v := range part.Info.Versions {
			if p := versions[v.SemVer.VersionKey()]; p != nil && p.count == len(parts) {
				v.Unlisted = p.unlisted
				v.Vulnerabilities = mergeVulnerabilities(v.Vulnerabilities, p.vulnerabilities)
				if v.Source == "" {
					v.Source = part.Source
				}
				kept = append(kept, v)
			}
		}
		SortVersionsDesc(kept)
		return kept
	}
	first := common(parts[0])
	if len(first) == 0 {
		return PackageMetadata{Failures: failures, AuditFailures: auditFailures, Err: fmt.Errorf("package %q: %w", parts[0].Info.ID, ErrNoCommonVersion)}
	}
	newest := newestForMetadata(first)
	chosen, chosenVersions := parts[0], first
	for _, part := range parts {
		if latest := nugetversion.ParseSemVer(part.Info.LatestVersion); latest.IsValid() && latest.Equal(newest.SemVer) {
			chosen, chosenVersions = part, common(part)
			break
		}
	}
	merged := *chosen.Info
	merged.Versions = chosenVersions
	if latest := nugetversion.ParseSemVer(merged.LatestVersion); !latest.IsValid() || !latest.Equal(newest.SemVer) {
		merged.LatestVersion = newest.SemVer.String()
	}
	return PackageMetadata{Info: &merged, Source: chosen.Source, Failures: failures, AuditFailures: auditFailures, Unserved: unserved}
}

// newestForMetadata returns the version SearchExact takes package-level
// metadata from: the newest listed stable, then newest listed, newest
// stable, newest. versions must be sorted newest first and not be empty.
func newestForMetadata(versions []PackageVersion) PackageVersion {
	for _, accept := range []func(PackageVersion) bool{
		func(v PackageVersion) bool { return !v.Unlisted && !v.SemVer.IsPreRelease() },
		func(v PackageVersion) bool { return !v.Unlisted },
		func(v PackageVersion) bool { return !v.SemVer.IsPreRelease() },
	} {
		for _, v := range versions {
			if accept(v) {
				return v
			}
		}
	}
	return versions[0]
}

// fetchMetadataFrom asks each eligible service for packageID in parallel and
// merges the answers. empty is the error when no service is eligible.
func fetchMetadataFrom(ctx context.Context, eligible []*NugetService, empty error, packageID string) PackageMetadata {
	if len(eligible) == 0 {
		return PackageMetadata{Err: empty}
	}
	type answer struct {
		info *PackageInfo
		err  error
	}
	answers := make([]answer, len(eligible))
	var wg sync.WaitGroup
	for i, service := range eligible {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := service.SearchExactContext(ctx, packageID)
			answers[i] = answer{info, err}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return PackageMetadata{Err: err}
	}

	var found []*PackageInfo
	var foundSources []string
	var failures []SourceFailure
	var notFound error
	var nugetOrg *PackageInfo
	for i, a := range answers {
		name := eligible[i].SourceName()
		switch {
		case a.err == nil && a.info != nil:
			found = append(found, a.info)
			foundSources = append(foundSources, name)
			if strings.EqualFold(name, "nuget.org") {
				nugetOrg = a.info
			}
		case errors.Is(a.err, ErrPackageNotFound):
			if notFound == nil {
				notFound = a.err
			}
		default:
			err := a.err
			if err == nil {
				err = fmt.Errorf("package %q %w", packageID, ErrPackageNotFound)
			}
			logging.Debug("Source [%s] failed for %s: %v", name, packageID, err)
			failures = append(failures, SourceFailure{Source: name, Err: err})
		}
	}
	if len(found) == 0 {
		if len(failures) == 0 {
			return PackageMetadata{Err: notFound}
		}
		// The sources that answered did not have it, so it may be on one
		// that failed: the failure is the answer, naming the source.
		return PackageMetadata{Failures: failures, Err: failedSourcesError(failures)}
	}

	info, source := mergePackageInfos(found, foundSources)
	if nugetOrg != nil && !strings.EqualFold(source, "nuget.org") {
		info.NugetOrgURL = "https://www.nuget.org/packages/" + nugetOrg.ID
		EnrichFromNugetOrg(info, nugetOrg)
	}
	return PackageMetadata{Info: info, Source: source, Failures: failures}
}

// failedSourcesError is "source company failed: …", or "sources company,
// tools failed: …" with the first failure, for a package no source that
// answered has.
func failedSourcesError(failures []SourceFailure) error {
	if len(failures) == 1 {
		return fmt.Errorf("source %s failed: %w", failures[0].Source, failures[0].Err)
	}
	names := make([]string, len(failures))
	for i, failure := range failures {
		names[i] = failure.Source
	}
	return fmt.Errorf("sources %s failed: %w", strings.Join(names, ", "), failures[0].Err)
}

// mergePackageInfos merges one package's metadata from several sources,
// given in source order. A version several sources have keeps the first
// listed entry, so a version counts as listed when any source lists it
// (each source's listed versions are NuGet's candidates). Package-level
// fields come from the source providing the version SearchExact would take
// them from: the newest listed stable, then newest listed, newest stable,
// newest.
func mergePackageInfos(infos []*PackageInfo, sources []string) (*PackageInfo, string) {
	if len(infos) == 1 {
		return infos[0], sources[0]
	}
	index := make(map[string]int)
	var versions []PackageVersion
	for i, info := range infos {
		for _, v := range info.Versions {
			if v.Source == "" {
				v.Source = sources[i]
			}
			key := v.SemVer.VersionKey()
			existing, ok := index[key]
			switch {
			case !ok:
				index[key] = len(versions)
				versions = append(versions, v)
			case versions[existing].Unlisted && !v.Unlisted:
				versions[existing] = v
			}
		}
	}
	SortVersionsDesc(versions)

	var meta *PackageVersion
	for _, accept := range []func(PackageVersion) bool{
		func(v PackageVersion) bool { return !v.Unlisted && !v.SemVer.IsPreRelease() },
		func(v PackageVersion) bool { return !v.Unlisted },
		func(v PackageVersion) bool { return !v.SemVer.IsPreRelease() },
		func(PackageVersion) bool { return true },
	} {
		for i := range versions {
			if accept(versions[i]) {
				meta = &versions[i]
				break
			}
		}
		if meta != nil {
			break
		}
	}
	chosen := 0
	if meta != nil {
		for i, source := range sources {
			if strings.EqualFold(source, meta.Source) {
				chosen = i
				break
			}
		}
	}
	merged := *infos[chosen]
	merged.Versions = versions
	return &merged, sources[chosen]
}

// EnrichFromNugetOrg merges vulnerability and metadata from nuget.org into
// a PackageInfo fetched from a private feed.
func EnrichFromNugetOrg(info, nugetInfo *PackageInfo) {
	// Build a version→vulnerabilities map from nuget.org data.
	nugetVersions := make(map[string]PackageVersion, len(nugetInfo.Versions))
	nugetVulns := make(map[string][]PackageVulnerability, len(nugetInfo.Versions))
	for _, v := range nugetInfo.Versions {
		nugetVersions[v.SemVer.VersionKey()] = v
		if len(v.Vulnerabilities) > 0 {
			nugetVulns[v.SemVer.VersionKey()] = v.Vulnerabilities
		}
	}

	for i := range info.Versions {
		key := info.Versions[i].SemVer.VersionKey()
		if public, ok := nugetVersions[key]; ok {
			info.Versions[i].NugetOrgPublished = public.Published
		}
		if len(info.Versions[i].Vulnerabilities) == 0 {
			if vulns, ok := nugetVulns[key]; ok {
				info.Versions[i].Vulnerabilities = vulns
			}
		}
	}

	if info.ProjectURL == "" {
		info.ProjectURL = nugetInfo.ProjectURL
	}
	if info.RepositoryURL == "" {
		info.RepositoryType = nugetInfo.RepositoryType
		info.RepositoryURL = nugetInfo.RepositoryURL
	}
}
