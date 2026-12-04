package nuget

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// Assess fetches every package the projects declare once for each distinct
// set of sources its projects may use (feed.FetchScopedPackageMetadata),
// adds the vulnerability data of each project's audit sources, and gives
// each declaration the versions its own project's sources supply, as the
// CLI's list does (cliMetadata.forProject in package main).
//
// Privacy: a package name is sent only to the sources package source
// mapping allows for a project that declares it. NuGet's advisories come
// from the sources' own vulnerability data, so no name goes to OSV. When
// the NuGet configuration cannot be read, nothing is fetched: without it
// the adapter cannot tell which sources may hear which names.
//
// Each version's Compat is computed for every version, against the
// project's target frameworks. The framework reduction is cached per
// framework pair (framework.CompatibilityFor), so the cost is one cache
// lookup per version, target framework and declared package framework.
func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	results := make([][]ecosystem.Assessment, len(projects))
	parsed := make([]*msbuild.ParsedProject, len(projects))
	var readable []*msbuild.ParsedProject
	for i, project := range projects {
		results[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		p, err := a.parsedProject(project)
		if err != nil {
			fail(results[i], err.Error())
			continue
		}
		parsed[i] = p
		readable = append(readable, p)
	}
	sources, err := resolveSources(readable)
	if err != nil {
		for i := range results {
			fail(results[i], "NuGet configuration: "+err.Error())
		}
		return results
	}
	services := metadataServices(sources.Sources)

	// Each package is fetched once, for the scopes of every project that
	// declares it.
	type use struct{ project, dep int }
	type request struct {
		id    string
		uses  []use
		paths []string
	}
	requests := make(map[string]*request)
	var order []string
	for i, project := range projects {
		if parsed[i] == nil {
			continue
		}
		for j, dep := range project.Dependencies {
			key := strings.ToLower(dep.Name)
			r := requests[key]
			if r == nil {
				r = &request{id: dep.Name}
				requests[key] = r
				order = append(order, key)
			}
			r.uses = append(r.uses, use{i, j})
			if !slices.Contains(r.paths, parsed[i].FilePath) {
				r.paths = append(r.paths, parsed[i].FilePath)
			}
		}
	}

	var wg sync.WaitGroup
	jobs := make(chan *request)
	for range min(8, len(order)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				scopes := sources.Mapping.ScopesForPaths(r.paths...)
				byScope := feed.FetchScopedPackageMetadata(ctx, services, sources.Mapping, r.id, scopes)
				byScope = feed.AuditScopedMetadata(ctx, sources.Mapping, byScope)
				shared := make(map[*feed.PackageInfo][]ecosystem.PublishedVersion)
				for _, u := range r.uses {
					p := parsed[u.project]
					metadata := feed.IntersectScopedMetadata(sources.Mapping.ScopesForPaths(p.FilePath), byScope)
					dep := projects[u.project].Dependencies[u.dep]
					results[u.project][u.dep] = assessment(metadata, p, dep, sources.Sources, shared)
				}
			}
		}()
	}
	for _, key := range order {
		jobs <- requests[key]
	}
	close(jobs)
	wg.Wait()
	return results
}

func fail(results []ecosystem.Assessment, err string) {
	for j := range results {
		results[j].Err = err
	}
}

// metadataServices are the services for the HTTP sources, which read their
// service index only when first asked about a package.
func metadataServices(sources []nugetconfig.Source) []*feed.NugetService {
	var services []*feed.NugetService
	for _, source := range sources {
		if !source.IsHTTP() {
			continue
		}
		service, err := feed.NewDeferredNugetService(source, sources)
		if err != nil {
			continue
		}
		services = append(services, service)
	}
	feed.DeduplicateADOUpstreams(services)
	return services
}

