package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/timing"
)

// defaultMetadataTimeout bounds the package metadata fetch of list and update
// when --timeout is not given, as search's default does. Workspace scanning
// and MSBuild evaluation are not bounded by it.
var defaultMetadataTimeout = 30 * time.Second

// cliUpdateTarget returns the update-target policy for an invocation: a
// selector flag of add or update (--latest-compatible means compatible-stable),
// then --update-target, then the user setting.
func cliUpdateTarget(args cliArgs) UpdateTarget {
	if args.bools["latest-compatible"] {
		return UpdateTargetCompatibleStable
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
	// ceilings are the references the update target keeps back, set in
	// limits once an update without PACKAGE has chosen its versions: its
	// nested updates choose by the same ones (capReader.ceilings).
	ceilings *[2]*nuget.Ceilings
}

// metadataContext bounds the metadata phase with the default timeout unless
// the user gave --timeout, which already bounds the whole command, or
// --interactive, whose sign-in may take longer.
//
// The context carries a feed.Run, so each NuGet source's service index is
// read once in the command, a failure included, and metadataTimeout can
// name the sources still waited for.
func metadataContext(ctx context.Context, inv *cliInvocation) (context.Context, context.CancelFunc) {
	ctx, _ = feed.WithRun(ctx)
	if inv.args.value("timeout", "") != "" || feed.InteractiveCredentials() {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultMetadataTimeout)
}

// metadataTimeout fails the command for a default-timeout expiry of the
// metadata phase, naming the sources it was still waiting for: the NuGet
// sources the phase's run saw cut off, then waiting, given by the caller,
// such as other ecosystems' registries.
func metadataTimeout(inv *cliInvocation, phase context.Context, waiting ...string) ExitCode {
	var names []string
	if run := feed.RunOf(phase); run != nil {
		names = run.Waiting()
	}
	for _, name := range waiting {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	message := fmt.Sprintf("timed out after %s fetching package metadata", defaultMetadataTimeout)
	if len(names) > 0 {
		message += "; still waiting for " + strings.Join(names, ", ")
	}
	return inv.fail(ExitTimeout, "%s; pass --timeout to allow longer", message)
}

// ecoWaiting names the registries whose lookups for projects' packages
// the metadata phase's end cut off: by configured name or host.
func ecoWaiting(projects []*ecoProject) []string {
	var names []string
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if i >= len(p.assessments) || !model.FromRegistry(dep) {
				continue
			}
			a := p.assessments[i]
			lower := strings.ToLower(a.Err)
			if !strings.Contains(lower, "canceled") && !strings.Contains(lower, "cancelled") && !strings.Contains(lower, "deadline exceeded") {
				continue
			}
			// A NuGet source by its NuGet.Config key; another registry
			// by its host, as an npm scope would not say where.
			name := registryHostOf(a.Source)
			if name == "" {
				name = registryHostOf(dep.Source)
			}
			if p.project.Ecosystem == ecosystem.NuGet || name == "" {
				name = cmp.Or(a.SourceName, dep.SourceName, name)
			}
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// registryHosts are the hosts of registries, for a timeout message.
func registryHosts(registries []ecosystem.Registry) []string {
	var hosts []string
	for _, r := range registries {
		if host := cmp.Or(registryHostOf(r.URL), r.Name); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts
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
	// Unaudited skips the sources' vulnerability data, for a package read
	// only for its dependencies.
	Unaudited bool
}

// forProject returns packageID's metadata from the sources the project's
// own NuGet configuration allows for it.
func (m cliMetadata) forProject(packageID, projectPath string) feed.PackageMetadata {
	scopes := m.mapping.ScopesForPaths(projectPath)
	return feed.IntersectScopedMetadata(scopes, m.packages[strings.ToLower(packageID)])
}

// fetchCLIMetadata creates a service for every HTTP source and fetches the
// merged metadata of each package, sixteen packages at a time. A package is
// fetched once for each distinct set of sources its projects may use.
func (r *cliRuntime) fetchCLIMetadata(ctx context.Context, snapshot *workspaceSnapshot, requests []metadataRequest) cliMetadata {
	ctx, sp := timing.Start(ctx, timing.Ecosystem, "nuget.metadata", "")
	defer sp.End()
	sp.Int("requests", int64(len(requests)))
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
	// A source that failed stays in view: a package it may serve is then
	// reported as failed there, not as not found, and each failure is
	// reported once, by sources below.
	var services []*feed.NugetService
	sources := newSourceReport()
	for i, service := range created {
		if errs[i] != nil {
			if ctx.Err() == nil {
				sources.failed(httpSources[i].Name, errs[i])
			}
			service = feed.NewFailedNugetService(httpSources[i], errs[i])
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
	for range min(16, len(requests)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for request := range jobs {
				scopes := scopesOf[strings.ToLower(request.ID)]
				key := metadataKey(request, scopes)
				byScope, cached := map[int]feed.PackageMetadata(nil), false
				if r.bulk != nil {
					byScope, cached = r.bulk.cachedMetadata(snapshot, key)
				}
				if !cached {
					byScope = feed.FetchScopedPackageMetadata(ctx, services, snapshot.SourceMapping, request.ID, scopes)
					if !request.Unaudited {
						byScope = feed.AuditScopedMetadata(ctx, snapshot.SourceMapping, byScope)
					}
					if r.bulk != nil && ctx.Err() == nil {
						r.bulk.keepMetadata(snapshot, key, byScope)
					}
				}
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

	var packageWarnings []string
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
				switch {
				case len(metadata.Failures) > 0 && sources.covers(metadata.Failures):
					// The sources' own lines say why, once.
					warn("metadata for %s unavailable: %s failed", id, failureSources(metadata.Failures))
				case len(metadata.Failures) > 0:
					// The source answered others; this package failed.
					warn("metadata for %s unavailable: %s", id, nugetSourceProblem(metadata.Failures[0].Source, metadata.Failures[0].Err))
				default:
					warn("metadata for %s unavailable: %v", id, metadata.Err)
				}
			case len(metadata.Failures) > 0:
				sourceFailed = false
				result.incomplete = true
				for _, failure := range metadata.Failures {
					sources.mayLack(failure.Source, id)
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
		packageWarnings = append(packageWarnings, warnings...)
	}
	// Vulnerability data is downloaded once per source, so its failure is
	// reported once, with the source's other failures. An audit source
	// without data is NuGet's warning NU1905; a failed download (NU1900)
	// leaves vulnerabilities unchecked.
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
					packageWarnings = append(packageWarnings, fmt.Sprintf("audit source %s provides no vulnerability data", failure.Source))
					continue
				}
				result.incomplete = true
				sources.unaudited(failure.Source, failure.Err)
			}
		}
	}
	result.warnings = append(sources.lines(), packageWarnings...)
	return result
}

// failureSources is "source company", or "sources company, tools".
func failureSources(failures []feed.SourceFailure) string {
	var names []string
	for _, failure := range failures {
		if !slices.Contains(names, failure.Source) {
			names = append(names, failure.Source)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "source " + names[0]
	}
	return "sources " + strings.Join(names, ", ")
}

// sourceReport gathers what each failed NuGet source cost a command, so
// the command warns once for each source: what happened, in the TUI's
// words (sourceProblem), what it left incomplete, and the next step:
//
//	source company did not answer: 2 packages may lack newer versions, vulnerabilities not checked
//	source company wants credentials, and none were found for it; add credentials for it to NuGet.Config, or install a credential provider
type sourceReport struct {
	order   []string
	sources map[string]*sourceReportEntry
}

type sourceReportEntry struct {
	err       error
	whole     bool     // it failed for every package (failed)
	lacking   []string // packages that may lack newer versions
	unaudited bool     // its vulnerability data was not read
}

func newSourceReport() *sourceReport {
	return &sourceReport{sources: map[string]*sourceReportEntry{}}
}

func (r *sourceReport) entry(name string, err error) *sourceReportEntry {
	e := r.sources[name]
	if e == nil {
		e = &sourceReportEntry{err: err}
		r.sources[name] = e
		r.order = append(r.order, name)
	}
	if e.err == nil {
		e.err = err
	}
	return e
}

// failed records a source that failed for the whole command, as one whose
// service index could not be read does.
func (r *sourceReport) failed(name string, err error) { r.entry(name, err).whole = true }

// covers reports whether every one of failures is a source that failed for
// the whole command.
func (r *sourceReport) covers(failures []feed.SourceFailure) bool {
	for _, failure := range failures {
		if e := r.sources[failure.Source]; e == nil || !e.whole {
			return false
		}
	}
	return true
}

func (r *sourceReport) mayLack(name, packageID string) {
	e := r.entry(name, nil)
	if !slices.Contains(e.lacking, strings.ToLower(packageID)) {
		e.lacking = append(e.lacking, strings.ToLower(packageID))
	}
}

func (r *sourceReport) unaudited(name string, err error) {
	r.entry(name, err).unaudited = true
}

// lines are the warnings, one for each source, in the order they failed.
func (r *sourceReport) lines() []string {
	var out []string
	for _, name := range r.order {
		e := r.sources[name]
		line := "source " + name + " failed"
		raw := ""
		if e.err != nil {
			raw = e.err.Error()
			line = nugetSourceProblem(name, e.err)
		}
		var costs []string
		if n := len(e.lacking); n > 0 {
			costs = append(costs, plural(n, "package")+" may lack newer versions")
		}
		if e.unaudited {
			costs = append(costs, "vulnerabilities not checked")
		}
		if len(costs) > 0 {
			line += ": " + strings.Join(costs, ", ")
		}
		if hint := sourceHint(raw); hint != "" {
			line += "; " + hint
		}
		out = append(out, line)
	}
	return out
}

// nugetSourceProblem is a NuGet source's failure in the TUI's words:
// "source company did not answer", or "source company failed: …" with the
// error itself when sourceProblem cannot read it.
func nugetSourceProblem(name string, err error) string {
	raw := err.Error()
	if worded := sourceProblem(name, raw); worded != raw {
		return "source " + worded
	}
	return "source " + name + " failed: " + raw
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
// A row without metadata gets metadataError, and one whose vulnerability
// data failed advisoryError. The warnings name the versions in use that
// no source lists, as the TUI's "? 9.9.9 not listed" does.
func assessListRows(rows []cliPackageRow, snapshot *workspaceSnapshot, metadata cliMetadata, policy UpdateTarget) []string {
	var warnings []string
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
		fetched := metadata.forProject(row.Package, row.ProjectPath)
		info := fetched.Info
		if info == nil {
			if fetched.Err != nil {
				row.MetadataError = stringPtr(logging.RedactCredentials(rowMetadataProblem(fetched)))
			}
			continue
		}
		if problem := rowAuditProblem(fetched.AuditFailures); problem != "" {
			row.AdvisoryError = stringPtr(logging.RedactCredentials(problem))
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
		var limits moveLimits
		if project := projects[row.ProjectPath]; project != nil && row.Direct {
			// An installed package whose dependency range caps the move
			// keeps the target below it, as update --all writes it.
			limits = caps.limitsOn(versionConsumers(snapshot, project, row.Package), row.Package, policy)
		}
		assessment := assessPackageCapped(info, []msbuild.PackageReference{ref}, frameworks, policy, limits)
		if project := projects[row.ProjectPath]; project != nil && row.Direct {
			if row.TargetFramework != nil {
				project = nuget.DeclarationViewFor(project, ref, *row.TargetFramework).Project
			}
			if version, linked := linkedChoice(linkedFor(row.Package), project); linked {
				assessment.Target = nil
				if version != "" {
					assessment.Target = listedVersion(info, version)
				}
				if assessment.Target != nil {
					assessment.CandidateCompatibility = compatibilityOf(info, assessment.Target, frameworks)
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
		if notListed(info, ref.Version) {
			warning := fmt.Sprintf("%s %s is not listed by any source", row.Package, ref.Version.String())
			if !slices.Contains(warnings, warning) {
				warnings = append(warnings, warning)
			}
		}
	}
	return warnings
}

// notListed reports a version in use that no source lists while every
// version they list is older, as a mistyped 9.9.9 is: guget can say
// nothing about it (model's Row.Unlisted).
func notListed(info *feed.PackageInfo, inUse nugetversion.SemVer) bool {
	if !inUse.IsValid() || len(info.Versions) == 0 {
		return false
	}
	for _, v := range info.Versions {
		if !inUse.IsNewerThan(v.SemVer) {
			return false
		}
	}
	return true
}

// rowMetadataProblem is metadataError for a row without metadata: the
// failed source in the TUI's words, or the error.
func rowMetadataProblem(metadata feed.PackageMetadata) string {
	if len(metadata.Failures) > 0 {
		return nugetSourceProblem(metadata.Failures[0].Source, metadata.Failures[0].Err)
	}
	return metadata.Err.Error()
}

// rowAuditProblem is advisoryError for a row whose sources' vulnerability
// data failed, or "": an audit source without data is not a failure.
func rowAuditProblem(failures []feed.SourceFailure) string {
	var parts []string
	for _, failure := range failures {
		if !errors.Is(failure.Err, feed.ErrNoVulnerabilityData) {
			parts = append(parts, nugetSourceProblem(failure.Source, failure.Err))
		}
	}
	return strings.Join(parts, "; ")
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
		for framework := range snapshot.frameworksFor(project)[strings.ToLower(installed.Name)] {
			frameworks.Add(framework)
		}
		for framework := range project.TargetFrameworks {
			frameworks.Add(framework)
		}
		if caps == nil {
			caps = newCapReader(snapshot, metadata)
		}
		limits := caps.limitsOn(versionConsumers(snapshot, project, installed.Name), installed.Name, policy)
		return assessPackageCapped(info, []msbuild.PackageReference{installed}, frameworks, policy, limits)
	}
}
