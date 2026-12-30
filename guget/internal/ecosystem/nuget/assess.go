package nuget

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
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

// Assess fetches every package the projects declare once for each source
// scope (the sources and source mapping a project restores with) that one
// of its declarations needs, adds the vulnerability data of each scope's
// audit sources, and gives each declaration the versions its own scope's
// sources supply. A version owned by a file other projects share
// (Directory.Packages.props, an imported props file) must suit every one of
// them, so such a declaration gets the versions every sharer's scope has,
// with Compat against all their target frameworks, as the TUI's NuGet rows
// always did. It emits a package's declarations as soon as that package's
// metadata is in, so a slow package does not hold back the rest.
//
// Answers are cached by package and scope configuration until Refresh, so
// a reload after an edit asks again only about what failed or changed.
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
	// One load reads a failing source's service index once: its metadata
	// and its vulnerability data then fail at once (feed.Run).
	ctx, _ = feed.WithRun(ctx)
	var emitMu sync.Mutex
	send := func(project, dep int, assessment ecosystem.Assessment) {
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(project, dep, assessment)
	}
	parsed := make([]*msbuild.ParsedProject, len(projects))
	for i, project := range projects {
		p, err := a.parsedProject(project)
		if err != nil {
			for j := range project.Dependencies {
				send(i, j, ecosystem.Assessment{Err: err.Error()})
			}
			continue
		}
		parsed[i] = p
	}
	workspace, graph, sources, err := a.workspaceFor(parsed)
	if err != nil {
		for i, project := range projects {
			if parsed[i] == nil {
				continue
			}
			for j := range project.Dependencies {
				send(i, j, ecosystem.Assessment{Err: "NuGet configuration: " + err.Error()})
			}
		}
		return
	}
	services := a.servicesFor(sources.Sources)

	// Each package is fetched once, for the scopes of every declaration of
	// it.
	type use struct {
		project, dep int
		sharers      []*msbuild.ParsedProject
		scopes       []int
	}
	type request struct {
		id     string
		uses   []use
		scopes []int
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
			sharers := a.sharers(graph, workspace, parsed[i], project, dep)
			paths := make([]string, len(sharers))
			for k, sharer := range sharers {
				paths[k] = sharer.FilePath
			}
			scopes := sources.Mapping.ScopesForPaths(paths...)
			r.uses = append(r.uses, use{i, j, sharers, scopes})
			for _, scope := range scopes {
				if !slices.Contains(r.scopes, scope) {
					r.scopes = append(r.scopes, scope)
				}
			}
		}
	}

	// Sixteen packages at a time; each may fetch its registration pages in
	// parallel too.
	var wg sync.WaitGroup
	jobs := make(chan *request)
	for range min(16, len(order)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				emitAll := func(byScope map[int]feed.PackageMetadata, pending bool) {
					shared := make(map[*feed.PackageInfo][]ecosystem.PublishedVersion)
					for _, u := range r.uses {
						metadata := feed.IntersectScopedMetadata(u.scopes, byScope)
						dep := projects[u.project].Dependencies[u.dep]
						a.remember(projects[u.project], dep.Name, metadata)
						restored := restoredRequest(parsed[u.project], dep)
						if restored != "" {
							dep.Spec = restored
						}
						out := assessment(metadata, u.sharers, dep, sources.Sources, shared)
						if at := nugetversion.RequestedVersion(restored); at.IsValid() && out.Err == "" {
							out.Resolved = at.String()
						}
						out.AdvisoriesPending = pending && out.Err == ""
						send(u.project, u.dep, out)
					}
				}
				// The versions go out as soon as they arrive: vulnerability
				// data is a download per audit source, which a slow source
				// can hold up.
				byScope := a.scopedMetadata(ctx, services, sources.Mapping, r.id, r.scopes, func(fetched map[int]feed.PackageMetadata) {
					if ctx.Err() == nil {
						emitAll(fetched, true)
					}
				})
				if ctx.Err() != nil {
					continue
				}
				emitAll(byScope, false)
			}
		}()
	}
	for _, key := range order {
		jobs <- requests[key]
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() == nil {
		// The rows ask for the references u keeps back next, on the event
		// loop; work them out here.
		a.companionState(false)
	}
}

