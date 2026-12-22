package lockgraph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// Kind is what a dependency may resolve to (NuGet's type constraint).
type Kind int

const (
	// KindPackage is a PackageReference: a package only.
	KindPackage Kind = iota
	// KindProject is a ProjectReference.
	KindProject
	// KindAny is a package's own dependency, which a project of the same
	// name would also satisfy.
	KindAny
)

func (k Kind) allowsPackage() bool { return k != KindProject }

// Dependency is one dependency of a project or package.
type Dependency struct {
	Name string
	// Range is the version range; a project reference has none.
	Range    nugetversion.VersionRange
	HasRange bool
	Kind     Kind
	// Suppress is PrivateAssets="All": the dependency does not flow to
	// whoever references its owner.
	Suppress bool
}

// Package is a package version restore picked, with its dependencies for
// the target framework.
type Package struct {
	ID           string // as the package spells it
	Version      nugetversion.SemVer
	Dependencies []Dependency
	// Above is set when no version matched the range's lower bound and a
	// higher one was taken: restore warns for a direct reference (NU1601).
	Above bool
}

// ProjectNode is a project in the graph, with its dependencies for the
// target framework.
type ProjectNode struct {
	Name string
	// Version is the project's version in restore; a project that
	// references it requires at least this version.
	Version      nugetversion.SemVer
	Dependencies []Dependency
}

// Provider answers the resolver for one target framework.
type Provider interface {
	// Package is the version of name restore picks for rng, with its
	// dependencies, or nil when no source has a version in rng.
	Package(ctx context.Context, name string, rng nugetversion.VersionRange) (*Package, error)
	// Project is the referenced project named name, or nil.
	Project(name string) (*ProjectNode, error)
}

// Request is what one target framework of a project restores.
type Request struct {
	Root ProjectNode
	// Pinned are the central versions that pin transitive packages
	// (CentralPackageTransitivePinningEnabled), by lowercase name.
	Pinned map[string]nugetversion.VersionRange
	// Prune are the packages restore leaves out of the graph, by
	// lowercase name, with the highest version it leaves out.
	Prune map[string]nugetversion.SemVer
	// Estimate keeps a graph restore warns about or refuses: a chosen
	// version outside a dependency's range, a cycle, a package that
	// depends on a project, or one whose lookup failed (Result.Failed).
	Estimate bool
}

// Result is the graph restore resolves: the packages and projects it
// keeps, in the order restore walks them.
type Result struct {
	Packages []*Package
	Projects []*ProjectNode
	// Warnings are restore warnings the graph raises (NU1601).
	Warnings []string
	// Failed is why the lookup of a package in Packages failed, by its ID,
	// for an Estimate: it stands at its range's lower bound, without
	// dependencies.
	Failed map[string]error
}

// ErrUnsupported is a graph the resolver does not resolve as restore
// does, or one restore refuses: its error says why.
var ErrUnsupported = errors.New("not covered")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

type set map[int]struct{}

func (s set) has(i int) bool { _, ok := s[i]; return ok }

// lib is a graph item: the root or a referenced project, or a package.
type lib struct {
	name    string
	pkg     *Package
	project *ProjectNode
	deps    []Dependency
}

type queued struct {
	dep        Dependency
	depIndex   int
	rangeIndex int
	parent     int
	path       []int
	supp       set
	isRoot     bool
	pinned     bool
}

type chosen struct {
	lib        *lib
	dep        Dependency
	rangeIndex int
	path       []int
	parents    set
	eclipsed   set
	supp       []set
	isRoot     bool
	pinned     bool
	childDep   []int
	childRange []int
}

type eviction struct {
	path     []int
	depIndex int
	kind     Kind
}

type resolver struct {
	ctx      context.Context
	p        Provider
	req      Request
	names    map[string]int
	ranges   map[string]int
	libs     map[int]*lib // by range index
	projects map[string]bool
	failed   map[*Package]error
}

