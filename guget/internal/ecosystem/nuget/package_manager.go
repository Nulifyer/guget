package nuget

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/set"
)

// scope is one project's source configuration: its scope indexes in the
// workspace view of the sources (an imported file's are those of the
// projects using it), and the services for its HTTP sources.
type scope struct {
	adapter  *Adapter
	project  *msbuild.ParsedProject
	sources  nugetconfig.Workspace
	index    int
	scopes   []int
	services []*feed.NugetService
	// frameworks are the target frameworks versions are compared with.
	frameworks set.Set[framework.TargetFramework]
}

// scopeOf resolves project's own source configuration, from the last Load
// when the project is one of its. It fails when the configuration cannot
// be read, so no package name is sent to a source the project's mapping
// would not allow.
func (a *Adapter) scopeOf(project ecosystem.Project) (scope, error) {
	parsed, err := a.parsedProject(project)
	if err != nil {
		return scope{}, err
	}
	workspace, _, sources, err := a.workspaceFor([]*msbuild.ParsedProject{parsed})
	if err != nil {
		return scope{}, fmt.Errorf("NuGet configuration: %w", err)
	}
	users := []*msbuild.ParsedProject{parsed}
	if project.Imported {
		if consumers := consumersOf(workspace, project.Manifest); len(consumers) > 0 {
			users = consumers
		}
	}
	paths := make([]string, len(users))
	frameworks := set.New[framework.TargetFramework]()
	for i, user := range users {
		paths[i] = user.FilePath
		for target := range user.TargetFrameworks {
			frameworks.Add(target)
		}
	}
	scopes := sources.Mapping.ScopesForPaths(paths...)
	return scope{
		adapter:    a,
		project:    parsed,
		sources:    sources,
		index:      scopes[0],
		scopes:     scopes,
		services:   a.servicesFor(sources.Sources),
		frameworks: frameworks,
	}, nil
}

// metadata is name's metadata from the sources the project may get it
// from, from the adapter's cache when Assess already fetched it.
func (s scope) metadata(ctx context.Context, name string) feed.PackageMetadata {
	return feed.IntersectScopedMetadata(s.scopes, s.adapter.scopedMetadata(ctx, s.services, s.sources.Mapping, name, s.scopes, nil))
}

// Search asks every HTTP source the project restores from, in parallel,
// and merges the results by package ID in source order. The query is the
// user's text, not a declared package, so package source mapping, which
// maps package IDs, does not limit which sources hear it, as dotnet
// package search does not; except that a query the mapping sends to
// private sources alone, which names a private package, is not sent to
// nuget.org (SearchServices).
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	return a.SearchPrerelease(ctx, project, query, limit, false)
}

var _ ecosystem.PrereleaseSearcher = (*Adapter)(nil)

