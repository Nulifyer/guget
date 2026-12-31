package nuget

import (
	"cmp"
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
)

// Blockers are the packages project must update before its declaration dep
// can move to to: to's dependency group for one of the project's target
// frameworks asks for a newer version of a package the project references
// directly than the project asks for. Restore would raise that reference
// (NU1605 downgrade), so guget's update refuses until it is updated.
//
// Packages the project does not declare are followed to the references
// they need in turn (Indirect), as far as their metadata has been read:
// ReadForUpdate reads the rest before an update.
//
// Only known direct-version downgrades count. It reads the dependency
// groups already fetched, from memory: a version whose metadata is not
// cached has no blockers. It does no file or network access.
//
// The framework rule: a group for exactly the project's framework wins;
// without one, every compatible group must ask for more (NuGet's nearest-
// framework choice is not guessed); groups usable only through
// AssetTargetFallback count when no group is directly compatible.
func (a *Adapter) Blockers(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" {
		return nil
	}
	if d := project.Dependencies[dep]; len(d.PinsFor) > 0 {
		return a.pinBlockers(project, d, to.Version)
	}
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	workspace, graph, sources, err, gen := a.workspace, a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if p == nil || err != nil || p.TargetFrameworks.Len() == 0 {
		return nil
	}
	d := project.Dependencies[dep]
	if InPackagesConfig(d) {
		if s := a.configState(project); s != nil {
			return s.blockers(project, d, nugetversion.ParseSemVer(to.Version))
		}
		return nil
	}
	sharers := a.sharers(graph, workspace, p, project, d)
	paths := make([]string, len(sharers))
	for i, sharer := range sharers {
		paths[i] = sharer.FilePath
	}
	metadata, ok := a.cachedMetadata(sources.Mapping, d.Name, sources.Mapping.ScopesForPaths(paths...))
	if !ok || metadata.Info == nil {
		return nil
	}
	want := nugetversion.ParseSemVer(to.Version)
	var candidate *feed.PackageVersion
	for i := range metadata.Info.Versions {
		if metadata.Info.Versions[i].SemVer.Equal(want) {
			candidate = &metadata.Info.Versions[i]
			break
		}
	}
	var out []ecosystem.Blocker
	if candidate != nil && len(candidate.DependencyGroups) > 0 {
		needs := Needs(p, d.Name, candidate.DependencyGroups, a.cachedInfo(sources))
		if graph != nil {
			needs = MergeNeeds(needs, a.indirectNeeds(graph, gen, sources, p, d.Name, want))
		}
		out = blockersFor(workspace, project, needs)
	}
	return append(out, a.limitBlockers(project, d.Name, want, sharers, graph, gen, sources)...)
}

// Limits are the upper limits on an update of project.Dependencies[dep]
// to to that no version lifts (Blocker.Limit): what a bulk update moves
// below instead (ecosystem.UpdateLimiter). Like Blockers, it reads only
// the metadata Assess fetched.
func (a *Adapter) Limits(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" {
		return nil
	}
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	workspace, graph, sources, err, gen := a.workspace, a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	d := project.Dependencies[dep]
	if p == nil || err != nil || p.TargetFrameworks.Len() == 0 && len(d.PinsFor) == 0 {
		return nil
	}
	var limits []ecosystem.Blocker
	if !InPackagesConfig(d) {
		limits = a.limitBlockers(project, d.Name, nugetversion.ParseSemVer(to.Version), a.sharers(graph, workspace, p, project, d), graph, gen, sources)
	} else if s := a.configState(project); s != nil {
		limits = s.limits(project, d, nugetversion.ParseSemVer(to.Version))
	}
	var out []ecosystem.Blocker
	for _, b := range limits {
		if b.Minimum == "" && b.Limit != "" {
			out = append(out, b)
		}
	}
	return out
}

// UpperBounded are the packages a dependency group of to bounds from above.
func (a *Adapter) UpperBounded(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []string {
	a.mu.Lock()
	p, sources, err := a.parsed[project.Manifest], a.sources, a.sourcesErr
	a.mu.Unlock()
	if p == nil || err != nil {
		return nil
	}
	if d := project.Dependencies[dep]; InPackagesConfig(d) {
		if s := a.configState(project); s != nil {
			return s.upperBounded(d, nugetversion.ParseSemVer(to.Version))
		}
		return nil
	}
	info, want := a.cachedInfo(sources)(p, project.Dependencies[dep].Name), nugetversion.ParseSemVer(to.Version)
	if info == nil {
		return nil
	}
	at := slices.IndexFunc(info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.Equal(want) })
	if at < 0 {
		return nil
	}
	return upperBoundedBy(&info.Versions[at])
}

