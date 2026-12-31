package nuget

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// configState weighs updates in one packages.config, which lists every
// package the project uses at one version, dependencies too. A package needs
// what the dependency group nearest to the project's framework asks for. It
// reads only metadata already read.
type configState struct {
	project *msbuild.ParsedProject
	target  framework.TargetFramework
	listed  map[string]msbuild.ConfigPackage // by lower-cased ID
	order   []string                         // the keys of listed, in the file's order
	info    func(id string) *feed.PackageInfo
	// names are how packages write the IDs the file does not list.
	names map[string]string

	mu       sync.Mutex
	versions map[[2]string]*configVersion
	followed map[[2]string]configFollowed
	caps     map[string][]string // by package, the listed ones that cap it
	capsOf   *ecosystem.Moves
}

// configVersion is a version of a package and what it needs, or why that is
// not known.
type configVersion struct {
	id    string // as the file, or a package that needs it, writes it
	info  *feed.PackageVersion
	needs []configNeed
	err   error
}

type configNeed struct {
	id, name string // lower-cased, and as the package writes it
	version  nugetversion.VersionRange
	text     string
}

// configFollowed is what an update brings through packages the file does not
// list.
type configFollowed struct {
	adds  []*configVersion
	needs []configNeed // of listed packages
	lacks []configLack
	// unread are the packages, by lower-cased ID, whose metadata it takes to
	// know the rest.
	unread map[string]string
	err    error
}

// configLack is a need of by, a package an update brings or the updated one,
// that no version of an unlisted package meets.
type configLack struct {
	by   *configVersion
	need configNeed
}

// configTargetOf is the framework of a packages.config guget edits: the .NET
// Framework project's one.
func configTargetOf(p *msbuild.ParsedProject) (framework.TargetFramework, bool) {
	if p.TargetFrameworks.Len() == 1 {
		for target := range p.TargetFrameworks {
			return target, target.Framework == ".NETFramework" && target.Profile == ""
		}
	}
	return framework.TargetFramework{}, false
}

// configFolder is target as nuget.exe writes it in targetFramework: net48.
func configFolder(target framework.TargetFramework) string {
	return "net" + strings.ReplaceAll(target.VersionText(2), ".", "")
}

func newConfigState(p *msbuild.ParsedProject, info func(id string) *feed.PackageInfo) *configState {
	target, ok := configTargetOf(p)
	if !ok || p.PackagesConfig == nil || p.PackagesConfig.Problem != "" {
		return nil
	}
	s := &configState{project: p, target: target, info: info, names: map[string]string{}, listed: map[string]msbuild.ConfigPackage{}, versions: map[[2]string]*configVersion{}, followed: map[[2]string]configFollowed{}}
	for _, entry := range p.PackagesConfig.Packages {
		id := strings.ToLower(entry.ID)
		s.listed[id], s.order = entry, append(s.order, id)
	}
	return s
}

// configState is project's, remembered while the projects and the metadata
// stay as they are. It is nil for one guget does not edit.
func (a *Adapter) configState(project ecosystem.Project) *configState {
	a.mu.Lock()
	p, graph, sources, err, gen := a.parsed[project.Manifest], a.graph, a.sources, a.sourcesErr, a.metadataGen
	a.mu.Unlock()
	if p == nil || graph == nil || err != nil {
		return nil
	}
	a.limitMu.Lock()
	defer a.limitMu.Unlock()
	memo := a.limitMemoLocked(graph, gen)
	s, known := memo.configs[p]
	if !known {
		infoFor := a.cachedInfo(sources)
		if with := withPackagesConfig(p); with != nil {
			s = newConfigState(with, func(id string) *feed.PackageInfo { return infoFor(p, id) })
		}
		memo.configs[p] = s
	}
	return s
}

// at is the version the file lists the package id at once moved is made, and
// how it names it.
func (s *configState) at(id string, moved *ecosystem.Moves) (nugetversion.SemVer, bool) {
	entry, ok := s.listed[id]
	if !ok {
		return nugetversion.SemVer{}, false
	}
	if moved != nil {
		if to := moved.To(s.project.FilePath, entry.ID); to != "" {
			return nugetversion.ParseSemVer(to), true
		}
	}
	return nugetversion.ParseSemVer(entry.Version), true
}

