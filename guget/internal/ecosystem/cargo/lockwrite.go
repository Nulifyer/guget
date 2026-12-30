package cargo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether guget writes lockfile itself: Cargo.lock.
func (a *Adapter) WritesLock(lockfile string) bool { return filepath.Base(lockfile) == "Cargo.lock" }

// WriteLock writes an existing Cargo.lock after changes, with moves made
// as cargo update -p name@locked --precise version makes them (a Refresh
// move) and as Cargo's next build resolves an edited manifest (a pin),
// followed by that same command for a version the user picked.
// It never creates one: a lockfile that is not there is left to Cargo.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	if !a.WritesLock(lockfile) {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by its tool", nil
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	read := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
				return changes[i].After, nil
			}
		}
		return os.ReadFile(path)
	}
	after, held, gaveWay, err := a.writeCargoLock(ctx, lockfile, read, moves)
	var refused *errLockRefused
	var format *errLockFormat
	switch {
	case errors.As(err, &refused):
		return edit.Change{}, nil, false, refused.why, nil
	case errors.As(err, &format):
		return edit.Change{}, nil, false, format.why, nil
	case errors.Is(err, errNoFit):
		return edit.Change{}, nil, false, err.Error(), nil
	case errors.Is(err, errBacktrack):
		return edit.Change{}, nil, false, fmt.Sprintf("no versions that fit together among the first %d tried", searchSteps), nil
	case err != nil:
		return edit.Change{}, nil, false, "", err
	}
	if len(gaveWay) > 0 {
		logging.Info("%s: old entries removed to resolve: %s", filepath.Base(lockfile), strings.Join(gaveWay, ", "))
	}
	if string(after) == string(before) {
		return edit.Change{}, held, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, held, true, "", nil
}