// limitBlockers are the installed packages whose own dependencies cap the
// move of packageID to want in every restore it reaches from the projects
// sharing the declaration's version (ProjectGraph.Limits): a reference of
// the project's own by its index, another project's by its manifest and
// name. gen is the metadataGen the caller read with graph. The references
// project.Moved names count at their new versions.
func (a *Adapter) limitBlockers(project ecosystem.Project, packageID string, want nugetversion.SemVer, sharers []*msbuild.ParsedProject, graph *ProjectGraph, gen uint64, sources nugetconfig.Workspace) []ecosystem.Blocker {
	if graph == nil {
		return nil
	}
	infoFor := a.cachedInfo(sources)
	if !want.IsValid() || !a.upperBounds(graph, gen, project.Moved, infoFor).Has(strings.ToLower(packageID)) {
		return nil // for every sharer, of which there can be hundreds
	}
	return referenceBlockers(project, sharers, func(sharer *msbuild.ParsedProject) []Need {
		return a.graphLimits(graph, gen, project.Moved, sharer, packageID, want, infoFor)
	})
}

// cachedInfo is the infoFor of ProjectGraph.Limits over the metadata
// already read.
func (a *Adapter) cachedInfo(sources nugetconfig.Workspace) func(*msbuild.ParsedProject, string) *feed.PackageInfo {
	return func(owner *msbuild.ParsedProject, id string) *feed.PackageInfo {
		metadata, ok := a.cachedMetadata(sources.Mapping, id, sources.Mapping.ScopesForPaths(owner.FilePath))
		if !ok {
			return nil
		}
		return metadata.Info
	}
}

// referenceBlockers are the needs of every sharer as blockers of project,
// each reference once.
func referenceBlockers(project ecosystem.Project, sharers []*msbuild.ParsedProject, needs func(*msbuild.ParsedProject) []Need) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	seen := map[string]bool{}
	for _, sharer := range sharers {
		for _, limit := range needs(sharer) {
			key := OwnerKey(filepath.Clean(limit.Project)) + "\x00" + strings.ToLower(limit.Name)
			if seen[key] {
				continue
			}
			seen[key] = true
			b := ecosystem.Blocker{Dep: -1, Requested: limit.Requested, Minimum: limit.Minimum, Limit: limit.Limit, Ceiling: limit.Ceiling, Project: limit.Project, Name: limit.Name}
			if sameFile(limit.Project, project.Manifest) {
				at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
					return d.Role != ecosystem.RoleDownload && strings.EqualFold(d.Name, limit.Name)
				})
				if at < 0 {
					continue
				}
				b.Dep, b.Project, b.Name = at, "", ""
			}
			out = append(out, b)
		}
	}
	return out
}

// limitMemo remembers ProjectGraph.Limits for one graph and metadata
// generation. Rows ask about every version of every package each time
// they are built, and few packages are bounded by anything.
type limitMemo struct {
	graph *ProjectGraph
	gen   uint64
	// installed are the limits of the installed versions, and after those of
	// the ones moved, the update last asked about, leaves.
	installed boundMemo
	after     *boundMemo
	moved     *ecosystem.Moves
	// ceilings is graph.Ceilings, without prereleases and with, each nil
	// until read; companions is each answer of Companions.
	ceilings   [2]*Ceilings
	companions map[companionAsked][]ecosystem.Blocker
	// indirect follows the dependencies of new versions, nil until asked,
	// and indirectNeeds is each answer, by project, package and version.
	indirect      *Indirect
	indirectNeeds map[[3]string][]Need
	// linkedNeeds is each answer of LinkedBlockers, by the same.
	linkedNeeds map[[3]string][]Need
	// configs are the packages.config files, as far as asked.
	configs map[*msbuild.ParsedProject]*configState
	// views is each answer of frameworkViews.
	views map[*msbuild.ParsedProject][]*msbuild.ParsedProject
}

// boundMemo is what limitMemo knows for one set of versions.
type boundMemo struct {
	// bounded is, by project (restoreKey) and lower-cased package ID,
	// whether anything the project's restores reach bounds the package from
	// above at all; needs is each answer, by project, package and version.
	bounded map[[2]string]bool
	needs   map[[3]string][]Need
	// upper is graph.UpperBounded, nil until read. A package not in it is
	// capped nowhere.
	upper *UpperBounds
}

func newBoundMemo() boundMemo {
	return boundMemo{bounded: map[[2]string]bool{}, needs: map[[3]string][]Need{}}
}

// bounds is what m knows for the installed versions, or for those moved leaves.
func (m *limitMemo) bounds(moved *ecosystem.Moves) *boundMemo {
	if moved == nil {
		return &m.installed
	}
	if m.moved != moved {
		after := newBoundMemo()
		m.moved, m.after = moved, &after
	}
	return m.after
}

// sharerMemo remembers sharersOf for one graph's workspace: it reads only
// the projects, and rows ask for it for every version they weigh.
type sharerMemo struct {
	graph *ProjectGraph
	of    map[sharerKey][]*msbuild.ParsedProject
	// entries are the sharers of each shared entry (sharersKnowing).
	entries map[string][]*msbuild.ParsedProject
	// takers is each answer of Adapter.takers, by lowercase package ID.
	takers map[string]map[string][]*msbuild.ParsedProject
}

type sharerKey struct {
	manifest, name, owner, condition string
	role                             ecosystem.Role
}

