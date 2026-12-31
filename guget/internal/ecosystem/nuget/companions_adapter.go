package nuget

import (
	"cmp"
	"context"
	"errors"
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
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// companionState is what one answer of Companions or Unread reads: the
// workspace as the last Load left it, and its Ceilings.
type companionState struct {
	parsed    map[string]*msbuild.ParsedProject
	workspace []*msbuild.ParsedProject
	graph     *ProjectGraph
	sources   nugetconfig.Workspace
	memo      *limitMemo
	ceilings  *Ceilings
}

func (a *Adapter) companionState(prereleases bool) (companionState, bool) {
	a.mu.Lock()
	s := companionState{parsed: a.parsed, workspace: a.workspace, graph: a.graph, sources: a.sources}
	err, gen := a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if s.graph == nil || err != nil {
		return s, false
	}
	at := 0
	if prereleases {
		at = 1
	}
	a.limitMu.Lock()
	s.memo = a.limitMemoLocked(s.graph, gen)
	s.ceilings = s.memo.ceilings[at]
	a.limitMu.Unlock()
	if s.ceilings == nil {
		s.ceilings = s.graph.Ceilings(prereleases, a.cachedInfo(s.sources))
		a.limitMu.Lock()
		if kept := s.memo.ceilings[at]; kept != nil {
			s.ceilings = kept
		} else {
			s.memo.ceilings[at] = s.ceilings
		}
		a.limitMu.Unlock()
	}
	return s, true
}

// Companions are the references u keeps at a version that dropped none of
// the project's frameworks, and that moving project.Dependencies[dep] to
// to needs above it, in any restore the move reaches (Ceilings.Limits).
// Like Blockers, it reads only metadata already read.
func (a *Adapter) Companions(project ecosystem.Project, dep int, to ecosystem.PublishedVersion, prereleases bool) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" || InPackagesConfig(project.Dependencies[dep]) {
		return nil
	}
	s, ok := a.companionState(prereleases)
	p := s.parsed[project.Manifest]
	if !ok || p == nil || !s.ceilings.Any() {
		return nil
	}
	asked := companionAsked{project.Manifest, dep, to.Version, prereleases}
	a.limitMu.Lock()
	out, known := s.memo.companions[asked]
	a.limitMu.Unlock()
	if !known {
		d, want := project.Dependencies[dep], nugetversion.ParseSemVer(to.Version)
		out = referenceBlockers(project, a.sharers(s.graph, s.workspace, p, project, d), func(sharer *msbuild.ParsedProject) []Need {
			return s.ceilings.Limits(sharer, d.Name, want)
		})
		a.limitMu.Lock()
		s.memo.companions[asked] = out
		a.limitMu.Unlock()
	}
	return out
}

// companionAsked is one question of Companions, for the projects of one
// Load. Callers only read the answer.
type companionAsked struct {
	manifest    string
	dep         int
	to          string
	prereleases bool
}

// dependencyRequest is a package to read to follow an update's
// dependencies, for the scopes of the projects that restore it.
type dependencyRequest struct {
	id, name string // lower-cased, and as the metadata writes it
	scopes   []int
}

func (a *Adapter) unread(moves []ecosystem.PlannedMove, prereleases bool) []dependencyRequest {
	out := a.unreadConfig(a.unreadIndirect(nil, moves), moves)
	s, ok := a.companionState(prereleases)
	if !ok || !s.ceilings.Any() {
		return out
	}
	for _, move := range moves {
		p := s.parsed[move.Project.Manifest]
		if p == nil || move.Dep < 0 || move.Dep >= len(move.Project.Dependencies) {
			continue
		}
		d := move.Project.Dependencies[move.Dep]
		if InPackagesConfig(d) {
			continue
		}
		for _, sharer := range a.sharers(s.graph, s.workspace, p, move.Project, d) {
			out = a.addUnread(out, s, sharer, d.Name, nugetversion.ParseSemVer(move.To))
		}
	}
	return out
}

// unreadConfig adds to out the packages to read for what moves add to a
// packages.config.
func (a *Adapter) unreadConfig(out []dependencyRequest, moves []ecosystem.PlannedMove) []dependencyRequest {
	a.mu.Lock()
	parsed, sources := a.parsed, a.sources
	a.mu.Unlock()
	for _, move := range moves {
		if move.Dep < 0 || move.Dep >= len(move.Project.Dependencies) || !InPackagesConfig(move.Project.Dependencies[move.Dep]) {
			continue
		}
		s := a.configState(move.Project)
		if s == nil {
			continue
		}
		unread := s.unread(move.Project.Dependencies[move.Dep], nugetversion.ParseSemVer(move.To))
		for _, id := range slices.Sorted(maps.Keys(unread)) {
			out = a.addRequest(out, sources, id, unread[id], parsed[move.Project.Manifest])
		}
	}
	return out
}