// writeCargoLock is Cargo.lock after the manifests read returns and
// moves. Each Refresh move is one cargo update -p name@locked --precise
// version, run in order on the lockfile the previous one left, and those
// that way refused are made together, as cargo update names them all;
// without one, it is Cargo's own resolution of the edited manifests, which
// keeps every locked version it can (cargo update --workspace), and then
// cargo update --precise for each version the user picked. held says which
// moves stay short, and gaveWay which crates' old entries gave way where
// Cargo's plain resolution did not do (lockWriter.gaveWay).
func (a *Adapter) writeCargoLock(ctx context.Context, lockfile string, read readFunc, moves []ecosystem.LockMove) (_ []byte, held, gaveWay []string, _ error) {
	lockData, err := read(lockfile)
	if err != nil {
		return nil, nil, nil, err
	}
	doc, err := parseLock(lockData)
	if err != nil {
		return nil, nil, nil, err
	}
	dir := filepath.Dir(lockfile)
	w, err := a.newLockWriter(dir, read, false)
	if err != nil {
		return nil, nil, nil, err
	}
	first, err := w.previous(doc)
	if err != nil {
		return nil, nil, nil, err
	}
	prev := first
	var stays []string
	var refused []ecosystem.LockMove
	ran := false
	for _, m := range moves {
		if !m.Refresh {
			continue
		}
		ran = true
		next, err := w.precise(ctx, prev, m.Name, m.Version)
		if errors.Is(err, errNoFit) {
			refused = append(refused, m)
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		prev = next
	}
	if len(refused) > 0 {
		if prev, stays, err = w.together(ctx, prev, refused); err != nil {
			return nil, nil, nil, err
		}
	}
	if !ran {
		if prev, err = w.run(ctx, prev, nil, nil, w.restore); err != nil {
			return nil, nil, nil, err
		}
	}
	for _, m := range moves {
		if m.Refresh || m.Picked == "" {
			continue
		}
		next, err := w.precise(ctx, prev, m.Name, m.Version)
		if errors.Is(err, errNoFit) {
			// Cargo refuses a version another requirement leaves out.
			if note := w.heldBy(prev, m); note != "" {
				stays = append(stays, note)
				continue
			}
		}
		if err != nil {
			return nil, nil, nil, err
		}
		prev = next
	}
	out, err := w.encode(doc, lockData, prev)
	if err != nil {
		return nil, nil, nil, err
	}
	if w.gaveWay {
		gaveWay = rebuilt(first, prev, moves)
	}
	return out, append(stays, w.held(prev, moves)...), gaveWay, nil
}

// together makes moves one at a time cannot make: the crates move at once,
// each to the newest version up to the one asked for that fits, as cargo
// update name name does. stays says which end below it.
func (w *lockWriter) together(ctx context.Context, prev *lockPrev, moves []ecosystem.LockMove) (_ *lockPrev, stays []string, _ error) {
	avoid := map[*prevPkg]bool{}
	var limits []*preciseMove
	for _, m := range moves {
		move, cur, err := w.moveOf(prev, m.Name, m.Version)
		if err != nil {
			return nil, nil, err
		}
		if cur.version == m.Version {
			continue
		}
		move.upTo = true
		avoid[cur] = true
		limits = append(limits, move)
	}
	next, err := w.run(ctx, prev, avoid, limits, w.own)
	if err != nil {
		return nil, nil, err
	}
	w.gaveWay = true
	for _, m := range limits {
		probe := (&pkgSummary{name: m.name, v: m.toV}).slot()
		for _, p := range next.pkgs {
			if p.name != m.name || p.source != m.source || (&pkgSummary{name: m.name, v: p.v}).slot() != probe || p.version == m.to {
				continue
			}
			note := w.heldBy(next, ecosystem.LockMove{Name: m.name, Version: m.to})
			if note == "" {
				note = fmt.Sprintf("%s stays at %s in Cargo.lock: %s does not fit the other locked crates", m.name, p.version, m.to)
			}
			stays = append(stays, note)
		}
	}
	return next, stays, nil
}

// rebuilt names the crates whose locked version gave way to another one
// though no move asked for it.
func rebuilt(before, after *lockPrev, moves []ecosystem.LockMove) []string {
	was, is, skip := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range moves {
		skip[m.Name] = true
	}
	for _, p := range before.pkgs {
		was[p.id()] = true
	}
	fresh := map[string]bool{} // crates locked at a version they did not have
	for _, p := range after.pkgs {
		is[p.id()] = true
		if !was[p.id()] {
			fresh[p.name] = true
		}
	}
	var out []string
	for _, p := range before.pkgs {
		if p.member == nil && !is[p.id()] && fresh[p.name] && !skip[p.name] {
			skip[p.name] = true
			out = append(out, p.name)
		}
	}
	return out
}

// heldBy says which requirement keeps the crate m names at the version prev
// locks and leaves m's out, or "" when none does.
func (w *lockWriter) heldBy(prev *lockPrev, m ecosystem.LockMove) string {
	to, _, err := splitBuild(m.Version)
	if err != nil {
		return ""
	}
	for _, p := range prev.pkgs {
		for _, d := range p.deps {
			if d.name != m.Name || d.member != nil {
				continue
			}
			for _, r := range w.requirementsOn(p, d) {
				if r.req.matches(d.v) && !r.req.matches(to) {
					return fmt.Sprintf("%s stays at %s in Cargo.lock: %s needs %s", m.Name, d.version, p.name, r.reqText)
				}
			}
		}
	}
	return ""
}

// requirementsOn are p's own requirements on the crate d is.
func (w *lockWriter) requirementsOn(p, d *prevPkg) []*resolveDep {
	var out []*resolveDep
	if p.member != nil {
		for _, dep := range p.member.deps {
			if dep.pkgName == d.name && dep.source == d.source && !dep.any {
				out = append(out, dep)
			}
		}
		return out
	}
	for _, iv := range w.files[fileKey(p.source, p.name)] {
		if iv.raw != p.version {
			continue
		}
		for _, dep := range iv.deps {
			if req, err := parseReq(dep.Req); err == nil && cmp.Or(dep.Package, dep.Name) == d.name && dep.Kind != "dev" {
				out = append(out, &resolveDep{pkgName: d.name, reqText: dep.Req, req: req})
			}
		}
	}
	return out
}

// lockWriter holds what one write needs: the workspace's members as
// summaries, the registries their packages come from, and every index
// file fetched.
type lockWriter struct {
	a       *Adapter
	dir     string
	members []*pkgSummary
	// outside are the path packages that are not members (lockWorkspace).
	outside []*pkgSummary
	byDir   map[string]*pkgSummary
	// infos is how to reach each registry source.
	infos map[string]registryInfo
	mu    sync.Mutex
	files map[string][]indexVersion // by source and crate name
	// own is how cargo update --precise weighs rust-version, restore how
	// the restore's cargo update --workspace weighs it after a manifest
	// edit (restoreEnv).
	own, restore rustWeight
	// lowest is the lowest member rust-version, which picks the lockfile
	// format Cargo writes.
	lowest *rustVersion
	// lax is set for an estimate: nothing is written, so what a write is
	// refused for is passed over, and a failed lookup is kept in failed.
	lax    bool
	failed map[string]error // by source and crate name
	// patches are the root's [patch] entries, by patchKey and crate name.
	patches map[string]map[string]memberDecl
	outage  outage
	// gaveWay is set once old entries stood in the way: the resolution took
	// steps back, moves had to be made together, or the lockfile listed a
	// path package that is gone.
	gaveWay bool
	// before is when a version must have been published for Cargo to
	// prefer it, by min-publish-age. Zero for no limit.
	before time.Time
}

// writeBlocker says why the workspace's Cargo.lock is left to Cargo.
func (a *Adapter) writeBlocker(ws *lockWorkspace, cfg cargoConfig) error {
	if t := ws.root.table("patch"); len(t) > 0 {
		return refuse("the workspace has a [patch] table")
	}
	if t := ws.root.table("replace"); len(t) > 0 {
		return refuse("the workspace has a [replace] table")
	}
	if cfg.lockBlocker != "" {
		return refuse("%s", cfg.lockBlocker)
	}
	if why := a.publishAgeSet(); why != "" {
		return refuse("%s", why)
	}
	for name, src := range cfg.Sources {
		if src.ReplaceWith != "" && name != "crates-io" {
			return refuse("source %s is replaced", name)
		}
	}
	return nil
}

func (a *Adapter) newLockWriter(dir string, read readFunc, lax bool) (*lockWriter, error) {
	ws, err := loadLockWorkspace(dir, read, lax)
	if err != nil {
		return nil, err
	}
	cfg := a.cargoConfig(dir)
	if !lax {
		if err := a.writeBlocker(ws, cfg); err != nil {
			return nil, err
		}
	}
	w := &lockWriter{a: a, dir: dir, byDir: map[string]*pkgSummary{}, infos: map[string]registryInfo{}, files: map[string][]indexVersion{},
		lax: lax, failed: map[string]error{}, outage: outage{fails: map[string]int{}, works: map[string]bool{}, reason: map[string]error{}}}
	sourceOf := func(d memberDecl) (string, error) {
		registry := d.registry
		if d.git != "" {
			return d.git, nil
		}
		if d.registryIndex == "" && (registry == "" || registry == "crates-io") {
			return cratesIOSource, nil
		}
		index := d.registryIndex
		if index == "" {
			index = a.registryIndexOf(cfg, registry)
		}
		if lax && index == "" {
			return "registry " + registry, nil
		}
		if lax {
			return indexSource(index), nil
		}
		if !strings.HasPrefix(index, "sparse+") || !strings.HasSuffix(index, "/") {
			return "", refuse("registry %s is not a sparse index guget names as Cargo does", registry)
		}
		return index, nil
	}
	for _, m := range ws.members {
		s, err := memberSummary(m, ws.root, sourceOf, lax)
		if err != nil && lax {
			continue
		}
		if err != nil {
			return nil, err
		}
		if w.byDir[s.source] != nil {
			return nil, refuse("two members in %s", s.source)
		}
		w.byDir[s.source] = s
		w.members = append(w.members, s)
		if s.rust != nil && (w.lowest == nil || compareRust(*s.rust, *w.lowest) < 0) {
			rv := *s.rust
			w.lowest = &rv
		}
	}
	for _, o := range ws.outside {
		s, err := memberSummary(o.m, o.root, sourceOf, lax)
		if err != nil && lax {
			continue
		}
		if err != nil {
			return nil, err
		}
		if w.byDir[s.source] != nil {
			return nil, refuse("two packages in %s", s.source)
		}
		w.byDir[s.source] = s
		w.outside = append(w.outside, s)
	}
	if lax {
		w.patches = patchesOf(ws.root, sourceOf)
		if age := cmp.Or(a.env("CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE"), cfg.minPublishAge); age != "" {
			w.before = publishedBefore(time.Now(), age)
		}
	}
	setting := cfg.incompatibleRustVersions
	var rust []rustVersion
	for _, s := range w.members {
		if s.rust != nil {
			rust = append(rust, *s.rust)
		}
	}
	root := lockRootManifest(ws.root)
	honors := setting == "fallback" || setting != "allow" && honorsRustVersion(root)
	if honors {
		if len(rust) > 0 {
			w.own.rust = rust
		} else {
			// Cargo weighs the toolchain's own Rust: 1.84 at least for
			// resolver 3 or the setting, 1.85 for edition 2024.
			floor := rustVersion{1, 84, 0}
			if setting != "fallback" && !honorsFromResolver(root) {
				floor = rustVersion{1, 85, 0}
			}
			w.own.floor = &floor
		}
		w.restore = w.own
	} else if setting == "" && len(rust) > 0 {
		// A restore asks Cargo to weigh rust-version where the resolver
		// would not (restoreEnv); a manifest edit's resolution does too.
		w.restore.rust = rust
	}
	return w, nil
}

// rustWeight is how a resolution weighs rust-version: by the rust-version
// of every member that declares one, or, with floor set, by the
// toolchain's own Rust, which guget does not know, only that it is at
// least floor. Neither set: not at all.
type rustWeight struct {
	rust  []rustVersion
	floor *rustVersion
}

// lockRootManifest reads root as Load's manifest, for the resolver
// version it chooses.
func lockRootManifest(root *rawManifest) *manifest {
	m := &manifest{hasPackage: root.hasPackage(), hasWorkspace: root.hasWorkspace()}
	m.resolver, _ = root.table("package")["resolver"].(string)
	m.wsResolver, _ = root.table("workspace")["resolver"].(string)
	switch e := root.table("package")["edition"].(type) {
	case string:
		m.edition = e
	case map[string]any:
		m.editionFromWorkspace = e["workspace"] == true
	}
	m.wsEdition, _ = root.table("workspace", "package")["edition"].(string)
	return m
}

// honorsFromResolver reports whether the workspace names resolver 3
// itself, which takes Cargo 1.84; resolver 3 from edition 2024 takes 1.85.
func honorsFromResolver(m *manifest) bool {
	return m.wsResolver == "3" || m.resolver == "3"
}

func compareRust(a, b rustVersion) int {
	return compareVersions(version{major: a.major, minor: a.minor, patch: a.patch}, version{major: b.major, minor: b.minor, patch: b.patch})
}

// publishAgeSet says why a configured min-publish-age stops the write:
// Cargo then skips versions newer than the age, as of when it runs.
func (a *Adapter) publishAgeSet() string {
	if a.env("CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE") != "" {
		return "a min-publish-age is set"
	}
	for _, kv := range a.environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "CARGO_REGISTRIES_") && strings.HasSuffix(key, "_MIN_PUBLISH_AGE") {
			return "a min-publish-age is set"
		}
	}
	return ""
}