// sharers is sharersOf(workspace, p, project, dep), remembered while graph,
// the index of workspace, stays current. Callers only read it.
func (a *Adapter) sharers(graph *ProjectGraph, workspace []*msbuild.ParsedProject, p *msbuild.ParsedProject, project ecosystem.Project, dep ecosystem.Dependency) []*msbuild.ParsedProject {
	if graph == nil {
		return sharersOf(workspace, p, project, dep)
	}
	key := sharerKey{project.Manifest, strings.ToLower(dep.Name), dep.VersionOwner, dep.Condition, dep.Role}
	a.limitMu.Lock()
	defer a.limitMu.Unlock()
	a.sharersMemo.startFor(graph)
	out, ok := a.sharersMemo.of[key]
	if !ok {
		out = sharersKnowing(a.sharersMemo.entries, workspace, p, project, dep)
		a.sharersMemo.of[key] = out
	}
	return out
}

// startFor empties the memo unless it is graph's.
func (m *sharerMemo) startFor(graph *ProjectGraph) {
	if m.graph != graph || m.of == nil {
		*m = sharerMemo{graph: graph, of: map[sharerKey][]*msbuild.ParsedProject{}, entries: map[string][]*msbuild.ParsedProject{}, takers: map[string]map[string][]*msbuild.ParsedProject{}}
	}
}

// takers are the projects of workspace by the owner they take packageID's
// version from (PackageOwner), in order, remembered while graph, the index
// of workspace, stays current. Callers only read it.
func (a *Adapter) takers(graph *ProjectGraph, workspace []*msbuild.ParsedProject, packageID string) map[string][]*msbuild.ParsedProject {
	a.limitMu.Lock()
	defer a.limitMu.Unlock()
	a.sharersMemo.startFor(graph)
	key := strings.ToLower(packageID)
	out, ok := a.sharersMemo.takers[key]
	if !ok {
		out = map[string][]*msbuild.ParsedProject{}
		for _, project := range workspace {
			owner := PackageOwner(project, packageID)
			out[owner] = append(out[owner], project)
		}
		a.sharersMemo.takers[key] = out
	}
	return out
}

// restoreKey tells the views of a project apart that Limits answers
// differently for: its file, and the target frameworks it is limited to.
func restoreKey(p *msbuild.ParsedProject) string {
	key := p.FilePath
	for _, tf := range sortedFrameworks(p) {
		key += "\x00" + tf.String()
	}
	return key
}

// UpperBounds are the references of a graph whose installed version
// bounds a package from above, by lower-cased package ID, project file, and
// lower-cased reference name.
type UpperBounds struct {
	references map[string]map[string]map[string]bool
	projects   map[string]bool
}

// Has reports whether anything in the graph bounds the package with the
// lower-cased id from above.
func (b *UpperBounds) Has(id string) bool { return b != nil && len(b.references[id]) > 0 }

// within are the references of p that bound the package from above; all
// is set for a project the bounds do not cover, whose references must all
// be read.
func (b *UpperBounds) within(p *msbuild.ParsedProject, id string) (names map[string]bool, all bool) {
	if b == nil || !b.projects[p.FilePath] {
		return nil, true
	}
	return b.references[id][p.FilePath], false
}

// UpperBounded are the packages that a dependency group of the installed
// version of any reference in the graph bounds from above. Limits finds
// nothing for a package not among them, so a caller asking about many
// versions of many packages can skip those. infoFor is as for Limits.
func (graph *ProjectGraph) UpperBounded(infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) *UpperBounds {
	return graph.upperBounded(nil, infoFor)
}

// upperBounded is UpperBounded for the versions moved leaves.
func (graph *ProjectGraph) upperBounded(moved *ecosystem.Moves, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) *UpperBounds {
	upper := &UpperBounds{references: map[string]map[string]map[string]bool{}, projects: make(map[string]bool, len(graph.byKey))}
	bounds := map[*feed.PackageVersion][]string{}
	for _, project := range graph.byKey {
		upper.projects[project.FilePath] = true
		for ref := range project.Packages {
			requested := requestedOf(project, ref, moved)
			installed, known := literalDependencyRequest(requested)
			if !known {
				continue
			}
			info := infoFor(project, ref.Name)
			if info == nil {
				continue
			}
			at := slices.IndexFunc(info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.Equal(installed) })
			if at < 0 {
				continue
			}
			version := &info.Versions[at]
			ids, known := bounds[version]
			if !known {
				ids = upperBoundedBy(version)
				bounds[version] = ids
			}
			for _, id := range ids {
				projects := upper.references[id]
				if projects == nil {
					projects = map[string]map[string]bool{}
					upper.references[id] = projects
				}
				if projects[project.FilePath] == nil {
					projects[project.FilePath] = map[string]bool{}
				}
				projects[project.FilePath][strings.ToLower(ref.Name)] = true
			}
		}
	}
	return upper
}

