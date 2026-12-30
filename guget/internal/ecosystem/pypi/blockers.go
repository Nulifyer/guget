package pypi

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

const (
	// limitsWait bounds how long an Assess with no later step (the CLI)
	// waits for learnLimits; what is not known by then limits nothing.
	limitsWait = 15 * time.Second
	// maxLimitWalk is how many versions of one package learnLimits reads,
	// newest first, to find one the project's own requirements allow.
	maxLimitWalk = 16
)

var (
	_ ecosystem.UpdateBlockers = (*Adapter)(nil)
	_ ecosystem.UpperBounder   = (*Adapter)(nil)
	_ ecosystem.Followup       = (*Adapter)(nil)
)

// projectLimits is what learnLimits read about one project that uv, Poetry,
// or PDM resolves as a whole, keyed by normalized package name.
type projectLimits struct {
	// python is the lowest Python the project supports, or nil.
	python *Version
	// walked are the newer versions of a declared package whose
	// requirements were read, newest first.
	walked map[string][]walkedVersion
	// caps are the locked packages that depend on a declared package.
	caps map[string][]lockCap
	// versions are the versions a declared package lists.
	versions map[string][]Version
	// skip are packages whose requirements say nothing certain: overridden
	// ones, and those locked at several versions, one per platform.
	skip map[string]bool
	// siblings are the other members of the uv workspace, which share its
	// lockfile and resolve together.
	siblings []ecosystem.Project
}

// walkedVersion is one version and what it always requires; all are its
// requirements as published, or nil when they could not be read.
type walkedVersion struct {
	version       Version
	requires, all []requirement
}

// lockCap is a locked package whose requirement on a declared one may cap
// it: at is the locked version's requirement, and newest that of the
// package's newest version the project can use, which is equal to at when
// it is locked at that one.
type lockCap struct {
	name, version, newestVersion string
	at, newest                   capSpec
}

type capSpec struct {
	spec string
	c    constraint
}

func (s capSpec) allows(v Version) bool { return s.spec == "" || s.c.allows(v) }

// Blockers are what keeps a project from moving its declaration dep to to
// when uv, Poetry, or PDM resolves it as a whole:
//
//   - to requires a version of another declared package that no version the
//     project's own requirement allows satisfies: flask 3.0.3 needs click
//     >=8.1.3, and the project asks for click >=8.0,<8.1.
//   - a locked package allows only older versions of dep: sphinx-rtd-theme
//     3.0.2 needs docutils <0.22.
//   - the project, or another member of its workspace, declares dep a second
//     time with a range that leaves to out.
//
// A package that another move of the run can clear gives the version it
// needs as Minimum; a requirement narrowed on purpose, and a locked package
// whose newest version allows no more, give a Limit. Only what is certain
// counts: a requirement that applies on some platforms only, an overridden
// package, and metadata the index did not give block nothing, and the tool
// has the last word (RefusedMove).
//
// It reads what learnLimits fetched, from memory. A project of another tool
// has none: pip resolves only when it installs.
func (a *Adapter) Blockers(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || resolvedApart(project.Dependencies[dep]) {
		return nil
	}
	a.mu.Lock()
	limits := a.limits[project.Manifest]
	var among []*projectLimits // what was read for the others of the workspace
	if limits != nil && project.Moved != nil {
		for _, in := range limits.siblings {
			if l := a.limits[in.Manifest]; l != nil {
				among = append(among, l)
			}
		}
	}
	a.mu.Unlock()
	if limits == nil {
		return nil
	}
	v, err := ParseVersion(to.Version)
	if err != nil {
		return nil
	}
	d := project.Dependencies[dep]
	project, limits = limits.after(project, dep, among)
	out := append(limits.required(project, d, v), limits.capped(project, d, v)...)
	return append(out, limits.declaredElsewhere(project, dep, v)...)
}

// after are project and l once an update has made the moves of project.Moved.
// One inside a declaration's requirement changes the lockfile alone. dep is the
// declaration asked about, which stays as it is, and among is what is known of
// the siblings' packages.
func (l *projectLimits) after(project ecosystem.Project, dep int, among []*projectLimits) (ecosystem.Project, *projectLimits) {
	if project.Moved == nil {
		return project, l
	}
	moved := func(in ecosystem.Project, except int) ecosystem.Project {
		in.Dependencies = slices.Clone(in.Dependencies)
		for i := range in.Dependencies {
			d := &in.Dependencies[i]
			to := project.Moved.To(in.Manifest, d.Name)
			if to == "" || i == except || resolvedApart(*d) {
				continue
			}
			if m, ok := (Versioning{}).Matches(d.EffectiveSpec, to); !ok || !m {
				if spec, ok := (Versioning{}).Rewrite(d.EffectiveSpec, to); ok {
					d.EffectiveSpec = spec
				}
			}
			d.Resolved = to
		}
		return in
	}
	next := *l
	next.siblings = make([]ecosystem.Project, len(l.siblings))
	for i, in := range l.siblings {
		next.siblings[i] = moved(in, -1)
	}
	next.caps = make(map[string][]lockCap, len(l.caps))
	for name, caps := range l.caps {
		for _, c := range caps {
			next.caps[name] = append(next.caps[name], l.capAfter(project, name, c))
		}
	}
	name := normalize(project.Dependencies[dep].Name)
	next.caps[name] = append(next.caps[name], l.newCaps(project, name, among)...)
	return moved(project, dep), &next
}