// Resolve walks the graph as NuGet's DependencyGraphResolver does: a
// direct reference always wins; otherwise a dependency nearer the project
// on the same path wins, and between branches the higher lower bound wins,
// each package taking the lowest version its range allows. A graph restore
// would fail or warn on in a way guget does not reproduce is
// ErrUnsupported.
func Resolve(ctx context.Context, p Provider, req Request) (*Result, error) {
	r := &resolver{ctx: ctx, p: p, req: req, names: map[string]int{}, ranges: map[string]int{}, libs: map[int]*lib{}, projects: map[string]bool{}, failed: map[*Package]error{}}
	rootDep := Dependency{Name: req.Root.Name, Kind: KindProject}
	r.nameIndex(req.Root.Name)
	r.rangeIndex(rootDep)
	root := &lib{name: req.Root.Name, project: &req.Root, deps: req.Root.Dependencies}
	r.libs[0] = root
	resolved, err := r.walk(rootDep)
	if err != nil {
		return nil, err
	}
	return r.flatten(resolved)
}

func (r *resolver) nameIndex(name string) int {
	key := strings.ToLower(name)
	if i, ok := r.names[key]; ok {
		return i
	}
	i := len(r.names)
	r.names[key] = i
	return i
}

// rangeIndex identifies a name, range and type constraint as NuGet's
// LibraryRangeComparer does: packages and package dependencies alike.
func (r *resolver) rangeIndex(d Dependency) int {
	class := "p"
	if d.Kind == KindProject {
		class = "x"
	}
	key := class + "\x00" + strings.ToLower(d.Name) + "\x00" + rangeKey(d)
	if i, ok := r.ranges[key]; ok {
		return i
	}
	i := len(r.ranges)
	r.ranges[key] = i
	return i
}

func rangeKey(d Dependency) string {
	if !d.HasRange {
		return "none"
	}
	v := d.Range
	var b strings.Builder
	if v.HasMin {
		b.WriteString(strings.ToLower(v.Min.Normalized()))
		if v.IncludeMin {
			b.WriteByte('[')
		}
	}
	b.WriteByte(',')
	if v.HasMax {
		b.WriteString(strings.ToLower(v.Max.Normalized()))
		if v.IncludeMax {
			b.WriteByte(']')
		}
	}
	if v.IsFloating() {
		fmt.Fprintf(&b, "|%d|%s", v.Float.Behavior, strings.ToLower(v.Float.ReleasePrefix))
	}
	return b.String()
}

// item is the graph item of a dependency: the project it names, or the
// package version its range picks.
func (r *resolver) item(q queued) (*lib, error) {
	if l, ok := r.libs[q.rangeIndex]; ok {
		return l, nil
	}
	var l *lib
	asProject := q.dep.Kind == KindProject
	if q.dep.Kind == KindAny && r.req.Estimate {
		// A package's dependency on a project of the same name is the
		// project.
		project, err := r.p.Project(q.dep.Name)
		asProject = err == nil && project != nil
	}
	if asProject {
		project, err := r.p.Project(q.dep.Name)
		if err != nil {
			return nil, err
		}
		if project == nil {
			return nil, unsupported("project %s is not found", q.dep.Name)
		}
		r.projects[strings.ToLower(project.Name)] = true
		l = &lib{name: project.Name, project: project, deps: r.pruned(project.Dependencies)}
	} else {
		if r.projects[strings.ToLower(q.dep.Name)] {
			return nil, unsupported("%s is both a project and a package", q.dep.Name)
		}
		if !q.dep.HasRange {
			return nil, unsupported("%s has no version", q.dep.Name)
		}
		pkg, err := r.p.Package(r.ctx, q.dep.Name, q.dep.Range)
		if err == nil && pkg == nil {
			err = unsupported("no source has %s %s (NU1102)", q.dep.Name, RangeString(q.dep.Range))
		}
		if err != nil && r.req.Estimate && r.ctx.Err() == nil {
			pkg = &Package{ID: q.dep.Name, Version: q.dep.Range.Min}
			r.failed[pkg], err = err, nil
		}
		if err != nil {
			return nil, err
		}
		l = &lib{name: pkg.ID, pkg: pkg, deps: r.pruned(pkg.Dependencies)}
	}
	r.libs[q.rangeIndex] = l
	return l, nil
}

// pruned leaves out the dependencies restore prunes from a package or a
// referenced project: a package the framework provides, at a version the
// range allows.
func (r *resolver) pruned(deps []Dependency) []Dependency {
	if len(r.req.Prune) == 0 {
		return deps
	}
	out := make([]Dependency, 0, len(deps))
	for _, d := range deps {
		if max, ok := r.req.Prune[strings.ToLower(d.Name)]; ok && d.HasRange && d.Kind.allowsPackage() && d.Range.Satisfies(max) {
			continue
		}
		out = append(out, d)
	}
	return out
}