// requestedOf is what p asks for of ref, or the version moved takes that to.
func requestedOf(p *msbuild.ParsedProject, ref msbuild.PackageReference, moved *ecosystem.Moves) string {
	if moved != nil {
		if to := moved.To(p.FilePath, ref.Name); to != "" {
			return to
		}
	}
	return cmp.Or(ref.Requested, ref.Version.String())
}

// upperBoundedBy are the lower-cased IDs of the packages a dependency group
// of v bounds from above.
func upperBoundedBy(v *feed.PackageVersion) []string {
	var ids []string
	for _, group := range v.DependencyGroups {
		for _, dependency := range group.Dependencies {
			if !strings.Contains(dependency.Range, ",") && !strings.HasPrefix(strings.TrimSpace(dependency.Range), "[") {
				continue // a plain minimum: no upper bound
			}
			if r, ok := nugetversion.ParseVersionRange(dependency.Range); ok && r.HasMax && !r.IsFloating() {
				ids = append(ids, strings.ToLower(dependency.ID))
			}
		}
	}
	return ids
}

// pastEveryBound is a version every upper bound caps: if it is not capped,
// no version is (an upper bound caps every version past one it caps).
var pastEveryBound = nugetversion.ParseSemVer("2147483647.0.0")

// limitMemoLocked is a.limits for graph and the metadata generation gen,
// started afresh when either changed. The caller holds limitMu.
func (a *Adapter) limitMemoLocked(graph *ProjectGraph, gen uint64) *limitMemo {
	if a.limits == nil || a.limits.graph != graph || a.limits.gen != gen {
		a.limits = &limitMemo{graph: graph, gen: gen, installed: newBoundMemo(), companions: map[companionAsked][]ecosystem.Blocker{}, indirectNeeds: map[[3]string][]Need{}, linkedNeeds: map[[3]string][]Need{}, views: map[*msbuild.ParsedProject][]*msbuild.ParsedProject{}, configs: map[*msbuild.ParsedProject]*configState{}}
	}
	return a.limits
}

// upperBounds is graph.upperBounded(moved, infoFor), remembered while graph and
// the metadata generation gen stay current.
func (a *Adapter) upperBounds(graph *ProjectGraph, gen uint64, moved *ecosystem.Moves, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) *UpperBounds {
	a.limitMu.Lock()
	memo := a.limitMemoLocked(graph, gen).bounds(moved)
	upper := memo.upper
	a.limitMu.Unlock()
	if upper == nil {
		upper = graph.upperBounded(moved, infoFor)
		a.limitMu.Lock()
		memo.upper = upper
		a.limitMu.Unlock()
	}
	return upper
}

// graphLimits is graph.Limits(sharer, packageID, want, infoFor) for the versions
// moved leaves, remembered while graph and the metadata generation gen stay
// current.
func (a *Adapter) graphLimits(graph *ProjectGraph, gen uint64, moved *ecosystem.Moves, sharer *msbuild.ParsedProject, packageID string, want nugetversion.SemVer, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) []Need {
	if !want.IsValid() {
		return nil
	}
	upper := a.upperBounds(graph, gen, moved, infoFor)
	id := strings.ToLower(packageID)
	if !upper.Has(id) {
		return nil
	}
	project := restoreKey(sharer)
	a.limitMu.Lock()
	memo := a.limitMemoLocked(graph, gen).bounds(moved)
	boundKey := [2]string{project, id}
	bounded, known := memo.bounded[boundKey]
	a.limitMu.Unlock()
	if !known {
		bounded = len(graph.limits(sharer, packageID, pastEveryBound, infoFor, upper, moved)) > 0
		a.limitMu.Lock()
		memo.bounded[boundKey] = bounded
		a.limitMu.Unlock()
	}
	if !bounded {
		return nil
	}
	key := [3]string{project, id, want.String()}
	a.limitMu.Lock()
	needs, known := memo.needs[key]
	a.limitMu.Unlock()
	if !known {
		needs = graph.limits(sharer, packageID, want, infoFor, upper, moved)
		a.limitMu.Lock()
		memo.needs[key] = needs
		a.limitMu.Unlock()
	}
	return needs
}

// Limits are the direct references of p whose installed version caps an
// update of packageID to to: a dependency group of the installed version,
// for one of p's target frameworks, allows packageID only up to a version
// to passes ("NSubstitute (>= 2.0.3 && < 6.0.0)"). Restore warns (NU1608),
// and a build that treats warnings as errors fails. Each comes with the
// oldest newer version of the reference that lifts the cap, as Minimum,
// or with Limit, what it allows, when infoFor knows none. infoFor gives a
// package's metadata from the project's sources, or nil when it is not
// known; a reference without it caps nothing.
func Limits(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer, infoFor func(id string) *feed.PackageInfo) []Need {
	if !to.IsValid() {
		return nil
	}
	return limitsIn(p, sortedFrameworks(p), packageID, to, false, infoFor, nil, nil)
}