// addUnread adds to out what Ceilings.Unread names for moving packageID in
// p to to, and has not been asked for.
func (a *Adapter) addUnread(out []dependencyRequest, s companionState, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []dependencyRequest {
	for id, roots := range s.ceilings.Unread(p, packageID, to) {
		for _, root := range roots {
			out = a.addRequest(out, s.sources, id, s.ceilings.Name(id), root)
		}
	}
	return out
}

// addRequest adds to out the package id, written name, for the sources
// root may use, unless it has been asked for.
func (a *Adapter) addRequest(out []dependencyRequest, sources nugetconfig.Workspace, id, name string, root *msbuild.ParsedProject) []dependencyRequest {
	for _, scope := range sources.Mapping.ScopesForPaths(root.FilePath) {
		if a.dependencyAsked(sources.Mapping, id, scope) {
			continue
		}
		at := slices.IndexFunc(out, func(r dependencyRequest) bool { return r.id == id })
		if at < 0 {
			at = len(out)
			out = append(out, dependencyRequest{id: id, name: name})
		}
		if !slices.Contains(out[at].scopes, scope) {
			out[at].scopes = append(out[at].scopes, scope)
		}
	}
	return out
}

func (a *Adapter) dependencyAsked(mapping *nugetconfig.PackageSourceMapping, id string, scope int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dependenciesAsked[metadataKey(mapping, id, scope)]
}

// Unread reports whether following the dependencies of moves needs
// packages not read yet: in a restore with a reference u holds back, or
// with one a move may need newer (Indirect).
func (a *Adapter) Unread(moves []ecosystem.PlannedMove, prereleases bool) bool {
	return len(a.unread(moves, prereleases)) > 0
}

// ReadForUpdate reads them, one level of dependencies after another, each
// from the sources package source mapping allows for it in the projects
// that restore it.
func (a *Adapter) ReadForUpdate(ctx context.Context, moves []ecosystem.PlannedMove, prereleases bool) []ecosystem.ReadFailure {
	return a.readDependencies(ctx, func() []dependencyRequest { return a.unread(moves, prereleases) })
}

// readDependencies reads what unread names until it names nothing it has
// not tried, and returns the packages no source supplied. Only those read
// count as asked, so a later read tries the others again, unless it shares
// ctx's FailedReads with this one.
func (a *Adapter) readDependencies(ctx context.Context, unread func() []dependencyRequest) []ecosystem.ReadFailure {
	tried, failed := map[string]bool{}, ecosystem.FailedReadsOf(ctx)
	var failures []ecosystem.ReadFailure
	fail := func(name string, err error) {
		if !slices.ContainsFunc(failures, func(f ecosystem.ReadFailure) bool { return f.Name == name }) {
			failures = append(failures, ecosystem.ReadFailure{Name: name, Err: err})
		}
	}
	// partial are the packages of which some source may have more versions:
	// a failure only when unread still names them.
	partial := map[string]error{}
	for ctx.Err() == nil {
		a.mu.Lock()
		sources := a.sources
		a.mu.Unlock()
		var requests []dependencyRequest
		for _, request := range unread() {
			request.scopes = slices.DeleteFunc(request.scopes, func(scope int) bool {
				key := metadataKey(sources.Mapping, request.id, scope)
				if err := failed.Err(key); err != nil {
					fail(request.name, err)
					return true
				}
				return tried[key]
			})
			if err := partial[request.id]; err != nil {
				fail(request.name, err)
			}
			if len(request.scopes) > 0 {
				requests = append(requests, request)
			}
		}
		if len(requests) == 0 {
			return failures
		}
		services := a.servicesFor(sources.Sources)
		fetched := make([]map[int]feed.PackageMetadata, len(requests))
		var wg sync.WaitGroup
		slots := make(chan struct{}, 8)
		for i, request := range requests {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				fetched[i] = feed.FetchScopedPackageMetadata(ctx, services, sources.Mapping, request.id, request.scopes)
			}()
		}
		wg.Wait()
		if ctx.Err() != nil {
			return failures
		}
		a.mu.Lock()
		if a.dependencies == nil {
			a.dependencies, a.dependenciesAsked = map[string]feed.PackageMetadata{}, map[string]bool{}
		}
		for i, request := range requests {
			for _, scope := range request.scopes {
				key := metadataKey(sources.Mapping, request.id, scope)
				tried[key] = true
				metadata := fetched[i][scope]
				err := unanswered(sources, request.id, scope, metadata)
				if err != nil {
					failed.Add(key, err)
				}
				if metadata.Info != nil || err == nil {
					a.dependencies[key] = metadata
				}
				switch {
				case err == nil:
					a.dependenciesAsked[key] = true
				case metadata.Info != nil:
					partial[request.id] = err
				default:
					fail(request.name, err)
				}
			}
		}
		a.metadataGen++
		a.mu.Unlock()
	}
	return failures
}