// lockPrev is a resolve as Cargo.lock records it: packages and their
// dependencies.
type lockPrev struct {
	pkgs []*prevPkg
}

type prevPkg struct {
	name, version, source, checksum string
	v                               version
	build                           string
	deps                            []*prevPkg
	// member is the workspace member a path package is.
	member *pkgSummary
}

func (p *prevPkg) id() string { return p.source + " " + p.name + " " + p.version }

// previous reads doc's packages as the resolver's package IDs: a path
// package is the member of that name.
func (w *lockWriter) previous(doc *lockDoc) (*lockPrev, error) {
	prev := &lockPrev{}
	at := make([]*prevPkg, len(doc.packages))
	gone := map[*prevPkg]bool{} // path packages that are not there any more
	for i, e := range doc.packages {
		v, build, err := splitBuild(e.version)
		if err != nil && !w.lax {
			return nil, refuse("Cargo.lock lists %s %s", e.name, e.version)
		}
		p := &prevPkg{name: e.name, version: e.version, source: e.source, checksum: e.checksum, v: v, build: build}
		at[i] = p
		switch {
		case e.source == "":
			for _, m := range append(append([]*pkgSummary(nil), w.members...), w.outside...) {
				if m.name == e.name {
					if p.member != nil && w.lax {
						if m.version == e.version {
							p.member = m
						}
						continue
					}
					if p.member != nil {
						return nil, refuse("two path packages are named %s", e.name)
					}
					p.member = m
				}
			}
			if p.member == nil {
				// Cargo drops it, and what only it needed.
				gone[p] = true
				w.gaveWay = true
				continue
			}
			p.source = p.member.source
		case w.lax:
			p.source = lockedSource(e.source)
		case strings.HasPrefix(e.source, "git+"):
			return nil, refuse("%s is a git dependency", e.name)
		case e.source == cratesIOSource || strings.HasPrefix(e.source, "sparse+"):
		default:
			return nil, refuse("%s comes from %s", e.name, e.source)
		}
		prev.pkgs = append(prev.pkgs, p)
	}
	for i, e := range doc.packages {
		for _, j := range e.deps {
			if !gone[at[j]] {
				at[i].deps = append(at[i].deps, at[j])
			}
		}
	}
	return prev, nil
}