// capAfter is c, on the package with the normalized name, at the version
// project.Moved takes it to, when what that one requires was read.
func (l *projectLimits) capAfter(project ecosystem.Project, name string, c lockCap) lockCap {
	to := ""
	for _, in := range append([]ecosystem.Project{project}, l.siblings...) {
		to = cmp.Or(to, project.Moved.To(in.Manifest, c.name))
	}
	if to == "" {
		return c
	}
	if to == c.newestVersion {
		c.version, c.at = to, c.newest
		return c
	}
	v, err := ParseVersion(to)
	if err != nil {
		return c
	}
	walked, ok := l.walkedAt(normalize(c.name), v)
	if !ok || walked.all == nil {
		return c
	}
	if spec, err := capSpecOf(onlySpec(walked.all, name, l.python)); err == nil {
		c.version, c.newestVersion, c.at, c.newest = to, to, spec, spec
	}
	return c
}

// newCaps are the packages project.Moved takes to a version that requires the
// one with the normalized name, and that l.caps does not have: the version
// locked allows every newer one of it.
func (l *projectLimits) newCaps(project ecosystem.Project, name string, among []*projectLimits) []lockCap {
	var out []lockCap
	if l.skip[name] {
		return nil
	}
	seen := map[string]bool{name: true}
	for _, c := range l.caps[name] {
		seen[normalize(c.name)] = true
	}
	for _, in := range append([]ecosystem.Project{project}, l.siblings...) {
		for _, d := range in.Dependencies {
			by := normalize(d.Name)
			to := project.Moved.To(in.Manifest, d.Name)
			v, err := ParseVersion(to)
			if to == "" || err != nil || seen[by] || l.skip[by] || resolvedApart(d) {
				continue
			}
			for _, known := range append([]*projectLimits{l}, among...) {
				walked, ok := known.walkedAt(by, v)
				if !ok {
					continue
				}
				seen[by] = true
				if spec, err := capSpecOf(onlySpec(walked.requires, name, l.python)); err == nil && spec.spec != "" {
					out = append(out, lockCap{name: d.Name, version: to, newestVersion: to, at: spec, newest: spec})
				}
				break
			}
		}
	}
	return out
}

// walkedAt is what version v of the package with the normalized name requires.
// The versions a walk that found none that fits did not read count as its last.
func (l *projectLimits) walkedAt(name string, v Version) (walkedVersion, bool) {
	walked := l.walked[name]
	at := slices.IndexFunc(walked, func(w walkedVersion) bool { return CompareVersions(w.version, v) == 0 })
	if last := len(walked) - 1; at < 0 && last+1 >= maxLimitWalk && CompareVersions(v, walked[last].version) < 0 {
		at = last
	}
	if at < 0 {
		return walkedVersion{}, false
	}
	return walked[at], true
}

// UpperBounded are the packages the requirements of to name.
func (a *Adapter) UpperBounded(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []string {
	a.mu.Lock()
	l := a.limits[project.Manifest]
	a.mu.Unlock()
	v, err := ParseVersion(to.Version)
	if l == nil || err != nil {
		return nil
	}
	walked, _ := l.walkedAt(normalize(project.Dependencies[dep].Name), v)
	var out []string
	for _, r := range walked.requires {
		if r.spec != "" {
			out = append(out, r.name)
		}
	}
	return out
}

// resolvedApart reports whether d is a [build-system] requirement, which
// the tools resolve on its own, outside the lockfile, to build the project.
func resolvedApart(d ecosystem.Dependency) bool { return d.Kind == "build-system" }

// Limits are the Blockers no other move clears.
func (a *Adapter) Limits(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	return slices.DeleteFunc(a.Blockers(project, dep, to), func(b ecosystem.Blocker) bool { return b.Limit == "" })
}

// required are the declarations to's own requirements clash with.
func (l *projectLimits) required(project ecosystem.Project, d ecosystem.Dependency, to Version) []ecosystem.Blocker {
	walked := l.walked[normalize(d.Name)]
	at := slices.IndexFunc(walked, func(w walkedVersion) bool { return CompareVersions(w.version, to) == 0 })
	if at < 0 {
		// The walk ended without finding a version that fits: the older
		// ones it did not read count as its last, down to the one d is at.
		last, current := len(walked)-1, currentVersion(d)
		if last+1 < maxLimitWalk || current == nil || CompareVersions(to, *current) <= 0 || CompareVersions(to, walked[last].version) > 0 {
			return nil
		}
		at = last
	}
	out := l.clashes(project, walked[at].requires)
	for i := range out {
		if out[i].Limit == "" {
			continue
		}
		// What the declaration allows: the versions below the oldest one
		// that clashes as this one does.
		oldest := walked[at]
		for _, w := range walked[at+1:] {
			if len(l.clashes(project, w.requires)) == 0 {
				break
			}
			oldest = w
		}
		out[i].Limit = d.Name + " <" + oldest.version.raw
	}
	return out
}

// clashes are the declarations of project and its siblings that no version
// satisfies together with requires. Limit is set, to the requirement, for
// one no move of it clears.
func (l *projectLimits) clashes(project ecosystem.Project, requires []requirement) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for _, r := range requires {
		name := normalize(r.name)
		want, err := parseConstraint(r.spec)
		if r.spec == "" || err != nil || l.skip[name] || len(l.versions[name]) == 0 {
			continue
		}
		check := func(in ecosystem.Project, i int, d ecosystem.Dependency) (ecosystem.Blocker, bool) {
			if normalize(d.Name) != name || d.Source == "" || resolvedApart(d) || holds(d.Condition, l.python) != yes {
				return ecosystem.Blocker{}, false
			}
			have, err := parseConstraint(d.EffectiveSpec)
			if err != nil {
				return ecosystem.Blocker{}, false
			}
			movable := false
			from := currentVersion(d)
			for _, v := range l.versions[name] {
				if !want.allows(v) {
					continue
				}
				if have.allows(v) {
					return ecosystem.Blocker{}, false
				}
				movable = movable || from == nil || CompareVersions(v, *from) > 0
			}
			b := ecosystem.Blocker{Dep: i, Requested: d.EffectiveSpec}
			if in.Manifest != project.Manifest {
				b.Dep, b.Project, b.Name = -1, in.Manifest, d.Name
			}
			if movable && d.Edit.Supported && !d.Held && !d.Pinned && d.Constraints == "" {
				b.Minimum = r.spec
			} else {
				b.Limit = r.spec
			}
			return b, true
		}
		for _, in := range append([]ecosystem.Project{project}, l.siblings...) {
			for i, d := range in.Dependencies {
				if b, ok := check(in, i, d); ok {
					out = append(out, b)
				}
			}
		}
	}
	return out
}

