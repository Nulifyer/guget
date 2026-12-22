package cargo

import (
	"errors"
	"sort"
	"strings"
)

// lockQueryer answers the resolver's queries as Cargo's PackageRegistry
// does with a previous lockfile (ops/resolve.rs register_previous_locks,
// registry.rs lock): packages kept from the lockfile lock their
// dependencies to what they locked, versions the lockfile used are tried
// first, and a source whose requirements changed is no longer locked.
type lockQueryer struct {
	w *lockWriter
	// members are the workspace's members with their dependencies locked.
	members []*pkgSummary
	byDir   map[string]*pkgSummary
	// locked lists kept packages by source and name, lowest version
	// first, each with the kept packages it depends on.
	locked map[string][]*prevPkg
	keep   map[*prevPkg]bool
	prefer map[string]bool
	move   *preciseMove
	rust   rustWeight
	// summaries are the index's versions as summaries, by package ID.
	summaries map[string]*pkgSummary
	queries   map[*resolveDep][]*pkgSummary
	missing   map[string]bool

	// The rest is for an estimate: the lockfile's packages, all and by
	// package ID, and why each package without a version has none.
	prev   *lockPrev
	byID   map[string]*prevPkg
	leaves map[*pkgSummary]error
}

func (w *lockWriter) newQueryer(prev *lockPrev, keepPrev func(*prevPkg) bool, move *preciseMove) *lockQueryer {
	q := &lockQueryer{w: w, byDir: map[string]*pkgSummary{}, locked: map[string][]*prevPkg{}, keep: map[*prevPkg]bool{},
		prefer: map[string]bool{}, move: move, summaries: map[string]*pkgSummary{}, queries: map[*resolveDep][]*pkgSummary{},
		prev: prev, byID: map[string]*prevPkg{}, leaves: map[*pkgSummary]error{}}
	for _, p := range prev.pkgs {
		q.byID[p.id()] = p
	}
	avoid := map[*prevPkg]bool{}
	var addDeps func(p *prevPkg)
	addDeps = func(p *prevPkg) {
		if avoid[p] {
			return
		}
		avoid[p] = true
		for _, d := range p.deps {
			addDeps(d)
		}
	}
	for _, p := range prev.pkgs {
		if !keepPrev(p) {
			addDeps(p)
		}
	}
	// A requirement of a path package nothing in the lockfile matches
	// unlocks its whole source: the manifest changed. A path package
	// that is not a member counts only its non-optional, non-dev ones.
	paths := append(append([]*pkgSummary(nil), w.members...), w.outside...)
	for i, m := range paths {
		for _, d := range m.deps {
			if strings.HasPrefix(d.source, "path+") || i >= len(w.members) && (d.optional || d.dev) {
				continue
			}
			matched := false
			for _, p := range prev.pkgs {
				if p.name == d.pkgName && (d.any || d.req.matches(p.v)) {
					matched = true
					break
				}
			}
			if matched {
				continue
			}
			for _, p := range prev.pkgs {
				if p.source == d.source {
					addDeps(p)
				}
			}
		}
	}
	for _, p := range prev.pkgs {
		if p.member != nil && p.member.version != p.version {
			avoid[p] = true
		}
	}
	sorted := append([]*prevPkg(nil), prev.pkgs...)
	sort.SliceStable(sorted, func(i, j int) bool { return lessPrev(sorted[i], sorted[j]) })
	for _, p := range sorted {
		if keepPrev(p) {
			q.prefer[p.id()] = true
		}
		if keepPrev(p) && !avoid[p] {
			q.keep[p] = true
			key := p.source + " " + p.name
			q.locked[key] = append(q.locked[key], p)
		}
	}
	for _, m := range w.members {
		lm := q.lock(m)
		q.members = append(q.members, lm)
		q.byDir[lm.source] = lm
	}
	for _, s := range w.outside {
		ls := q.lock(s)
		q.byDir[ls.source] = ls
	}
	return q
}

func lessPrev(a, b *prevPkg) bool {
	return lessPackage(&lockOut{name: a.name, v: a.v, build: a.build, source: a.source}, &lockOut{name: b.name, v: b.v, build: b.build, source: b.source})
}

// lock is Cargo's lock(): a copy of s whose dependencies are locked to
// the version s locked them to, when s is kept, or else to a kept
// package of that name the requirement allows.
func (q *lockQueryer) lock(s *pkgSummary) *pkgSummary {
	var pair *prevPkg
	for _, p := range q.locked[s.source+" "+s.name] {
		if p.version == s.version {
			pair = p
			break
		}
	}
	out := *s
	out.deps = make([]*resolveDep, len(s.deps))
	for i, d := range s.deps {
		ld := *d
		matches := func(p *prevPkg) bool {
			return p.name == d.pkgName && p.source == d.source && (d.any || d.req.matches(p.v))
		}
		found := false
		if pair != nil {
			deps := append([]*prevPkg(nil), pair.deps...)
			sort.SliceStable(deps, func(i, j int) bool { return lessPrev(deps[i], deps[j]) })
			for _, p := range deps {
				if q.keep[p] && matches(p) {
					ld.locked, found = p.version, true
					break
				}
			}
		}
		if !found {
			for _, p := range q.locked[d.source+" "+d.pkgName] {
				if matches(p) {
					ld.locked = p.version
					break
				}
			}
		}
		out.deps[i] = &ld
	}
	return &out
}