// precise is cargo update -p name@locked --precise version on prev.
func (w *lockWriter) precise(ctx context.Context, prev *lockPrev, name, to string) (*lockPrev, error) {
	move, cur, err := w.moveOf(prev, name, to)
	if err != nil {
		return nil, err
	}
	if cur.version == to {
		return prev, nil
	}
	return w.run(ctx, prev, map[*prevPkg]bool{cur: true}, []*preciseMove{move}, w.own)
}

// moveOf is the move of name to version to, and the locked package it moves.
func (w *lockWriter) moveOf(prev *lockPrev, name, to string) (*preciseMove, *prevPkg, error) {
	toV, toBuild, err := splitBuild(to)
	if err != nil {
		return nil, nil, refuse("%q is not a version", to)
	}
	var locked []*prevPkg
	for _, p := range prev.pkgs {
		if p.name == name && p.member == nil {
			locked = append(locked, p)
		}
	}
	var cur *prevPkg
	switch len(locked) {
	case 0:
		return nil, nil, refuse("Cargo.lock does not lock %s", name)
	case 1:
		cur = locked[0]
	default:
		probe := &pkgSummary{name: name, v: toV, build: toBuild}
		for _, p := range locked {
			if (&pkgSummary{name: name, v: p.v}).slot() == probe.slot() {
				cur = p
			}
		}
		if cur == nil {
			return nil, nil, refuse("Cargo.lock locks %s more than once", name)
		}
	}
	return &preciseMove{source: cur.source, name: name, current: cur.version, to: to, toV: toV, toBuild: toBuild}, cur, nil
}

