package cargo

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// This file is Cargo's dependency resolver as it writes Cargo.lock
// (resolver/mod.rs, dep_cache.rs, context.rs, version_prefs.rs and
// ops/resolve.rs at cargo 0.101.0), for registry and workspace packages:
// the same order of work, the same candidates in the same order, and the
// same features. Where Cargo would backtrack, resolve stops
// (errBacktrack), and the write goes on with Cargo's search (search.go).

// pkgSummary is one package as the resolver sees it: a workspace member,
// or one version from a registry index.
type pkgSummary struct {
	name    string
	version string // as written, build metadata included
	v       version
	build   string
	// source is the package's source as Cargo.lock writes it, or
	// "path+" and the package's directory for a member.
	source   string
	deps     []*resolveDep
	features map[string][]featureValue
	links    string
	rust     *rustVersion
	checksum string
	yanked   bool
	member   bool

	// The rest is for an estimate (estimate.go). frozen is a package
	// known only from the lockfile: its dependencies are those locked,
	// whatever its features. was names the crates it depended on in the
	// lockfile. leaf is a package of which nothing is known.
	frozen, leaf bool
	was          map[string]bool
	// tooNew is a version published more recently than Cargo is set to use.
	tooNew bool
}

func (s *pkgSummary) id() string { return s.source + " " + s.name + " " + s.version }

// slot is the activation key: Cargo holds one version of a crate per
// source and SemVer-compatible series (1.x, 0.3.x, 0.0.4).
func (s *pkgSummary) slot() string {
	series := fmt.Sprintf("M%d", s.v.major)
	switch {
	case s.v.major != 0:
	case s.v.minor != 0:
		series = fmt.Sprintf("m%d", s.v.minor)
	default:
		series = fmt.Sprintf("p%d", s.v.patch)
	}
	return s.source + " " + s.name + " " + series
}

// resolveDep is one dependency of a summary.
type resolveDep struct {
	nameInToml string
	pkgName    string
	reqText    string
	req        req
	any        bool // no requirement: a path dependency without a version
	// locked is the version Cargo.lock locks the dependency to, "" when
	// it is free.
	locked          string
	source          string
	features        []string
	defaultFeatures bool
	optional        bool
	dev             bool
}

func (d *resolveDep) transitive() bool { return !d.dev }

// matchesVersion reports whether the dependency's requirement, locked or
// not, accepts version.
func (d *resolveDep) matchesVersion(raw string, v version) bool {
	if d.locked != "" {
		return d.locked == raw
	}
	return d.any || d.req.matches(v)
}

// featureValue is one entry of a feature's list.
type featureValue struct {
	feature string // a feature of the same package
	dep     string // dep:name, or the name of dep/feature
	depFeat string
	weak    bool
	isDep   bool // dep:name
}

func parseFeatureValue(s string) featureValue {
	if name, ok := strings.CutPrefix(s, "dep:"); ok {
		return featureValue{dep: name, isDep: true}
	}
	if dep, feat, ok := strings.Cut(s, "/"); ok {
		weak := strings.HasSuffix(dep, "?")
		return featureValue{dep: strings.TrimSuffix(dep, "?"), depFeat: feat, weak: weak}
	}
	return featureValue{feature: s}
}

// buildFeatures is a summary's feature map: its own features, and an
// implicit feature for each optional dependency no feature names with
// dep:.
func buildFeatures(own map[string][]string, deps []*resolveDep) map[string][]featureValue {
	out := map[string][]featureValue{}
	explicit := map[string]bool{}
	for name, list := range own {
		var fvs []featureValue
		for _, s := range list {
			fv := parseFeatureValue(s)
			if fv.isDep {
				explicit[fv.dep] = true
			}
			fvs = append(fvs, fv)
		}
		out[name] = fvs
	}
	for _, d := range deps {
		if !d.optional {
			continue
		}
		if _, ok := own[d.nameInToml]; ok || explicit[d.nameInToml] {
			continue
		}
		out[d.nameInToml] = []featureValue{{dep: d.nameInToml, isDep: true}}
	}
	return out
}

