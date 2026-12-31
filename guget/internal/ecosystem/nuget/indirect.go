package nuget

import (
	"cmp"
	"fmt"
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
)

// Indirect finds the references an update needs newer through packages the
// project does not declare: EntityFrameworkCore.Sqlite 11 needs Sqlite.Core
// 11, which needs Relational 11, and restore refuses a project that keeps
// Relational 9 (NU1605). Needs reads only the first of those steps.
//
// It follows only what the update changes. A dependency the version in use
// asks for just as high is in today's restore already, so what is under it
// needs nothing new. It is safe for concurrent use.
type Indirect struct {
	mu sync.Mutex
	packageReader
	// answered reports that every source a project may take a package from
	// answered for it, so what they lack is on none; and provided that its
	// restore gets a dependency without a package.
	answered func(*msbuild.ParsedProject, string) bool
	provided func(*msbuild.ParsedProject, framework.TargetFramework, minimum) bool
	// declared are what each project declares, and walks the updates
	// followed: the projects of a shared version entry, and those that
	// build against them, ask for the same ones.
	declared map[*msbuild.ParsedProject]map[string]declared
	walks    map[walkKey]*indirectWalk
}

// walkKey is one update in one project's restore: info's version at index
// at, for the one at index was.
type walkKey struct {
	root    *msbuild.ParsedProject
	info    *feed.PackageInfo
	at, was int
}

// NewIndirect reads packages with infoFor, which gives a package's metadata
// from a project's own sources, or nil when it is not known.
func NewIndirect(infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) *Indirect {
	never := func(*msbuild.ParsedProject, string) bool { return false }
	return &Indirect{packageReader: newPackageReader(infoFor), answered: never, provided: func(*msbuild.ParsedProject, framework.TargetFramework, minimum) bool { return false }, declared: map[*msbuild.ParsedProject]map[string]declared{}, walks: map[walkKey]*indirectWalk{}}
}

// Name is id, a lower-cased ID Unread gives, as the dependency groups that
// name it write it.
func (x *Indirect) Name(id string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return cmp.Or(x.names[id], id)
}