// preciseMove is --precise: requirements on name from source that match
// current take exactly to, or with upTo any version up to it.
type preciseMove struct {
	source, name, current, to string
	toV                       version
	toBuild                   string
	upTo                      bool
}

// takes reports whether the move leaves version v, with its build
// metadata, to a requirement it applies to.
func (m *preciseMove) takes(v version, build string) bool {
	c := compareVersions(v, m.toV)
	return m.upTo && c < 0 || c == 0 && (build == m.toBuild || m.toBuild == "")
}

// run is one resolution with prev as the previous lockfile: every
// package of it kept but avoid (the packages cargo update names).
func (w *lockWriter) run(ctx context.Context, prev *lockPrev, avoid map[*prevPkg]bool, moves []*preciseMove, rust rustWeight) (*lockPrev, error) {
	keep := func(p *prevPkg) bool { return !avoid[p] }
	q := w.newQueryer(prev, keep, moves)
	q.rust = rust
	if err := w.prefetch(ctx, prev); err != nil {
		return nil, err
	}
	for pass := 0; ; pass++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q.missing = map[string]bool{}
		res, err := resolve(q, q.members, nil)
		searched := false
		if len(q.missing) == 0 && errors.Is(err, errBacktrack) {
			why := err
			searched = true
			if res, err = resolveSearching(q, q.members); errors.Is(err, errNoFit) {
				err = fmt.Errorf("%w: %s", errNoFit, strings.TrimPrefix(why.Error(), errBacktrack.Error()+": "))
			}
		}
		if len(q.missing) == 0 {
			if err != nil {
				return nil, err
			}
			w.gaveWay = w.gaveWay || searched
			return w.result(prev, res)
		}
		if pass > 256 {
			return nil, refuse("the resolution did not settle")
		}
		if err := w.fetch(ctx, q.missing); err != nil {
			return nil, err
		}
	}
}

