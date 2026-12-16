package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
)

// defaultMetadataTimeout bounds the package metadata fetch of list and update
// when --timeout is not given, as search's default does. Workspace scanning
// and MSBuild evaluation are not bounded by it.
var defaultMetadataTimeout = 30 * time.Second

// cliUpdateTarget returns the update-target policy for an invocation: a
// selector flag of add or update (--latest and --latest-stable mean stable),
// then --update-target, then the user setting.
func cliUpdateTarget(args cliArgs) UpdateTarget {
	switch {
	case args.bools["latest-compatible"]:
		return UpdateTargetCompatibleStable
	case args.bools["latest-stable"]:
		return UpdateTargetStable
	}
	if raw := args.value("update-target", ""); raw != "" {
		return updateTargetOrDefault(raw)
	}
	return updateTargetOrDefault(effectiveSettings().UpdateTarget)
}

// cliMetadata is the package metadata a CLI command fetched, per package and
// source scope: each project gets only what its own sources supply.
type cliMetadata struct {
	packages map[string]map[int]feed.PackageMetadata // lower-case package ID → scope index
	mapping  *nugetconfig.PackageSourceMapping
	warnings []string
	// failed counts packages without metadata; sourceFailed counts those
	// whose sources failed rather than answering "not found".
	failed, sourceFailed int
	incomplete           bool // a package's metadata misses a failed source
	// limits, when set, is where the packages that may cap an update
	// are read from instead (capReader): fetched apart, so a package
	// that fails there makes no warning.
	limits *cliMetadata
}

// metadataContext bounds the metadata phase with the default timeout unless
// the user gave --timeout, which already bounds the whole command, or
// --interactive, whose sign-in may take longer.
func metadataContext(ctx context.Context, inv *cliInvocation) (context.Context, context.CancelFunc) {
	if inv.args.value("timeout", "") != "" || feed.InteractiveCredentials() {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultMetadataTimeout)
}

// metadataTimedOut reports a default-timeout expiry of the metadata phase.
func metadataTimedOut(parent, phase context.Context) bool {
	return parent.Err() == nil && errors.Is(phase.Err(), context.DeadlineExceeded)
}

// metadataRequest asks for one package's metadata for the projects that
// reference it.
type metadataRequest struct {
	ID       string
	Projects []string // project file paths
}

// forProject returns packageID's metadata from the sources the project's
// own NuGet configuration allows for it.
func (m cliMetadata) forProject(packageID, projectPath string) feed.PackageMetadata {
	scopes := m.mapping.ScopesForPaths(projectPath)
	return feed.IntersectScopedMetadata(scopes, m.packages[strings.ToLower(packageID)])
}