// SearchPrerelease is Search with prereleases when prerelease is set. Each
// source the project may use is asked, except nuget.org for a query that
// names a privately mapped package (SearchServices), and a result is kept
// only when package source mapping lets the source that found it supply
// that package to the project. A package found on two sources is listed
// for each.
func (a *Adapter) SearchPrerelease(ctx context.Context, project ecosystem.Project, query string, limit int, prerelease bool) ([]ecosystem.SearchResult, error) {
	var answers [][]ecosystem.SearchResult
	var errs []error
	err := a.searchEach(ctx, project, query, limit, prerelease, func(services []*feed.NugetService) {
		answers, errs = make([][]ecosystem.SearchResult, len(services)), make([]error, len(services))
	}, nil, func(i int, results []ecosystem.SearchResult, err error) {
		answers[i], errs[i] = results, err
	})
	if err != nil {
		return nil, err
	}
	var results []ecosystem.SearchResult
	seen := make(map[string]bool)
	for _, answer := range answers {
		for _, r := range answer {
			// Two source keys can name one URL: list its package once.
			key := strings.ToLower(r.Name) + "\x00" + r.Source
			if !seen[key] {
				seen[key] = true
				results = append(results, r)
			}
		}
	}
	if len(results) == 0 {
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

var _ ecosystem.StreamingSearcher = (*Adapter)(nil)

// SearchStream is SearchPrerelease reporting each source's results as it
// answers (ecosystem.StreamingSearcher). Each report keeps at most limit
// results of its source; nothing caps them all.
func (a *Adapter) SearchStream(ctx context.Context, project ecosystem.Project, query string, limit int, prerelease bool, report func(ecosystem.SearchProgress)) {
	var asked []ecosystem.Registry
	var answered []bool
	pending := func() []ecosystem.Registry {
		var out []ecosystem.Registry
		for i, r := range asked {
			if !answered[i] {
				out = append(out, r)
			}
		}
		return out
	}
	err := a.searchEach(ctx, project, query, limit, prerelease, func(services []*feed.NugetService) {
		for _, service := range services {
			asked = append(asked, ecosystem.Registry{Name: service.SourceName(), URL: service.SourceURL(), Public: PublicSearchSource(service.SourceName(), service.SourceURL())})
		}
		answered = make([]bool, len(services))
		report(ecosystem.SearchProgress{Pending: pending()})
	}, func(i int, results []ecosystem.SearchResult) {
		report(ecosystem.SearchProgress{Source: asked[i], Results: results, Pending: pending()})
	}, func(i int, results []ecosystem.SearchResult, err error) {
		answered[i] = true
		report(ecosystem.SearchProgress{Source: asked[i], Results: results, Err: err, Pending: pending()})
	})
	if err != nil {
		report(ecosystem.SearchProgress{Err: err})
	}
}

// searchEach asks every source a search of query asks (SearchServices), all
// at once. It calls asking with those sources, then answered, one call at
// a time, as each answers: i is the source's place among them, and results
// the packages it found that package source mapping lets it supply, each
// once. found, when not nil, hears what a source that has not answered yet
// found so far (feed.NugetService.SearchProgressContext), in the same turn.
func (a *Adapter) searchEach(ctx context.Context, project ecosystem.Project, query string, limit int, prerelease bool, asking func([]*feed.NugetService), found func(i int, results []ecosystem.SearchResult), answered func(i int, results []ecosystem.SearchResult, err error)) error {
	s, err := a.scopeOf(project)
	if err != nil {
		return err
	}
	if len(s.services) == 0 {
		return errors.New("no HTTP NuGet source to search")
	}
	allows := func(service *feed.NugetService, id string) bool {
		return len(nugetconfig.EligibleServices(s.sources.Mapping, []*feed.NugetService{service}, s.index, id)) > 0
	}
	services := SearchServices(s.services, query, allows)
	asking(services)
	opts := feed.SearchOptions{Take: limit, Prerelease: prerelease, PrivateQuery: s.sources.Mapping.Names(s.index, query)}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, service := range services {
		wg.Add(1)
		go func() {
			defer wg.Done()
			convert := func(answer []feed.SearchResult) []ecosystem.SearchResult {
				var results []ecosystem.SearchResult
				seen := make(map[string]bool)
				for _, r := range answer {
					key := strings.ToLower(r.ID)
					if seen[key] || !allows(service, r.ID) {
						continue
					}
					seen[key] = true
					result := ecosystem.SearchResult{Name: r.ID, Description: r.Description, Latest: r.Version, Source: service.SourceURL(), SourceName: service.SourceName(), Unconfirmed: r.Unconfirmed}
					if r.TotalDownloads != nil {
						result.Downloads = *r.TotalDownloads
					}
					results = append(results, result)
				}
				return results
			}
			var progress func([]feed.SearchResult)
			if found != nil {
				progress = func(answer []feed.SearchResult) {
					results := convert(answer)
					mu.Lock()
					defer mu.Unlock()
					found(i, results)
				}
			}
			answer, err := service.SearchProgressContext(ctx, query, opts, progress)
			results := convert(answer)
			mu.Lock()
			defer mu.Unlock()
			answered(i, results, err)
		}()
	}
	wg.Wait()
	return nil
}

var _ ecosystem.SourceGate = (*Adapter)(nil)

// MaySupply reports whether source is one of the project's sources and
// package source mapping lets it supply name: for an imported file, to
// every project that uses the file.
func (a *Adapter) MaySupply(project ecosystem.Project, source, name string) bool {
	s, err := a.scopeOf(project)
	if err != nil {
		return false
	}
	for _, index := range s.scopes {
		found := false
		for _, service := range nugetconfig.EligibleServices(s.sources.Mapping, s.services, index, name) {
			if sameSourceURL(service.SourceURL(), source) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// sameSourceURL compares two source URLs as NuGet configuration spells
// them: without case, and with or without a trailing slash.
func sameSourceURL(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/"))
}

// Package is what the sources the project may get name from say about it.
// Unlisted versions are among Versions, marked so: a reference can name one,
// but nothing chooses it. Each version's Compat is against the project's
// frameworks.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	metadata := s.metadata(ctx, name)
	a.remember(project, name, metadata)
	info := metadata.Info
	if info == nil {
		if metadata.Err != nil {
			return ecosystem.PackageInfo{}, metadata.Err
		}
		return ecosystem.PackageInfo{}, fmt.Errorf("package %q %w", name, feed.ErrPackageNotFound)
	}
	out := ecosystem.PackageInfo{
		Name:        info.ID,
		Description: info.Description,
		Repository:  info.RepositoryURL,
		Homepage:    info.ProjectURL,
		Source:      sourceURL(s.sources.Sources, metadata.Source),
		Versions:    []ecosystem.PublishedVersion{},
		Unserved:    unservedVersions(metadata),
		Unanswered:  unansweredSources(metadata),
	}
	if out.Homepage == out.Repository {
		out.Homepage = ""
	}
	for author := range info.Authors {
		if author = strings.TrimSpace(author); author != "" {
			out.Authors = append(out.Authors, author)
		}
	}
	sort.Strings(out.Authors)
	if info.Deprecated {
		out.Deprecated = info.DeprecationMessage
		if out.Deprecated == "" {
			out.Deprecated = "deprecated"
		}
	}
	out.Versions = withCompat(publishedVersions(info), info, s.frameworks)
	for i, v := range info.Versions {
		for _, vulnerability := range v.Vulnerabilities {
			if s.reports(vulnerability) {
				out.Versions[i].Advisories = append(out.Versions[i].Advisories, advisory(vulnerability))
			}
		}
	}
	return out, nil
}

// reports says whether restore reports a vulnerability for the project,
// under its NuGetAudit settings. An imported file has none of its own, so
// every vulnerability counts.
func (s scope) reports(v feed.PackageVulnerability) bool {
	if strings.EqualFold(filepath.Ext(s.project.FilePath), ".props") {
		return true
	}
	return s.project.Audit.Reports(int(v.Severity), v.AdvisoryURL)
}

// Dependencies are the dependency groups version of name declares, one
// entry per dependency and target framework, the framework as Condition.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil, err
	}
	metadata := s.metadata(ctx, name)
	if metadata.Info == nil {
		if metadata.Err != nil {
			return nil, metadata.Err
		}
		return nil, fmt.Errorf("package %q %w", name, feed.ErrPackageNotFound)
	}
	want := nugetversion.ParseSemVer(version)
	for _, v := range metadata.Info.Versions {
		if v.SemVer.Equal(want) {
			return requires(v.DependencyGroups), nil
		}
	}
	return nil, fmt.Errorf("%s %s is not published by the project's NuGet sources", name, version)
}

// RestoredGraph reads the restored graph from the project's project.assets.json
// (AssetsFile), a file read with no process, so it works offline: every
// package and ProjectReference restore resolved, what requires what, and
// for a project with several target frameworks, which frameworks each is
// in. A ProjectReference is a Local node. Each package's Source is the one
// source package source mapping lets the project get it from, as Load
// gives a declaration's, so a privately mapped package is never labelled
// with a public source. A project without the file is not restored
// (NotRestoredError), and one whose file is out of date is that too, with
// the graph the file has.
func (a *Adapter) RestoredGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	if project.Imported {
		return ecosystem.Graph{}, fmt.Errorf("%s is imported by projects and has no restored graph of its own; select a project", filepath.Base(project.Manifest))
	}
	parsed, err := a.parsedProject(project)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	if parsed.UsesPackagesConfig() {
		return a.configGraph(project, parsed), nil
	}
	path := AssetsFile(parsed)
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return ecosystem.Graph{}, err
		}
		return ecosystem.Graph{}, &NotRestoredError{Problems: fmt.Sprintf("%s is not restored: %s does not exist", parsed.FileName, a.shownPath(project, path))}
	}
	stale := staleAssets(parsed, data)
	graph, err := assetsGraph(project.Manifest, path, data)
	if err == nil {
		a.fillGraphSources(project, &graph)
	}
	if stale != "" {
		return graph, &NotRestoredError{Problems: fmt.Sprintf("the restore of %s is out of date: %s", parsed.FileName, stale)}
	}
	return graph, err
}