// ProjectGraph is the workspace's projects with their ProjectReferences,
// indexed for Limits.
type ProjectGraph struct {
	references map[string][]string
	byKey      map[string]*msbuild.ParsedProject
	// referencedBy are, by OwnerKey of a project file, the projects that
	// build against it, directly or through others.
	referencedBy map[string][]*msbuild.ParsedProject
	// projects are the workspace's, in order.
	projects []*msbuild.ParsedProject
	// bounds is each answer of boundsOf.
	boundsMu sync.Mutex
	bounds   map[*msbuild.ParsedProject][]upperBound
}

// NewProjectGraph indexes projects; references are their
// ProjectReferences, or nil to read them.
func NewProjectGraph(projects []*msbuild.ParsedProject, references map[string][]string) *ProjectGraph {
	if references == nil {
		references = ProjectReferences(projects)
	}
	g := &ProjectGraph{references: references, byKey: make(map[string]*msbuild.ParsedProject, len(projects)), referencedBy: map[string][]*msbuild.ParsedProject{}, projects: projects}
	for _, project := range projects {
		g.byKey[OwnerKey(filepath.Clean(project.FilePath))] = project
	}
	for _, project := range projects {
		self := OwnerKey(filepath.Clean(project.FilePath))
		for _, path := range references[project.FilePath] {
			if key := OwnerKey(filepath.Clean(path)); key != self {
				g.referencedBy[key] = append(g.referencedBy[key], project)
			}
		}
	}
	return g
}

// Limits are Limits over every restore an update of packageID in p
// reaches, so that a cap split across a ProjectReference is found: the
// restore of p and, unless p's reference is private (PrivateAssets all),
// of every project that references p, directly or through others. Each
// of those restores reads its own references and, except private ones,
// those of every project it references, directly or through others, for
// its own target frameworks. A project referencing a test library that
// has AutoFixture.AutoNSubstitute 4.18.1 caps NSubstitute below 6.0.0 in
// the library's references (NuGet's NU1107 in the referencing project),
// and a test project with NSubstitute is capped by AutoNSubstitute in a
// library it references (NU1608). Each Need names the project whose
// reference it is (Need.Project), once. infoFor gives a package's
// metadata from a project's own sources, or nil.
func (g *ProjectGraph) Limits(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer, infoFor func(project *msbuild.ParsedProject, id string) *feed.PackageInfo) []Need {
	return g.limits(p, packageID, to, infoFor, nil, nil)
}

// limits is Limits for the versions moved leaves, reading only the references
// upper says bound packageID from above: graph.upperBounded for the same moved
// and infoFor, or nil to read all.
func (g *ProjectGraph) limits(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer, infoFor func(project *msbuild.ParsedProject, id string) *feed.PackageInfo, upper *UpperBounds, moved *ecosystem.Moves) []Need {
	if !to.IsValid() {
		return nil
	}
	// The restores the update reaches: p's own, and those of the projects
	// that reference it.
	roots := []*msbuild.ParsedProject{p}
	if !privateReference(p, packageID) {
		roots = append(roots, g.referencedBy[OwnerKey(filepath.Clean(p.FilePath))]...)
	}
	var out []Need
	seen := map[string]bool{}
	add := func(needs []Need) {
		for _, need := range needs {
			key := OwnerKey(filepath.Clean(need.Project)) + "\x00" + strings.ToLower(need.Name)
			if !seen[key] {
				seen[key] = true
				out = append(out, need)
			}
		}
	}
	for _, root := range roots {
		frameworks := sortedFrameworks(root)
		add(limitsIn(root, frameworks, packageID, to, false, func(id string) *feed.PackageInfo { return infoFor(root, id) }, upper, moved))
		for _, path := range g.references[root.FilePath] {
			project := g.byKey[OwnerKey(filepath.Clean(path))]
			if project == nil {
				continue
			}
			add(limitsIn(project, frameworks, packageID, to, true, func(id string) *feed.PackageInfo { return infoFor(project, id) }, upper, moved))
		}
	}
	return out
}

// privateReference reports whether p's reference to packageID stays in
// p's own restore (PrivateAssets all), so it reaches no project that
// references p.
func privateReference(p *msbuild.ParsedProject, packageID string) bool {
	for ref := range p.Packages {
		if strings.EqualFold(ref.Name, packageID) {
			return isPrivate(ref)
		}
	}
	return false
}

// isPrivate reports whether ref flows to no project that references its
// project: PrivateAssets all.
func isPrivate(ref msbuild.PackageReference) bool {
	for _, asset := range strings.Split(ref.PrivateAssets, ";") {
		if strings.EqualFold(strings.TrimSpace(asset), "all") {
			return true
		}
	}
	return false
}

func sortedFrameworks(p *msbuild.ParsedProject) []framework.TargetFramework {
	frameworks := p.TargetFrameworks.ToSlice()
	slices.SortFunc(frameworks, func(a, b framework.TargetFramework) int { return strings.Compare(a.String(), b.String()) })
	return frameworks
}