func (r *resolver) choose(l *lib, q queued, parents set) *chosen {
	c := &chosen{lib: l, dep: q.dep, rangeIndex: q.rangeIndex, path: q.path, parents: parents, isRoot: q.isRoot, pinned: q.pinned, supp: []set{q.supp}}
	if c.parents == nil && q.pinned && !q.isRoot {
		c.parents = set{q.parent: {}}
	}
	c.childDep = make([]int, len(l.deps))
	c.childRange = make([]int, len(l.deps))
	for i, d := range l.deps {
		c.childDep[i] = r.nameIndex(d.Name)
		c.childRange[i] = r.rangeIndex(d)
	}
	return c
}

func commonAncestor(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func pathWith(path []int, last int) []int {
	out := make([]int, len(path)+1)
	copy(out, path)
	out[len(path)] = last
	return out
}

const maxRestarts = 1000

func (r *resolver) walk(rootDep Dependency) (map[int]*chosen, error) {
	pinning := len(r.req.Pinned) > 0
	pinnedIndex := map[int]nugetversion.VersionRange{}
	for name, rng := range r.req.Pinned {
		pinnedIndex[r.nameIndex(name)] = rng
	}
	evictions := map[int]eviction{}
	var resolved map[int]*chosen
	for restart := 0; ; restart++ {
		if restart > maxRestarts {
			return nil, unsupported("the graph does not settle")
		}
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		resolved = map[int]*chosen{}
		queue := []queued{{dep: rootDep, depIndex: 0, rangeIndex: 0, parent: -1, supp: set{}}}
		var direct set
		again := false
	next:
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			isRootProject := cur.depIndex == 0
			item, err := r.item(cur)
			if err != nil {
				return nil, err
			}
			if ev, ok := evictions[cur.rangeIndex]; ok {
				if !((ev.kind == KindAny || ev.kind == KindProject) && cur.dep.Kind == KindPackage) {
					continue
				}
			}
			c, exists := resolved[cur.depIndex]
			switch {
			case !exists:
				c = r.choose(item, cur, nil)
				resolved[cur.depIndex] = c
			case c.isRoot:
				continue
			case c.dep.Kind == KindProject && cur.dep.Kind.allowsPackage() && item.project != nil:
				continue
			case (c.lib.project != nil) != (item.project != nil):
				return nil, unsupported("%s is both a project and a package", cur.dep.Name)
			case !geq(c.dep, cur.dep):
				if c.dep.Kind.allowsPackage() && cur.dep.Kind.allowsPackage() {
					for p := range c.parents {
						if len(cur.path) > 2 && cur.path[len(cur.path)-2] == p {
							continue next
						}
					}
					if commonAncestor(c.path, cur.path) {
						continue
					}
					for p := range c.eclipsed {
						if slices.Contains(cur.path, p) {
							continue next
						}
					}
				}
				delete(resolved, cur.depIndex)
				evicted := c.rangeIndex
				for k, ev := range evictions {
					if slices.Contains(ev.path, evicted) && !(ev.depIndex == cur.depIndex && (ev.kind == KindProject || ev.kind == KindAny)) {
						delete(evictions, k)
						again = true
					}
				}
				for _, other := range resolved {
					if slices.Contains(other.path, evicted) {
						again = true
						break
					}
				}
				evictions[evicted] = eviction{path: pathWith(cur.path, cur.rangeIndex), depIndex: cur.depIndex, kind: c.dep.Kind}
				if again {
					break next
				}
				c = r.choose(item, cur, nil)
				resolved[cur.depIndex] = c
				kept := queue[:0:0]
				for _, q := range queue {
					if !slices.Contains(q.path, evicted) {
						kept = append(kept, q)
					}
				}
				queue = kept
			case !preciseEqual(c.dep, cur.dep):
				if !commonAncestor(c.path, cur.path) {
					if c.eclipsed == nil {
						c.eclipsed = set{}
					}
					c.eclipsed[cur.path[len(cur.path)-1]] = struct{}{}
				}
				continue
			default:
				if !c.isRoot && c.parents != nil {
					c.parents[cur.parent] = struct{}{}
				}
				switch {
				case len(c.supp) == 1 && len(c.supp[0]) == 0 && commonAncestor(c.path, cur.path):
					continue
				case len(cur.supp) == 0:
					replaced := r.choose(item, cur, c.parents)
					replaced.pinned, replaced.isRoot = c.pinned, c.isRoot
					c = replaced
					resolved[cur.depIndex] = c
				default:
					for _, s := range c.supp {
						if superset(cur.supp, s) {
							continue next
						}
					}
					replaced := r.choose(item, cur, c.parents)
					replaced.pinned, replaced.isRoot = c.pinned, c.isRoot
					replaced.supp = append([]set{cur.supp}, c.supp...)
					c = replaced
					resolved[cur.depIndex] = c
				}
			}
			if isRootProject {
				direct = set{}
				for i, d := range c.lib.deps {
					if d.Kind.allowsPackage() {
						direct[c.childDep[i]] = struct{}{}
					}
				}
			}
			var supp set
			if !isRootProject {
				for i, d := range c.lib.deps {
					if (d.HasRange || d.Kind == KindProject) && d.Suppress {
						if supp == nil {
							supp = set{}
						}
						supp[c.childDep[i]] = struct{}{}
					}
				}
			}
			if supp != nil {
				for k := range cur.supp {
					supp[k] = struct{}{}
				}
			} else {
				supp = cur.supp
			}
			for i, child := range c.lib.deps {
				ci := c.childDep[i]
				if ci == 0 {
					continue
				}
				cr := c.childRange[i]
				isPackage := child.Kind.allowsPackage()
				isRootPackage := isRootProject && isPackage
				if child.Kind != KindProject && !child.HasRange {
					continue
				}
				if (!cur.pinned && supp.has(ci)) || (!isRootPackage && direct.has(ci)) {
					continue
				}
				if other, ok := resolved[ci]; ok && other.rangeIndex == cr && len(other.supp) == 1 && len(other.supp[0]) == 0 {
					if !other.isRoot && other.parents != nil {
						other.parents[cur.rangeIndex] = struct{}{}
					}
					continue
				}
				pinnedRange, isPinned := pinnedIndex[ci]
				isPinned = isPinned && pinning && isPackage
				if isPinned && !isRootPackage {
					child.Range, child.HasRange = pinnedRange, true
					cr = r.rangeIndex(child)
				}
				path := []int{0}
				if !isPinned && !isRootPackage {
					path = pathWith(cur.path, cur.rangeIndex)
				}
				queue = append(queue, queued{dep: child, depIndex: ci, rangeIndex: cr, parent: cur.rangeIndex, path: path, supp: supp, isRoot: isRootPackage, pinned: isPinned})
			}
		}
		if !again {
			return resolved, nil
		}
	}
}