// shownPath is path relative to the project's directory when it is under
// it.
func (a *Adapter) shownPath(project ecosystem.Project, path string) string {
	if rel, err := filepath.Rel(filepath.Dir(project.Manifest), path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}

// fillGraphSources gives each package node the source Load would give its
// declaration: the only one package source mapping lets the project use
// for it, or none when several may supply it.
func (a *Adapter) fillGraphSources(project ecosystem.Project, graph *ecosystem.Graph) {
	s, err := a.scopeOf(project)
	if err != nil {
		return
	}
	for i, node := range graph.Nodes {
		if node.Local {
			continue
		}
		graph.Nodes[i].Source, _ = onlySourceFor(s.sources.Mapping, s.sources.Sources, []string{s.project.FilePath}, node.Name)
	}
}

// Registries are the sources the project restores from, nuget.org first,
// with the package patterns its source mapping gives each.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil
	}
	sources, patterns := s.sources.Mapping.ScopeSources(s.index)
	var out []ecosystem.Registry
	for _, source := range sources {
		r := ecosystem.Registry{
			Name:          source.Name,
			URL:           source.URL,
			Scope:         "all",
			Public:        PublicSource(source.URL),
			Authenticated: source.Username != "" || source.Password != "",
			ConfiguredIn:  source.ConfiguredIn,
		}
		if patterns != nil {
			r.Scope = strings.Join(patterns[source.Name], " ")
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Public && !out[j].Public })
	return out
}

