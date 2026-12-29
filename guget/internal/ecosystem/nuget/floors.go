package nuget

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// floors are the references in the restore of p that ask for packageID newer
// than to, directly or through packages nothing declares: restore refuses a
// reference of p's own below that (NU1605). Each is one of p's, or of a project
// p builds against, whose own reference to packageID counts too. unread are the
// packages to read to know, for the projects whose sources give them.
func (x *Indirect) floors(g *ProjectGraph, p *msbuild.ParsedProject, views []*msbuild.ParsedProject, packageID string, to nugetversion.SemVer) (out []Need, unread map[string][]*msbuild.ParsedProject) {
	x.mu.Lock()
	defer x.mu.Unlock()
	self := strings.ToLower(packageID)
	unread = map[string][]*msbuild.ParsedProject{}
	sources := []*msbuild.ParsedProject{p}
	for _, path := range g.references[p.FilePath] {
		if q := g.byKey[OwnerKey(filepath.Clean(path))]; q != nil {
			sources = append(sources, q)
		}
	}
	// A reference for some frameworks sets the version in those only.
	refers := func(view *msbuild.ParsedProject) bool { return ReferencesPackage(view, packageID) }
	if slices.ContainsFunc(views, refers) {
		views = slices.DeleteFunc(slices.Clone(views), func(view *msbuild.ParsedProject) bool { return !refers(view) })
	}
	for _, view := range views {
		own := x.declaredBy(view)
		for _, target := range sortedFrameworks(view) {
			known := map[string]nugetversion.SemVer{}
			// asked is the highest version of packageID that version at of id, or
			// what it brings in, asks for.
			var asked func(q *msbuild.ParsedProject, id string, at nugetversion.SemVer) nugetversion.SemVer
			asked = func(q *msbuild.ParsedProject, id string, at nugetversion.SemVer) (highest nugetversion.SemVer) {
				key := id + " " + at.String()
				if v, seen := known[key]; seen {
					return v
				}
				known[key] = highest // against cycles
				info := x.info(q, id)
				if info == nil {
					if !slices.Contains(unread[id], q) {
						unread[id] = append(unread[id], q)
					}
					return highest
				}
				i := lowestFrom(info, at)
				if i < 0 {
					return highest
				}
				for _, m := range x.minimumsOf(info.Versions[i].DependencyGroups, target) {
					if x.provided(p, target, m) {
						continue
					}
					next := m.at
					if m.id != self {
						have, declared := own[m.id]
						if declared && have.pinnedIn == "" {
							continue // its own reference answers for it
						}
						if declared && have.known {
							next = have.at
						}
						next = asked(q, m.id, next)
					}
					if next.IsValid() && (!highest.IsValid() || next.IsNewerThan(highest)) {
						highest = next
					}
				}
				known[key] = highest
				return highest
			}
			for _, q := range sources {
				refs := own
				if q != p {
					refs = x.declaredBy(q)
				}
				for _, id := range slices.Sorted(maps.Keys(refs)) {
					have := refs[id]
					_, mine := own[id]
					if have.pinnedIn != "" || !have.at.IsValid() || q == p && id == self || q != p && (mine && id != self || privateReference(q, id)) {
						continue
					}
					need := Need{Name: have.name, Requested: have.requested, Project: q.FilePath}
					at := have.at
					if id == self {
						need.Limit = have.name + " " + have.requested // a reference of its own (Blocker.OwnPin)
					} else {
						at = asked(q, id, have.at)
						need.Limit = packageID + " >= " + at.String()
					}
					if at.IsValid() && at.IsNewerThan(to) && !slices.Contains(out, need) {
						out = append(out, need)
					}
				}
			}
		}
	}
	return out, unread
}

// addFloors are the floors of a reference of packageID at to in p, reading what
// it takes to know them.
func (a *Adapter) addFloors(ctx context.Context, project ecosystem.Project, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	read := func() (needs []Need, requests []dependencyRequest) {
		a.mu.Lock()
		graph, sources, gen := a.graph, a.sources, a.metadataGen
		a.mu.Unlock()
		if graph == nil {
			return nil, nil
		}
		a.limitMu.Lock()
		memo := a.limitMemoLocked(graph, gen)
		if memo.views[p] == nil {
			memo.views[p] = frameworkViews(p)
		}
		x, views := a.indirectLocked(memo, sources), memo.views[p]
		a.limitMu.Unlock()
		needs, unread := x.floors(graph, p, views, packageID, to)
		for _, id := range slices.Sorted(maps.Keys(unread)) {
			for _, q := range unread[id] {
				requests = a.addRequest(requests, sources, id, x.Name(id), q)
			}
		}
		return needs, requests
	}
	failures := a.readDependencies(ctx, func() []dependencyRequest { _, requests := read(); return requests })
	needs, _ := read()
	return referenceBlockers(project, []*msbuild.ParsedProject{p}, func(*msbuild.ParsedProject) []Need { return needs }), failures
}

// caps are the references of p that allow packageID only below to, where the
// project has restore refuse that (ParsedProject.RangeErrors). It reads the
// packages p references.
func (a *Adapter) caps(ctx context.Context, project ecosystem.Project, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	if !p.RangeErrors {
		return nil, nil
	}
	a.mu.Lock()
	sources := a.sources
	a.mu.Unlock()
	info := a.cachedInfo(sources)
	failures := a.readDependencies(ctx, func() (requests []dependencyRequest) {
		for ref := range p.Packages {
			if !strings.EqualFold(ref.Name, packageID) && info(p, ref.Name) == nil {
				requests = a.addRequest(requests, sources, strings.ToLower(ref.Name), ref.Name, p)
			}
		}
		return requests
	})
	return referenceBlockers(project, []*msbuild.ParsedProject{p}, func(p *msbuild.ParsedProject) []Need {
		return Limits(p, packageID, to, func(id string) *feed.PackageInfo { return info(p, id) })
	}), failures
}