// capped are the locked packages whose requirement to leaves.
func (l *projectLimits) capped(project ecosystem.Project, d ecosystem.Dependency, to Version) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for _, c := range l.caps[normalize(d.Name)] {
		if c.at.allows(to) {
			continue
		}
		at := slices.IndexFunc(project.Dependencies, func(o ecosystem.Dependency) bool {
			return normalize(o.Name) == normalize(c.name) && !resolvedApart(o)
		})
		b := ecosystem.Blocker{Dep: at, Requested: c.version}
		if at < 0 {
			b.Project, b.Name = project.Manifest, c.name
		}
		if !c.newest.allows(to) {
			if slices.ContainsFunc(l.versions[normalize(d.Name)], func(v Version) bool { return CompareVersions(v, to) > 0 && c.newest.allows(v) }) {
				// The newest one has moved past to, so one between the two
				// may allow it: the tool decides.
				continue
			}
			b.Limit = d.Name + " " + c.at.spec
			out = append(out, b)
			continue
		}
		// A newer version of it lifts the cap. The tool takes that one
		// itself, unless the project's own requirement on it stands in the
		// way.
		if at < 0 {
			continue
		}
		spec := project.Dependencies[at].EffectiveSpec
		if m, ok := (Versioning{}).Matches(spec, c.newestVersion); !ok || m {
			continue
		}
		b.Requested, b.Minimum = spec, ">="+c.newestVersion
		out = append(out, b)
	}
	return out
}

// declaredElsewhere are the other declarations of the same package, in
// project or in a sibling, whose narrowed range leaves to out. One that is
// not narrowed moves with the same update.
func (l *projectLimits) declaredElsewhere(project ecosystem.Project, dep int, to Version) []ecosystem.Blocker {
	d := project.Dependencies[dep]
	if d.Pinned || l.skip[normalize(d.Name)] {
		return nil
	}
	if d.Held {
		// Past its own range, as with --include-pinned, the others move too.
		if own, err := parseConstraint(d.EffectiveSpec); err != nil || !own.allows(to) {
			return nil
		}
	}
	var out []ecosystem.Blocker
	for _, in := range append([]ecosystem.Project{project}, l.siblings...) {
		for i, o := range in.Dependencies {
			if normalize(o.Name) != normalize(d.Name) || !o.Held || o.Source == "" || resolvedApart(o) || holds(o.Condition, l.python) != yes {
				continue
			}
			if c, err := parseConstraint(o.EffectiveSpec); err != nil || c.allows(to) {
				continue
			}
			b := ecosystem.Blocker{Dep: i, Requested: o.EffectiveSpec, Limit: d.Name + " " + o.EffectiveSpec}
			if in.Manifest != project.Manifest {
				b.Dep, b.Project, b.Name = -1, in.Manifest, o.Name
			}
			out = append(out, b)
		}
	}
	return out
}

// currentVersion is the version d is at: locked, or its requirement's floor.
func currentVersion(d ecosystem.Dependency) *Version {
	v, err := ParseVersion(cmp.Or(d.Resolved, Versioning{}.Floor(d.EffectiveSpec)))
	if err != nil {
		return nil
	}
	return &v
}