// AddPlaces are the files a PackageReference can be added to, as static
// evaluation found them: the project file ("PackageReference"), a
// Directory.Build.props or imported .props file every project under it
// gets, each by its file name. Under central package management the only
// place is Directory.Packages.props, which takes the PackageVersion while
// the project takes the reference. An imported file of its own takes a
// PackageReference, unless it is a central package file, whose projects
// must each reference the package. For a packages.config project see
// configPlaces.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	parsed, err := a.parsedProject(project)
	if err != nil {
		return nil
	}
	if !project.Imported {
		if places := configPlaces(parsed); places != nil {
			return places
		}
	} else {
		a.mu.Lock()
		workspace := a.workspace
		a.mu.Unlock()
		for _, consumer := range workspace {
			if central := ProjectCPMTarget(consumer); central != "" && sameFile(central, project.Manifest) {
				return nil
			}
		}
		return []ecosystem.AddPlace{{File: project.Manifest, Kind: "PackageReference"}}
	}
	targets := addTargets(parsed)
	places := make([]ecosystem.AddPlace, 0, len(targets))
	for _, target := range targets {
		places = append(places, ecosystem.AddPlace{File: target.FilePath, Kind: placeKind(parsed, target), Description: target.Description})
	}
	if len(places) == 0 {
		places = ecosystem.PlacesIn(project.Manifest, "PackageReference")
	}
	return places
}

// addTargets are the places static evaluation found for a new reference:
// only the central package file under central package management.
func addTargets(project *msbuild.ParsedProject) []msbuild.AddTarget {
	if ProjectCPMTarget(project) == "" {
		return project.AddTargets
	}
	var targets []msbuild.AddTarget
	for _, target := range project.AddTargets {
		if target.Kind == msbuild.AddTargetCPM {
			targets = append(targets, target)
		}
	}
	return targets
}

// placeKind names an add target: the project file is "PackageReference",
// any other file its name.
func placeKind(project *msbuild.ParsedProject, target msbuild.AddTarget) string {
	if target.Kind == msbuild.AddTargetProject || sameFile(target.FilePath, project.FilePath) {
		return "PackageReference"
	}
	return filepath.Base(target.FilePath)
}

// AddDependency plans adding name at version in the place kind names
// (AddPlaces; empty is the first): a PackageReference in the project or a
// .props file it imports, and under central package management a
// PackageVersion in Directory.Packages.props with the reference in the
// project. With pending edits the project is evaluated from the files as they
// leave them.
func (a *Adapter) AddDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	update, err := a.AddWarned(ctx, pending, project, name, version, kind)
	return update.Changes, err
}

var _ ecosystem.WarningManager = (*Adapter)(nil)