func superset(s, of set) bool {
	for k := range of {
		if !s.has(k) {
			return false
		}
	}
	return true
}

// geq is RemoteDependencyWalker.IsGreaterThanOrEqualTo: near's lower bound
// is at least far's. A floating range counts as the highest version it can
// match, so it is above the same range without the float, and of two
// floating prerelease ranges the shorter prefix matches more.
func geq(near, far Dependency) bool {
	if !near.HasRange || !near.Range.HasMin {
		return true
	}
	if !far.HasRange || !far.Range.HasMin {
		return false
	}
	n, f := near.Range, far.Range
	if !n.IsFloating() && !f.IsFloating() {
		return n.Min.Compare(f.Min) >= 0
	}
	if n.IsFloating() && n.Float.Behavior == nugetversion.FloatMajor {
		return true
	}
	if f.IsFloating() && f.Float.Behavior == nugetversion.FloatMajor {
		return false
	}
	nv, nr := floatFloor(n)
	fv, fr := floatFloor(f)
	for i := range nv {
		if nv[i] != fv[i] {
			return nv[i] > fv[i]
		}
	}
	switch {
	case nr == "":
		return true
	case fr == "":
		return false
	}
	l := min(len(nr), len(fr))
	if c := strings.Compare(strings.ToUpper(nr[:l]), strings.ToUpper(fr[:l])); c != 0 {
		return c > 0
	}
	if n.IsFloating() != f.IsFloating() {
		return n.IsFloating()
	}
	return len(nr) <= len(fr)
}