// Followups learns what limits the updates Assess found (Blockers), which
// takes a request for most of them. It names one row of each project whose
// rows that may change: one limited now, or limited the last time.
func (a *Adapter) Followups(ctx context.Context, projects []ecosystem.Project, assessments [][]ecosystem.Assessment, emit func(project, dep int, d ecosystem.Detail)) {
	known := func() []*projectLimits {
		a.mu.Lock()
		defer a.mu.Unlock()
		out := make([]*projectLimits, len(projects))
		for i, project := range projects {
			out[i] = a.limits[project.Manifest]
		}
		return out
	}
	before := known()
	a.learnLimits(ctx, projects, assessments)
	if ctx.Err() != nil {
		return
	}
	for i, now := range known() {
		for j, d := range projects[i].Dependencies {
			if before[i].touches(projects[i], d) || now.touches(projects[i], d) {
				emit(i, j, ecosystem.Detail{Limits: true})
				break
			}
		}
	}
}

// touches reports whether l may limit an update of d.
func (l *projectLimits) touches(project ecosystem.Project, d ecosystem.Dependency) bool {
	if l == nil {
		return false
	}
	name := normalize(d.Name)
	walked := l.walked[name]
	if len(walked) > 0 &&
		slices.ContainsFunc(append([]ecosystem.Project{project}, l.siblings...), func(in ecosystem.Project) bool {
			return slices.ContainsFunc(in.Dependencies, func(o ecosystem.Dependency) bool { return o.Held && normalize(o.Name) == name })
		}) {
		return true
	}
	return len(l.caps[name]) > 0 || len(walked) > 0 && len(l.clashes(project, walked[0].requires)) > 0
}

// learnLimits reads what Blockers needs about each package with a newer
// version to offer: the requirements of that version, and of the locked
// packages that depend on it. uv.lock names those packages without their
// requirements, so they are asked of the index; poetry.lock and pdm.lock
// hold them. A failed request limits nothing. What it learns replaces what
// was known about each project.
func (a *Adapter) learnLimits(ctx context.Context, projects []ecosystem.Project, assessments [][]ecosystem.Assessment) {
	read := newRequirementReader(a)
	var wg sync.WaitGroup
	for i, project := range projects {
		if i >= len(assessments) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var limits *projectLimits
			if resolvesWhole(project) {
				limits = a.limitsFor(ctx, read, project, assessments[i])
			}
			if ctx.Err() != nil {
				return // a wait that ended is no answer
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if limits == nil {
				delete(a.limits, project.Manifest)
			} else {
				a.limits[project.Manifest] = limits
			}
		}()
	}
	wg.Wait()
}

// resolvesWhole reports whether project's tool resolves all it declares
// together into a lockfile.
func resolvesWhole(project ecosystem.Project) bool {
	switch toolOf(project) {
	case "uv", "poetry", "pdm":
		return project.Lockfile != ""
	}
	return false
}

// whole is project with every declaration Load found: a caller may assess
// only some of them. Those it passed stay as it gave them.
func (a *Adapter) whole(project ecosystem.Project) ecosystem.Project {
	a.mu.Lock()
	loaded := a.loaded[project.Manifest].Dependencies
	a.mu.Unlock()
	given := project.Dependencies
	out := slices.Clone(given)
	for _, d := range loaded {
		if !slices.ContainsFunc(given, func(g ecosystem.Dependency) bool {
			return normalize(g.Name) == normalize(d.Name) && g.Kind == d.Kind
		}) {
			out = append(out, d)
		}
	}
	project.Dependencies = out
	return project
}