// AddWarned is AddDependency, with the warnings of an add to a
// packages.config.
func (a *Adapter) AddWarned(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) (ecosystem.Update, error) {
	if !project.Imported {
		parsed, err := a.planReading(project, pending, false)
		if err != nil {
			return ecosystem.Update{}, err
		}
		if addsToConfig(parsed, kind) {
			return a.addConfig(ctx, pending, project, name, version)
		}
	}
	a.noteNewConfig(project.Manifest, false)
	changes, err := a.addReference(ctx, pending, project, name, version, kind)
	return ecosystem.Update{Changes: changes}, err
}

// addReference is AddDependency for a PackageReference.
func (a *Adapter) addReference(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	disk, parsed, err := readOn(pending, project)
	if err != nil {
		return nil, err
	}
	reference, referenced := findReference(parsed, name)
	if _, ok := findReference(disk, name); ok && referenced {
		return nil, fmt.Errorf("%s already references %s", parsed.FileName, name)
	}
	target := MutationTarget{Project: parsed}
	if project.Imported {
		if len(a.AddPlaces(project)) == 0 {
			return nil, fmt.Errorf("%s holds central package versions; select a project to add %s to", parsed.FileName, name)
		}
		target.AddTarget = &msbuild.AddTarget{Kind: msbuild.AddTargetProject, FilePath: parsed.FilePath}
	} else if kind != "" {
		var found *msbuild.AddTarget
		for _, t := range addTargets(parsed) {
			if strings.EqualFold(placeKind(parsed, t), kind) {
				t := t
				found = &t
				break
			}
		}
		if found == nil && !strings.EqualFold(kind, "PackageReference") {
			return nil, fmt.Errorf("%s cannot get %s in %s", parsed.FileName, name, kind)
		}
		target.AddTarget = found
	}
	guards := func() []edit.Change {
		if project.Imported {
			return nil
		}
		return a.guards(project, name)
	}
	central := ProjectCPMTarget(parsed) != ""
	if entry, ok := parsed.CentralVersions[strings.ToLower(name)]; ok && central {
		if _, onDisk := disk.CentralVersions[strings.ToLower(name)]; !onDisk {
			if err := ecosystem.PendingAdded(entry.Owner, name, entry.Version, version); err != nil {
				return nil, err
			}
		}
	}
	if referenced {
		// pending added the reference: nothing is left to write when it
		// did so in the same place.
		file := parsed.FilePath
		if target.AddTarget != nil && !central {
			file = target.AddTarget.FilePath
		}
		if !sameFile(parsed.ReferenceFileForPackage(name), file) {
			return nil, fmt.Errorf("%s already references %s", parsed.FileName, name)
		}
		if !central {
			if err := ecosystem.PendingAdded(file, name, reference.Requested, version); err != nil {
				return nil, err
			}
		}
		change, err := asPending(pending, file)
		if err != nil {
			return nil, err
		}
		return append([]edit.Change{change}, guards()...), nil
	}
	plan, _, err := PlanPackageMutation("add", name, version, []MutationTarget{target}, MutationOptions{Context: ctx, Pending: pending})
	if err != nil {
		return nil, err
	}
	changes, err := changesOf(plan, "adding "+name)
	if err != nil {
		return nil, err
	}
	return append(changes, guards()...), nil
}

// readOn is project's file read again from disk, and as pending leaves the
// files.
func readOn(pending []edit.Change, project ecosystem.Project) (disk, now *msbuild.ParsedProject, err error) {
	if disk, err = parseReading(project, nil); err != nil || len(pending) == 0 {
		return disk, disk, err
	}
	now, err = parseReading(project, func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) })
	if err != nil {
		return nil, nil, fmt.Errorf("with the edits not written yet: %w", err)
	}
	return disk, now, nil
}

// asPending is the change of path that adds nothing to pending's.
func asPending(pending []edit.Change, path string) (edit.Change, error) {
	before, err := edit.ReadBefore(pending, path)
	if err != nil {
		return edit.Change{}, err
	}
	after, err := edit.ReadAfter(pending, path)
	if err != nil {
		return edit.Change{}, err
	}
	return edit.NewChange(path, before, after)
}