// limitsIn are Limits for p's references, judged for frameworks, leaving
// out private references when skipPrivate (a project another builds
// against, whose private references stay in its own restore) and those
// upper says bound nothing here.
func limitsIn(p *msbuild.ParsedProject, frameworks []framework.TargetFramework, packageID string, to nugetversion.SemVer, skipPrivate bool, infoFor func(id string) *feed.PackageInfo, upper *UpperBounds, moved *ecosystem.Moves) []Need {
	bounding, all := upper.within(p, strings.ToLower(packageID))
	if !all && len(bounding) == 0 {
		return nil
	}
	var refs []msbuild.PackageReference
	for ref := range p.Packages {
		if !all && !bounding[strings.ToLower(ref.Name)] {
			continue
		}
		if !strings.EqualFold(ref.Name, packageID) && (!skipPrivate || !isPrivate(ref)) {
			refs = append(refs, ref)
		}
	}
	slices.SortFunc(refs, func(a, b msbuild.PackageReference) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	var out []Need
	for _, ref := range refs {
		requested := requestedOf(p, ref, moved)
		installed, known := literalDependencyRequest(requested)
		if !known {
			continue
		}
		info := infoFor(ref.Name)
		if info == nil {
			continue
		}
		at := slices.IndexFunc(info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.Equal(installed) })
		if at < 0 {
			continue
		}
		limit, capped := upperLimit(info.Versions[at].DependencyGroups, frameworks, packageID, to)
		if !capped {
			continue
		}
		need := Need{Name: ref.Name, Requested: requested, Limit: packageID + " " + limit, Project: p.FilePath}
		if moved != nil && moved.To(p.FilePath, ref.Name) != "" {
			at = 0 // the update leaves it there, whatever a newer one allows
		}
		for i := at - 1; i >= 0; i-- { // newest first: the oldest newer one first
			v := info.Versions[i]
			if v.Unlisted || v.SemVer.IsPreRelease() && !installed.IsPreRelease() {
				continue
			}
			if _, capped := upperLimit(v.DependencyGroups, frameworks, packageID, to); !capped {
				need.Minimum, need.Limit = ">="+v.SemVer.String(), ""
				break
			}
		}
		out = append(out, need)
	}
	return out
}

// upperLimit is the upper bound groups put on packageID for one of
// frameworks that to passes, as "< 6.0.0" or "<= 6.0.0". As in Needs,
// NuGet's nearest-framework choice is not guessed: a framework counts
// only when every group that applies to it caps the package, and the
// loosest of their bounds is the one given (AutoNSubstitute 4.18.1 caps
// NSubstitute below 5.0.0 for netstandard1.5 and below 6.0.0 for
// netstandard2.0, which net10.0 reads).
func upperLimit(groups []feed.DependencyGroup, frameworks []framework.TargetFramework, packageID string, to nugetversion.SemVer) (string, bool) {
	for _, target := range frameworks {
		applying := preflightDependencyGroups(groups, target)
		var loosest nugetversion.VersionRange
		capped := len(applying) > 0
		for _, group := range applying {
			r, ok := groupUpperLimit(group, packageID, to)
			if !ok {
				capped = false
				break
			}
			if loosest.Max.IsValid() && !r.Max.IsNewerThan(loosest.Max) && (!r.Max.Equal(loosest.Max) || loosest.IncludeMax) {
				continue
			}
			loosest = r
		}
		if !capped {
			continue
		}
		if loosest.IncludeMax {
			return "<= " + loosest.Max.String(), true
		}
		return "< " + loosest.Max.String(), true
	}
	return "", false
}

// groupUpperLimit is group's range for packageID when its upper bound is
// one to passes.
func groupUpperLimit(group feed.DependencyGroup, packageID string, to nugetversion.SemVer) (nugetversion.VersionRange, bool) {
	for _, dependency := range group.Dependencies {
		if !strings.EqualFold(dependency.ID, packageID) {
			continue
		}
		r, ok := nugetversion.ParseVersionRange(dependency.Range)
		if !ok || !r.HasMax || r.IsFloating() {
			return nugetversion.VersionRange{}, false
		}
		if to.IsNewerThan(r.Max) || to.Equal(r.Max) && !r.IncludeMax {
			return r, true
		}
		return nugetversion.VersionRange{}, false
	}
	return nugetversion.VersionRange{}, false
}

// blockersFor are needs, of the project file project was read from, as
// blockers of project. workspace are the projects that may share a central
// pin with it.
func blockersFor(workspace []*msbuild.ParsedProject, project ecosystem.Project, needs []Need) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for _, need := range needs {
		if need.Project != "" {
			// A central pin: no declaration of project's.
			out = append(out, ecosystem.Blocker{Dep: -1, Project: PinnedIn(workspace, need), Name: need.Name, Requested: need.Requested, Minimum: need.Minimum, Lack: need.Lack})
			continue
		}
		at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
			return d.Role != ecosystem.RoleDownload && strings.EqualFold(d.Name, need.Name)
		})
		if at < 0 {
			continue
		}
		out = append(out, ecosystem.Blocker{Dep: at, Requested: need.Requested, Minimum: need.Minimum})
	}
	return out
}