func (a *Adapter) limitsFor(ctx context.Context, read *requirementReader, project ecosystem.Project, assessments []ecosystem.Assessment) *projectLimits {
	candidates := map[int][]Version{}
	assessed := project.Dependencies
	project = a.whole(project)
	l := &projectLimits{python: a.rulesFor(project).python, walked: map[string][]walkedVersion{}, caps: map[string][]lockCap{}, versions: map[string][]Version{}}
	for j, d := range assessed {
		if j >= len(assessments) || d.Source == "" || resolvedApart(d) || assessments[j].Err != "" {
			continue
		}
		l.versions[normalize(d.Name)] = listedVersions(assessments[j].Versions)
		if newer := newerVersions(d, assessments[j].Versions, project.Prereleases); len(newer) > 0 {
			candidates[j] = newer
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	var ok bool
	if l.skip, ok = overridden(cmp.Or(project.WorkspaceRoot, project.Manifest)); !ok {
		return nil
	}
	l.siblings = a.siblingsOf(project)
	packages, err := read.locked(ctx, project)
	if err != nil {
		return nil
	}
	at := map[string]string{}
	locked := map[string]int{}
	for _, p := range packages {
		at[normalize(p.name)] = p.version
		if locked[normalize(p.name)]++; locked[normalize(p.name)] > 1 {
			l.skip[normalize(p.name)] = true
		}
	}
	rules := a.rulesFor(project)
	var mu sync.Mutex
	var wg sync.WaitGroup
	// listed looks up the versions of the declared packages requires names
	// that the run did not assess, as for update PACKAGE, which assesses
	// that one alone.
	listed := func(requires []requirement) {
		for _, r := range requires {
			name := normalize(r.name)
			mu.Lock()
			_, known := l.versions[name]
			mu.Unlock()
			if known || l.skip[name] {
				continue
			}
			if versions, ok, _ := a.declaredVersions(ctx, append([]ecosystem.Project{project}, l.siblings...), name); ok {
				mu.Lock()
				l.versions[name] = versions
				mu.Unlock()
			}
		}
	}
	for j, newer := range candidates {
		d := assessed[j]
		name := normalize(d.Name)
		if l.skip[name] {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			walked := a.walk(ctx, read, project, d, newer, func(w walkedVersion) bool {
				mu.Lock()
				defer mu.Unlock()
				return slices.ContainsFunc(l.clashes(project, w.requires), func(b ecosystem.Blocker) bool { return b.Limit != "" }) || l.leavesOut(project, w.requires, at)
			}, listed)
			mu.Lock()
			defer mu.Unlock()
			l.walked[name] = walked
		}()
		for _, p := range packages {
			spec, requires := p.requires[name]
			if !requires || p.version == "" || l.skip[normalize(p.name)] {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, ok := a.lockCapOf(ctx, read, project, rules, p, name, spec, newer)
				if !ok {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				l.caps[name] = append(l.caps[name], c)
			}()
		}
	}
	wg.Wait()
	for _, caps := range l.caps {
		slices.SortFunc(caps, func(a, b lockCap) int { return strings.Compare(a.name, b.name) })
	}
	return l
}

// leavesOut reports whether requires does not allow the version, in locked, of
// a package project or a sibling declares: an update goes no lower than that.
func (l *projectLimits) leavesOut(project ecosystem.Project, requires []requirement, locked map[string]string) bool {
	return slices.ContainsFunc(requires, func(r requirement) bool {
		name := normalize(r.name)
		at, err := ParseVersion(locked[name])
		if err != nil || r.spec == "" || l.skip[name] {
			return false
		}
		want, err := parseConstraint(r.spec)
		// One it requires newer moves up with it.
		return err == nil && !want.allows(at) && slices.ContainsFunc(append([]ecosystem.Project{project}, l.siblings...), func(in ecosystem.Project) bool {
			return slices.ContainsFunc(in.Dependencies, func(d ecosystem.Dependency) bool { return normalize(d.Name) == name && !resolvedApart(d) })
		}) && !slices.ContainsFunc(l.versions[name], func(v Version) bool { return CompareVersions(v, at) > 0 && want.allows(v) })
	})
}

// siblingsOf are the other projects that resolve into project's lockfile.
func (a *Adapter) siblingsOf(project ecosystem.Project) []ecosystem.Project {
	var out []ecosystem.Project
	a.mu.Lock()
	for _, other := range a.loaded {
		if project.Lockfile != "" && other.Lockfile == project.Lockfile && other.Manifest != project.Manifest && fileExists(other.Manifest) {
			out = append(out, other)
		}
	}
	a.mu.Unlock()
	slices.SortFunc(out, func(a, b ecosystem.Project) int { return strings.Compare(a.Manifest, b.Manifest) })
	return out
}

// declaredVersions are the versions the package with the normalized name has
// for the first of projects that declares it; ok is false when none does, or
// its index did not answer, for which err is why.
func (a *Adapter) declaredVersions(ctx context.Context, projects []ecosystem.Project, name string) (versions []Version, ok bool, err error) {
	for _, in := range projects {
		at := slices.IndexFunc(in.Dependencies, func(d ecosystem.Dependency) bool { return d.Source != "" && normalize(d.Name) == name })
		if at < 0 {
			continue
		}
		found := a.lookup(ctx, name, a.candidates(in, in.Dependencies[at]), a.rulesFor(in).merge)
		if found.err != nil {
			return nil, false, found.err
		}
		return listedVersions(publishedVersions(found.page)), true, nil
	}
	return nil, false, nil
}

var _ ecosystem.AddLimiter = (*Adapter)(nil)

// AddLimits are the declarations of project, and of the workspace members it
// resolves with, that no version satisfies together with what version of name
// requires, for a project uv, Poetry, or PDM resolves as a whole. As in
// Blockers, only what is certain counts. There are none when the newest
// version the written requirement allows has none, which the tool then takes.
// It asks the index for the requirements of both. For a name the project
// declares, that requirement moves to version, and the locked packages that
// leave version out count too (capped).
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, kind string, _ bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	switch toolOf(project) {
	case "uv", "poetry", "pdm":
	default:
		return nil, nil
	}
	project = a.whole(project)
	declared := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
		return d.Source != "" && normalize(d.Name) == normalize(name) && d.Kind == kind
	})
	if declared >= 0 && (resolvedApart(project.Dependencies[declared]) || holds(project.Dependencies[declared].Condition, a.rulesFor(project).python) != yes) {
		return nil, nil
	}
	skip, ok := overridden(cmp.Or(project.WorkspaceRoot, project.Manifest))
	if !ok {
		return nil, nil
	}
	l := &projectLimits{python: a.rulesFor(project).python, versions: map[string][]Version{}, skip: skip, siblings: a.siblingsOf(project)}
	read := newRequirementReader(a)
	clashes := func(version string) (out []ecosystem.Blocker, unread []ecosystem.ReadFailure) {
		requires, err := read.read(ctx, project, name, version, a.indexesFor(project, name))
		if err != nil {
			if errors.As(err, new(unpublishedMetadata)) {
				return nil, nil
			}
			return nil, []ecosystem.ReadFailure{{Name: name, Err: err}}
		}
		requires = always(requires, l.python)
		for _, r := range requires {
			if required := normalize(r.name); l.versions[required] == nil && r.spec != "" && !l.skip[required] {
				if l.versions[required], _, err = a.declaredVersions(ctx, append([]ecosystem.Project{project}, l.siblings...), required); err != nil {
					unread = append(unread, ecosystem.ReadFailure{Name: r.name, Err: err})
				}
			}
		}
		return l.clashes(project, requires), unread
	}
	out, unread := clashes(version)
	var caps []ecosystem.Blocker
	if declared >= 0 {
		caps = a.lockedCaps(ctx, read, l, project, project.Dependencies[declared], version)
	}
	if len(out) == 0 {
		return caps, unread
	}
	if newest := a.newestWritten(ctx, project, declared, name, version); newest != "" && newest != version {
		if later, failed := clashes(newest); len(later) == 0 {
			return caps, failed
		}
	}
	for i := range out {
		out[i].Minimum, out[i].Limit = cmp.Or(out[i].Minimum, out[i].Limit), ""
	}
	return append(out, caps...), unread
}