// RemoveDependency plans removing the reference as the TUI's remove does.
// It refuses a GlobalPackageReference or a reference inherited from an
// imported file, which other projects share, and a PackageDownload.
func (a *Adapter) RemoveDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int) ([]edit.Change, error) {
	update, err := a.RemoveWarned(ctx, pending, project, dep)
	return update.Changes, err
}

// RemoveWarned is RemoveDependency, with the warnings of a removal from a
// packages.config.
func (a *Adapter) RemoveWarned(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int) (ecosystem.Update, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return ecosystem.Update{}, fmt.Errorf("no dependency %d in %s", dep, project.Manifest)
	}
	if d := project.Dependencies[dep]; InPackagesConfig(d) {
		return a.removeConfig(ctx, pending, project, d)
	}
	changes, err := a.removeReference(ctx, pending, project, dep)
	return ecosystem.Update{Changes: changes}, err
}

// removeReference is RemoveDependency for a PackageReference.
func (a *Adapter) removeReference(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int) ([]edit.Change, error) {
	d := project.Dependencies[dep]
	if reason := a.RemoveRefusal(project, dep); reason != "" {
		return nil, errors.New(reason)
	}
	disk, parsed, err := readOn(pending, project)
	if err != nil {
		return nil, err
	}
	if _, ok := findReference(disk, d.Name); ok {
		if _, ok := findReference(parsed, d.Name); !ok {
			// pending already removed it.
			change, err := asPending(pending, disk.ReferenceFileForPackage(d.Name))
			if err != nil {
				return nil, err
			}
			changes := []edit.Change{change}
			if !project.Imported {
				changes = append(changes, a.guards(project, d.Name)...)
			}
			return changes, nil
		}
	}
	if project.Imported {
		// The file's own declaration: remove it there, for every project
		// that imports it.
		plan, _, err := PlanPackageMutation("remove", d.Name, "", []MutationTarget{{Project: parsed}}, MutationOptions{
			Context:         ctx,
			RemoveInherited: true,
			Pending:         pending,
		})
		if err != nil {
			return nil, err
		}
		return changesOf(plan, "removing "+d.Name)
	}
	plan, _, err := PlanPackageMutation("remove", d.Name, "", []MutationTarget{{Project: parsed}}, MutationOptions{Context: ctx, Pending: pending})
	if err != nil {
		return nil, err
	}
	changes, err := changesOf(plan, "removing "+d.Name)
	if err != nil {
		return nil, err
	}
	return append(changes, a.guards(project, d.Name)...), nil
}

// RemoveRefusal is why RemoveDependency refuses the declaration before
// reading any file: a PackageDownload, a packages.config entry another one needs, a project's GlobalPackageReference,
// which is removed from the file that declares it, or a row of an imported
// file (such as Directory.Packages.props) that only sets the package's
// version for projects that reference it themselves.
func (a *Adapter) RemoveRefusal(project ecosystem.Project, dep int) string {
	if dep < 0 || dep >= len(project.Dependencies) {
		return ""
	}
	d := project.Dependencies[dep]
	if d.Role == ecosystem.RoleDownload {
		return fmt.Sprintf("%s is a PackageDownload in %s; guget does not edit it", d.Name, filepath.Base(d.VersionOwner))
	}
	if InPackagesConfig(d) {
		if !d.Edit.Supported {
			return d.Edit.Reason
		}
		if s := a.configState(project); s != nil {
			by, _ := s.neededBy(d.Name)
			return by
		}
		return ""
	}
	if !project.Imported && d.Kind == globalKind && d.ReferenceOwner != "" {
		return fmt.Sprintf("%s is a GlobalPackageReference in %s; remove it from all projects", d.Name, filepath.Base(d.ReferenceOwner))
	}
	if project.Imported && !a.declaredForProjects(project, d.Name) {
		return fmt.Sprintf("%s only sets %s's version; remove its reference from a project", filepath.Base(project.Manifest), d.Name)
	}
	return ""
}

// declaredForProjects reports whether an imported file declares the
// package's reference for a project (a PackageReference or
// GlobalPackageReference in it), rather than only its version.
func (a *Adapter) declaredForProjects(project ecosystem.Project, name string) bool {
	a.mu.Lock()
	workspace := a.workspace
	a.mu.Unlock()
	for _, consumer := range workspace {
		if ReferencesPackage(consumer, name) && sameFile(consumer.ReferenceFileForPackage(name), project.Manifest) {
			return true
		}
	}
	return false
}