func (q *lockQueryer) query(dep *resolveDep) ([]*pkgSummary, error) {
	if c, ok := q.queries[dep]; ok {
		return c, nil
	}
	var out []*pkgSummary
	if strings.HasPrefix(dep.source, "path+") {
		m := q.byDir[dep.source]
		if q.w.lax {
			if m == nil {
				m = q.leaf(dep, errors.New("path dependency not found"))
			}
			q.queries[dep] = []*pkgSummary{m}
			return q.queries[dep], nil
		}
		if m == nil {
			return nil, refuse("path dependency %s is outside the workspace", dep.pkgName)
		}
		if m.name != dep.pkgName {
			return nil, refuse("path dependency %s finds %s", dep.pkgName, m.name)
		}
		if dep.matchesVersion(m.version, m.v) {
			out = []*pkgSummary{m}
		}
		q.queries[dep] = out
		return out, nil
	}
	if q.w.lax {
		if out, ok := q.offIndex(dep); ok {
			q.queries[dep] = out
			return out, nil
		}
	}
	key := fileKey(dep.source, dep.pkgName)
	q.w.mu.Lock()
	file, ok := q.w.files[key]
	q.w.mu.Unlock()
	if !ok {
		q.missing[key] = true
		return nil, errPending
	}
	precise := q.move != nil && q.move.source == dep.source && q.move.name == dep.pkgName && q.preciseApplies(dep)
	for i := range file {
		iv := &file[i]
		if iv.name != dep.pkgName || iv.schema > 2 {
			continue
		}
		v, build, err := splitBuild(iv.raw)
		if err != nil && q.w.lax {
			continue
		}
		if err != nil {
			return nil, refuse("the index lists %s %q", iv.name, iv.raw)
		}
		if precise && !(compareVersions(v, q.move.toV) == 0 && (build == q.move.toBuild || q.move.toBuild == "")) {
			continue
		}
		if !dep.matchesVersion(iv.raw, v) {
			continue
		}
		id := dep.source + " " + iv.name + " " + iv.raw
		if iv.yanked && !(precise && iv.raw == q.move.to) && !q.prefer[id] {
			continue
		}
		s, err := q.summary(dep.source, iv, v, build)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	rust := q.rust.rust
	compat := func(s *pkgSummary) int {
		if s.rust == nil {
			return len(rust)
		}
		n := 0
		for _, r := range rust {
			if s.rust.compatibleWith(r) {
				n++
			}
		}
		return n
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if pa, pb := q.prefer[a.id()], q.prefer[b.id()]; pa != pb {
			return pa
		}
		if a.tooNew != b.tooNew {
			return b.tooNew
		}
		if len(rust) > 0 {
			if ca, cb := compat(a), compat(b); ca != cb {
				return ca > cb
			}
		}
		if c := compareVersions(a.v, b.v); c != 0 {
			return c > 0
		}
		return compareBuild(a.build, b.build) > 0
	})
	q.queries[dep] = out
	return out, nil
}

// preciseApplies is the registry's --precise rule: a requirement that
// matches the version locked before takes the precise one instead.
func (q *lockQueryer) preciseApplies(dep *resolveDep) bool {
	cur, _, err := splitBuild(q.move.current)
	if err != nil {
		return false
	}
	return dep.matchesVersion(q.move.current, cur)
}

// pick refuses a choice that hangs on the toolchain's Rust version,
// which guget does not know: a newly chosen version that needs a newer
// Rust than the toolchain surely has.
func (q *lockQueryer) pick(dep *resolveDep, s *pkgSummary) error {
	floor := q.rust.floor
	if floor == nil || q.w.lax || s.member || q.prefer[s.id()] || s.rust == nil || s.rust.compatibleWith(*floor) {
		return nil
	}
	return refuse("%s %s needs Rust %s; set rust-version so guget knows the toolchain", s.name, s.version, s.rust)
}

// summary is one index version as the resolver sees it, locked.
func (q *lockQueryer) summary(source string, iv *indexVersion, v version, build string) (*pkgSummary, error) {
	id := source + " " + iv.name + " " + iv.raw
	if s, ok := q.summaries[id]; ok {
		return s, nil
	}
	s := &pkgSummary{name: iv.name, version: iv.raw, v: v, build: build, source: source, links: iv.links,
		rust: iv.rustVersion, checksum: iv.cksum, yanked: iv.yanked}
	for _, d := range iv.deps {
		rd := &resolveDep{nameInToml: d.Name, pkgName: d.Name, reqText: d.Req, features: nonEmpty(d.Features),
			defaultFeatures: d.DefaultFeatures == nil || *d.DefaultFeatures, optional: d.Optional, dev: d.Kind == "dev", source: source}
		if d.Package != "" {
			rd.pkgName = d.Package
		}
		if d.Registry != nil && *d.Registry != "" {
			src, err := indexDepSource(*d.Registry)
			if err != nil && q.w.lax {
				src, err = indexSource(*d.Registry), nil
			}
			if err != nil {
				return nil, err
			}
			rd.source = src
		}
		r, err := parseReq(d.Req)
		if err != nil && !q.w.lax {
			return nil, refuse("%s %s asks for %s %q", iv.name, iv.raw, d.Name, d.Req)
		}
		rd.any = err != nil
		rd.req = r
		s.deps = append(s.deps, rd)
	}
	s.features = buildFeatures(iv.features, s.deps)
	locked := q.lock(s)
	if q.w.lax {
		locked.was = q.dependenciesOf(s)
		locked.tooNew = !q.w.before.IsZero() && iv.pubtime.After(q.w.before)
	}
	q.summaries[id] = locked
	return locked, nil
}

// indexDepSource is the source of an index dependency that names its
// registry: crates.io by its git index, or a sparse index.
func indexDepSource(registry string) (string, error) {
	switch {
	case strings.TrimSuffix(registry, "/") == "https://github.com/rust-lang/crates.io-index":
		return cratesIOSource, nil
	case strings.HasPrefix(registry, "sparse+") && strings.HasSuffix(registry, "/"):
		return registry, nil
	}
	return "", refuse("a dependency comes from %s", registry)
}