// workspaceFor is the workspace the projects belong to, with its graph and
// its source configuration: the last Load's, or when a project is not from it
// (a caller that parsed it itself), the projects alone, without a graph.
func (a *Adapter) workspaceFor(parsed []*msbuild.ParsedProject) ([]*msbuild.ParsedProject, *ProjectGraph, nugetconfig.Workspace, error) {
	a.mu.Lock()
	workspace, graph, sources, err := a.workspace, a.graph, a.sources, a.sourcesErr
	known := make(map[*msbuild.ParsedProject]bool, len(a.parsed))
	for _, p := range a.parsed {
		known[p] = true
	}
	a.mu.Unlock()
	for _, p := range parsed {
		if p != nil && !known[p] {
			var own []*msbuild.ParsedProject
			for _, q := range parsed {
				if q != nil && !strings.EqualFold(filepath.Ext(q.FilePath), ".props") {
					own = append(own, q)
				}
			}
			sources, err := resolveSources(own)
			return own, nil, sources, err
		}
	}
	return workspace, graph, sources, err
}

// sharersOf are the projects whose version of dep is the one the
// declaration sets, each as the target frameworks that read it there see it
// (readersOf): the project alone when the version is its own; every
// workspace project taking the package's version from the same place when
// its file is shared; for an imported file's own declaration, the projects
// that take that package's version from it, or that it pins the package
// for (PinConsumers), or else those that import it.
func sharersOf(workspace []*msbuild.ParsedProject, p *msbuild.ParsedProject, project ecosystem.Project, dep ecosystem.Dependency) []*msbuild.ParsedProject {
	return sharersKnowing(map[string][]*msbuild.ParsedProject{}, workspace, p, project, dep)
}

// sharersKnowing is sharersOf. The projects of a shared entry all have the
// same sharers, each with itself first: known keeps them by entry, for the
// next project of workspace that is asked about.
func sharersKnowing(known map[string][]*msbuild.ParsedProject, workspace []*msbuild.ParsedProject, p *msbuild.ParsedProject, project ecosystem.Project, dep ecosystem.Dependency) []*msbuild.ParsedProject {
	if InPackagesConfig(dep) {
		return []*msbuild.ParsedProject{p}
	}
	frameworks := declarationFrameworks(p, dep)
	if project.Imported {
		var out []*msbuild.ParsedProject
		for _, consumer := range workspace {
			if ReferencesPackage(consumer, dep.Name) && sameFile(consumer.SourceFileForPackage(dep.Name), project.Manifest) {
				out = append(out, consumer)
			}
		}
		if readers := readersOf(out, dep.Name, siteKeys(p, groupSites(p, dep.Name, frameworks))); len(readers) > 0 {
			out = readers
		}
		if len(out) == 0 {
			out = PinConsumers(workspace, project.Manifest, dep.Name)
		}
		if len(out) == 0 {
			out = consumersOf(workspace, project.Manifest)
		}
		if len(out) == 0 {
			out = []*msbuild.ParsedProject{p}
		}
		return out
	}
	if dep.Role == ecosystem.RoleDownload || sameFile(dep.VersionOwner, p.FilePath) {
		// A declaration only some frameworks read is assessed for those.
		if frameworks == nil {
			frameworks = onlyFrameworks(p, dep.Name)
		}
		return []*msbuild.ParsedProject{withFrameworks(p, frameworks)}
	}
	sites := siteKeys(p, groupSites(p, dep.Name, frameworks))
	key := strings.Join(append(slices.Sorted(maps.Keys(sites)), PackageOwner(p, dep.Name), strings.ToLower(dep.Name)), "\x01")
	readers, ok := known[key]
	if !ok {
		affected := AffectedProjects(workspace, []*msbuild.ParsedProject{p}, dep.Name)
		if !slices.Contains(affected, p) {
			affected = append([]*msbuild.ParsedProject{p}, affected...)
		}
		readers = readersOf(affected, dep.Name, sites)
		known[key] = readers
	}
	out := make([]*msbuild.ParsedProject, 0, len(readers))
	for _, own := range []bool{true, false} {
		for _, reader := range readers {
			if (reader.FilePath == p.FilePath) == own {
				out = append(out, reader)
			}
		}
	}
	return out
}