// Need is a package reference of a project that must move before another
// package can: the project asks for Requested, and the update needs
// Minimum, with ">=" or ">" before it.
type Need struct {
	Name, Requested, Minimum string
	// Limit is what Name allows of the package that would move, when it
	// caps the update and no version lifts the cap (Limits).
	Limit string
	// Ceiling is the version the compatible update targets stop Name at,
	// when Minimum is above it (Ceilings.Limits).
	Ceiling string
	// Lack is set for a dependency Project does not reference and no version meets:
	// what the sources have instead (Indirect.Needs).
	Lack string
	// Project is the file of the project whose reference it is, for
	// Limits and ProjectGraph.Limits. For Needs it is empty for a
	// reference of the project's own, and the central file for a
	// PackageVersion that pins a package the project only gets
	// transitively.
	Project string
}

// PinnedIn is where need, a central pin, can be moved: a project of
// projects that references the package and takes its version from the same
// entry, whose update moves the pin too, else the central file.
func PinnedIn(projects []*msbuild.ParsedProject, need Need) string {
	for _, p := range projects {
		if ReferencesPackage(p, need.Name) && sameFile(p.SourceFileForPackage(need.Name), need.Project) {
			return p.FilePath
		}
	}
	return need.Project
}

// Needs applies Blockers' rule to p, for an update of packageID to a
// version whose dependency groups are groups: the direct references of p
// the update needs newer first, by name. With
// CentralPackageTransitivePinningEnabled, a central PackageVersion sets
// the version of a package p only gets transitively too, and restore
// refuses one below what the update needs (NU1109), so it counts as well
// (Need.Project). infoFor is as for declaredFor.
func Needs(p *msbuild.ParsedProject, packageID string, groups []feed.DependencyGroup, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) []Need {
	ids := make(map[string]bool)
	for _, group := range groups {
		for _, dependency := range group.Dependencies {
			if !strings.EqualFold(dependency.ID, packageID) {
				ids[strings.ToLower(dependency.ID)] = true
			}
		}
	}
	references := make(map[string][]msbuild.PackageReference)
	for ref := range p.Packages {
		id := strings.ToLower(ref.Name)
		if ids[id] {
			references[id] = append(references[id], ref)
		}
	}
	frameworks := p.TargetFrameworks.ToSlice()
	slices.SortFunc(frameworks, func(a, b framework.TargetFramework) int { return strings.Compare(a.String(), b.String()) })
	groupsByTarget := make(map[framework.TargetFramework][]feed.DependencyGroup)
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)
	var out []Need
	for _, id := range sorted {
		have, ok := declaredFor(p, id, references[id], infoFor)
		if !ok || !have.known {
			continue
		}
		name, current := have.name, have.at
		for _, target := range frameworks {
			targetGroups, cached := groupsByTarget[target]
			if !cached {
				targetGroups = preflightDependencyGroups(groups, target)
				groupsByTarget[target] = targetGroups
			}
			if len(targetGroups) == 0 {
				continue
			}
			var required nugetversion.SemVer
			requiredInclusive, conflict := false, false
			for _, group := range targetGroups {
				minimum, inclusive, found := dependencyGroupMinimum(group, name)
				if !found || current.IsNewerThan(minimum) || (!minimum.IsNewerThan(current) && inclusive) || have.floatsTo(minimum) {
					conflict = false
					break
				}
				if !conflict || required.IsNewerThan(minimum) {
					required, requiredInclusive = minimum, inclusive
				} else if !minimum.IsNewerThan(required) {
					requiredInclusive = requiredInclusive || inclusive
				}
				conflict = true
			}
			if !conflict {
				continue
			}
			operator := ">="
			if !requiredInclusive {
				operator = ">"
			}
			out = append(out, Need{Name: name, Requested: have.requested, Minimum: operator + required.String(), Project: have.pinnedIn})
			break // one blocker per dependency, whichever framework found it
		}
	}
	return out
}

// declared is the version a project's restore takes of a package because
// a file says so.
type declared struct {
	name, requested string
	// at is the version restore takes for requested: the one it names, or of
	// those the sources list the lowest in a range and the newest a float
	// matches. known is whether that is known; unread is set when it takes the
	// package's metadata to know, and at is then the lowest requested allows.
	at            nugetversion.SemVer
	known, unread bool
	// float is what a floating requested matches, or nil.
	float *nugetversion.FloatRange
	// pinnedIn is the central file of a PackageVersion that pins a package
	// the project only gets transitively; empty for a reference.
	pinnedIn string
}