// lockedCaps are the locked packages of project that leave version of d out
// (capped), which it teaches l.
func (a *Adapter) lockedCaps(ctx context.Context, read *requirementReader, l *projectLimits, project ecosystem.Project, d ecosystem.Dependency, version string) []ecosystem.Blocker {
	name := normalize(d.Name)
	to, err := ParseVersion(version)
	if err != nil || project.Lockfile == "" || l.skip[name] {
		return nil
	}
	packages, err := read.locked(ctx, project)
	if err != nil {
		return nil
	}
	rules, caps := a.rulesFor(project), make([]*lockCap, len(packages))
	var wg sync.WaitGroup
	for i, p := range packages {
		spec, requires := p.requires[name]
		twice := slices.ContainsFunc(packages, func(o lockedPackage) bool { return normalize(o.name) == normalize(p.name) && o.version != p.version })
		if !requires || p.version == "" || l.skip[normalize(p.name)] || twice {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, ok := a.lockCapOf(ctx, read, project, rules, p, name, spec, []Version{to}); ok {
				caps[i] = &c
			}
		}()
	}
	wg.Wait()
	l.caps = map[string][]lockCap{}
	for _, c := range caps {
		if c != nil {
			l.caps[name] = append(l.caps[name], *c)
		}
	}
	if len(l.caps) > 0 && l.versions[name] == nil {
		l.versions[name], _, _ = a.declaredVersions(ctx, []ecosystem.Project{project}, name)
	}
	return l.capped(project, d, to)
}

// newestWritten is the newest version of name that the requirement an add of
// version to project writes, or an update of its dependency declared, allows
// and the project can use, or "".
func (a *Adapter) newestWritten(ctx context.Context, project ecosystem.Project, declared int, name, version string) string {
	v, err := ParseVersion(version)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(project.Manifest)
	if err != nil {
		return ""
	}
	bound := a.addBound(project, data, v)
	if declared >= 0 {
		if moved, ok := (Versioning{}).Rewrite(project.Dependencies[declared].EffectiveSpec, version); ok {
			bound = moved
		}
	}
	written, err := parseConstraint(bound)
	rules := a.rulesFor(project)
	found := a.lookup(ctx, name, a.indexesFor(project, name), rules.merge)
	if err != nil || found.err != nil {
		return ""
	}
	page := limited(found.page, name, rules)
	if rules.python != nil {
		page = page.within(supportsPython(page, *rules.python))
	}
	for _, other := range listedVersions(publishedVersions(page)) { // newest first
		if written.allows(other) && (!other.IsPrerelease() || v.IsPrerelease()) {
			return other.raw
		}
	}
	return ""
}

// walk reads the requirements of newer, newest first, up to and including
// the first version limited does not report. Most packages stop at the
// newest; the others are then read together. listed is told about the
// packages a version requires before limited is asked.
func (a *Adapter) walk(ctx context.Context, read *requirementReader, project ecosystem.Project, d ecosystem.Dependency, newer []Version, limited func(walkedVersion) bool, listed func([]requirement)) []walkedVersion {
	newer = newer[:min(len(newer), maxLimitWalk)]
	walked := make([]walkedVersion, len(newer))
	python := a.rulesFor(project).python
	fetch := func(i int) {
		indexes := a.candidates(project, d)
		all, err := read.read(ctx, project, d.Name, newer[i].raw, indexes)
		if err == nil && len(indexes) > 0 && all == nil {
			all = []requirement{}
		}
		walked[i] = walkedVersion{version: newer[i], requires: always(all, python), all: all}
		listed(walked[i].requires)
	}
	if fetch(0); !limited(walked[0]) {
		return walked[:1]
	}
	var wg sync.WaitGroup
	for i := 1; i < len(newer); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fetch(i)
		}()
	}
	wg.Wait()
	for i := range walked {
		if !limited(walked[i]) {
			return walked[:i+1]
		}
	}
	return walked
}