var errNoSourceAnswered = errors.New("no source supplied it")

// addCompanions are the references a new one of name at to needs above the
// version u keeps them at, in any restore it reaches, reading what it takes
// to know.
func (a *Adapter) addCompanions(ctx context.Context, project ecosystem.Project, name string, to nugetversion.SemVer, prereleases bool) ([]Need, []ecosystem.ReadFailure) {
	s, ok := a.companionState(prereleases)
	p := s.parsed[project.Manifest]
	if !ok || p == nil || !s.ceilings.Reached(p, name) {
		return nil, nil
	}
	if needs := s.ceilings.Limits(p, name, to); len(needs) > 0 {
		return needs, nil // known without reading more
	}
	failures := a.readDependencies(ctx, func() []dependencyRequest {
		if s, ok = a.companionState(prereleases); !ok {
			return nil
		}
		return a.addUnread(nil, s, p, name, to)
	})
	if !ok {
		return nil, failures
	}
	return s.ceilings.Limits(p, name, to), failures
}

// addNeeds are what a restore with a new reference of packageID at to in p
// would refuse: a package that p, a central pin, or a project linked to p
// declares lower than to needs it (NU1605), and a dependency no source has
// (Need.Lack). It reads what it takes to know, once to's own dependency groups
// name none. Each Need names its project or central file.
func (a *Adapter) addNeeds(ctx context.Context, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) ([]Need, []ecosystem.ReadFailure) {
	state := func() (*Indirect, *ProjectGraph, nugetconfig.Workspace, []*msbuild.ParsedProject) {
		a.mu.Lock()
		graph, sources, gen := a.graph, a.sources, a.metadataGen
		a.mu.Unlock()
		if graph == nil {
			return nil, nil, sources, nil
		}
		a.limitMu.Lock()
		defer a.limitMu.Unlock()
		memo := a.limitMemoLocked(graph, gen)
		if memo.views[p] == nil {
			memo.views[p] = frameworkViews(p)
		}
		return a.indirectLocked(memo, sources), graph, sources, memo.views[p]
	}
	x, graph, sources, views := state()
	if x == nil {
		return nil, nil
	}
	var out []Need
	add := func(needs []Need) {
		for _, need := range needs {
			if need.Project == "" {
				need.Project = p.FilePath
			}
			out = MergeNeeds(out, []Need{need})
		}
	}
	if info := a.cachedInfo(sources)(p, packageID); info != nil {
		if at := info.IndexOf(to); at >= 0 {
			for _, view := range views {
				add(Needs(view, packageID, info.Versions[at].DependencyGroups, a.cachedInfo(sources)))
			}
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	failures := a.readDependencies(ctx, func() (requests []dependencyRequest) {
		x, graph, sources, views = state()
		if x == nil {
			return nil
		}
		for _, view := range views {
			for _, id := range x.Unread(view, packageID, to) {
				requests = a.addRequest(requests, sources, id, x.Name(id), p)
			}
		}
		for id, roots := range x.LinkedUnread(graph, p, packageID, to) {
			for _, root := range roots {
				requests = a.addRequest(requests, sources, id, x.Name(id), root)
			}
		}
		return requests
	})
	if x, graph, _, views = state(); x == nil {
		return nil, failures
	}
	for _, view := range views {
		add(x.Needs(view, packageID, to))
	}
	add(x.LinkedNeeds(graph, p, packageID, to))
	return out, failures
}

// frameworkViews are p as the restore of each of its target frameworks sees
// it, when they do not all declare the same versions, or else p alone.
func frameworkViews(p *msbuild.ParsedProject) []*msbuild.ParsedProject {
	targets := sortedFrameworks(p)
	views := make([]*msbuild.ParsedProject, len(targets))
	same := true
	for i, target := range targets {
		view := *p
		view.TargetFrameworks, view.Packages = set.New[framework.TargetFramework](), set.New[msbuild.PackageReference]()
		view.TargetFrameworks.Add(target)
		for _, use := range p.Uses {
			if use.Framework == "" {
				return []*msbuild.ParsedProject{p} // one evaluation for all
			}
			if !use.Implicit && framework.ParseTargetFramework(use.Framework) == target {
				view.Packages.Add(msbuild.PackageReference{Name: use.ID, Version: nugetversion.RequestedVersion(use.Version), Requested: use.Version, PrivateAssets: use.PrivateAssets, Global: use.Global})
			}
		}
		views[i] = &view
		same = same && maps.Equal(view.Packages, views[0].Packages)
	}
	if same {
		return []*msbuild.ParsedProject{p}
	}
	return views
}

// getters are the projects that get a new reference in kind of project, whose
// file is p: project, or those that read the file kind names.
func (a *Adapter) getters(project ecosystem.Project, p *msbuild.ParsedProject, kind string) []*msbuild.ParsedProject {
	a.mu.Lock()
	workspace := a.workspace
	a.mu.Unlock()
	if file := sharedAddFile(project, p, kind); file != "" {
		return consumersOf(workspace, file)
	}
	return []*msbuild.ParsedProject{p}
}

// addBlockers are the addNeeds of a new reference of name at to in every
// project that gets it: project, or those that read the file kind names.
func (a *Adapter) addBlockers(ctx context.Context, project ecosystem.Project, p *msbuild.ParsedProject, name, kind string, to nugetversion.SemVer) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	a.mu.Lock()
	workspace, graph := a.workspace, a.graph
	a.mu.Unlock()
	var out []ecosystem.Blocker
	var failures []ecosystem.ReadFailure
	for _, p := range a.getters(project, p, kind) {
		needs, unread := a.addNeeds(ctx, p, name, to)
		failures = append(failures, unread...)
		for _, need := range needs {
			restores := p
			if q := graph.byKey[OwnerKey(filepath.Clean(need.Project))]; q != nil {
				restores = q
			}
			for _, b := range blockersFor(workspace, project, []Need{need}) {
				b.Tolerated = need.Lack == "" && restores.AllowsDowngrade(need.Name)
				out = append(out, b)
			}
		}
	}
	return out, failures
}

// AddLimits are the installed packages whose dependency ranges a new
// reference of name at version would break (Limits), or else what it needs
// that a restore would refuse (addNeeds), or else the references it needs
// above the version u keeps them at (Companions).
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, kind string, prereleases bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	to := nugetversion.ParseSemVer(version)
	a.mu.Lock()
	p, graph, sources, err, gen := a.parsed[project.Manifest], a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if p == nil || err != nil {
		return nil, nil
	}
	if addsToConfig(p, kind) {
		return a.configAddLimits(ctx, project, p, name, to)
	}
	self := []*msbuild.ParsedProject{p}
	limits := slices.DeleteFunc(a.limitBlockers(project, name, to, self, graph, gen, sources), func(b ecosystem.Blocker) bool { return b.Limit == "" || b.Minimum != "" })
	if len(limits) > 0 {
		return limits, nil
	}
	unmet, failures := a.addBlockers(ctx, project, p, name, kind, to)
	if len(unmet) > 0 {
		return unmet, failures
	}
	needs, unread := a.addCompanions(ctx, project, name, to, prereleases)
	return referenceBlockers(project, self, func(*msbuild.ParsedProject) []Need { return needs }), append(failures, unread...)
}

