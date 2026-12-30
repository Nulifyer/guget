package cargo

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// This file resolves a workspace for its graph when Cargo.lock is missing
// or no longer fits, with the resolver that writes Cargo.lock
// (resolve.go). Nothing is written, so where a write stops, an estimate
// settles for less: a package guget cannot look up is as Cargo.lock has
// it, or has no version, and a conflict Cargo's search finds no way out of
// is settled for the versions closest to fitting.

// estimateFetches bounds an estimate's simultaneous index requests: it
// asks for every crate the lockfile names, and shows nothing until then.
const estimateFetches = 32

// asLocked is asked of a package, as if a feature, by one known only from
// the lockfile: which features it turns on is unknown, so the optional
// dependencies the package had in the lockfile stay, and no others come.
const asLocked = "\x00as-locked"

// errRetry has the resolution start again with what laxity has learned.
var errRetry = errors.New("resolve again")

// laxity is what an estimate has learned about versions that conflict.
type laxity struct {
	// limits are requirements the version of a slot must meet too.
	limits map[string][]limit
	banned map[string]bool // package IDs
	// force settles for what conflicts: nothing else is left to try.
	force bool
	leaf  func(dep *resolveDep, why error) *pkgSummary
}

type limit struct {
	dep    *resolveDep
	parent *pkgSummary
}

func (l *laxity) rejects(s *pkgSummary) bool {
	if l == nil || l.force {
		return false
	}
	return l.banned[s.id()] || l.unmet(s) >= 0
}

func (l *laxity) unmet(s *pkgSummary) int {
	for i, m := range l.limits[s.slot()] {
		if !s.leaf && !m.dep.matchesVersion(s.version, s.v) {
			return i
		}
	}
	return -1
}

// learn works out what to change so that parent's dependency has a
// version after all: another version of the package in its way, or else
// of a package that asks for it.
func (l *laxity) learn(r *resolution, parent *pkgSummary, info depInfo) {
	for _, c := range info.candidates {
		if l.rejects(c) {
			continue
		}
		if held := r.activations[c.slot()]; held != nil && held != c && !held.member && !held.leaf {
			l.limits[c.slot()] = append(l.limits[c.slot()], limit{info.dep, parent})
			return
		}
		if holder := r.links[c.links]; c.links != "" && holder != "" && holder != c.id() && !strings.HasPrefix(holder, "path+") {
			l.banned[holder] = true
			return
		}
	}
	for _, c := range info.candidates {
		if i := l.unmet(c); i >= 0 {
			limits := l.limits[c.slot()]
			if by := limits[i].parent; r.movesFirst(by, parent) {
				l.banned[by.id()] = true
				l.limits[c.slot()] = append(limits[:i:i], limits[i+1:]...)
				return
			}
			break
		}
	}
	if !parent.member {
		l.banned[parent.id()] = true
		return
	}
	l.force = true
}

// movesFirst reports whether, of two packages that cannot agree, another
// version of a is to be tried rather than of b: the one that has another,
// or else the one Cargo picked last, as it would backtrack to that first.
func (r *resolution) movesFirst(a, b *pkgSummary) bool {
	others := func(s *pkgSummary) bool {
		return slices.ContainsFunc(r.choices[s], func(c *pkgSummary) bool { return c != s && !r.lax.rejects(c) })
	}
	switch oa, ob := others(a), others(b); {
	case a.member || b.member:
		return b.member && !a.member
	case oa != ob:
		return oa
	}
	return slices.Index(r.order, a) > slices.Index(r.order, b)
}

// compromise settles a dependency none of whose candidates can be
// activated: it learns why and resolves again, or takes what is there.
func (r *resolution) compromise(parent *pkgSummary, info depInfo) error {
	if !r.lax.force {
		r.lax.learn(r, parent, info)
		return errRetry
	}
	if len(info.candidates) == 0 {
		info.candidates = []*pkgSummary{r.lax.leaf(info.dep, fmt.Errorf("no version fits %s's requirement %s", parent.name, info.dep.reqText))}
	}
	cand := info.candidates[0]
	if held := r.activations[cand.slot()]; held != nil && held != cand {
		r.link(parent, held)
		return nil
	}
	frame, err := r.activate(parent, info.dep, cand, info.features, false)
	if err == nil && frame != nil {
		r.push(frame)
	}
	return err
}

// estimate resolves the workspace from prev, keeping every locked version
// the manifests still allow.
func (w *lockWriter) estimate(ctx context.Context, prev *lockPrev) (*resolution, *lockQueryer, error) {
	q := w.newQueryer(prev, func(*prevPkg) bool { return true }, nil)
	q.rust = w.own
	if err := w.prefetch(ctx, prev); err != nil {
		return nil, nil, err
	}
	lax := &laxity{limits: map[string][]limit{}, banned: map[string]bool{}, leaf: q.leaf}
	for tries := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		q.missing = map[string]bool{}
		res, err := resolve(q, q.members, lax)
		if errors.Is(err, errRetry) && tries == 0 && len(q.missing) == 0 {
			// Cargo's own answer, where there is one.
			if found, err := resolveSearching(q, q.members); err == nil && len(q.missing) == 0 {
				return found, q, nil
			}
		}
		switch {
		case len(q.missing) > 0:
			if err := w.fetch(ctx, q.missing); err != nil {
				return nil, nil, err
			}
		case errors.Is(err, errRetry):
			if tries++; tries > 200 {
				lax.force = true
			}
		default:
			return res, q, err
		}
	}
}