// lockCapOf is how p, a locked package that requires name, caps it, with
// spec the requirement the lockfile gives, if any. ok is false when it lets
// every version of newer through.
func (a *Adapter) lockCapOf(ctx context.Context, read *requirementReader, project ecosystem.Project, rules projectRules, p lockedPackage, name, spec string, newer []Version) (lockCap, bool) {
	c := lockCap{name: p.name, version: p.version, newestVersion: p.version}
	// A package without a source, such as one from git, is asked of no index.
	var indexes []string
	if p.source != "" {
		indexes = a.candidates(project, ecosystem.Dependency{Name: p.name, Source: p.source})
	}
	if spec == "" {
		spec = onlySpec(read.of(ctx, project, p.name, p.version, indexes), name, rules.python)
	}
	var err error
	if c.at, err = capSpecOf(spec); err != nil || !slices.ContainsFunc(newer, func(v Version) bool { return !c.at.allows(v) }) {
		return c, false
	}
	// Its newest version may allow more.
	c.newest = c.at
	if len(indexes) == 0 {
		return c, true
	}
	r := a.lookup(ctx, normalize(p.name), indexes, rules.merge)
	if r.err != nil {
		return c, false
	}
	page := limited(r.page, p.name, rules)
	if rules.python != nil {
		page = page.within(supportsPython(page, *rules.python))
	}
	newest, ok := latestOf(page)
	if !ok || newest.raw == p.version {
		return c, true
	}
	if at, err := ParseVersion(p.version); err == nil && CompareVersions(newest, at) <= 0 {
		return c, true
	}
	meta, err := a.requiresOf(ctx, r, p.name, newest)
	if err != nil {
		return c, false
	}
	c.newestVersion = newest.raw
	if c.newest, err = capSpecOf(onlySpec(requirementLines(meta), name, rules.python)); err != nil {
		return c, false
	}
	return c, true
}

func capSpecOf(spec string) (capSpec, error) {
	if spec == "" || spec == "*" {
		return capSpec{}, nil
	}
	c, err := parseConstraint(spec)
	return capSpec{spec, c}, err
}

// listedVersions are the versions of list an install may pick.
func listedVersions(list []ecosystem.PublishedVersion) []Version {
	out := make([]Version, 0, len(list))
	for _, pv := range list {
		if v, err := ParseVersion(pv.Version); err == nil && !pv.Unlisted {
			out = append(out, v)
		}
	}
	return out
}