// fetchCLIMetadata creates a service for every HTTP source and fetches the
// merged metadata of each package, eight packages at a time. A package is
// fetched once for each distinct set of sources its projects may use.
func (r *cliRuntime) fetchCLIMetadata(ctx context.Context, snapshot *workspaceSnapshot, requests []metadataRequest) cliMetadata {
	result := cliMetadata{packages: make(map[string]map[int]feed.PackageMetadata, len(requests)), mapping: snapshot.SourceMapping}
	if len(requests) == 0 {
		return result
	}
	var httpSources []nugetconfig.Source
	for _, source := range snapshot.Sources {
		if source.IsHTTP() {
			httpSources = append(httpSources, source)
		}
	}
	created := make([]*feed.NugetService, len(httpSources))
	errs := make([]error, len(httpSources))
	var wg sync.WaitGroup
	for i, source := range httpSources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created[i], errs[i] = r.newService(ctx, source)
		}()
	}
	wg.Wait()
	var services []*feed.NugetService
	for i, service := range created {
		if errs[i] != nil {
			if ctx.Err() == nil {
				result.warnings = append(result.warnings, fmt.Sprintf("source %s unavailable: %v", httpSources[i].Name, errs[i]))
			}
			continue
		}
		services = append(services, service)
	}
	feed.DeduplicateADOUpstreams(services)

	var mu sync.Mutex
	jobs := make(chan metadataRequest)
	scopesOf := make(map[string][]int, len(requests))
	for _, request := range requests {
		scopesOf[strings.ToLower(request.ID)] = snapshot.SourceMapping.ScopesForPaths(request.Projects...)
	}
	for range min(8, len(requests)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for request := range jobs {
				byScope := feed.FetchScopedPackageMetadata(ctx, services, snapshot.SourceMapping, request.ID, scopesOf[strings.ToLower(request.ID)])
				byScope = feed.AuditScopedMetadata(ctx, snapshot.SourceMapping, byScope)
				mu.Lock()
				result.packages[strings.ToLower(request.ID)] = byScope
				mu.Unlock()
			}
		}()
	}
	for _, request := range requests {
		jobs <- request
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		return result
	}

	sorted := append([]metadataRequest(nil), requests...)
	sort.Slice(sorted, func(i, j int) bool { return strings.ToLower(sorted[i].ID) < strings.ToLower(sorted[j].ID) })
	for _, request := range sorted {
		id := request.ID
		byScope := result.packages[strings.ToLower(id)]
		var warnings []string
		warn := func(format string, args ...any) {
			if warning := fmt.Sprintf(format, args...); !slices.Contains(warnings, warning) {
				warnings = append(warnings, warning)
			}
		}
		// A package fails when a project gets no metadata, and fails because
		// of its sources when no project got any.
		failed, sourceFailed := false, true
		for _, scope := range scopesOf[strings.ToLower(id)] {
			metadata := byScope[scope]
			switch {
			case metadata.Err != nil:
				failed = true
				sourceFailed = sourceFailed && (len(metadata.Failures) > 0 || len(services) == 0)
				warn("metadata for %s unavailable: %v", id, metadata.Err)
			case len(metadata.Failures) > 0:
				sourceFailed = false
				result.incomplete = true
				for _, failure := range metadata.Failures {
					warn("metadata for %s may be incomplete: source %s failed: %v", id, failure.Source, failure.Err)
				}
			default:
				sourceFailed = false
			}
		}
		if failed {
			result.failed++
			if sourceFailed {
				result.sourceFailed++
			}
		}
		result.warnings = append(result.warnings, warnings...)
	}
	// Vulnerability data is downloaded once per source, so its failure is
	// reported once. An audit source without data is NuGet's warning NU1905;
	// a failed download (NU1900) leaves vulnerabilities unchecked.
	reported := make(map[string]bool)
	for _, request := range sorted {
		byScope := result.packages[strings.ToLower(request.ID)]
		for _, scope := range scopesOf[strings.ToLower(request.ID)] {
			for _, failure := range byScope[scope].AuditFailures {
				if reported[failure.Source] {
					continue
				}
				reported[failure.Source] = true
				if errors.Is(failure.Err, feed.ErrNoVulnerabilityData) {
					result.warnings = append(result.warnings, fmt.Sprintf("audit source %s provides no vulnerability data", failure.Source))
					continue
				}
				result.incomplete = true
				result.warnings = append(result.warnings, fmt.Sprintf("vulnerability data from source %s unavailable, so some vulnerabilities are not checked: %v", failure.Source, failure.Err))
			}
		}
	}
	return result
}

// allSourcesFailed reports that no package got metadata because sources
// failed, the case list and update exit 3 for.
func (m cliMetadata) allSourcesFailed() bool {
	return len(m.packages) > 0 && m.sourceFailed == len(m.packages)
}

// assessableRow reports whether a list row can have an update target:
// PackageDownload rows are exact restore-only downloads, not dependencies.
func assessableRow(row cliPackageRow) bool { return !row.Download }