// version is the package id at version, nil when the sources' metadata of it
// is not read or has no such version. The caller holds mu.
func (s *configState) version(id string, version nugetversion.SemVer) *configVersion {
	key := [2]string{id, version.VersionKey()}
	if v, known := s.versions[key]; known {
		return v
	}
	var out *configVersion
	if info := s.info(id); info != nil {
		if at := info.IndexOf(version); at >= 0 {
			out = &configVersion{id: cmp.Or(s.listed[id].ID, s.names[id], info.ID), info: &info.Versions[at]}
			out.needs, out.err = configNeeds(out.info.DependencyGroups, s.target)
			for _, need := range out.needs {
				if s.names[need.id] == "" {
					s.names[need.id] = need.name
				}
			}
		}
	}
	s.versions[key] = out
	return out
}

func configNeeds(groups []feed.DependencyGroup, target framework.TargetFramework) ([]configNeed, error) {
	dependencies, err := nearestDependencies(groups, target)
	if err != nil {
		return nil, err
	}
	var out []configNeed
	for _, d := range dependencies {
		need := configNeed{id: strings.ToLower(d.ID), name: d.ID, text: d.Range}
		if strings.TrimSpace(d.Range) != "" {
			var ok bool
			if need.version, ok = nugetversion.ParseVersionRange(d.Range); !ok {
				return nil, fmt.Errorf("it needs %s at %q", d.ID, d.Range)
			}
		}
		out = append(out, need)
	}
	return out, nil
}

// meets reports whether v is a version n takes.
func (n configNeed) meets(v nugetversion.SemVer) bool {
	return !n.version.HasMin && !n.version.HasMax || n.version.Satisfies(v)
}

// String is n as text shows it: "Serilog >=4.0.0".
func (n configNeed) String() string {
	r := n.version
	switch {
	case !r.HasMin && !r.HasMax:
		return n.name
	case r.HasMin && r.HasMax && r.Min.Equal(r.Max):
		return n.name + " " + r.Min.String()
	}
	var parts []string
	if r.HasMin {
		parts = append(parts, n.minimum())
	}
	if r.HasMax {
		operator := "<"
		if r.IncludeMax {
			operator = "<="
		}
		parts = append(parts, operator+r.Max.String())
	}
	return n.name + " " + strings.Join(parts, " ")
}

// minimum is the least n takes: ">=4.0.0".
func (n configNeed) minimum() string {
	if !n.version.HasMin {
		return ""
	}
	if !n.version.IncludeMin {
		return ">" + n.version.Min.String()
	}
	return ">=" + n.version.Min.String()
}

// below reports whether v is lower than any n takes.
func (n configNeed) below(v nugetversion.SemVer) bool {
	return n.version.HasMin && (n.version.Min.IsNewerThan(v) || !n.version.IncludeMin && n.version.Min.Equal(v))
}

// maxConfigTries bounds the versions follow tries in one search. A package
// that brings a hundred others takes a hundred when the newest of each fits.
const maxConfigTries = 2000

var errConfigTries = errors.New("guget cannot tell which versions of its dependencies fit together")

// follow is what the package id, at version to, brings to the file: the
// packages to add, each at the newest version that fits, and what they and it
// need of the listed ones. With settled, moved is all that moves, so an added
// package has to fit the listed ones as they end. Without, one may need a
// listed package to move, when a version of that fits. An add moves none, so
// for a package the file does not list, that is only when nothing else fits.
// The caller holds mu.
func (s *configState) follow(id string, to nugetversion.SemVer, moved *ecosystem.Moves, settled bool) configFollowed {
	root := s.version(id, to)
	if root == nil {
		return configFollowed{unread: map[string]string{id: s.listed[id].ID}}
	}
	if root.err != nil {
		return configFollowed{err: fmt.Errorf("%s %s: %w", root.id, root.info.SemVer, root.err)}
	}
	_, listed := s.listed[id]
	search := &configSearch{s: s, id: id, root: root, moved: moved, settled: settled || !listed, base: map[string][]configNeed{}}
	for _, other := range s.order {
		if v, _ := s.at(other, moved); other != id {
			search.collect(s.version(other, v))
		}
	}
	search.collect(root)
	fits, err := search.run()
	if !fits && !settled && !listed {
		search.settled = false
		fits, err = search.run()
	}
	if !fits {
		search.lenient = true
		_, _ = search.run() // it tries one version of each
	}
	out := search.brings()
	out.err = err
	return out
}