// readersOf are those of projects that read packageID's version from one of
// the places in sites (siteKeys), each limited to the target frameworks that
// do. A declaration written in several places moves them all at once, so its
// other places count too, for every project. A project with no place written,
// whose version guget cannot follow, is kept whole.
func readersOf(projects []*msbuild.ParsedProject, packageID string, sites map[string]bool) []*msbuild.ParsedProject {
	if len(sites) == 0 {
		return projects
	}
	groups := make([][]versionGroup, len(projects))
	keys := make([][]map[string]bool, len(projects))
	reads := make([][]bool, len(projects))
	for i, p := range projects {
		groups[i] = versionGroups(p, packageID)
		reads[i] = make([]bool, len(groups[i]))
		for _, group := range groups[i] {
			keys[i] = append(keys[i], siteKeys(p, group.Sites))
		}
	}
	for grown := true; grown; {
		grown = false
		for i := range projects {
			for g, own := range keys[i] {
				if reads[i][g] || !sharesKey(own, sites) {
					continue
				}
				reads[i][g], grown = true, true
				for key := range own {
					sites[key] = true
				}
			}
		}
	}
	var out []*msbuild.ParsedProject
	for i, p := range projects {
		switch {
		case len(groups[i]) == 0:
			out = append(out, p)
		case len(groups[i]) == 1 && reads[i][0]:
			out = append(out, withFrameworks(p, onlyFrameworks(p, packageID)))
		case slices.Contains(reads[i], true):
			var frameworks []string
			for g, group := range groups[i] {
				if reads[i][g] {
					frameworks = append(frameworks, group.Frameworks...)
				}
			}
			out = append(out, withFrameworks(p, frameworks))
		}
	}
	return out
}

// siteKeys tell the places versions are written in p apart from those of
// other projects, which may spell the path of a file they share otherwise.
func siteKeys(p *msbuild.ParsedProject, sites []msbuild.VersionSite) map[string]bool {
	keys := make(map[string]bool, len(sites))
	for _, site := range sites {
		at := site.Site
		if identity := p.PackageOwnerIdentities[at.File]; identity != "" {
			at.File = identity
		}
		at.File = OwnerKey(filepath.Clean(at.File))
		keys[at.Key()] = true
	}
	return keys
}

func sharesKey(a, b map[string]bool) bool {
	for key := range a {
		if b[key] {
			return true
		}
	}
	return false
}

// sourcesKey identifies a source list, credentials only hashed.
func sourcesKey(sources []nugetconfig.Source) string {
	var b strings.Builder
	for _, source := range sources {
		fmt.Fprintf(&b, "%s\x00%s\x00%x\x01", source.Name, source.URL, sha256.Sum256([]byte(source.Username+"\x00"+source.Password)))
	}
	return b.String()
}

// servicesFor are the metadata services for sources: the ones already
// made while the sources are the same, so their service indexes, and
// sources that failed, are read once.
func (a *Adapter) servicesFor(sources []nugetconfig.Source) []*feed.NugetService {
	key := sourcesKey(sources)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.services == nil || a.servicesKey != key {
		a.services, a.servicesKey = metadataServices(sources), key
		a.metadata, a.flights, a.dependencies, a.dependenciesAsked = nil, nil, nil, nil
		a.metadataGen++
	}
	return a.services
}

// metadataKey is the cache key of packageID's metadata for scope.
func metadataKey(mapping *nugetconfig.PackageSourceMapping, packageID string, scope int) string {
	key := mapping.ScopeKey(scope)
	if scope == nugetconfig.WorkspaceScope {
		key = "workspace\x00" + mapping.Signature()
	}
	return strings.ToLower(packageID) + "\x00" + key
}