// result is the resolution as a resolve, with checksums from the index,
// which must match those the previous lockfile recorded.
func (w *lockWriter) result(prev *lockPrev, res *resolution) (*lockPrev, error) {
	old := map[string]*prevPkg{}
	for _, p := range prev.pkgs {
		old[p.id()] = p
	}
	out := &lockPrev{}
	by := map[*pkgSummary]*prevPkg{}
	for _, s := range res.order {
		p := &prevPkg{name: s.name, version: s.version, source: s.source, checksum: s.checksum, v: s.v, build: s.build}
		if s.member {
			p.member = s
		} else if s.checksum == "" {
			return nil, refuse("the index gives %s %s no checksum", s.name, s.version)
		}
		if o := old[p.id()]; o != nil && o.member == nil && o.checksum != p.checksum {
			return nil, fmt.Errorf("checksum for %s %s changed between lock files", s.name, s.version)
		}
		by[s] = p
		out.pkgs = append(out.pkgs, p)
	}
	for s, p := range by {
		for _, c := range res.edges[s] {
			p.deps = append(p.deps, by[c])
		}
	}
	return out, nil
}

// encode writes res as Cargo writes it: in the lockfile's own format
// when that leaves it as it was, else in the format the members'
// rust-version allows, if newer.
func (w *lockWriter) encode(doc *lockDoc, orig []byte, res *lockPrev) ([]byte, error) {
	outs := map[*prevPkg]*lockOut{}
	var list []*lockOut
	for _, p := range res.pkgs {
		o := &lockOut{name: p.name, version: p.version, source: p.source, checksum: p.checksum, v: p.v, build: p.build}
		if p.member != nil {
			o.source, o.checksum = "", ""
		}
		outs[p] = o
		list = append(list, o)
	}
	for _, p := range res.pkgs {
		for _, d := range p.deps {
			outs[p].deps = append(outs[p].deps, outs[d])
		}
	}
	out, err := encodeLock(doc.format, doc.comments, list)
	if err != nil {
		return nil, err
	}
	if sameLines(out, orig) {
		return orig, nil
	}
	format := 4
	if w.lowest != nil {
		switch rv := *w.lowest; {
		case compareRust(rv, rustVersion{1, 83, 0}) >= 0:
		case compareRust(rv, rustVersion{1, 53, 0}) >= 0:
			format = 3
		case compareRust(rv, rustVersion{1, 41, 0}) >= 0:
			format = 2
		default:
			return nil, refuse("rust-version %s takes Cargo.lock version 1", rv)
		}
	}
	if doc.format < format {
		return encodeLock(format, doc.comments, list)
	}
	return out, nil
}