// estimateGraph is the project's graph as Cargo would resolve it now:
// from the manifests, what Cargo.lock has, and the registries.
func (a *Adapter) estimateGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	dir := filepath.Dir(project.Manifest)
	var lock *lockfile
	switch {
	case project.Lockfile != "":
		dir = filepath.Dir(project.Lockfile)
		var err error
		if lock, err = readLock(project.Lockfile); err != nil {
			return ecosystem.Graph{}, err
		}
	case project.WorkspaceRoot != "":
		dir = filepath.Dir(project.WorkspaceRoot)
	}
	w, err := a.newLockWriter(dir, os.ReadFile, true)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	prev, err := w.previous(lock.doc())
	if err != nil {
		return ecosystem.Graph{}, err
	}
	res, q, err := w.estimate(ctx, prev)
	if err != nil {
		return ecosystem.Graph{}, err
	}

	self := q.byDir["path+"+filepath.Dir(project.Manifest)]
	roots := q.members
	if self != nil {
		roots = []*pkgSummary{self}
	}
	asked, failed := 0, 0
	var firstErr error
	for _, s := range roots {
		for _, c := range res.edges[s] {
			if strings.HasPrefix(c.source, "path+") || strings.HasPrefix(c.source, "git+") {
				continue
			}
			asked++
			if err := w.failed[fileKey(c.source, c.name)]; err != nil && c.leaf {
				failed++
				if firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	if asked > 0 && failed == asked {
		return ecosystem.Graph{}, firstErr
	}

	at := map[*pkgSummary]int{}
	crates := crateGraph{pkgs: make([]lockPackage, len(res.order)), edges: make([][]int, len(res.order))}
	for i, s := range res.order {
		at[s] = i
		p := lockPackage{Name: s.name, Version: s.version, Source: s.source}
		if strings.HasPrefix(s.source, "path+") {
			p.Source = ""
		}
		crates.pkgs[i] = p
	}
	for s, children := range res.edges {
		for _, c := range children {
			crates.edges[at[s]] = append(crates.edges[at[s]], at[c])
		}
	}
	var from []int
	for _, s := range roots {
		if i, ok := at[s]; ok {
			from = append(from, i)
		}
	}
	g, reached := a.graphOf(filepath.Dir(project.Manifest), crates, from, self == nil)
	g.From, g.Approximate = "Cargo.toml and the registry's index", true
	lacks := map[string]error{}
	for i, s := range res.order {
		if err := q.leaves[s]; err != nil && reached[i] {
			lacks[s.name] = err
		}
	}
	g.Incomplete = ecosystem.Incompletion(lacks)
	return g, nil
}

// doc is the lockfile's packages for the resolver, whatever its format.
func (l *lockfile) doc() *lockDoc {
	doc := &lockDoc{}
	if l == nil {
		return doc
	}
	resolve := l.resolver()
	for _, p := range l.Package {
		e := lockEntry{name: p.Name, version: p.Version, source: p.Source}
		for _, d := range p.Dependencies {
			if i, ok := resolve(d); ok {
				e.deps = append(e.deps, i)
			}
		}
		doc.packages = append(doc.packages, e)
	}
	return doc
}

// offIndex is dep's candidates when they do not come from a registry's
// index: a [patch] entry, a git package, or a crate whose lookup failed,
// which are as the lockfile has them. ok is false otherwise.
func (q *lockQueryer) offIndex(dep *resolveDep) (_ []*pkgSummary, ok bool) {
	if patch := q.w.patched(dep); patch != nil {
		if m := q.byDir["path+"+patch.path]; patch.path != "" && m != nil && (dep.any || dep.req.matches(m.v)) {
			return []*pkgSummary{m}, true
		}
		if patch.git != "" {
			free := *dep
			free.locked = ""
			if out := q.asInLock(&free, patch.git); len(out) > 0 {
				return out, true
			}
		}
	}
	var err error
	if strings.HasPrefix(dep.source, "git+") {
		err = errors.New("git dependency not read")
	} else {
		q.w.mu.Lock()
		err = q.w.failed[fileKey(dep.source, dep.pkgName)]
		q.w.mu.Unlock()
		if err == nil {
			return nil, false
		}
	}
	if out := q.asInLock(dep, dep.source); len(out) > 0 {
		return out, true
	}
	return []*pkgSummary{q.leaf(dep, err)}, true
}

// asInLock is the packages the lockfile has from source that dep accepts,
// newest first, each with the dependencies it is locked to.
func (q *lockQueryer) asInLock(dep *resolveDep, source string) []*pkgSummary {
	var out []*pkgSummary
	for _, p := range q.prev.pkgs {
		if p.source != source || p.name != dep.pkgName || !dep.matchesVersion(p.version, p.v) {
			continue
		}
		s := q.summaries[p.id()]
		if s == nil {
			s = &pkgSummary{name: p.name, version: p.version, v: p.v, build: p.build, source: p.source, frozen: true}
			for _, d := range p.deps {
				s.deps = append(s.deps, &resolveDep{nameInToml: d.name, pkgName: d.name, reqText: "=" + d.version, any: true,
					locked: d.version, source: d.source})
			}
			q.summaries[p.id()] = s
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return compareVersions(out[i].v, out[j].v) > 0 })
	return out
}

// leaf stands for the package dep names when nothing is known of it.
func (q *lockQueryer) leaf(dep *resolveDep, why error) *pkgSummary {
	key := dep.source + " " + dep.pkgName + " "
	s := q.summaries[key]
	if s == nil {
		s = &pkgSummary{name: dep.pkgName, source: dep.source, frozen: true, leaf: true}
		q.summaries[key] = s
	}
	q.leaves[s] = why
	return s
}

// dependenciesOf names the crates s depended on in the lockfile, nil when
// it is not there.
func (q *lockQueryer) dependenciesOf(s *pkgSummary) map[string]bool {
	p := q.byID[s.id()]
	if p == nil {
		return nil
	}
	out := map[string]bool{}
	for _, d := range p.deps {
		out[d.name] = true
	}
	return out
}

// publishedBefore is age, as min-publish-age writes it ("4 days"), before
// now; zero for one guget does not read.
func publishedBefore(now time.Time, age string) time.Time {
	f := strings.Fields(age)
	if len(f) != 2 {
		return time.Time{}
	}
	n, err := strconv.Atoi(f[0])
	unit := map[string]time.Duration{"second": time.Second, "minute": time.Minute, "hour": time.Hour,
		"day": 24 * time.Hour, "week": 7 * 24 * time.Hour, "month": 30 * 24 * time.Hour}[strings.TrimSuffix(f[1], "s")]
	if err != nil || unit == 0 {
		return time.Time{}
	}
	return now.Add(-time.Duration(n) * unit)
}

// lockedSource is a Cargo.lock source as a declaration names it: a git
// source without its commit.
func lockedSource(source string) string {
	if !strings.HasPrefix(source, "git+") {
		return source
	}
	source, _, _ = strings.Cut(source, "#")
	repo, at, ok := strings.Cut(source, "?")
	if !ok {
		return source
	}
	if plain, err := url.QueryUnescape(at); err == nil {
		at = plain
	}
	return repo + "?" + at
}

// indexSource is an index URL as Cargo.lock names the source.
func indexSource(index string) string {
	if strings.HasPrefix(index, "sparse+") || strings.HasPrefix(index, "registry+") {
		return index
	}
	return "registry+" + index
}

// patchesOf reads root's [patch] tables.
func patchesOf(root *rawManifest, sourceOf func(memberDecl) (string, error)) map[string]map[string]memberDecl {
	out := map[string]map[string]memberDecl{}
	for of, entries := range root.table("patch") {
		t, _ := entries.(map[string]any)
		byName := map[string]memberDecl{}
		for name, v := range t {
			d, err := parseDecl(root, root, name, v, "", true)
			if err != nil {
				continue
			}
			if d.pkg != "" {
				name = d.pkg
			}
			byName[name] = d
		}
		if strings.Contains(of, "://") {
			out[patchKey("git+"+of)], out[patchKey(indexSource(of))] = byName, byName
		} else if src, err := sourceOf(memberDecl{registry: of}); err == nil {
			out[patchKey(src)] = byName
		}
	}
	return out
}

// patchKey is a source as [patch.<source>] names it: a git one by its
// repository.
func patchKey(source string) string {
	repo, _, _ := strings.Cut(source, "?")
	return strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
}

// patched is the [patch] entry for dep's crate, if any.
func (w *lockWriter) patched(dep *resolveDep) *memberDecl {
	if d, ok := w.patches[patchKey(dep.source)][dep.pkgName]; ok {
		return &d
	}
	return nil
}

// outage says when a source stops being asked: once a few requests have
// failed and none has succeeded, the rest would fail too.
type outage struct {
	mu     sync.Mutex
	fails  map[string]int
	works  map[string]bool
	reason map[string]error
}

func (o *outage) down(source string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.works[source] || o.fails[source] < 3 {
		return nil
	}
	return o.reason[source]
}

func (o *outage) note(source string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err == nil || errors.Is(err, errNotFound) {
		o.works[source] = true
		return
	}
	o.fails[source]++
	o.reason[source] = err
}