// metadataFlight is one scopedMetadata fetch on its way, which a call for
// the same package and scope waits for instead of fetching too.
type metadataFlight struct {
	// fetched is closed once unaudited holds the fetch's answers, before
	// their audit; done once result holds the audited ones and the flight
	// is no longer listed. Both maps stay nil when the fetch's context
	// ended first.
	fetched, done chan struct{}
	unaudited     map[int]feed.PackageMetadata
	result        map[int]feed.PackageMetadata
}

// scopedMetadata is packageID's audited metadata for each scope, from the
// cache where an earlier answer is kept, fetched for the rest. Complete
// answers are kept; one with a failed source is asked again next time.
// A scope another call is fetching gets that call's answer.
//
// unaudited, when not nil, is told the fetched metadata before its audit
// and the look at the sources' upstreams start, when either has a server
// to ask.
func (a *Adapter) scopedMetadata(ctx context.Context, services []*feed.NugetService, mapping *nugetconfig.PackageSourceMapping, packageID string, scopes []int, unaudited func(map[int]feed.PackageMetadata)) map[int]feed.PackageMetadata {
	byScope := make(map[int]feed.PackageMetadata, len(scopes))
	var missing []int
	joined := make(map[int]*metadataFlight)
	a.mu.Lock()
	for _, scope := range scopes {
		key := metadataKey(mapping, packageID, scope)
		if metadata, ok := a.metadata[key]; ok {
			byScope[scope] = metadata
		} else if f := a.flights[key]; f != nil {
			joined[scope] = f
		} else {
			missing = append(missing, scope)
		}
	}
	var own *metadataFlight
	if len(missing) > 0 {
		own = &metadataFlight{fetched: make(chan struct{}), done: make(chan struct{})}
		if a.flights == nil {
			a.flights = make(map[string]*metadataFlight)
		}
		for _, scope := range missing {
			a.flights[metadataKey(mapping, packageID, scope)] = own
		}
	}
	a.mu.Unlock()
	if len(missing) == 0 && len(joined) == 0 {
		return byScope
	}
	// release lets the calls waiting for own go as soon as its answer is
	// kept, before this call waits for the ones it joined.
	release := func() {}
	if own != nil {
		var once sync.Once
		release = func() {
			once.Do(func() {
				a.mu.Lock()
				for _, scope := range missing {
					if key := metadataKey(mapping, packageID, scope); a.flights[key] == own {
						delete(a.flights, key)
					}
				}
				a.mu.Unlock()
				select {
				case <-own.fetched:
				default:
					close(own.fetched)
				}
				close(own.done)
			})
		}
		defer release()
	}
	var fetched map[int]feed.PackageMetadata
	if own != nil {
		fetched = feed.FetchScopedPackageMetadata(ctx, services, mapping, packageID, missing)
		if ctx.Err() == nil {
			own.unaudited = fetched
		}
		close(own.fetched)
	}
	// A scope whose fetch ended without an answer is fetched here after all.
	var retry []int
	others := make(map[int]feed.PackageMetadata, len(joined))
	for scope, f := range joined {
		select {
		case <-ctx.Done():
			return byScope
		case <-f.fetched:
		}
		if metadata, ok := f.unaudited[scope]; ok {
			others[scope] = metadata
		} else {
			retry = append(retry, scope)
		}
	}
	if ctx.Err() != nil {
		return byScope
	}
	if unaudited != nil && (audits(mapping, fetched) || audits(mapping, others) || feed.HasUpstreams(services)) {
		partial := make(map[int]feed.PackageMetadata, len(byScope)+len(fetched)+len(others))
		for _, part := range []map[int]feed.PackageMetadata{byScope, fetched, others} {
			for scope, metadata := range part {
				partial[scope] = metadata
			}
		}
		unaudited(partial)
	}
	if own != nil {
		// An upstream's newer versions are asked for while the audit runs.
		var upstream map[int]feed.PackageMetadata
		done := make(chan struct{})
		go func() {
			defer close(done)
			upstream = feed.AddUnserved(ctx, services, mapping, packageID, fetched)
		}()
		audited := feed.AuditScopedMetadata(ctx, mapping, fetched)
		<-done
		fetched = make(map[int]feed.PackageMetadata, len(audited))
		for scope, metadata := range audited {
			metadata.Unserved = upstream[scope].Unserved
			fetched[scope] = metadata
		}
		if ctx.Err() != nil {
			return byScope
		}
		a.mu.Lock()
		for scope, metadata := range fetched {
			byScope[scope] = metadata
			if metadata.Info != nil && len(metadata.Failures) == 0 && len(metadata.AuditFailures) == 0 {
				if a.metadata == nil {
					a.metadata = make(map[string]feed.PackageMetadata)
				}
				a.metadata[metadataKey(mapping, packageID, scope)] = metadata
				a.metadataGen++
			}
		}
		a.mu.Unlock()
		own.result = fetched
		release()
	}
	for scope, f := range joined {
		select {
		case <-ctx.Done():
			return byScope
		case <-f.done:
		}
		if slices.Contains(retry, scope) {
			continue
		}
		if metadata, ok := f.result[scope]; ok {
			byScope[scope] = metadata
		} else {
			retry = append(retry, scope)
		}
	}
	if len(retry) > 0 {
		slices.Sort(retry)
		for scope, metadata := range a.scopedMetadata(ctx, services, mapping, packageID, retry, nil) {
			byScope[scope] = metadata
		}
	}
	return byScope
}