// assessListRows fills each row's assessment fields. A direct row is judged
// against every target framework of the projects sharing its version owner,
// since an update changes them all; a transitive row against its own
// framework. The version in use is the restored version when known.
func assessListRows(rows []cliPackageRow, snapshot *workspaceSnapshot, metadata cliMetadata, policy UpdateTarget) {
	projects := make(map[string]*msbuild.ParsedProject, len(snapshot.ParsedProjects))
	for _, project := range snapshot.ParsedProjects {
		projects[project.FilePath] = project
	}
	frameworkViews := make(map[*msbuild.ParsedProject]map[string]set.Set[framework.TargetFramework])
	caps := newCapReader(snapshot, metadata)
	// A project linked to others by ProjectReference takes its group's
	// version, as update --all writes it (linkedChoices), judged from the
	// version in use, as each row is: the restored one where the restore
	// recorded it.
	inUse := map[[2]string]nugetversion.SemVer{}
	for _, row := range rows {
		if !row.Direct || row.ResolvedVersion == nil {
			continue
		}
		resolved := nugetversion.ParseSemVer(*row.ResolvedVersion)
		if !resolved.IsValid() {
			continue
		}
		key := [2]string{row.ProjectPath, strings.ToLower(row.Package)}
		if at, ok := inUse[key]; !ok || at.IsNewerThan(resolved) {
			inUse[key] = resolved // the oldest of its frameworks
		}
	}
	linkedByPackage := map[string]map[string]string{}
	linkedFor := func(packageID string) map[string]string {
		key := strings.ToLower(packageID)
		if chosen, ok := linkedByPackage[key]; ok {
			return chosen
		}
		var users []*msbuild.ParsedProject
		for _, project := range snapshot.ParsedProjects {
			if referencesPackage(project, packageID) {
				if restored, ok := inUse[[2]string{project.FilePath, key}]; ok {
					project = restoredView(project, packageID, restored)
				}
				users = append(users, project)
			}
		}
		own := latestVersionSelector(snapshot, metadata, func(project *msbuild.ParsedProject) *feed.PackageInfo {
			return metadata.forProject(packageID, project.FilePath).Info
		}, policy, false)
		chosen, _, _ := linkedChoices(snapshot, metadata, users, packageID, policy, true, own)
		linkedByPackage[key] = chosen
		return chosen
	}
	for i := range rows {
		row := &rows[i]
		if !assessableRow(*row) {
			continue
		}
		info := metadata.forProject(row.Package, row.ProjectPath).Info
		if info == nil {
			continue
		}
		frameworks := set.New[framework.TargetFramework]()
		if project := projects[row.ProjectPath]; project != nil && row.Direct {
			if row.TargetFramework != nil {
				// A framework with a declaration of its own is judged
				// by its own frameworks.
				project = nuget.DeclarationViewFor(project, msbuild.PackageReference{Name: row.Package}, *row.TargetFramework).Project
			}
			view, ok := frameworkViews[project]
			if !ok {
				view = packageFrameworksForView(snapshot.ParsedProjects, project)
				frameworkViews[project] = view
			}
			for framework := range view[strings.ToLower(row.Package)] {
				frameworks.Add(framework)
			}
		}
		if frameworks.Len() == 0 && row.TargetFramework != nil {
			frameworks.Add(framework.ParseTargetFramework(*row.TargetFramework))
		}
		ref := msbuild.PackageReference{Name: row.Package}
		if row.RequestedExpression != nil {
			ref.Requested = *row.RequestedExpression
			ref.Version = nugetversion.RequestedVersion(ref.Requested)
		}
		if row.ResolvedVersion != nil {
			if resolved := nugetversion.ParseSemVer(*row.ResolvedVersion); resolved.IsValid() {
				ref.Version = resolved
				if ref.Requested == "" {
					ref.Requested = resolved.String()
				}
			}
		}
		var capped func(string) bool
		if project := projects[row.ProjectPath]; project != nil && row.Direct {
			// An installed package whose dependency range caps the move
			// keeps the target below it, as update --all writes it.
			capped = caps.capped(versionConsumers(snapshot, project, row.Package), row.Package)
		}
		assessment := assessPackageCapped(info, []msbuild.PackageReference{ref}, frameworks, policy, capped)
		if project := projects[row.ProjectPath]; project != nil && row.Direct {
			if version, linked := linkedFor(row.Package)[nuget.OwnerKey(filepath.Clean(project.FilePath))]; linked {
				assessment.Target = nil
				if version != "" {
					assessment.Target = listedVersion(info, version)
				}
				if assessment.Target != nil {
					assessment.CandidateCompatibility = assessment.Target.CompatibilityFor(frameworks)
				}
			}
		}
		if frameworks.Len() > 0 {
			// The limit the target was judged against: every framework
			// the reference applies to.
			names := make([]string, 0, frameworks.Len())
			for f := range frameworks {
				names = append(names, f.String())
			}
			slices.Sort(names)
			row.Platform = stringPtr(strings.Join(names, ", "))
		}
		// Report what restore reports for the row's project: its
		// NuGetAudit, NuGetAuditLevel, and NuGetAuditSuppress apply.
		if project := projects[row.ProjectPath]; project != nil {
			assessment.Advisories = reportedAdvisories(assessment.Advisories, []*msbuild.ParsedProject{project})
		}
		setAssessmentFields(row, assessment)
	}
}

// restoredView is a copy of project with its reference to packageID at
// restored, the version the restore recorded.
func restoredView(project *msbuild.ParsedProject, packageID string, restored nugetversion.SemVer) *msbuild.ParsedProject {
	copied := *project
	copied.Packages = set.New[msbuild.PackageReference]()
	for ref := range project.Packages {
		if strings.EqualFold(ref.Name, packageID) {
			if ref.Requested == "" {
				ref.Requested = ref.Version.Raw
			}
			ref.Version = restored
		}
		copied.Packages.Add(ref)
	}
	return &copied
}