// configSearch looks for versions of the packages root brings that fit
// together and with the listed ones: depth first, the newest version first. A
// failure goes back to the last package that has a part in it.
type configSearch struct {
	s       *configState
	id      string // of root
	root    *configVersion
	moved   *ecosystem.Moves
	settled bool
	// lenient leaves out a package that no version fits, instead of going
	// back.
	lenient bool
	base    map[string][]configNeed // of root and the listed packages
	chosen  map[string]*configVersion
	left    map[string]bool // by lenient
	tries   int
}

func (c *configSearch) collect(v *configVersion) {
	if v != nil {
		for _, need := range v.needs {
			c.base[need.id] = append(c.base[need.id], need)
		}
	}
}

func (c *configSearch) run() (bool, error) {
	c.chosen, c.left, c.tries = map[string]*configVersion{}, map[string]bool{}, 0
	_, fits := c.solve(c.root.needs)
	if !fits && c.tries > maxConfigTries {
		return false, errConfigTries
	}
	return fits, nil
}

// at is the version of root or a listed package.
func (c *configSearch) at(id string) (nugetversion.SemVer, bool) {
	if id == c.id {
		return c.root.info.SemVer, true
	}
	return c.s.at(id, c.moved)
}

// solve chooses the packages of queue and what they bring. When it cannot,
// blame are the chosen packages, by ID, without which it might.
func (c *configSearch) solve(queue []configNeed) (blame set.Set[string], fits bool) {
	for ; len(queue) > 0; queue = queue[1:] {
		id := queue[0].id
		if _, listed := c.at(id); listed || c.chosen[id] != nil || c.left[id] {
			continue
		}
		info := c.s.info(id)
		if info == nil {
			continue // brings has it as unread
		}
		blame = set.New[string]()
		needs := slices.Clone(c.base[id])
		for by, v := range c.chosen {
			for _, need := range v.needs {
				if need.id == id {
					needs = append(needs, need)
					blame.Add(by)
				}
			}
		}
		for candidate := range c.candidates(id, info, needs, blame) {
			if c.tries++; c.tries > maxConfigTries {
				return blame, false
			}
			c.chosen[id] = candidate
			under, fits := c.solve(slices.Concat(queue[1:], candidate.needs))
			if fits {
				return nil, true
			}
			delete(c.chosen, id)
			if c.tries > maxConfigTries || !under.Contains(id) {
				return under, false // another version of id changes nothing
			}
			for by := range under {
				if by != id {
					blame.Add(by)
				}
			}
		}
		if !c.lenient {
			return blame, false
		}
		c.left[id] = true
	}
	return nil, true
}

// candidates are the versions of the unlisted package id, newest first, that
// meet needs and work with the target framework, the listed packages and the
// chosen ones: the stable ones, then the prereleases. It adds to blame the
// chosen packages that rule one out.
func (c *configSearch) candidates(id string, info *feed.PackageInfo, needs []configNeed, blame set.Set[string]) iter.Seq[*configVersion] {
	targets := set.New[framework.TargetFramework]()
	targets.Add(c.s.target)
	return func(yield func(*configVersion) bool) {
		for _, prerelease := range []bool{false, true} {
			for i, v := range info.Versions { // newest first
				if v.Unlisted || v.SemVer.IsPreRelease() != prerelease || slices.ContainsFunc(needs, func(n configNeed) bool { return !n.meets(v.SemVer) }) {
					continue
				}
				if level := info.CompatibilityAt(i, targets); level != framework.FrameworkCompatible && level != framework.FrameworkUnknown {
					continue
				}
				candidate := c.s.version(id, v.SemVer)
				if candidate == nil || candidate.err != nil || slices.ContainsFunc(candidate.needs, func(n configNeed) bool {
					has, listed := c.at(n.id)
					return listed && !n.meets(has) && (c.settled || n.id == c.id || !c.s.canReach(n, has))
				}) {
					continue
				}
				fits := true
				for _, n := range candidate.needs {
					if other := c.chosen[n.id]; other != nil && !n.meets(other.info.SemVer) {
						fits = false
						blame.Add(n.id)
					}
				}
				if fits && !yield(candidate) {
					return
				}
			}
		}
	}
}