// errBacktrack stops a resolution Cargo would finish only by
// backtracking.
var errBacktrack = errors.New("needs Cargo's backtracking")

// errPending is a query whose index file has not been fetched yet.
var errPending = errors.New("pending")

// depInfo is a dependency to activate, its candidates in the order Cargo
// tries them, and the features asked of it.
type depInfo struct {
	dep        *resolveDep
	candidates []*pkgSummary
	features   map[string]bool
}

// depsFrame is the dependencies of one activation not yet activated.
type depsFrame struct {
	parent   *pkgSummary
	siblings []depInfo
	next     int
	time     int
	// by is the search's decision that asked for these dependencies.
	by int
}

func (f *depsFrame) minCandidates() int {
	if f.next >= len(f.siblings) {
		return 0
	}
	return len(f.siblings[f.next].candidates)
}

// queryer answers the resolver's registry queries.
type queryer interface {
	// query lists dep's candidates in Cargo's order: errPending when the
	// index file is not here yet.
	query(dep *resolveDep) ([]*pkgSummary, error)
	// pick checks the candidate the resolver took for dep: an error stops
	// the resolution (a choice guget cannot make as Cargo would).
	pick(dep *resolveDep, chosen *pkgSummary) error
}

// resolution is the resolver's state: activations, their features, and
// the dependency edges between them.
type resolution struct {
	q           queryer
	activations map[string]*pkgSummary // by slot
	features    map[string]map[string]bool
	links       map[string]string
	edges       map[*pkgSummary][]*pkgSummary
	order       []*pkgSummary
	frames      []*depsFrame
	time        int
	pending     bool
	// lax is set for an estimate, and choices then has what each package
	// was picked from.
	lax     *laxity
	choices map[*pkgSummary][]*pkgSummary
	// search is set for Cargo's search, which takes steps back.
	search *search
}

// resolve activates every member with all its features, then their
// dependencies, most constrained first, as Cargo's activate_deps_loop
// does. pending is set when an index file was missing: the result is then
// incomplete and the caller fetches what it lacked and resolves again.
func resolve(q queryer, members []*pkgSummary, lax *laxity) (*resolution, error) {
	r := newResolution(q, lax)
	if err := r.activateMembers(members); err != nil {
		return r, err
	}
	for {
		from, info, ok := r.popMostConstrained()
		if !ok {
			return r, nil
		}
		parent := from.parent
		activated := false
		for _, cand := range info.candidates {
			if r.lax.rejects(cand) {
				continue
			}
			if prev := r.activations[cand.slot()]; prev != nil && prev != cand {
				continue
			}
			if cand.links != "" {
				if holder, ok := r.links[cand.links]; ok && holder != cand.id() {
					continue
				}
			}
			if err := r.q.pick(info.dep, cand); err != nil {
				return r, err
			}
			frame, err := r.activate(parent, info.dep, cand, info.features, false)
			if errors.Is(err, errConflict) {
				continue
			}
			if err != nil {
				return r, err
			}
			if frame != nil {
				r.push(frame)
			}
			if r.lax != nil {
				r.choices[cand] = info.candidates
			}
			activated = true
			break
		}
		if !activated {
			if r.pending {
				// A missing index file may be why; resolve again once it
				// is here.
				return r, nil
			}
			if r.lax != nil {
				if err := r.compromise(parent, info); err != nil {
					return r, err
				}
				continue
			}
			return r, fmt.Errorf("%w: no version of %s fits %s's requirement %s", errBacktrack, info.dep.pkgName, parent.name, info.dep.reqText)
		}
	}
}

func newResolution(q queryer, lax *laxity) *resolution {
	return &resolution{q: q, lax: lax, choices: map[*pkgSummary][]*pkgSummary{}, activations: map[string]*pkgSummary{}, features: map[string]map[string]bool{},
		links: map[string]string{}, edges: map[*pkgSummary][]*pkgSummary{}}
}