// floatFloor is the version a range compares by in geq, without its
// release label, and that label: a floating range's segments from the float
// on are the highest possible.
func floatFloor(r nugetversion.VersionRange) ([4]int, string) {
	const top = 1<<31 - 1
	m := r.Min
	if !r.IsFloating() {
		return [4]int{m.Major, m.Minor, m.Patch, m.Revision}, m.PreRelease
	}
	v := [4]int{m.Major, m.Minor, m.Patch, m.Revision}
	switch r.Float.Behavior {
	case nugetversion.FloatMajor, nugetversion.FloatPrereleaseMajor:
		v = [4]int{top, top, top, 0}
	case nugetversion.FloatMinor, nugetversion.FloatPrereleaseMinor:
		v = [4]int{m.Major, top, top, top}
	case nugetversion.FloatPatch, nugetversion.FloatPrereleasePatch:
		v = [4]int{m.Major, m.Minor, top, top}
	case nugetversion.FloatRevision, nugetversion.FloatPrereleaseRevision:
		v = [4]int{m.Major, m.Minor, m.Patch, top}
	case nugetversion.FloatAbsoluteLatest:
		v = [4]int{top, top, top, top}
	}
	return v, r.Float.ReleasePrefix
}

func preciseEqual(a, b Dependency) bool {
	if a.HasRange != b.HasRange {
		return false
	}
	return rangeKey(a) == rangeKey(b)
}

// flatten keeps what restore keeps of the resolved items: those reached
// from the project through the chosen items. A dependency the chosen
// version does not satisfy (a downgrade, a conflict, a version outside a
// dependency's range) or a cycle fails or warns in restore, so it is
// ErrUnsupported.
func (r *resolver) flatten(resolved map[int]*chosen) (*Result, error) {
	out := &Result{Failed: map[string]error{}}
	visited := set{}
	queue := []int{0}
	added := set{}
	for len(queue) > 0 {
		di := queue[0]
		queue = queue[1:]
		c, ok := resolved[di]
		if !ok {
			continue
		}
		if !added.has(di) {
			added[di] = struct{}{}
			if di != 0 {
				if c.lib.pkg != nil {
					// The lock file lists what is left of its
					// dependencies once pruned.
					pkg := *c.lib.pkg
					pkg.Dependencies = c.lib.deps
					out.Packages = append(out.Packages, &pkg)
					if err := r.failed[c.lib.pkg]; err != nil {
						out.Failed[pkg.ID] = err
					}
					if c.lib.pkg.Above && c.isRoot && !c.dep.Range.IsFloating() {
						out.Warnings = append(out.Warnings, fmt.Sprintf("%s %s is not found; restore takes %s (NU1601)", c.lib.pkg.ID, c.dep.Range.Min.Normalized(), c.lib.pkg.Version.Normalized()))
					}
				} else {
					project := *c.lib.project
					project.Dependencies = c.lib.deps
					out.Projects = append(out.Projects, &project)
				}
			}
		}
		for i, child := range c.lib.deps {
			if child.Kind != KindProject && !child.HasRange {
				continue
			}
			if strings.EqualFold(child.Name, c.lib.name) || strings.EqualFold(child.Name, r.req.Root.Name) {
				if r.req.Estimate {
					continue
				}
				return nil, unsupported("%s depends on itself (NU1108)", c.lib.name)
			}
			ci := c.childDep[i]
			cr, ok := resolved[ci]
			if !ok {
				continue
			}
			suppressed := child.Suppress || len(c.supp) > 0 && c.supp[0].has(ci)
			if !r.req.Estimate && cr.lib.pkg != nil && child.HasRange && !suppressed && !child.Range.Satisfies(cr.lib.pkg.Version) {
				return nil, unsupported("%s needs %s %s; restore takes %s", c.lib.name, child.Name, RangeString(child.Range), cr.lib.pkg.Version.Normalized())
			}
			if visited.has(ci) {
				if !r.req.Estimate && slices.Contains(c.path, c.childRange[i]) {
					return nil, unsupported("%s depends on itself (NU1108)", child.Name)
				}
				continue
			}
			visited[ci] = struct{}{}
			queue = append(queue, ci)
		}
	}
	return out, nil
}