// brings is what the chosen packages come to, from root on.
func (c *configSearch) brings() configFollowed {
	out := configFollowed{unread: map[string]string{}}
	seen := map[string]bool{}
	for queue := []*configVersion{c.root}; len(queue) > 0; queue = queue[1:] {
		v := queue[0]
		for _, need := range v.needs {
			if _, listed := c.at(need.id); listed {
				out.needs = append(out.needs, need)
				continue
			}
			if seen[need.id] {
				continue
			}
			seen[need.id] = true
			switch pick := c.chosen[need.id]; {
			case pick != nil:
				out.adds, queue = append(out.adds, pick), append(queue, pick)
			case c.s.info(need.id) == nil:
				out.unread[need.id] = need.name
			default:
				out.lacks = append(out.lacks, configLack{v, need})
			}
		}
	}
	slices.SortFunc(out.adds, func(a, b *configVersion) int { return cmp.Compare(strings.ToLower(a.id), strings.ToLower(b.id)) })
	return out
}

// canReach reports whether a version of the listed package n needs, newer than
// has, meets it, and nothing the sources say or the file allows rules it out.
func (s *configState) canReach(n configNeed, has nugetversion.SemVer) bool {
	if !n.below(has) {
		return false
	}
	info := s.info(n.id)
	if info == nil {
		return true
	}
	allowed, limited := nugetversion.ParseVersionRange(s.listed[n.id].AllowedVersions)
	return slices.ContainsFunc(info.Versions, func(v feed.PackageVersion) bool {
		return !v.Unlisted && n.meets(v.SemVer) && (!limited || allowed.Satisfies(v.SemVer))
	})
}

// blockers are the listed packages that must move before project's
// declaration dep, d, can move to to: those it, or a package it adds, needs
// newer, and those that cap it.
func (s *configState) blockers(project ecosystem.Project, d ecosystem.Dependency, to nugetversion.SemVer) []ecosystem.Blocker {
	s.mu.Lock()
	id := strings.ToLower(d.Name)
	key := [2]string{id, to.VersionKey()}
	followed, known := s.followed[key]
	if !known {
		followed = s.follow(id, to, nil, false)
		s.followed[key] = followed
	}
	s.mu.Unlock()
	var out []ecosystem.Blocker
	least := map[int]nugetversion.SemVer{}
	for _, need := range followed.needs {
		has, _ := s.at(need.id, nil)
		if need.id == id || !need.below(has) {
			continue
		}
		dep := configIndex(project, need.id)
		if dep < 0 {
			continue
		}
		at := slices.IndexFunc(out, func(b ecosystem.Blocker) bool { return b.Dep == dep })
		if at < 0 {
			at = len(out)
			out = append(out, ecosystem.Blocker{Dep: dep, Requested: s.listed[need.id].Version})
		} else if !need.version.Min.IsNewerThan(least[dep]) {
			continue
		}
		least[dep], out[at].Minimum = need.version.Min, need.minimum()
	}
	for _, lack := range followed.lacks {
		out = append(out, ecosystem.Blocker{Dep: -1, Project: project.Manifest, Name: lack.need.name, Minimum: strings.TrimPrefix(lack.need.String(), lack.need.name+" "), Lack: "which no source has"})
	}
	return append(out, s.limits(project, d, to)...)
}

func configIndex(project ecosystem.Project, id string) int {
	return slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
		return InPackagesConfig(d) && strings.EqualFold(d.Name, id)
	})
}