// sameLines compares two files line by line, as Rust's str::lines reads
// them: a final newline and carriage returns do not count.
func sameLines(a, b []byte) bool {
	split := func(s []byte) []string {
		lines := strings.Split(strings.TrimSuffix(string(s), "\n"), "\n")
		for i := range lines {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
		return lines
	}
	x, y := split(a), split(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// held lists pins the resolve did not reach: a member's requirement
// now asks for the version, so Cargo locks it or newer in its series.
func (w *lockWriter) held(res *lockPrev, moves []ecosystem.LockMove) []string {
	var out []string
	for _, m := range moves {
		if m.Refresh {
			continue
		}
		want, _, err := splitBuild(m.Version)
		if err != nil {
			continue
		}
		probe := (&pkgSummary{name: m.Name, v: want}).slot()
		for _, p := range res.pkgs {
			if p.name != m.Name || p.member != nil || (&pkgSummary{name: m.Name, v: p.v}).slot() != probe {
				continue
			}
			if compareVersions(p.v, want) < 0 {
				out = append(out, fmt.Sprintf("%s stays at %s: another requirement holds it", m.Name, p.version))
			}
		}
	}
	return out
}

// registry returns how to reach a lockfile source.
func (w *lockWriter) registry(source string) (registryInfo, error) {
	w.mu.Lock()
	info, ok := w.infos[source]
	w.mu.Unlock()
	if ok {
		return info, nil
	}
	var src string
	index, isIndex := strings.CutPrefix(source, "registry+")
	switch {
	case source == cratesIOSource:
		src = w.a.sourceFor(w.dir, &depEntry{})
	case w.lax && isIndex && index != "":
		src = w.a.sourceFor(w.dir, &depEntry{registryIndex: index})
	case strings.HasPrefix(source, "sparse+"):
		src = w.a.sourceFor(w.dir, &depEntry{registryIndex: source})
	default:
		return registryInfo{}, refuse("%s is not a registry guget reads", source)
	}
	info = w.a.registryFor(src)
	if info.index == "" {
		return registryInfo{}, refuse("%s", info.err)
	}
	w.mu.Lock()
	w.infos[source] = info
	w.mu.Unlock()
	return info, nil
}

func fileKey(source, name string) string { return source + "\x00" + strings.ToLower(name) }

// prefetch asks for the index file of every registry package the
// previous lockfile names and every registry dependency of a member, at
// once.
func (w *lockWriter) prefetch(ctx context.Context, prev *lockPrev) error {
	want := map[string]bool{}
	for _, p := range prev.pkgs {
		if p.member == nil && !strings.HasPrefix(p.source, "git+") {
			want[fileKey(p.source, p.name)] = true
		}
	}
	for _, m := range append(append([]*pkgSummary(nil), w.members...), w.outside...) {
		for _, d := range m.deps {
			if !strings.HasPrefix(d.source, "path+") && !strings.HasPrefix(d.source, "git+") {
				want[fileKey(d.source, d.pkgName)] = true
			}
		}
	}
	return w.fetch(ctx, want)
}

// fetch asks for the index files named, eight at a time, skipping those
// already here. An estimate asks for more at once, keeps the failures,
// and stops asking a registry that does not answer.
func (w *lockWriter) fetch(ctx context.Context, keys map[string]bool) error {
	var todo []string
	w.mu.Lock()
	for k := range keys {
		if _, ok := w.files[k]; !ok && w.failed[k] == nil {
			todo = append(todo, k)
		}
	}
	w.mu.Unlock()
	sort.Strings(todo)
	var wg sync.WaitGroup
	var first error
	var errMu sync.Mutex
	limit := maxConcurrentFetches
	if w.lax {
		limit = estimateFetches
	}
	sem := make(chan struct{}, limit)
	for _, key := range todo {
		source, name, _ := strings.Cut(key, "\x00")
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			info, err := w.registry(source)
			if err == nil && w.lax {
				err = w.outage.down(source)
			}
			var versions []indexVersion
			if err == nil {
				versions, err = w.a.crate(ctx, info, name)
				w.outage.note(source, err)
			}
			if err != nil && w.lax && ctx.Err() == nil {
				w.mu.Lock()
				w.failed[key] = err
				w.mu.Unlock()
				return
			}
			if err != nil {
				errMu.Lock()
				if first == nil {
					first = err
				}
				errMu.Unlock()
				return
			}
			w.mu.Lock()
			w.files[key] = versions
			w.mu.Unlock()
		}()
	}
	wg.Wait()
	return first
}