func (r *resolution) activateMembers(members []*pkgSummary) error {
	for _, m := range members {
		frame, err := r.activate(nil, nil, m, nil, true)
		if err != nil {
			return err
		}
		if frame != nil {
			frame.by = noDecision
			r.push(frame)
		}
	}
	return nil
}

// errConflict is a candidate Cargo would skip at activation: it lacks a
// feature asked of it.
var errConflict = errors.New("conflict")

func (r *resolution) push(f *depsFrame) {
	f.time = r.time
	r.time++
	r.frames = append(r.frames, f)
}

// popMostConstrained takes the next dependency of the frame whose next
// dependency has the fewest candidates, the oldest frame first among
// equals; frames with nothing left are dropped.
func (r *resolution) popMostConstrained() (*depsFrame, depInfo, bool) {
	for {
		best := -1
		for i, f := range r.frames {
			if best < 0 {
				best = i
				continue
			}
			b := r.frames[best]
			if f.minCandidates() < b.minCandidates() || f.minCandidates() == b.minCandidates() && f.time < b.time {
				best = i
			}
		}
		if best < 0 {
			return nil, depInfo{}, false
		}
		f := r.frames[best]
		if f.next >= len(f.siblings) {
			r.frames = append(r.frames[:best], r.frames[best+1:]...)
			continue
		}
		info := f.siblings[f.next]
		f.next++
		return f, info, true
	}
}

// activate is Cargo's activate: it records the edge from parent, and
// unless cand is already active with every feature asked, works out the
// dependencies the features ask for, each with its candidates. A member
// (root) is asked for all its features and dev-dependencies.
func (r *resolution) activate(parent *pkgSummary, dep *resolveDep, cand *pkgSummary, asked map[string]bool, root bool) (*depsFrame, error) {
	prev := r.activations[cand.slot()]
	if prev != nil && !root {
		have := r.features[cand.id()]
		subset := true
		for f := range asked {
			if !have[f] {
				subset = false
				break
			}
		}
		_, hasDefault := cand.features["default"]
		if subset && (!dep.defaultFeatures || have["default"] || !hasDefault) {
			r.link(parent, cand)
			return nil, nil
		}
	}
	defaults := true
	if dep != nil {
		defaults = dep.defaultFeatures
	}
	used, deps, err := resolveFeatures(cand, asked, defaults, root, cand.frozen || r.lax != nil && (root || r.lax.force))
	if err != nil {
		return nil, err
	}
	frame := &depsFrame{parent: cand}
	for _, d := range deps {
		cands, err := r.q.query(d.dep)
		if errors.Is(err, errPending) {
			r.pending = true
			continue
		}
		if err != nil {
			return nil, err
		}
		d.candidates = cands
		frame.siblings = append(frame.siblings, d)
	}
	sort.SliceStable(frame.siblings, func(i, j int) bool {
		return len(frame.siblings[i].candidates) < len(frame.siblings[j].candidates)
	})
	if prev == nil {
		if cand.links != "" {
			if holder, ok := r.links[cand.links]; ok && holder != cand.id() && (r.lax == nil || !r.lax.force) {
				return nil, fmt.Errorf("two packages link %s", cand.links)
			}
			r.links[cand.links] = cand.id()
		}
		r.activations[cand.slot()] = cand
		r.order = append(r.order, cand)
		r.search.onUndo(func() {
			if r.links[cand.links] == cand.id() {
				delete(r.links, cand.links)
			}
			delete(r.activations, cand.slot())
			r.order = r.order[:len(r.order)-1]
		})
	}
	r.link(parent, cand)
	if len(used) > 0 {
		have := r.features[cand.id()]
		if have == nil {
			have = map[string]bool{}
			r.features[cand.id()] = have
		}
		for f := range used {
			if !have[f] {
				have[f] = true
				r.search.onUndo(func() { delete(have, f) })
			}
		}
	}
	return frame, nil
}

func (r *resolution) link(parent, child *pkgSummary) {
	if parent == nil {
		return
	}
	for _, c := range r.edges[parent] {
		if c == child {
			return
		}
	}
	r.edges[parent] = append(r.edges[parent], child)
	r.search.onUndo(func() { r.edges[parent] = r.edges[parent][:len(r.edges[parent])-1] })
}