// Needs are the references of p, and its central pins, that moving
// packageID to to needs newer, as the package function Needs gives them,
// directly or through packages whose metadata is known, and before them the
// dependencies no version meets (Need.Lack).
func (x *Indirect) Needs(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []Need {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.follow(p, p, packageID, to).tooOld()
}

// LinkedNeeds are what moving packageID in p to to needs of other
// projects: the restore of each project that builds against p reads p's
// references too, and refuses one of its own that is older than to needs
// (NU1605), directly or through other packages. A project in one of those
// restores, or in p's, that allows such a package only below what to needs
// is in the way too (NU1608). Each Need names its project.
//
// A project that references packageID itself has its own version of it, so
// p's does not reach its restore.
//
// A packages.config project that builds against p gets nothing from restore,
// but p's packages run with the versions its file lists, so those count too.
func (x *Indirect) LinkedNeeds(g *ProjectGraph, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []Need {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []Need
	add := func(project string, need Need) {
		need.Project = project
		at := slices.IndexFunc(out, func(n Need) bool { return n.Project == project && strings.EqualFold(n.Name, need.Name) })
		switch {
		case at < 0:
			out = append(out, need)
		case needMinimum(need).IsNewerThan(needMinimum(out[at])):
			out[at] = need
		}
	}
	for _, root := range g.restoresOf(p, packageID) {
		w := x.follow(root, p, packageID, to)
		if w == nil {
			continue
		}
		if root != p {
			own := x.follow(p, p, packageID, to)
			for _, need := range w.tooOld() {
				if need.Lack != "" && root.UsesPackagesConfig() {
					continue // nothing restores it there
				}
				if need.Lack != "" && slices.ContainsFunc(own.lacks, func(n Need) bool { return n.Name == need.Name }) {
					continue // p's own restore lacks it
				}
				if need.Project == "" {
					add(root.FilePath, need)
				} else {
					add(PinnedIn(g.projects, need), need)
				}
			}
		}
		for _, path := range g.references[root.FilePath] {
			q := g.byKey[OwnerKey(filepath.Clean(path))]
			if q == nil || sameFile(q.FilePath, p.FilePath) || q == root {
				continue
			}
			for _, bound := range g.boundsOf(q) {
				if at, raised := w.raised.at(bound.id); raised && (at.IsNewerThan(bound.max) || at.Equal(bound.max) && !bound.inclusive) {
					add(q.FilePath, Need{Name: bound.name, Requested: bound.requested, Minimum: ">=" + at.String()})
				}
			}
		}
	}
	return out
}

// LinkedUnread is Unread for LinkedNeeds: the packages to read, and the
// projects whose restores need each.
func (x *Indirect) LinkedUnread(g *ProjectGraph, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) map[string][]*msbuild.ParsedProject {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := map[string][]*msbuild.ParsedProject{}
	for _, root := range g.restoresOf(p, packageID) {
		w := x.follow(root, p, packageID, to)
		if w == nil || len(w.found.unread) == 0 {
			continue
		}
		bounded := slices.ContainsFunc(g.references[root.FilePath], func(path string) bool {
			q := g.byKey[OwnerKey(filepath.Clean(path))]
			return q != nil && !sameFile(q.FilePath, p.FilePath) && q != root && len(g.boundsOf(q)) > 0
		})
		if !bounded && root == p {
			continue
		}
		for _, id := range w.found.unread {
			out[id] = append(out[id], root)
		}
	}
	return out
}

// restoresOf are the projects whose restores read p's reference to
// packageID: p, and unless the reference is private, those that build
// against p and do not reference the package themselves, those with a
// packages.config too.
func (g *ProjectGraph) restoresOf(p *msbuild.ParsedProject, packageID string) []*msbuild.ParsedProject {
	out := []*msbuild.ParsedProject{p}
	if !privateReference(p, packageID) {
		for _, root := range g.referencedBy[OwnerKey(filepath.Clean(p.FilePath))] {
			if !ReferencesPackage(root, packageID) && !listsPackage(root, packageID) {
				out = append(out, root)
			}
		}
	}
	return out
}

// upperBound is a project's reference that allows a package only up to a
// version: [9.0.23], or [9.0.0,10.0.0).
type upperBound struct {
	id, name, requested string
	max                 nugetversion.SemVer
	inclusive           bool
}

// boundsOf are p's references with an upper bound that reach the projects
// building against p.
func (g *ProjectGraph) boundsOf(p *msbuild.ParsedProject) []upperBound {
	g.boundsMu.Lock()
	defer g.boundsMu.Unlock()
	out, known := g.bounds[p]
	if known {
		return out
	}
	for ref := range p.Packages {
		r, ok := nugetversion.ParseVersionRange(ref.Requested)
		if !ok || !r.HasMax || r.IsFloating() || isPrivate(ref) {
			continue
		}
		out = append(out, upperBound{strings.ToLower(ref.Name), ref.Name, ref.Requested, r.Max, r.IncludeMax})
	}
	slices.SortFunc(out, func(a, b upperBound) int { return strings.Compare(a.id, b.id) })
	if g.bounds == nil {
		g.bounds = map[*msbuild.ParsedProject][]upperBound{}
	}
	g.bounds[p] = out
	return out
}

// tooOld are the dependencies no version meets, and the declared packages
// the update needs newer.
func (w *indirectWalk) tooOld() []Need {
	if w == nil {
		return nil
	}
	out := slices.Clone(w.lacks)
	for _, m := range w.found.needs {
		have := w.declared[m.id]
		if have.known && m.at.IsNewerThan(have.at) && !have.floatsTo(m.at) {
			out = append(out, Need{Name: have.name, Requested: have.requested, Minimum: ">=" + m.at.String(), Project: have.pinnedIn})
		}
	}
	return out
}

// Unread are the packages whose metadata is not known and that Needs would
// read, by lower-cased ID. That p declares nothing else, or the others at their
// newest versions, is no reason to skip the read: a package can need one, or a
// version of one, that no source has.
func (x *Indirect) Unread(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	w := x.follow(p, p, packageID, to)
	if w == nil {
		return nil
	}
	return w.found.unread
}

// indirectWalk is one update followed through one project's restore.
type indirectWalk struct {
	reader   *Indirect
	project  *msbuild.ParsedProject
	declared map[string]declared
	seen     map[indirectStep]bool
	found    reach
	// raised are the packages the update asks for newer than before,
	// declared or not, each at the highest version asked for.
	raised reach
	// lacks are the dependencies no source has a version for.
	lacks []Need
}

// indirectStep is a package that moves from the version at index was, or -1
// when the restore gets it only now, to the one at index at.
type indirectStep struct {
	target  framework.TargetFramework
	id      string
	at, was int
}

// follow follows the update of packageID in p to to through the restore of
// root: p, or a project that builds against p. Nil when to is not known.
func (x *Indirect) follow(root, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) *indirectWalk {
	self := strings.ToLower(packageID)
	info := x.info(p, self)
	if info == nil || !to.IsValid() {
		return nil
	}
	at := info.IndexOf(to)
	if at < 0 {
		return nil
	}
	was := -1
	for ref := range p.Packages {
		// The oldest of several: what it asks for, all of them do or more.
		if strings.EqualFold(ref.Name, self) && ref.Version.IsValid() {
			was = max(was, info.IndexOf(ref.Version))
		}
	}
	if pin := x.declaredBy(p)[self]; was < 0 && pin.pinnedIn != "" && pin.known {
		was = info.IndexOf(pin.at)
	}
	key := walkKey{root, info, at, was}
	if w := x.walks[key]; w != nil {
		return w
	}
	w := &indirectWalk{reader: x, project: root, declared: x.declaredBy(root), seen: map[indirectStep]bool{}}
	targets := sortedFrameworks(root)
	if root != p && root.UsesPackagesConfig() {
		targets = frameworksUsed(p, targets)
	}
	for _, target := range targets {
		w.step(indirectStep{target, self, at, was}, info)
	}
	w.found.needs = slices.DeleteFunc(w.found.needs, func(m minimum) bool { return m.id == self })
	slices.Sort(w.found.unread)
	x.walks[key] = w
	return w
}

// declaredBy is what p declares, by lower-cased ID.
func (x *Indirect) declaredBy(p *msbuild.ParsedProject) map[string]declared {
	if known := x.declared[p]; known != nil {
		return known
	}
	references := map[string][]msbuild.PackageReference{}
	for ref := range p.Packages {
		id := strings.ToLower(ref.Name)
		references[id] = append(references[id], ref)
	}
	if p.UsesPackagesConfig() {
		for _, entry := range p.PackagesConfig.Packages {
			references[strings.ToLower(entry.ID)] = []msbuild.PackageReference{{Name: entry.ID, Version: nugetversion.ParseSemVer(entry.Version), Requested: entry.Version}}
		}
	}
	out := make(map[string]declared, len(references))
	for id, refs := range references {
		out[id], _ = declaredFor(p, id, refs, x.info)
	}
	if p.CentralTransitivePinning {
		for id := range p.CentralVersions {
			if len(references[id]) == 0 {
				if pin, ok := declaredFor(p, id, nil, x.info); ok {
					out[id] = pin
				}
			}
		}
	}
	x.declared[p] = out
	return out
}

// frameworksUsed are the frameworks of p that projects for targets build
// against, whose packages come along: all of p's where that is not known.
func frameworksUsed(p *msbuild.ParsedProject, targets []framework.TargetFramework) []framework.TargetFramework {
	has := sortedFrameworks(p)
	var out []framework.TargetFramework
	for _, target := range targets {
		at, err := framework.Nearest(target, has)
		if err != nil || at < 0 {
			return has
		}
		if !slices.Contains(out, has[at]) {
			out = append(out, has[at])
		}
	}
	return out
}

// listsPackage reports whether p's packages.config lists packageID.
func listsPackage(p *msbuild.ParsedProject, packageID string) bool {
	return p.UsesPackagesConfig() && slices.ContainsFunc(p.PackagesConfig.Packages, func(entry msbuild.ConfigPackage) bool { return strings.EqualFold(entry.ID, packageID) })
}

// step follows what one package's new version asks for and the version it
// had did not: up to a declared package, which restore takes at the
// declared version, and through any other at the lowest version asked for.
func (w *indirectWalk) step(s indirectStep, info *feed.PackageInfo) {
	if w.seen[s] {
		return
	}
	w.seen[s] = true
	before := map[string]nugetversion.SemVer{}
	if s.was >= 0 {
		for _, m := range w.reader.minimumsOf(info.Versions[s.was].DependencyGroups, s.target) {
			before[m.id] = m.at
		}
	}
	for _, dependency := range w.reader.minimumsOf(info.Versions[s.at].DependencyGroups, s.target) {
		old, had := before[dependency.id]
		if !had || dependency.at.IsNewerThan(old) {
			w.raised.need(dependency)
		}
		have, isDeclared := w.declared[dependency.id]
		if isDeclared {
			w.found.need(dependency)
			if have.unread && dependency.at.IsNewerThan(have.at) && !have.floatsTo(dependency.at) {
				w.found.skip(dependency.id)
			}
			if have.pinnedIn == "" {
				continue // its own update answers for what it needs
			}
		}
		if had && !dependency.at.IsNewerThan(old) {
			continue
		}
		if isDeclared && have.known && !dependency.at.IsNewerThan(have.at) {
			if had {
				continue // the pin sets it before and after
			}
			dependency.at = have.at
		}
		next := w.reader.info(w.project, dependency.id)
		if next == nil || !isDeclared && !dependency.inRange(next) {
			switch {
			case w.reader.provided(w.project, s.target, dependency):
			case w.reader.answered(w.project, dependency.id):
				w.lack(dependency, next)
			default:
				w.found.skip(dependency.id)
			}
			continue
		}
		at, was := lowestFrom(next, dependency.at), -1
		if had {
			was = lowestFrom(next, old)
		}
		if at >= 0 && at != was {
			w.step(indirectStep{s.target, dependency.id, at, was}, next)
		}
	}
}

// lack notes that no source has a version of m, whose metadata is info, or nil
// when none has the package.
func (w *indirectWalk) lack(m minimum, info *feed.PackageInfo) {
	need := Need{Name: w.reader.names[m.id], Minimum: ">=" + m.at.String(), Lack: "which no source has", Project: w.project.FilePath}
	if r, ok := nugetversion.ParseVersionRange(m.ranges[0]); ok && r.HasMin {
		if !r.IncludeMin {
			need.Minimum = need.Minimum[:1] + m.at.String()
		}
		if r.HasMax {
			need.Minimum += map[bool]string{true: " <=", false: " <"}[r.IncludeMax] + r.Max.String()
		}
	}
	if info != nil && len(info.Versions) > 0 {
		newest := info.Versions[0].SemVer
		if at := slices.IndexFunc(info.Versions, func(v feed.PackageVersion) bool { return !v.SemVer.IsPreRelease() }); at >= 0 && !m.at.IsPreRelease() {
			newest = info.Versions[at].SemVer
		}
		need.Lack = "newest is " + newest.String()
	}
	if !slices.ContainsFunc(w.lacks, func(n Need) bool { return n.Name == need.Name }) {
		w.lacks = append(w.lacks, need)
	}
}

// inRange reports whether restore finds a version of info for m, going by the
// range of any group that may apply.
func (m minimum) inRange(info *feed.PackageInfo) bool {
	versions := make([]nugetversion.SemVer, len(info.Versions))
	for i, v := range info.Versions {
		versions[i] = v.SemVer
	}
	return slices.ContainsFunc(m.ranges, func(expression string) bool {
		r, ok := nugetversion.ParseVersionRange(expression)
		_, found := r.FindBestMatch(versions)
		return !ok || found
	})
}

// MergeNeeds is needs with more, each package once, at the higher minimum.
func MergeNeeds(needs, more []Need) []Need {
	out := slices.Clone(needs)
	for _, need := range more {
		at := slices.IndexFunc(out, func(n Need) bool { return strings.EqualFold(n.Name, need.Name) && n.Project == need.Project })
		if at < 0 {
			out = append(out, need)
			continue
		}
		if needMinimum(need).IsNewerThan(needMinimum(out[at])) {
			out[at].Minimum = need.Minimum
		}
	}
	return out
}

func needMinimum(need Need) nugetversion.SemVer {
	lower, _, _ := strings.Cut(strings.TrimLeft(need.Minimum, ">="), " ")
	return nugetversion.ParseSemVer(lower)
}

// indirectNeeds is Indirect.Needs over the metadata already read,
// remembered while graph and the metadata generation gen stay current.
func (a *Adapter) indirectNeeds(graph *ProjectGraph, gen uint64, sources nugetconfig.Workspace, p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []Need {
	key := [3]string{restoreKey(p), strings.ToLower(packageID), to.String()}
	a.limitMu.Lock()
	memo := a.limitMemoLocked(graph, gen)
	out, known := memo.indirectNeeds[key]
	x := a.indirectLocked(memo, sources)
	a.limitMu.Unlock()
	if known {
		return out
	}
	out = x.Needs(p, packageID, to)
	a.limitMu.Lock()
	memo.indirectNeeds[key] = out
	a.limitMu.Unlock()
	return out
}

// LinkedBlockers are what other projects that restore with project must
// change before its declaration dep can move to to (Indirect.LinkedNeeds).
// Like Blockers, it reads only metadata already read.
func (a *Adapter) LinkedBlockers(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" || InPackagesConfig(project.Dependencies[dep]) {
		return nil
	}
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	graph, sources, err, gen := a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if p == nil || graph == nil || err != nil {
		return nil
	}
	name, want := project.Dependencies[dep].Name, nugetversion.ParseSemVer(to.Version)
	key := [3]string{restoreKey(p), strings.ToLower(name), want.String()}
	a.limitMu.Lock()
	memo := a.limitMemoLocked(graph, gen)
	needs, known := memo.linkedNeeds[key]
	x := a.indirectLocked(memo, sources)
	a.limitMu.Unlock()
	if !known {
		needs = x.LinkedNeeds(graph, p, name, want)
		a.limitMu.Lock()
		memo.linkedNeeds[key] = needs
		a.limitMu.Unlock()
	}
	var out []ecosystem.Blocker
	for _, need := range needs {
		out = append(out, ecosystem.Blocker{Dep: -1, Project: need.Project, Name: need.Name, Requested: need.Requested, Minimum: need.Minimum, Lack: need.Lack})
	}
	return out
}

// indirectLocked is memo.indirect. The caller holds limitMu.
func (a *Adapter) indirectLocked(memo *limitMemo, sources nugetconfig.Workspace) *Indirect {
	if memo.indirect == nil {
		x, graph := NewIndirect(a.cachedInfo(sources)), memo.graph
		x.answered = func(p *msbuild.ParsedProject, id string) bool {
			return !slices.ContainsFunc(sources.Mapping.ScopesForPaths(p.FilePath), func(index int) bool {
				metadata, ok := a.cachedMetadata(sources.Mapping, id, []int{index})
				return !ok || unanswered(sources, id, index, metadata) != nil
			})
		}
		x.provided = func(root *msbuild.ParsedProject, target framework.TargetFramework, m minimum) bool {
			if slices.ContainsFunc(graph.references[root.FilePath], func(path string) bool {
				name := filepath.Base(path)
				return strings.EqualFold(strings.TrimSuffix(name, filepath.Ext(name)), m.id)
			}) {
				return true // restore takes the project of that name
			}
			if !target.IsNetCoreApp(10) {
				return false
			}
			limit, pruned := nearestPrune(target, pruneFrameworks)[m.id]
			return pruned && !m.at.IsNewerThan(limit)
		}
		memo.indirect = x
	}
	return memo.indirect
}

// unanswered is why metadata, the answer of the sources scope index may take
// package id from, does not show what they lack, or nil when it does.
func unanswered(sources nugetconfig.Workspace, id string, index int, metadata feed.PackageMetadata) error {
	if !MetadataAnswered(metadata) {
		return cmp.Or(metadata.Err, errNoSourceAnswered)
	}
	if len(metadata.Failures) > 0 {
		return fmt.Errorf("source %s failed: %w", metadata.Failures[0].Source, metadata.Failures[0].Err)
	}
	if folders := (scope{sources: sources, scopes: []int{index}}).unread(id); len(folders) > 0 {
		return fmt.Errorf("source %s is a folder, which Guget does not read", folders[0])
	}
	return nil
}

// unreadIndirect adds to out the packages to read for what moves need
// through packages no project declares, and has not been asked for.
func (a *Adapter) unreadIndirect(out []dependencyRequest, moves []ecosystem.PlannedMove) []dependencyRequest {
	a.mu.Lock()
	parsed, workspace, graph, sources, err, gen := a.parsed, a.workspace, a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if graph == nil || err != nil {
		return out
	}
	a.limitMu.Lock()
	x := a.indirectLocked(a.limitMemoLocked(graph, gen), sources)
	a.limitMu.Unlock()
	type step struct {
		project *msbuild.ParsedProject
		name    string
		to      nugetversion.SemVer
		linked  bool
	}
	var steps []step
	for _, move := range moves {
		p := parsed[move.Project.Manifest]
		if p == nil || move.Dep < 0 || move.Dep >= len(move.Project.Dependencies) {
			continue
		}
		d, to := move.Project.Dependencies[move.Dep], nugetversion.ParseSemVer(move.To)
		if InPackagesConfig(d) {
			continue
		}
		for _, sharer := range a.sharers(graph, workspace, p, move.Project, d) {
			steps = append(steps, step{sharer, d.Name, to, move.Linked})
		}
	}
	for _, s := range steps {
		for _, id := range x.Unread(s.project, s.name, s.to) {
			out = a.addRequest(out, sources, id, x.Name(id), s.project)
		}
		if !s.linked {
			continue
		}
		for id, roots := range x.LinkedUnread(graph, s.project, s.name, s.to) {
			for _, root := range roots {
				out = a.addRequest(out, sources, id, x.Name(id), root)
			}
		}
	}
	return out
}