// declaredFor is what p, whose references to the package with the
// lower-cased id are refs, declares of it: one reference, or a central pin
// with CentralPackageTransitivePinningEnabled. ok is false without either;
// several references, such as one per framework, name no one version.
// infoFor gives a package's metadata from a project's sources, or nil when it
// is not known, to tell what restore takes for a range or a float.
func declaredFor(p *msbuild.ParsedProject, id string, refs []msbuild.PackageReference, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) (d declared, ok bool) {
	switch pin, pinned := p.CentralVersions[id]; {
	case len(refs) == 1:
		d.name, d.requested = refs[0].Name, refs[0].Requested
		if d.requested == "" {
			d.requested = refs[0].Version.String()
		}
	case len(refs) > 1:
		return declared{name: refs[0].Name}, true
	case p.CentralTransitivePinning && pinned && pin.VersionKnown && !pin.Conditional && !pin.Global:
		d.name, d.requested, d.pinnedIn = pin.ID, pin.Version, pin.Owner
	default:
		return declared{}, false
	}
	if d.at, d.known = literalDependencyRequest(d.requested); d.known {
		return d, true
	}
	r, readable := nugetversion.ParseVersionRange(d.requested)
	if !readable || !r.HasMin {
		return d, true // restore holds nothing against "(,9.0.0)"
	}
	if r.IsFloating() {
		d.float = &r.Float
	}
	if info := infoFor(p, id); info != nil {
		d.at, d.known = feed.ResolveRequestedVersion(d.requested, info.Versions)
	} else {
		d.at, d.unread = r.Min, true
	}
	return d, true
}

// floatsTo reports whether d floats over at: restore refuses no need of a
// version a float matches, even one it does not find.
func (d declared) floatsTo(at nugetversion.SemVer) bool {
	return d.float != nil && d.float.Satisfies(at)
}

// preflightDependencyGroups are the groups of a version that apply to
// target: an exact framework group, or else every compatible group, or
// else the AssetTargetFallback ones. A group whose framework is unknown
// makes the choice unknowable, so none apply.
func preflightDependencyGroups(groups []feed.DependencyGroup, target framework.TargetFramework) []feed.DependencyGroup {
	if target.IsUnsupported() {
		return nil
	}
	var exact, compatible, fallback []feed.DependencyGroup
	unknown := false
	for _, group := range groups {
		groupFramework := framework.ParsePackageFramework(group.TargetFramework)
		if framework.SameFramework(groupFramework, target) {
			exact = append(exact, group)
		}
		if groupFramework.IsUnsupported() {
			unknown = true
			continue
		}
		switch target.CompatibilityWith([]framework.TargetFramework{groupFramework}) {
		case framework.FrameworkCompatible:
			compatible = append(compatible, group)
		case framework.FrameworkFallback:
			fallback = append(fallback, group)
		}
	}
	switch {
	case len(exact) > 0:
		return exact
	case unknown:
		return nil
	case len(compatible) > 0:
		return compatible
	}
	return fallback
}

// literalDependencyRequest is the version a request names exactly: a
// plain version or an exact pin. Ranges and floats name none.
func literalDependencyRequest(requested string) (nugetversion.SemVer, bool) {
	value := strings.TrimSpace(requested)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") && !strings.Contains(value, ",") {
		value = value[1 : len(value)-1]
	}
	if strings.ContainsAny(value, "[](),*") || projectedit.ValidateVersion(value) != nil {
		return nugetversion.SemVer{}, false
	}
	return nugetversion.ParseSemVer(value), true
}

// dependencyGroupMinimum is the lowest version of packageID group asks
// for, and whether that bound is inclusive. A package listed twice is
// ambiguous, and counts as not found.
func dependencyGroupMinimum(group feed.DependencyGroup, packageID string) (nugetversion.SemVer, bool, bool) {
	var result nugetversion.SemVer
	inclusive, found := false, false
	for _, dependency := range group.Dependencies {
		if !strings.EqualFold(dependency.ID, packageID) {
			continue
		}
		if found {
			return nugetversion.SemVer{}, false, false
		}
		var known bool
		result, inclusive, known = dependencyMinimum(dependency.Range)
		if !known {
			return nugetversion.SemVer{}, false, false
		}
		found = true
	}
	return result, inclusive, found
}

// dependencyMinimum is a dependency range's lower bound and whether it is
// inclusive; ok is false for a range without one, or one that is empty.
func dependencyMinimum(expression string) (nugetversion.SemVer, bool, bool) {
	value := strings.TrimSpace(expression)
	if projectedit.ValidateVersion(value) != nil {
		return nugetversion.SemVer{}, false, false
	}
	if minimum, known := literalDependencyRequest(value); known {
		return minimum, true, true
	}
	if len(value) < 3 || !strings.ContainsAny(value[:1], "[(") || !strings.Contains(value, ",") {
		return nugetversion.SemVer{}, false, false
	}
	lower, upper, _ := strings.Cut(value[1:len(value)-1], ",")
	minimum, known := literalDependencyRequest(lower)
	if !known {
		return nugetversion.SemVer{}, false, false
	}
	inclusive := value[0] == '['
	if strings.TrimSpace(upper) != "" {
		maximum, known := literalDependencyRequest(upper)
		if !known || minimum.IsNewerThan(maximum) || (!maximum.IsNewerThan(minimum) && (!inclusive || value[len(value)-1] != ']')) {
			return nugetversion.SemVer{}, false, false
		}
	}
	return minimum, inclusive, true
}
