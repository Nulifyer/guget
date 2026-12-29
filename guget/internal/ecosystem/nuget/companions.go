package nuget

import (
	"cmp"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// Ceilings are the direct references of a graph that the compatible
// update targets keep below newer versions because those dropped a target
// framework (framework.FrameworkDropped), or need another reference above
// its own ceiling. They are safe for concurrent use.
type Ceilings struct {
	graph *ProjectGraph
	packageReader
	// prereleases lets every reference move to a prerelease (the
	// compatible policy).
	prereleases bool
	nodes       map[ceilingKey]*ceiling
	// heldIn are the files of the projects with a held reference: only
	// their restores can need one above its ceiling.
	heldIn map[string]bool

	// mu guards what is remembered while the questions are answered: the
	// reader, and restores by project.
	mu       sync.Mutex
	restores map[*msbuild.ParsedProject]*restore
}

// Name is id, a lower-cased ID Unread gives, as the dependency groups
// that name it write it.
func (c *Ceilings) Name(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(c.names[id], id)
}

// packageReader remembers what following dependencies reads of packages.
// It is not safe for concurrent use.
type packageReader struct {
	// infoFor gives a package's metadata from a project's own sources, or
	// nil when it is not known.
	infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo
	// infos are its answers by project file and lower-cased ID, and
	// minimums those of minimumsOf by the groups' first entry.
	infos    map[[2]string]*feed.PackageInfo
	minimums map[minimumsKey][]minimum
	// names are the packages' IDs as the dependency groups write them,
	// by lower-cased ID.
	names map[string]string
}

func newPackageReader(infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) packageReader {
	return packageReader{infoFor: infoFor, infos: map[[2]string]*feed.PackageInfo{}, minimums: map[minimumsKey][]minimum{}, names: map[string]string{}}
}

// restore is a project whose restore reads a reference being moved.
type restore struct {
	project *msbuild.ParsedProject
	targets []framework.TargetFramework
	// direct are the project's references by lower-cased ID, with their
	// node, or nil without one.
	direct map[string]*ceiling
	// reached remembers what each package version needs in this restore.
	reached map[packageAt]*reach
}

// packageAt is a package version, by its index in the metadata, in the
// restore of one target framework.
type packageAt struct {
	target, version int
	id              string // lower-cased
}

// reach is what a package version needs, directly or through packages the
// project does not reference.
type reach struct {
	// needs are the project's references it needs, by ID, each at the
	// highest version asked of it.
	needs []minimum
	// unread are the packages it could not be followed through.
	unread []string
}

func (r *reach) need(m minimum) {
	i, found := slices.BinarySearchFunc(r.needs, m.id, func(n minimum, id string) int { return strings.Compare(n.id, id) })
	if !found {
		r.needs = slices.Insert(r.needs, i, m)
	} else if m.at.IsNewerThan(r.needs[i].at) {
		r.needs[i] = m
	}
}

// at is the version needed of the package with the lower-cased id.
func (r *reach) at(id string) (nugetversion.SemVer, bool) {
	i, found := slices.BinarySearchFunc(r.needs, id, func(n minimum, id string) int { return strings.Compare(n.id, id) })
	if !found {
		return nugetversion.SemVer{}, false
	}
	return r.needs[i].at, true
}

func (r *reach) skip(id string) {
	if !slices.Contains(r.unread, id) {
		r.unread = append(r.unread, id)
	}
}

// minimum is a dependency and the lowest version asked of it.
type minimum struct {
	id string // lower-cased
	at nugetversion.SemVer
	// ranges are the ranges of the groups that may apply.
	ranges []string
}

type minimumsKey struct {
	groups *feed.DependencyGroup
	target framework.TargetFramework
}

// ceilingKey is one version entry: the file that sets it, and the ID.
// Entries of projects linked by ProjectReference share a node, as u gives
// them one version.
type ceilingKey struct{ owner, id string }

// member is a project of a node and the version it is at.
type member struct {
	project *msbuild.ParsedProject
	at      nugetversion.SemVer
}

type ceiling struct {
	name    string
	members []member
	info    *feed.PackageInfo
	targets set.Set[framework.TargetFramework]
	// installed is the oldest version a member is at.
	installed nugetversion.SemVer
	// gone are the target frameworks every member's version dropped
	// already, none unless every member is on a Dropped version. A Dropped
	// version that dropped nothing else may be offered.
	gone []string
	// at is the index in info.Versions of the newest version u may offer,
	// or -1 for none above installed.
	at   int
	held bool
}

func (c *ceiling) version() nugetversion.SemVer {
	if c.at < 0 {
		return c.installed
	}
	return c.info.Versions[c.at].SemVer
}

// next is the newest version u may offer at or after index i, skipping
// Dropped ones unless dropped is set or they dropped nothing but gone; -1
// when none is above installed.
func (c *ceiling) next(i int, dropped, prereleases bool) int {
	for ; i < len(c.info.Versions); i++ {
		v := &c.info.Versions[i]
		if !v.SemVer.IsNewerThan(c.installed) {
			break
		}
		if v.Unlisted || v.SemVer.IsPreRelease() && !prereleases && !c.installed.IsPreRelease() {
			continue
		}
		switch c.info.CompatibilityAt(i, c.targets) {
		case framework.FrameworkCompatible, framework.FrameworkFallback:
			return i
		case framework.FrameworkDropped:
			if dropped || subset(c.info.DroppedTargets(i, c.targets), c.gone) {
				return i
			}
		}
	}
	return -1
}

func ceilingKeyOf(p *msbuild.ParsedProject, name string) ceilingKey {
	owner := p.SourceFileForPackage(name)
	if owner == "" {
		owner = p.FilePath
	}
	return ceilingKey{OwnerKey(filepath.Clean(owner)), strings.ToLower(name)}
}

// Ceilings works them out from metadata in memory. It starts from the
// newest version of each reference that dropped nothing, and lowers those
// that need a held reference above its ceiling until none does, so chains
// and cycles settle: a ceiling only moves down, to the version in use at
// the lowest.
func (g *ProjectGraph) Ceilings(prereleases bool, infoFor func(*msbuild.ParsedProject, string) *feed.PackageInfo) *Ceilings {
	c := &Ceilings{graph: g, packageReader: newPackageReader(infoFor), prereleases: prereleases, nodes: map[ceilingKey]*ceiling{}, heldIn: map[string]bool{}, restores: map[*msbuild.ParsedProject]*restore{}}
	for _, p := range g.byKey {
		for ref := range p.Packages {
			if !ref.Version.IsValid() {
				continue
			}
			key := ceilingKeyOf(p, ref.Name)
			n := c.nodes[key]
			if n == nil {
				info := c.info(p, key.id)
				if info == nil {
					continue
				}
				n = &ceiling{name: ref.Name, info: info, targets: set.New[framework.TargetFramework]()}
				c.nodes[key] = n
			}
			n.members = append(n.members, member{p, ref.Version})
			for target := range p.TargetFrameworks {
				n.targets.Add(target)
			}
			if len(n.members) == 1 || n.installed.IsNewerThan(ref.Version) {
				n.installed = ref.Version
			}
		}
	}
	c.link()
	var order []*ceiling
	seen := map[*ceiling]bool{}
	for _, n := range c.nodes {
		if seen[n] {
			continue
		}
		seen[n] = true
		n.gone = n.droppedAlready()
		newest := n.next(0, true, prereleases)
		n.at = n.next(0, false, prereleases)
		if n.at != newest {
			c.hold(n)
		}
		order = append(order, n)
	}
	for changed := len(c.heldIn) > 0; changed; {
		changed = false
		for _, n := range order {
			for n.at >= 0 && c.blocks(n) {
				n.at = n.next(n.at+1, false, prereleases)
				c.hold(n)
				changed = true
			}
		}
	}
	return c
}

// droppedAlready are the target frameworks every member's version dropped,
// none when a member is on a version that is not Dropped.
func (n *ceiling) droppedAlready() []string {
	var gone []string
	for k, m := range n.members {
		i := n.info.IndexOf(m.at)
		if i < 0 || n.info.CompatibilityAt(i, n.targets) != framework.FrameworkDropped {
			return nil
		}
		own := n.info.DroppedTargets(i, n.targets)
		if k == 0 {
			gone = own
		} else {
			gone = slices.DeleteFunc(gone, func(t string) bool { return !slices.Contains(own, t) })
		}
	}
	return gone
}

// subset reports whether every member of a is in b.
func subset(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func (c *Ceilings) hold(n *ceiling) {
	n.held = true
	for _, m := range n.members {
		c.heldIn[m.project.FilePath] = true
	}
}

// link merges the nodes of projects that reference each other and both
// declare a package.
func (c *Ceilings) link() {
	for _, p := range c.graph.byKey {
		for _, path := range c.graph.references[p.FilePath] {
			q := c.graph.byKey[OwnerKey(filepath.Clean(path))]
			if q == nil || q == p {
				continue
			}
			for ref := range p.Packages {
				a, b := c.nodes[ceilingKeyOf(p, ref.Name)], c.nodes[ceilingKeyOf(q, ref.Name)]
				if a == nil || b == nil || a == b {
					continue
				}
				if len(a.members) < len(b.members) {
					a, b = b, a
				}
				a.members = append(a.members, b.members...)
				for target := range b.targets {
					a.targets.Add(target)
				}
				if a.installed.IsNewerThan(b.installed) {
					a.installed = b.installed
				}
				for _, m := range b.members {
					c.nodes[ceilingKeyOf(m.project, b.name)] = a
				}
			}
		}
	}
}

// blocks reports whether n at its ceiling needs a held reference above
// that one's ceiling, in a restore one of its projects reaches.
func (c *Ceilings) blocks(n *ceiling) bool {
	asked := map[string]bool{}
	for _, m := range n.members {
		for _, root := range c.roots(m.project, n.name) {
			if asked[root.FilePath] {
				continue
			}
			asked[root.FilePath] = true
			if len(c.needsIn(root, n.name, n.info, n.at, nil)) > 0 {
				return true
			}
		}
	}
	return false
}

// Any reports whether any reference is held: without one, Limits and
// Unread find nothing.
func (c *Ceilings) Any() bool { return c != nil && len(c.heldIn) > 0 }

// info is infoFor, asked once.
func (c *packageReader) info(p *msbuild.ParsedProject, id string) *feed.PackageInfo {
	key := [2]string{p.FilePath, id}
	info, ok := c.infos[key]
	if !ok {
		info = c.infoFor(p, id)
		c.infos[key] = info
	}
	return info
}

// restoreOf is p's restore, remembered for the graph's own projects. A
// caller may ask for a view of one limited to some frameworks, which has a
// restore of its own, or for the same project read again.
func (c *Ceilings) restoreOf(p *msbuild.ParsedProject) *restore {
	if own := c.graph.byKey[OwnerKey(filepath.Clean(p.FilePath))]; own != nil && maps.Equal(own.TargetFrameworks, p.TargetFrameworks) {
		p = own
	}
	if r := c.restores[p]; r != nil {
		return r
	}
	r := &restore{project: p, targets: sortedFrameworks(p), direct: make(map[string]*ceiling, p.Packages.Len()), reached: map[packageAt]*reach{}}
	for ref := range p.Packages {
		r.direct[strings.ToLower(ref.Name)] = c.nodes[ceilingKeyOf(p, ref.Name)]
	}
	if c.graph.byKey[OwnerKey(filepath.Clean(p.FilePath))] == p {
		c.restores[p] = r
	}
	return r
}

// Reached reports whether a restore an update of packageID in p reaches has
// a held reference.
func (c *Ceilings) Reached(p *msbuild.ParsedProject, packageID string) bool {
	return c.Any() && len(c.roots(p, packageID)) > 0
}

// Limits are the held references, in every restore an update of packageID
// in p to to reaches, that to needs above their ceiling, directly or
// through packages whose metadata infoFor knows.
func (c *Ceilings) Limits(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) []Need {
	var out []Need
	c.walk(p, packageID, to, nil, func(needs []Need) { out = append(out, needs...) })
	return out
}

// Unread are the packages whose metadata infoFor does not know and that
// Limits would read to follow to's dependencies, by lower-cased ID, with
// the projects whose restores need them. Empty when no restore the update
// reaches has a held reference.
func (c *Ceilings) Unread(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer) map[string][]*msbuild.ParsedProject {
	out := map[string][]*msbuild.ParsedProject{}
	c.walk(p, packageID, to, func(root *msbuild.ParsedProject, id string) {
		if !slices.Contains(out[id], root) {
			out[id] = append(out[id], root)
		}
	}, func([]Need) {})
	return out
}

func (c *Ceilings) walk(p *msbuild.ParsedProject, packageID string, to nugetversion.SemVer, unread func(*msbuild.ParsedProject, string), found func([]Need)) {
	if !c.Any() || !to.IsValid() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	info := c.info(p, strings.ToLower(packageID))
	if info == nil {
		return
	}
	at := info.IndexOf(to)
	if at < 0 {
		return
	}
	for _, root := range c.roots(p, packageID) {
		found(c.needsIn(root, packageID, info, at, unread))
	}
}

// roots are the projects with a held reference whose restore reads p's
// reference to packageID: p, and those that reference p.
func (c *Ceilings) roots(p *msbuild.ParsedProject, packageID string) []*msbuild.ParsedProject {
	var out []*msbuild.ParsedProject
	if c.heldIn[p.FilePath] {
		out = append(out, p)
	}
	if !privateReference(p, packageID) {
		for _, root := range c.graph.referencedBy[OwnerKey(filepath.Clean(p.FilePath))] {
			if c.heldIn[root.FilePath] {
				out = append(out, root)
			}
		}
	}
	return out
}

// needsIn are root's held references that version at of packageID needs
// above their ceiling. unread, when set, is told the packages it cannot be
// followed through.
func (c *Ceilings) needsIn(root *msbuild.ParsedProject, packageID string, info *feed.PackageInfo, at int, unread func(*msbuild.ParsedProject, string)) []Need {
	var out []Need
	self := strings.ToLower(packageID)
	from := c.restoreOf(root)
	for target := range from.targets {
		found, _ := c.follow(from, packageAt{target, at, self}, info, map[packageAt]int{})
		for _, m := range found.needs {
			if n := from.direct[m.id]; n != nil && m.id != self {
				if need, ok := n.needs(root, m.at); ok && !slices.Contains(out, need) {
					out = append(out, need)
				}
			}
		}
		if unread != nil {
			for _, id := range found.unread {
				unread(root, id)
			}
		}
	}
	return out
}

// follow is what the package version at needs in r. It follows dependencies
// as restore resolves them: up to a direct reference, at its own version,
// which that reference's own update answers for, and through any other
// package at the lowest version asked for. open are the versions being
// followed, by depth: in a cycle only the first of them knows the whole
// answer, so only that one is remembered. cut is the depth of the earliest
// version the answer stopped at, or a number past every depth.
func (c *Ceilings) follow(r *restore, at packageAt, info *feed.PackageInfo, open map[packageAt]int) (found *reach, cut int) {
	if known := r.reached[at]; known != nil {
		return known, math.MaxInt
	}
	if depth, ok := open[at]; ok {
		return &reach{}, depth
	}
	depth := len(open)
	open[at] = depth
	found, cut = &reach{}, math.MaxInt
	for _, dependency := range c.minimumsOf(info.Versions[at.version].DependencyGroups, r.targets[at.target]) {
		if _, direct := r.direct[dependency.id]; direct {
			found.need(dependency)
			continue
		}
		next := c.info(r.project, dependency.id)
		if next == nil {
			found.skip(dependency.id)
			continue
		}
		i := lowestFrom(next, dependency.at)
		if i < 0 {
			continue
		}
		under, underCut := c.follow(r, packageAt{at.target, i, dependency.id}, next, open)
		cut = min(cut, underCut)
		for _, m := range under.needs {
			found.need(m)
		}
		for _, id := range under.unread {
			found.skip(id)
		}
	}
	delete(open, at)
	if cut >= depth {
		r.reached[at], cut = found, math.MaxInt
	}
	return found, cut
}

// needs is the Need of n in root at minimum, when n is held below it and
// root is not there yet.
func (n *ceiling) needs(root *msbuild.ParsedProject, minimum nugetversion.SemVer) (Need, bool) {
	if !n.held || !minimum.IsNewerThan(n.version()) {
		return Need{}, false
	}
	at := n.installed
	for _, m := range n.members {
		if m.project.FilePath == root.FilePath {
			at = m.at
		}
	}
	if !minimum.IsNewerThan(at) {
		return Need{}, false
	}
	stops := n.version()
	if at.IsNewerThan(stops) {
		stops = at
	}
	return Need{Name: n.name, Requested: at.String(), Minimum: ">=" + minimum.String(), Ceiling: stops.String(), Project: root.FilePath}, true
}

// lowestFrom is the index of the oldest version of info at or above
// minimum, which restore picks for a package no project references, or -1.
func lowestFrom(info *feed.PackageInfo, minimum nugetversion.SemVer) int {
	return sort.Search(len(info.Versions), func(i int) bool { return minimum.IsNewerThan(info.Versions[i].SemVer) }) - 1
}

// minimumsOf are the versions groups ask for in a project targeting
// target, by ID. NuGet's nearest-framework choice is not guessed: when
// several groups apply, only what every one of them asks for counts, at
// the lowest of their versions.
func (c *packageReader) minimumsOf(groups []feed.DependencyGroup, target framework.TargetFramework) []minimum {
	if len(groups) == 0 {
		return nil
	}
	key := minimumsKey{&groups[0], target}
	out, ok := c.minimums[key]
	if ok {
		return out
	}
	applying := preflightDependencyGroups(groups, target)
	if len(applying) > 0 {
		for _, dependency := range applying[0].Dependencies {
			var lowest nugetversion.SemVer
			var ranges []string
			all := true
			for i, group := range applying {
				at, _, ok := dependencyGroupMinimum(group, dependency.ID)
				if !ok {
					all = false
					break
				}
				if i == 0 || lowest.IsNewerThan(at) {
					lowest = at
				}
				named := slices.IndexFunc(group.Dependencies, func(d feed.PackageDependency) bool { return strings.EqualFold(d.ID, dependency.ID) })
				ranges = append(ranges, group.Dependencies[named].Range)
			}
			if all {
				id := strings.ToLower(dependency.ID)
				out = append(out, minimum{id, lowest, ranges})
				if _, known := c.names[id]; !known {
					c.names[id] = dependency.ID
				}
			}
		}
		slices.SortFunc(out, func(a, b minimum) int { return strings.Compare(a.id, b.id) })
	}
	c.minimums[key] = out
	return out
}