// assessment is what metadata says about dep in project p. shared keeps
// one version list (without Compat) per PackageInfo, so projects that got
// the same metadata share the version strings and dependency lists.
func assessment(metadata feed.PackageMetadata, p *msbuild.ParsedProject, dep ecosystem.Dependency, sources []nugetconfig.Source, shared map[*feed.PackageInfo][]ecosystem.PublishedVersion) ecosystem.Assessment {
	var out ecosystem.Assessment
	out.AdvisoryErr = auditProblem(metadata.AuditFailures)
	info := metadata.Info
	if info == nil {
		err := metadata.Err
		if err == nil {
			err = feed.ErrPackageNotFound
		}
		out.Err = err.Error()
		return out
	}
	out.Source = sourceURL(sources, metadata.Source)
	base, ok := shared[info]
	if !ok {
		base = publishedVersions(info)
		shared[info] = base
	}
	out.Versions = withCompat(base, info, p.TargetFrameworks)

	installed := nugetversion.RequestedVersion(dep.Spec)
	if !installed.IsValid() {
		if resolved, ok := feed.ResolveRequestedVersion(dep.Spec, info.Versions); ok {
			installed = resolved
			out.Resolved = resolved.String()
		}
	}
	if !installed.IsValid() {
		return out
	}
	for _, v := range info.Versions {
		if !v.SemVer.Equal(installed) {
			continue
		}
		if v.Deprecation != nil {
			out.Deprecated = deprecationText(v.Deprecation)
			out.Successor = v.Deprecation.AlternatePackageID
		}
		for _, vulnerability := range v.Vulnerabilities {
			// What restore reports for the project: its NuGetAudit,
			// NuGetAuditLevel and NuGetAuditSuppress apply.
			if !p.Audit.Reports(int(vulnerability.Severity), vulnerability.AdvisoryURL) {
				continue
			}
			out.Advisories = append(out.Advisories, ecosystem.Advisory{
				Aliases:  []string{},
				Severity: vulnerability.SeverityLabel(),
				URL:      vulnerability.AdvisoryURL,
			})
		}
		break
	}
	return out
}

// publishedVersions lists info's versions newest first, without Compat.
func publishedVersions(info *feed.PackageInfo) []ecosystem.PublishedVersion {
	versions := make([]ecosystem.PublishedVersion, len(info.Versions))
	for i, v := range info.Versions {
		versions[i] = ecosystem.PublishedVersion{
			Version:    v.SemVer.String(),
			Published:  v.Published,
			Prerelease: v.SemVer.IsPreRelease(),
			Unlisted:   v.Unlisted,
			Requires:   requires(v.DependencyGroups),
		}
		if v.Deprecation != nil {
			versions[i].Deprecated = deprecationText(v.Deprecation)
		}
	}
	return versions
}

// withCompat is a copy of base with each version's compatibility with the
// project's target frameworks.
func withCompat(base []ecosystem.PublishedVersion, info *feed.PackageInfo, targets set.Set[framework.TargetFramework]) []ecosystem.PublishedVersion {
	versions := slices.Clone(base)
	for i := range versions {
		versions[i].Compat = Compatibility(info.Versions[i].CompatibilityFor(targets))
	}
	return versions
}

// Compatibility maps NuGet's framework compatibility to the shared scale.
func Compatibility(c framework.FrameworkCompatibility) ecosystem.Compatibility {
	switch c {
	case framework.FrameworkCompatible:
		return ecosystem.Compatible
	case framework.FrameworkFallback:
		return ecosystem.Fallback
	}
	return ecosystem.Incompatible
}

// requires lists a version's dependency groups, one entry per dependency
// and target framework, the framework as Condition.
func requires(groups []feed.DependencyGroup) []ecosystem.DeclaredDependency {
	var out []ecosystem.DeclaredDependency
	for _, group := range groups {
		for _, dependency := range group.Dependencies {
			out = append(out, ecosystem.DeclaredDependency{Name: dependency.ID, Spec: dependency.Range, Condition: group.TargetFramework})
		}
	}
	return out
}

func deprecationText(d *feed.PackageDeprecation) string {
	switch {
	case d.Message != "":
		return d.Message
	case len(d.Reasons) > 0:
		return strings.Join(d.Reasons, ", ")
	}
	return "deprecated"
}

// auditProblem reports vulnerability data that could not be downloaded.
// An audit source that has none is NuGet's warning NU1905, not a failure.
func auditProblem(failures []feed.SourceFailure) string {
	var parts []string
	for _, failure := range failures {
		if errors.Is(failure.Err, feed.ErrNoVulnerabilityData) {
			continue
		}
		parts = append(parts, fmt.Sprintf("vulnerability data from source %s unavailable: %v", failure.Source, failure.Err))
	}
	return strings.Join(parts, "; ")
}

// sourceURL is the URL of the configured source with this name.
func sourceURL(sources []nugetconfig.Source, name string) string {
	for _, source := range sources {
		if strings.EqualFold(source.Name, name) {
			return source.URL
		}
	}
	return ""
}