// resolveFeatures is Cargo's resolve_features: the features s turns on
// when asked for asked (all of them for a member) and its default
// features, and the dependencies those features need, each with the
// features asked of it. A missing feature is errConflict; for a member it
// is an error, as Cargo fails then. With lax set neither is, and asking
// for asLocked asks for the optional dependencies the lockfile has too.
func resolveFeatures(s *pkgSummary, asked map[string]bool, defaults, root, lax bool) (map[string]bool, []depInfo, error) {
	q := &requirements{s: s, lax: lax, deps: map[string]map[string]bool{}, features: map[string]bool{}}
	var err error
	if root {
		names := make([]string, 0, len(s.features))
		for name := range s.features {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err = q.feature(name); err != nil {
				break
			}
		}
	} else {
		names := make([]string, 0, len(asked))
		for name := range asked {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err = q.feature(name); err != nil {
				break
			}
		}
	}
	if err == nil && defaults {
		if _, ok := s.features["default"]; ok {
			err = q.feature("default")
		}
	}
	if err != nil {
		if root {
			return nil, nil, fmt.Errorf("%s: %w", s.name, err)
		}
		return nil, nil, errConflict
	}
	if asked[asLocked] {
		for _, d := range s.deps {
			if d.optional && s.was[d.pkgName] && q.deps[d.nameInToml] == nil {
				q.deps[d.nameInToml] = map[string]bool{}
			}
		}
	}
	shape := s.frozen || asked[asLocked] && s.was != nil
	var out []depInfo
	valid := map[string]bool{}
	for _, d := range s.deps {
		if !d.transitive() && !root {
			continue
		}
		asked, wanted := q.deps[d.nameInToml]
		if d.optional && !wanted {
			continue
		}
		valid[d.nameInToml] = true
		base := map[string]bool{}
		for f := range asked {
			base[f] = true
		}
		for _, f := range d.features {
			base[f] = true
		}
		if shape {
			base[asLocked] = true
		}
		out = append(out, depInfo{dep: d, features: base})
	}
	if root && !lax {
		for name := range q.deps {
			if !valid[name] {
				return nil, nil, fmt.Errorf("%s has no dependency named %s", s.name, name)
			}
		}
	}
	return q.features, out, nil
}

// requirements is Cargo's Requirements: the features turned on and the
// dependencies they need, with the features asked of each.
type requirements struct {
	s        *pkgSummary
	deps     map[string]map[string]bool
	features map[string]bool
	lax      bool
}

func (q *requirements) feature(name string) error {
	if q.features[name] {
		return nil
	}
	q.features[name] = true
	fvs, ok := q.s.features[name]
	if !ok && (q.lax || name == asLocked) {
		return nil
	}
	if !ok {
		return fmt.Errorf("no feature %s", name)
	}
	for _, fv := range fvs {
		if fv.feature == name && !fv.isDep && fv.dep == "" && q.lax {
			continue
		}
		if fv.feature == name && !fv.isDep && fv.dep == "" {
			return fmt.Errorf("feature %s depends on itself", name)
		}
		if err := q.value(fv); err != nil {
			return err
		}
	}
	return nil
}

func (q *requirements) value(fv featureValue) error {
	switch {
	case fv.isDep:
		if q.deps[fv.dep] == nil {
			q.deps[fv.dep] = map[string]bool{}
		}
	case fv.dep != "":
		if !fv.weak {
			optional := false
			for _, d := range q.s.deps {
				if d.nameInToml == fv.dep && d.optional {
					optional = true
					break
				}
			}
			if _, ok := q.s.features[fv.dep]; optional && ok {
				if err := q.feature(fv.dep); err != nil {
					return err
				}
			}
		}
		if q.deps[fv.dep] == nil {
			q.deps[fv.dep] = map[string]bool{}
		}
		q.deps[fv.dep][fv.depFeat] = true
	default:
		return q.feature(fv.feature)
	}
	return nil
}