func setAssessmentFields(row *cliPackageRow, a PackageAssessment) {
	version := func(v *feed.PackageVersion) *string {
		if v == nil {
			return nil
		}
		return stringPtr(v.SemVer.String())
	}
	row.UpdateTarget = version(a.Target)
	if a.Target != nil {
		row.UpdateTargetCompatibility = stringPtr(compatibilityLabel(a.CandidateCompatibility))
	}
	row.UpdateTargetLimit = stringPtr(string(a.Limit))
	row.LatestStable, row.LatestVersion = version(a.LatestStable), version(a.LatestVersion)
	vulnerable, deprecated := a.Vulnerable(), a.Deprecated()
	row.Vulnerable, row.Deprecated = &vulnerable, &deprecated
	row.Advisories = []cliAdvisory{}
	for _, advisory := range a.Advisories {
		row.Advisories = append(row.Advisories, cliAdvisory{ID: stringPtr(advisory.AdvisoryID()), Aliases: []string{}, Severity: advisory.SeverityLabel(), URL: advisory.AdvisoryURL})
	}
	row.DeprecationReasons = []string{}
	for _, deprecation := range a.Deprecations {
		for _, reason := range deprecation.Reasons {
			if !containsFold(row.DeprecationReasons, reason) {
				row.DeprecationReasons = append(row.DeprecationReasons, reason)
			}
		}
		if row.AlternatePackage == nil && deprecation.AlternatePackageID != "" {
			row.AlternatePackage = stringPtr(deprecation.AlternatePackageID)
		}
	}
}

// nugetRowMatches reports whether filter (--outdated, --vulnerable,
// --deprecated) keeps a NuGet list row: one with any selected problem.
// NuGet rows are not built from the row model yet, so this reads the
// row's assessment fields.
func nugetRowMatches(filter model.Filter, row cliPackageRow) bool {
	return filter.Outdated && row.UpdateTarget != nil ||
		filter.Vulnerable && row.Vulnerable != nil && *row.Vulnerable ||
		filter.Deprecated && row.Deprecated != nil && *row.Deprecated
}

// latestVersionSelector returns update's per-project version choice for
// --latest: the assessment target of the installed reference under policy,
// from the metadata of the project's own sources (infoFor), judged against
// the frameworks of every project sharing its version owner. It compares
// with the requested lower bound, as dotnet package update does. An
// installed package whose dependency range caps the move, in a restore
// it reaches, keeps it below the cap (capReader), read from metadata.
func latestVersionSelector(snapshot *workspaceSnapshot, metadata cliMetadata, infoFor func(*msbuild.ParsedProject) *feed.PackageInfo, policy UpdateTarget, pastHolds bool) versionSelector {
	assess := packageAssessor(snapshot, metadata, infoFor, policy)
	return func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
		assessment := assess(project, installed)
		target := assessment.Target
		if pastHolds && assessment.Unheld != nil {
			// --include-pinned: past a range narrowed on purpose, when
			// the editor can rewrite it in its own form, such as 1.* to
			// 2.*. A bounded range it cannot rewrite stays and caps.
			if _, ok := (nugetversion.Versioning{}).Rewrite(installed.Requested, assessment.Unheld.SemVer.String()); ok {
				target = assessment.Unheld
			}
		}
		if target == nil {
			return "", false
		}
		// The editor keeps an exact pin's brackets.
		return target.SemVer.String(), true
	}
}

// packageAssessor assesses a project's reference as latestVersionSelector
// describes. The assessment is empty when no metadata is known.
func packageAssessor(snapshot *workspaceSnapshot, metadata cliMetadata, infoFor func(*msbuild.ParsedProject) *feed.PackageInfo, policy UpdateTarget) func(*msbuild.ParsedProject, msbuild.PackageReference) PackageAssessment {
	var caps *capReader
	return func(project *msbuild.ParsedProject, installed msbuild.PackageReference) PackageAssessment {
		info := infoFor(project)
		if info == nil {
			return PackageAssessment{}
		}
		frameworks := set.New[framework.TargetFramework]()
		for framework := range packageFrameworksForView(snapshot.ParsedProjects, project)[strings.ToLower(installed.Name)] {
			frameworks.Add(framework)
		}
		for framework := range project.TargetFrameworks {
			frameworks.Add(framework)
		}
		if caps == nil {
			caps = newCapReader(snapshot, metadata)
		}
		capped := caps.capped(versionConsumers(snapshot, project, installed.Name), installed.Name)
		return assessPackageCapped(info, []msbuild.PackageReference{installed}, frameworks, policy, capped)
	}
}