// newerVersions are the versions u could move d to, newest first: those of
// list past the version d is at that the project can use, inside a held
// range when it has one, and final releases alone unless d is at a prerelease
// or prereleases is set.
func newerVersions(d ecosystem.Dependency, list []ecosystem.PublishedVersion, prereleases bool) []Version {
	at := currentVersion(d)
	if at == nil || d.Pinned {
		return nil
	}
	var out []Version
	for _, pv := range list {
		v, err := ParseVersion(pv.Version)
		if err != nil || pv.Unlisted || pv.Compat.Disqualifies() || v.IsPrerelease() && !at.IsPrerelease() && !prereleases {
			continue
		}
		if CompareVersions(v, *at) <= 0 {
			break
		}
		if d.Held {
			if m, ok := (Versioning{}).Matches(d.EffectiveSpec, pv.Version); !ok || !m {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

// requirementReader reads the requirements of package versions, each once.
// It reads each uv.lock once too, which every member of a workspace shares.
type requirementReader struct {
	a     *Adapter
	mu    sync.Mutex
	seen  map[string]func() ([]requirement, error)
	locks map[string]func() ([]lockedPackage, error)
}

func newRequirementReader(a *Adapter) *requirementReader {
	return &requirementReader{a: a, seen: map[string]func() ([]requirement, error){}, locks: map[string]func() ([]lockedPackage, error){}}
}

// lockedPackage is a package in a lockfile that is no project of the
// workspace, and what it requires: each normalized name with its specifier,
// which is empty when the lockfile gives none.
type lockedPackage struct {
	name, version string
	// source is the index it came from, or empty for one from git, a path,
	// or a URL, whose name no index is asked about.
	source   string
	requires map[string]string
}

// locked are the packages project's lockfile holds. uv resolves a
// workspace as a whole, so for uv.lock they are every member's: one that
// only another member uses limits this one too.
func (r *requirementReader) locked(ctx context.Context, project ecosystem.Project) ([]lockedPackage, error) {
	if filepath.Base(project.Lockfile) == "uv.lock" {
		r.mu.Lock()
		once := r.locks[project.Lockfile]
		if once == nil {
			once = sync.OnceValues(func() ([]lockedPackage, error) { return r.a.uvLocked(project.Lockfile) })
			r.locks[project.Lockfile] = once
		}
		r.mu.Unlock()
		return once()
	}
	graph, _, err := r.a.lockGraph(project)
	if err != nil {
		return nil, err
	}
	var out []lockedPackage
	for _, node := range graph.Nodes {
		if node.Local {
			continue
		}
		p := lockedPackage{name: node.Name, version: node.Version, source: node.Source, requires: map[string]string{}}
		for _, edge := range node.Requires {
			p.requires[normalize(graph.Nodes[edge.Node].Name)] = edge.Spec
		}
		out = append(out, p)
	}
	return out, nil
}

// uvLocked are the packages of the uv.lock at path.
func (a *Adapter) uvLocked(path string) ([]lockedPackage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Package []uvLockPackage `toml:"package"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	var out []lockedPackage
	for _, pkg := range doc.Package {
		if pkg.Source["editable"] != nil || pkg.Source["virtual"] != nil {
			continue // a project of the workspace, read from its manifest
		}
		p := lockedPackage{name: pkg.Name, version: pkg.Version, requires: map[string]string{}}
		if registry, ok := pkg.Source["registry"].(string); ok && registry != "" {
			p.source = a.source(registry)
		}
		for _, d := range pkg.Dependencies {
			p.requires[normalize(d.Name)] = ""
		}
		for _, extra := range pkg.Optional {
			for _, d := range extra {
				p.requires[normalize(d.Name)] = ""
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// of is what version of name requires, or nil when that is unknown.
// indexes are where the project takes name from, in order.
func (r *requirementReader) of(ctx context.Context, project ecosystem.Project, name, version string, indexes []string) []requirement {
	requires, _ := r.read(ctx, project, name, version, indexes)
	return requires
}

// read is of, with why it is unknown.
func (r *requirementReader) read(ctx context.Context, project ecosystem.Project, name, version string, indexes []string) ([]requirement, error) {
	if len(indexes) == 0 {
		return nil, nil
	}
	key := strings.Join(append([]string{normalize(name), version}, indexes...), "\x00")
	r.mu.Lock()
	once := r.seen[key]
	if once == nil {
		once = sync.OnceValues(func() ([]requirement, error) {
			v, err := ParseVersion(version)
			if err != nil {
				return nil, err
			}
			found := r.a.lookup(ctx, normalize(name), indexes, r.a.rulesFor(project).merge)
			if found.err != nil {
				return nil, found.err
			}
			lines, err := r.a.requiresOf(ctx, found, name, v)
			if err != nil {
				return nil, err
			}
			return requirementLines(lines), nil
		})
		r.seen[key] = once
	}
	r.mu.Unlock()
	return once()
}

// requiresOf is the Requires-Dist of version of name, which r found: from
// its metadata file, which every wheel on PyPI has and a CDN keeps, or
// else PyPI's JSON API, which can take a second to build an answer.
func (a *Adapter) requiresOf(ctx context.Context, r lookupResult, name string, version Version) ([]string, error) {
	meta, err := a.coreMetadata(ctx, r.from, r.page, version)
	if err != nil && publicIndex(r.from) {
		meta, err = a.jsonAPI(ctx, r.from, name, version.raw)
	}
	if err != nil {
		return nil, err
	}
	return meta.requires, nil
}

func requirementLines(lines []string) []requirement {
	var out []requirement
	for _, line := range lines {
		if r, err := parseRequirement(line); err == nil && r.url == "" {
			out = append(out, r)
		}
	}
	return out
}

// always are the requirements that apply to every environment of a project
// whose lowest Python is python, without an extra.
func always(requires []requirement, python *Version) []requirement {
	return slices.DeleteFunc(slices.Clone(requires), func(r requirement) bool {
		extras, condition := splitExtras(r.marker)
		return len(extras) > 0 || holds(condition, python) != yes
	})
}

// onlySpec is the one specifier requires asks of name in every environment
// of a project whose lowest Python is python, or empty when there is none
// or several, or when that depends on the platform. The lockfile says the
// package needs name, so when only extras ask for it, one of them is in
// use.
func onlySpec(requires []requirement, name string, python *Version) string {
	var plain, extra []string
	for _, r := range requires {
		if normalize(r.name) != name {
			continue
		}
		extras, condition := splitExtras(r.marker)
		switch holds(condition, python) {
		case maybe:
			return ""
		case no:
			continue
		}
		if len(extras) > 0 {
			extra = append(extra, r.spec)
		} else {
			plain = append(plain, r.spec)
		}
	}
	specs := plain
	if len(specs) == 0 {
		specs = extra
	}
	slices.Sort(specs)
	if specs = slices.Compact(specs); len(specs) == 1 {
		return specs[0]
	}
	return ""
}

// overridden are the packages whose requirements the pyproject.toml at path
// replaces: uv's override-dependencies and dependency-metadata, and PDM's
// resolution overrides. ok is false when the project resolves parts of it
// apart (uv's conflicts), or cannot be read.
func overridden(path string) (names map[string]bool, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var doc struct {
		Tool struct {
			UV struct {
				Overrides []any            `toml:"override-dependencies"`
				Metadata  []map[string]any `toml:"dependency-metadata"`
				Conflicts []any            `toml:"conflicts"`
			} `toml:"uv"`
			PDM struct {
				Resolution struct {
					Overrides map[string]any `toml:"overrides"`
				} `toml:"resolution"`
			} `toml:"pdm"`
		} `toml:"tool"`
	}
	if err := toml.Decode(data, &doc); err != nil || len(doc.Tool.UV.Conflicts) > 0 {
		return nil, false
	}
	names = map[string]bool{}
	for _, override := range doc.Tool.UV.Overrides {
		if line, ok := override.(string); ok {
			if r, err := parseRequirement(line); err == nil {
				names[normalize(r.name)] = true
			}
		}
	}
	for _, metadata := range doc.Tool.UV.Metadata {
		if name, ok := metadata["name"].(string); ok {
			names[normalize(name)] = true
		}
	}
	for name := range doc.Tool.PDM.Resolution.Overrides {
		names[normalize(name)] = true
	}
	return names, true
}