// configAddLimits are the packages of the packages.config of project, read as
// p, that would have to move for name at to, or that allow only an older one.
func (a *Adapter) configAddLimits(ctx context.Context, project ecosystem.Project, p *msbuild.ParsedProject, name string, to nugetversion.SemVer) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	d := ecosystem.Dependency{Name: name}
	a.mu.Lock()
	sources := a.sources
	a.mu.Unlock()
	failures := a.readDependencies(ctx, func() []dependencyRequest {
		var out []dependencyRequest
		if s := a.configState(project); s != nil {
			unread := s.unread(d, to)
			for _, id := range slices.Sorted(maps.Keys(unread)) {
				out = a.addRequest(out, sources, id, cmp.Or(unread[id], id), p)
			}
		}
		return out
	})
	s := a.configState(project)
	if s == nil {
		return nil, failures
	}
	return s.blockers(project, d, to), failures
}

// AddUnmet is addNeeds for the version restore takes for spec, with what else
// in each project that gets it asks for a newer one (floors) or, where restore
// refuses that, allows only older ones (caps).
func (a *Adapter) AddUnmet(ctx context.Context, project ecosystem.Project, name, spec, kind string) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	a.mu.Lock()
	p, sources, err := a.parsed[project.Manifest], a.sources, a.sourcesErr
	a.mu.Unlock()
	if p == nil || err != nil || addsToConfig(p, kind) { // AddDependency refuses it
		return nil, nil
	}
	info := a.cachedInfo(sources)(p, name)
	if info == nil {
		return nil, nil
	}
	to, ok := feed.ResolveRequestedVersion(spec, info.Versions)
	if !ok {
		return nil, nil
	}
	out, failures := a.addBlockers(ctx, project, p, name, kind, to)
	newer := slices.ContainsFunc(info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.IsNewerThan(to) })
	for _, p := range a.getters(project, p, kind) {
		own := project
		if p.FilePath != project.Manifest {
			own = ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: p.FilePath}
		}
		if newer && !p.AllowsDowngrade(name) { // or nothing can ask for one
			floors, unread := a.addFloors(ctx, own, p, name, to)
			out, failures = append(out, floors...), append(failures, unread...)
		}
		caps, unread := a.caps(ctx, own, p, name, to)
		out, failures = append(out, caps...), append(failures, unread...)
	}
	return out, failures
}