// limits are the listed packages that allow d only below to, at the versions
// project.Moved leaves them: with the oldest newer version that allows it as
// Minimum, or with Limit when there is none.
func (s *configState) limits(project ecosystem.Project, d ecosystem.Dependency, to nugetversion.SemVer) []ecosystem.Blocker {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.caps == nil || s.capsOf != project.Moved {
		s.caps, s.capsOf = map[string][]string{}, project.Moved
		for _, id := range s.order {
			at, _ := s.at(id, project.Moved)
			for _, name := range upperBounds(s.version(id, at)) {
				s.caps[name] = append(s.caps[name], id)
			}
		}
	}
	id := strings.ToLower(d.Name)
	past := func(v *configVersion) (configNeed, bool) {
		if v != nil {
			for _, need := range v.needs {
				if need.id == id && need.version.HasMax && !need.below(to) && !need.meets(to) {
					return need, true
				}
			}
		}
		return configNeed{}, false
	}
	var out []ecosystem.Blocker
	for _, by := range s.caps[id] {
		at, _ := s.at(by, project.Moved)
		need, capped := past(s.version(by, at))
		dep := configIndex(project, by)
		if by == id || !capped || dep < 0 {
			continue
		}
		operator := " < "
		if need.version.IncludeMax {
			operator = " <= "
		}
		b := ecosystem.Blocker{Dep: dep, Requested: at.String(), Limit: d.Name + operator + need.version.Max.String()}
		entry := s.listed[by]
		if info := s.info(by); info != nil && (project.Moved == nil || project.Moved.To(s.project.FilePath, entry.ID) == "") {
			for i := info.IndexOf(at) - 1; i >= 0; i-- { // the oldest newer one first
				v := info.Versions[i]
				if v.Unlisted || v.SemVer.IsPreRelease() && !at.IsPreRelease() {
					continue
				}
				newer := s.version(by, v.SemVer)
				if _, capped := past(newer); newer != nil && newer.err == nil && !capped {
					b.Minimum, b.Limit = ">="+v.SemVer.String(), ""
					break
				}
			}
		}
		out = append(out, b)
	}
	return out
}

// upperBounds are the lower-cased IDs of the packages v bounds from above.
func upperBounds(v *configVersion) []string {
	var out []string
	if v != nil {
		for _, need := range v.needs {
			if need.version.HasMax && !need.version.IsFloating() {
				out = append(out, need.id)
			}
		}
	}
	return out
}

// upperBounded are the packages project's declaration d bounds from above at
// to.
func (s *configState) upperBounded(d ecosystem.Dependency, to nugetversion.SemVer) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return upperBounds(s.version(strings.ToLower(d.Name), to))
}

// unread are the packages, by lower-cased ID, to read to know what moving d to
// to brings.
func (s *configState) unread(d ecosystem.Dependency, to nugetversion.SemVer) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.follow(strings.ToLower(d.Name), to, nil, false).unread
}

// broken says which need the update leaves unmet between two packages of the
// file once moved is made, or "": one that involves the package id or one of
// adds, and that was met before.
func (s *configState) broken(id string, adds []*configVersion, moved *ecosystem.Moves) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	added := map[string]*configVersion{}
	for _, v := range adds {
		added[strings.ToLower(v.id)] = v
	}
	at := func(other string, moved *ecosystem.Moves) (*configVersion, nugetversion.SemVer, bool) {
		if v := added[other]; v != nil {
			return v, v.info.SemVer, moved != nil
		}
		version, ok := s.at(other, moved)
		if !ok {
			return nil, version, false
		}
		return s.version(other, version), version, true
	}
	met := func(by *configVersion, need configNeed, moved *ecosystem.Moves) (met bool, has nugetversion.SemVer) {
		_, has, listed := at(need.id, moved)
		return !listed || by == nil || need.meets(has), has
	}
	for _, other := range slices.Concat(s.order, slices.Sorted(maps.Keys(added))) {
		by, version, _ := at(other, moved)
		if by == nil {
			continue
		}
		for _, need := range by.needs {
			if other != id && added[other] == nil && need.id != id && added[need.id] == nil {
				continue
			}
			ok, has := met(by, need, moved)
			if ok {
				continue
			}
			if was, _, listed := at(other, nil); listed && was != nil {
				before := slices.IndexFunc(was.needs, func(n configNeed) bool { return n.id == need.id })
				if before >= 0 {
					if ok, _ := met(was, was.needs[before], nil); !ok {
						continue
					}
				}
			}
			return fmt.Sprintf("%s %s needs %s, not %s", by.id, version, need, has)
		}
	}
	return ""
}
