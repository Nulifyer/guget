package nuget

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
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
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" {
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
	out := a.unreadIndirect(nil, moves)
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
		for _, sharer := range a.sharers(s.graph, s.workspace, p, move.Project, d) {
			out = a.addUnread(out, s, sharer, d.Name, nugetversion.ParseSemVer(move.To))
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
// count as asked, so a later read tries the others again.
func (a *Adapter) readDependencies(ctx context.Context, unread func() []dependencyRequest) []ecosystem.ReadFailure {
	tried := map[string]bool{}
	var failures []ecosystem.ReadFailure
	for ctx.Err() == nil {
		a.mu.Lock()
		sources := a.sources
		a.mu.Unlock()
		var requests []dependencyRequest
		for _, request := range unread() {
			request.scopes = slices.DeleteFunc(request.scopes, func(scope int) bool {
				return tried[metadataKey(sources.Mapping, request.id, scope)]
			})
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
				if metadata.Info != nil {
					a.dependenciesAsked[key] = true
					a.dependencies[key] = metadata
					continue
				}
				if !slices.ContainsFunc(failures, func(f ecosystem.ReadFailure) bool { return f.Name == request.name }) {
					failures = append(failures, ecosystem.ReadFailure{Name: request.name, Err: cmp.Or(metadata.Err, errNoSourceAnswered)})
				}
			}
		}
		a.metadataGen++
		a.mu.Unlock()
	}
	return failures
}

// UseDependencies adds packages read elsewhere, by lower-cased ID and scope
// of the workspace's source mapping, to those ReadForUpdate has read, so
// it does not ask for them again. Assess comes first, as it may drop what
// was read from other sources.
func (a *Adapter) UseDependencies(packages map[string]map[int]feed.PackageMetadata) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dependencies == nil {
		a.dependencies, a.dependenciesAsked = map[string]feed.PackageMetadata{}, map[string]bool{}
	}
	for id, byScope := range packages {
		for scope, metadata := range byScope {
			if metadata.Info == nil {
				continue
			}
			key := metadataKey(a.sources.Mapping, id, scope)
			a.dependencies[key], a.dependenciesAsked[key] = metadata, true
		}
	}
	a.metadataGen++
}

var errNoSourceAnswered = errors.New("no source supplied it")

// AddVersion is the newest final release project can use that needs none
// of its references above the version u keeps it at (Companions), reading
// the dependencies of the versions it looks at.
func (a *Adapter) AddVersion(ctx context.Context, project ecosystem.Project, name string, info ecosystem.PackageInfo) (string, []ecosystem.ReadFailure) {
	var failures []ecosystem.ReadFailure
	s, ok := a.companionState(false)
	p := s.parsed[project.Manifest]
	for _, v := range info.Versions {
		if v.Unlisted || v.Prerelease || v.Deprecated != "" || v.Compat.Disqualifies() {
			continue
		}
		if !ok || p == nil || !s.ceilings.Reached(p, name) {
			return v.Version, failures
		}
		to := nugetversion.ParseSemVer(v.Version)
		if len(s.ceilings.Limits(p, name, to)) > 0 {
			continue // known without reading more
		}
		failures = append(failures, a.readDependencies(ctx, func() []dependencyRequest {
			s, ok = a.companionState(false)
			if !ok {
				return nil
			}
			return a.addUnread(nil, s, p, name, to)
		})...)
		if !ok || len(s.ceilings.Limits(p, name, to)) == 0 {
			return v.Version, failures
		}
	}
	return "", failures
}