// ValidSpec accepts the version forms a PackageReference takes: a version, a
// range, and a floating version, but no MSBuild expression.
func (a *Adapter) ValidSpec(spec string) bool { return projectedit.ValidateVersion(spec) == nil }

// SpecListed reports whether spec names one of versions, by NuGet version
// equality, or for a range or a floating version allows one.
func (a *Adapter) SpecListed(versions []ecosystem.PublishedVersion, spec string) bool {
	parsed := make([]nugetversion.SemVer, len(versions))
	for i, v := range versions {
		parsed[i] = nugetversion.ParseSemVer(v.Version)
	}
	return versionAmong(parsed, spec)
}

// UnreadSources are the folders among the project's sources that package
// source mapping lets it get name from, for an imported file by any project
// that uses it: restore reads them, guget does not.
func (a *Adapter) UnreadSources(project ecosystem.Project, name string) []string {
	s, err := a.scopeOf(project)
	if err != nil {
		return nil
	}
	return s.unread(name)
}

func (s scope) unread(name string) []string {
	var out []string
	for _, source := range s.sources.Sources {
		if !source.IsHTTP() && slices.ContainsFunc(s.scopes, func(index int) bool { return s.sources.Mapping.AllowsIn(index, source.Name, source.URL, name) }) {
			out = append(out, source.Name)
		}
	}
	return out
}

// AddProblem checks an add to an imported .props file against every project
// that imports it, when they have different sources. A PackageVersion in a
// central file reaches only the projects that reference the package.
func (a *Adapter) AddProblem(ctx context.Context, project ecosystem.Project, name, version, kind string) string {
	parsed, err := a.parsedProject(project)
	if err != nil {
		return ""
	}
	file := sharedAddFile(project, parsed, kind)
	if file == "" {
		return ""
	}
	a.mu.Lock()
	workspace, sources := a.workspace, a.sources
	a.mu.Unlock()
	var consumers []*msbuild.ParsedProject
	var paths []string
	for _, consumer := range consumersOf(workspace, file) {
		index := sources.Mapping.ScopesForPaths(consumer.FilePath)
		if len((scope{sources: sources, scopes: index}).unread(name)) == 0 {
			consumers, paths = append(consumers, consumer), append(paths, consumer.FilePath)
		}
	}
	if len(consumers) == 0 || len(sources.Mapping.ScopesForPaths(paths...)) < 2 {
		return ""
	}
	return a.versionSourceProblem(ctx, consumers, file, name, version)
}

// sharedAddFile is the imported file an add in kind to project, read as
// parsed, puts the reference in, or "" for the project's own. Under central
// package management it is always the project's own.
func sharedAddFile(project ecosystem.Project, parsed *msbuild.ParsedProject, kind string) string {
	if ProjectCPMTarget(parsed) != "" {
		return ""
	}
	if project.Imported {
		return project.Manifest
	}
	for _, target := range addTargets(parsed) {
		if strings.EqualFold(placeKind(parsed, target), kind) && !sameFile(target.FilePath, parsed.FilePath) {
			return target.FilePath
		}
	}
	return ""
}