// audits reports whether AuditScopedMetadata has a source to ask for any
// of fetched.
func audits(mapping *nugetconfig.PackageSourceMapping, fetched map[int]feed.PackageMetadata) bool {
	for scope, metadata := range fetched {
		if metadata.Info != nil && len(mapping.VulnerabilitySources(scope)) > 0 {
			return true
		}
	}
	return false
}

// cachedMetadata is packageID's metadata for scopes when every scope's is
// cached, without asking any source.
func (a *Adapter) cachedMetadata(mapping *nugetconfig.PackageSourceMapping, packageID string, scopes []int) (feed.PackageMetadata, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	byScope := make(map[int]feed.PackageMetadata, len(scopes))
	for _, scope := range scopes {
		key := metadataKey(mapping, packageID, scope)
		metadata, ok := a.metadata[key]
		if !ok {
			metadata, ok = a.dependencies[key]
		}
		if !ok {
			return feed.PackageMetadata{}, false
		}
		byScope[scope] = metadata
	}
	return feed.IntersectScopedMetadata(scopes, byScope), true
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

// assessment is what metadata says about dep for the projects sharing
// its version. shared keeps one version list (without Compat) per
// PackageInfo, so declarations that got the same metadata share the
// version strings and dependency lists.
func assessment(metadata feed.PackageMetadata, sharers []*msbuild.ParsedProject, dep ecosystem.Dependency, sources []nugetconfig.Source, shared map[*feed.PackageInfo][]ecosystem.PublishedVersion) ecosystem.Assessment {
	var out ecosystem.Assessment
	out.AdvisoryErr = auditProblem(metadata.AuditFailures)
	info := metadata.Info
	if info == nil {
		err := metadata.Err
		if err == nil {
			err = feed.ErrPackageNotFound
		}
		out.Err = err.Error()
		// The sources that failed, so the failure names them rather than
		// whichever source a project lists first.
		var names []string
		for _, failure := range metadata.Failures {
			names = append(names, failure.Source)
		}
		if len(names) > 0 {
			out.Source = sourceURL(sources, names[0])
			out.SourceName = strings.Join(names, ", ")
		}
		return out
	}
	out.Source = sourceURL(sources, metadata.Source)
	out.SourceName = metadata.Source
	base, ok := shared[info]
	if !ok {
		base = publishedVersions(info)
		shared[info] = base
	}
	targets := set.New[framework.TargetFramework]()
	for _, sharer := range sharers {
		for target := range sharer.TargetFrameworks {
			targets.Add(target)
		}
	}
	reports := func(v feed.PackageVulnerability) bool {
		// What restore reports for a project: its NuGetAudit,
		// NuGetAuditLevel and NuGetAuditSuppress apply. A shared version
		// is reported when any project using it reports it.
		for _, sharer := range sharers {
			if sharer.Audit.Reports(int(v.Severity), v.AdvisoryURL) {
				return true
			}
		}
		return false
	}
	out.Versions = withCompat(base, info, targets)
	out.Unserved = unservedVersions(metadata)
	out.Unanswered = unansweredSources(metadata)
	for i, v := range info.Versions {
		for _, vulnerability := range v.Vulnerabilities {
			if reports(vulnerability) {
				out.Versions[i].Advisories = append(out.Versions[i].Advisories, advisory(vulnerability))
			}
		}
	}

	installed := nugetversion.RequestedVersion(dep.Spec)
	if dep.Role == ecosystem.RoleTransitive {
		// A package the project resolves but does not declare has no spec;
		// restore chose its version.
		installed = nugetversion.RequestedVersion(dep.Resolved)
	}
	if !installed.IsValid() {
		if resolved, ok := feed.ResolveRequestedVersion(dep.Spec, info.Versions); ok {
			installed = resolved
			out.Resolved = resolved.String()
		}
	}
	if !installed.IsValid() {
		return out
	}
	for i, v := range info.Versions {
		if !v.SemVer.Equal(installed) {
			continue
		}
		if v.Deprecation != nil {
			out.Deprecated = deprecationText(v.Deprecation)
		}
		out.Advisories = out.Versions[i].Advisories
		break
	}
	return out
}

// advisory is a NuGet vulnerability as the contract reports one.
func advisory(v feed.PackageVulnerability) ecosystem.Advisory {
	return ecosystem.Advisory{
		ID:       v.AdvisoryID(),
		Aliases:  []string{},
		Severity: v.SeverityLabel(),
		URL:      v.AdvisoryURL,
	}
}

// unansweredSources lists the sources that failed for a package another
// source answered for.
func unansweredSources(metadata feed.PackageMetadata) []ecosystem.SourceProblem {
	var out []ecosystem.SourceProblem
	for _, f := range metadata.Failures {
		out = append(out, ecosystem.SourceProblem{Source: f.Source, Err: f.Err.Error()})
	}
	return out
}

// unservedVersions lists what an upstream has and the source does not.
func unservedVersions(metadata feed.PackageMetadata) []ecosystem.UnservedVersion {
	var out []ecosystem.UnservedVersion
	for _, v := range metadata.Unserved {
		out = append(out, ecosystem.UnservedVersion{Version: v.SemVer.String(), Published: v.Published, Prerelease: v.SemVer.IsPreRelease(), Registry: v.Registry})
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
		for _, target := range v.Frameworks {
			versions[i].Platforms = append(versions[i].Platforms, target.String())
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
		versions[i].Compat = Compatibility(info.CompatibilityAt(i, targets))
		if versions[i].Compat == ecosystem.Dropped {
			versions[i].DroppedFor = info.DroppedTargets(i, targets)
			if !versions[i].Unlisted {
				versions[i].Reason = "no " + strings.Join(versions[i].DroppedFor, " or ") + " build"
			}
		}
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
	case framework.FrameworkDropped:
		return ecosystem.Dropped
	case framework.FrameworkUnknown:
		return ecosystem.Unchecked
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

// deprecationText is a deprecation's message, or its reasons, followed by
// the alternate package the feed names when the message does not already
// name it.
func deprecationText(d *feed.PackageDeprecation) string {
	text := "deprecated"
	switch {
	case d.Message != "":
		text = d.Message
	case len(d.Reasons) > 0:
		text = strings.Join(d.Reasons, ", ")
	}
	if alternate := d.AlternatePackageID; alternate != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(alternate)) {
		text = strings.TrimSuffix(text, ".") + "; use " + alternate + " instead"
	}
	return text
}

// auditProblem reports vulnerability data that could not be downloaded.
// An audit source that has none is NuGet's warning NU1905, not a failure.
func auditProblem(failures []feed.SourceFailure) string {
	var parts []string
	for _, failure := range failures {
		if errors.Is(failure.Err, feed.ErrNoVulnerabilityData) {
			continue
		}
		parts = append(parts, fmt.Sprintf("source %s failed: %v", failure.Source, failure.Err))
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
