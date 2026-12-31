package gomod

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// guget builds a project's module graph itself, the way `go mod graph`
// does, from the go.mod file of every module version the graph reaches.
// It follows cmd/go/internal/modload (buildlist.go's readModGraph and
// expandGraph, modfile.go's goModSummary, replacement and exclusion) and
// cmd/go/internal/mvs (graph.go):
//
//   - The graph's roots are the main module's requirements, or, for a
//     go.work, the workspace's modules.
//   - A module whose go.mod says go 1.17 or later is pruned: the graph has
//     its requirements, but not theirs, unless a module the graph loads in
//     full needs them. Below an older module (or one with no go line),
//     everything is loaded.
//   - In a workspace, every requirement of a workspace module is loaded,
//     and a module whose selected version is higher than a requirement
//     names is loaded again at that version, until nothing changes.
//   - Each path's selected version is the highest any loaded go.mod
//     requires (minimal version selection). A workspace module's own
//     version is higher than any.
//   - A replace directive of the main module (go.work's first, then the
//     workspace modules') says where a module's go.mod comes from: another
//     module version, or a directory. An exclude directive drops a
//     requirement on that version.
//
// A go.mod is read from the module cache when the go command has
// downloaded it, as the go command reads it, and otherwise fetched from the
// GOPROXY that serves the module (`/@v/<version>.mod`). A module that only
// version control serves (GOPRIVATE, GONOPROXY, or GOPROXY=direct) must be
// in the module cache.

// graphFrom is Graph.From.
const graphFrom = "go.mod files"

// maxGraphFetches bounds the go.mod files read at once.
const maxGraphFetches = 16

// pruning is modload.modPruning.
type pruning int

const (
	pruned pruning = iota
	unpruned
	workspacePruning
)

// modSummary is what the graph needs from one go.mod: its requirements,
// after exclusions, and whether it is pruned.
type modSummary struct {
	require []module.Version
	pruned  bool
	// goVersion is the go line's version, or "".
	goVersion string
}

// mainModule is a main module: the go.mod of a single-module project, or
// one module a go.work uses.
type mainModule struct {
	path string
	dir  string
	file *modfile.File
}

// replaceTarget is where a replace directive points: a module version, or
// a directory (Version "") that dir resolves.
type replaceTarget struct {
	mod module.Version
	dir string // the directory a relative path is relative to
}

type replaceMap map[module.Version]replaceTarget

func replacesOf(dir string, replaces []*modfile.Replace) replaceMap {
	out := replaceMap{}
	for _, r := range replaces {
		out[r.Old] = replaceTarget{mod: r.New, dir: dir}
	}
	return out
}

// lookup is modload.replacement: a replace for path@version wins over one
// for path alone.
func (m replaceMap) lookup(mod module.Version) (replaceTarget, bool) {
	if r, ok := m[mod]; ok {
		return r, true
	}
	r, ok := m[module.Version{Path: mod.Path}]
	return r, ok
}

// mvsGraph is cmd/go/internal/mvs.Graph: each loaded module version's
// requirements, and the highest version of each path among the roots and
// those requirements.
type mvsGraph struct {
	required map[module.Version][]module.Version
	selected map[string]string
}

func newMVSGraph(roots []module.Version) *mvsGraph {
	g := &mvsGraph{required: map[module.Version][]module.Version{}, selected: map[string]string{}}
	for _, r := range roots {
		g.note(r)
	}
	return g
}

func (g *mvsGraph) note(m module.Version) {
	if cur, ok := g.selected[m.Path]; !ok || cmpVersion(cur, m.Version) < 0 {
		g.selected[m.Path] = m.Version
	}
}

func (g *mvsGraph) require(m module.Version, reqs []module.Version) {
	g.required[m] = reqs
	for _, r := range reqs {
		g.note(r)
	}
}

// cmpVersion is modload.cmpVersion: a main module's version, "", is higher
// than any other.
func cmpVersion(v1, v2 string) int {
	switch {
	case v1 == v2:
		return 0
	case v2 == "":
		return -1
	case v1 == "":
		return 1
	}
	return semver.Compare(v1, v2)
}

// goAtLeast reports whether a go line's version is at least major.minor.
func goAtLeast(v string, major, minor int) bool {
	ma, rest, _ := strings.Cut(v, ".")
	mi := rest
	for i, c := range rest {
		if c < '0' || c > '9' {
			mi = rest[:i]
			break
		}
	}
	x, err1 := strconv.Atoi(ma)
	y, err2 := strconv.Atoi(mi)
	if err1 != nil || (err2 != nil && mi != "") {
		return false
	}
	return x > major || x == major && y >= minor
}

// graphLoader loads one project's module graph.
type graphLoader struct {
	a       *Adapter
	mains   []mainModule
	isMain  map[string]bool
	work    replaceMap   // go.work's replaces
	replace []replaceMap // each main module's replaces
	exclude map[module.Version]bool
	cache   string // the module cache, or ""

	mu        sync.Mutex
	summaries map[module.Version]*summaryCall

	// onGoMod, when set, hears each go.mod read from the module cache or a
	// proxy: go.sum keeps a hash of it.
	onGoMod func(m module.Version, data []byte)

	// mods, when set, are the go.mod files loaders before this one read. It
	// is for a loader with no replace or exclude directives (newGraphRun):
	// those say what a module version's go.mod is, or leaves out.
	mods *goModStore
}

// goModStore keeps the go.mod of each module version read, with what the
// graph needs of it: a version's go.mod never changes, and every step of a
// plan loads the graph again. A failed read is not kept.
type goModStore struct {
	mu   sync.Mutex
	mods map[module.Version]keptGoMod
	// alone are the edits that change nothing but their own line
	// (goGetEdit), which follows from the go.mod's bytes and mods: the step
	// planned after ReadAhead need not find it again.
	alone map[loneEdit]bool
	// gets are the edits guget could not match go get for, by go.mod and
	// target, with why.
	gets map[string]string
}

// loneEdit is moving target in the go.mod with this hash.
type loneEdit struct {
	goMod  [sha256.Size]byte
	target module.Version
}

func (g *goModStore) isAlone(e loneEdit) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.alone[e]
}

func (g *goModStore) keepAlone(e loneEdit) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.alone[e] = true
}

func getKey(goMod string, target module.Version) string {
	return goMod + "\x00" + target.String()
}

// noteGet keeps why guget could not match go get target in the go.mod at
// path, or, with why empty, that it could.
func (g *goModStore) noteGet(path string, target module.Version, why string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if why == "" {
		delete(g.gets, getKey(path, target))
		return
	}
	g.gets[getKey(path, target)] = why
}

// unmatchedGet is the why noteGet kept last for target, or "".
func (g *goModStore) unmatchedGet(path string, target module.Version) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gets[getKey(path, target)]
}

type keptGoMod struct {
	data []byte
	s    *modSummary
}

func newGoModStore() *goModStore {
	return &goModStore{mods: map[module.Version]keptGoMod{}, alone: map[loneEdit]bool{}, gets: map[string]string{}}
}

func (g *goModStore) get(m module.Version) (keptGoMod, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	kept, ok := g.mods[m]
	return kept, ok
}

func (g *goModStore) keep(m module.Version, kept keptGoMod) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mods[m] = kept
}

type summaryCall struct {
	done chan struct{}
	s    *modSummary
	err  error
}

// moduleCacheDir follows cmd/go/internal/cfg: GOMODCACHE, else pkg/mod in
// the first GOPATH entry, else in $HOME/go.
func (e *goEnv) moduleCacheDir() string {
	if v := e.get("GOMODCACHE"); v != "" {
		return v
	}
	gopath := e.get("GOPATH")
	if gopath == "" {
		home := e.lookup("HOME")
		if runtime.GOOS == "windows" {
			home = e.lookup("USERPROFILE")
		}
		if home == "" {
			return ""
		}
		gopath = filepath.Join(home, "go")
	}
	first, _, _ := strings.Cut(gopath, string(os.PathListSeparator))
	if first == "" {
		return ""
	}
	return filepath.Join(first, "pkg", "mod")
}

// replacement is modload.Replacement for m: go.work's replace wins, then
// the first workspace module's that has one. A workspace module's own
// version is never replaced.
func (l *graphLoader) replacement(m module.Version) (replaceTarget, bool) {
	if m.Version == "" && l.isMain[m.Path] {
		return replaceTarget{}, false
	}
	if r, ok := l.work.lookup(m); ok {
		return r, true
	}
	for _, rm := range l.replace {
		if r, ok := rm.lookup(m); ok {
			return r, true
		}
	}
	return replaceTarget{}, false
}

// summary reads m's go.mod once, however many callers ask.
func (l *graphLoader) summary(ctx context.Context, m module.Version) (*modSummary, error) {
	l.mu.Lock()
	call, ok := l.summaries[m]
	if !ok {
		call = &summaryCall{done: make(chan struct{})}
		l.summaries[m] = call
		l.mu.Unlock()
		call.s, call.err = l.readSummary(ctx, m)
		close(call.done)
	} else {
		l.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return call.s, call.err
}

func (l *graphLoader) readSummary(ctx context.Context, m module.Version) (*modSummary, error) {
	var f *modfile.File
	var data []byte
	main := m.Version == "" && l.isMain[m.Path]
	if l.mods != nil && !main {
		if kept, ok := l.mods.get(m); ok {
			if l.onGoMod != nil {
				l.onGoMod(m, kept.data)
			}
			return kept.s, nil
		}
	}
	if main {
		for _, mm := range l.mains {
			if mm.path == m.Path {
				f = mm.file
			}
		}
	} else {
		var name string
		var err error
		if data, name, err = l.goModData(ctx, m); err != nil {
			return nil, err
		}
		if l.onGoMod != nil {
			l.onGoMod(m, data)
		}
		if f, err = modfile.ParseLax(name, data, nil); err != nil {
			return nil, fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
		}
	}
	s := &modSummary{pruned: f.Go != nil && goAtLeast(f.Go.Version, 1, 17)}
	if f.Go != nil {
		s.goVersion = f.Go.Version
	}
	for _, r := range f.Require {
		if !l.exclude[r.Mod] {
			s.require = append(s.require, r.Mod)
		}
	}
	if l.mods != nil && !main {
		l.mods.keep(m, keptGoMod{data, s})
	}
	return s, nil
}

// goModData is the go.mod of m, after replacement, and a name for errors.
func (l *graphLoader) goModData(ctx context.Context, m module.Version) ([]byte, string, error) {
	actual := m
	if r, ok := l.replacement(m); ok {
		actual = r.mod
		if actual.Version == "" {
			dir := filepath.FromSlash(actual.Path)
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(r.dir, dir)
			}
			name := filepath.Join(dir, "go.mod")
			data, err := os.ReadFile(name)
			if err != nil {
				return nil, name, fmt.Errorf("%s@%s (replaced by %s): reading %s: %w", m.Path, m.Version, actual.Path, name, err)
			}
			return data, name, nil
		}
	}
	name := actual.Path + "@" + actual.Version + "/go.mod"
	if l.cache != "" {
		if path, err := cachedModPath(l.cache, actual); err == nil {
			if data, err := os.ReadFile(path); err == nil {
				return data, name, nil
			}
		}
	}
	route := l.a.env.route(actual.Path)
	var data []byte
	_, err := l.a.client.try(ctx, route, func(proxy string) error {
		var err error
		data, err = l.a.client.versionFile(ctx, proxy, actual.Path, actual.Version, "mod")
		return err
	})
	if err != nil {
		if len(route.proxies) == 0 || errors.Is(err, errDirect) {
			return nil, name, fmt.Errorf("%s@%s: its go.mod is not in the module cache, and no module proxy serves it (%v); run go mod download to fetch it", actual.Path, actual.Version, err)
		}
		return nil, name, fmt.Errorf("%s@%s: %w", actual.Path, actual.Version, err)
	}
	return data, name, nil
}

// cachedModPath is where the go command keeps m's go.mod in the module
// cache (cmd/go/internal/modfetch/cache.go).
func cachedModPath(cache string, m module.Version) (string, error) {
	path, err := module.EscapePath(m.Path)
	if err != nil {
		return "", err
	}
	v, err := module.EscapeVersion(m.Version)
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "cache", "download", filepath.FromSlash(path), "@v", v+".mod"), nil
}

type loadKey struct {
	m module.Version
	p pruning
}

// load is readModGraph: it loads the graph from roots, enqueued with
// mode, into g, and, in a workspace, loads again the modules whose
// selected versions moved.
func (l *graphLoader) load(ctx context.Context, g *mvsGraph, roots []module.Version, mode pruning) error {
	enqueued := map[loadKey]bool{}
	loaded := map[module.Version]bool{}
	var queue []loadKey
	enqueue := func(m module.Version, p pruning) {
		if m.Version == "none" || enqueued[loadKey{m, p}] {
			return
		}
		enqueued[loadKey{m, p}] = true
		queue = append(queue, loadKey{m, p})
	}
	var errs []error
	drain := func() error {
		for len(queue) > 0 {
			batch := queue
			queue = nil
			results := make([]*modSummary, len(batch))
			failures := make([]error, len(batch))
			var wg sync.WaitGroup
			sem := make(chan struct{}, maxGraphFetches)
			for i, k := range batch {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					results[i], failures[i] = l.summary(ctx, k.m)
				}()
			}
			wg.Wait()
			if err := ctx.Err(); err != nil {
				return err
			}
			for i, k := range batch {
				s := results[i]
				if failures[i] != nil {
					errs = append(errs, failures[i])
					continue
				}
				if !loaded[k.m] {
					loaded[k.m] = true
					g.require(k.m, s.require)
				}
				next := unpruned
				if s.pruned {
					next = pruned
				}
				if k.p == unpruned {
					next = unpruned
				}
				for _, r := range s.require {
					if k.p != pruned || !s.pruned {
						enqueue(r, next)
					}
				}
			}
		}
		return nil
	}
	for _, r := range roots {
		enqueue(r, mode)
	}
	if err := drain(); err != nil {
		return err
	}
	if mode == workspacePruning {
		hasDepsInAll := map[string]bool{}
		for _, r := range roots {
			hasDepsInAll[r.Path] = true
		}
		seen := map[module.Version]bool{}
		for {
			needs := map[module.Version]bool{}
			for p := range hasDepsInAll {
				m := module.Version{Path: p, Version: g.selected[p]}
				if !seen[m] {
					needs[m] = true
					continue
				}
				for _, r := range g.required[m] {
					s := module.Version{Path: r.Path, Version: g.selected[r.Path]}
					if cmpVersion(s.Version, r.Version) > 0 && !seen[s] {
						needs[s] = true
					}
				}
			}
			if len(needs) == 0 {
				break
			}
			for m := range needs {
				enqueue(m, workspacePruning)
				seen[m] = true
				hasDepsInAll[m.Path] = true
			}
			if err := drain(); err != nil {
				return err
			}
		}
	}
	return errors.Join(sortErrors(errs)...)
}

func sortErrors(errs []error) []error {
	sort.Slice(errs, func(i, j int) bool { return errs[i].Error() < errs[j].Error() })
	if len(errs) > 5 {
		errs = append(errs[:5], fmt.Errorf("and %d more", len(errs)-5))
	}
	return errs
}

// moduleGraph loads the module graph of the main modules: one go.mod's,
// or a go.work's.
func (l *graphLoader) moduleGraph(ctx context.Context, workspace bool) (*mvsGraph, error) {
	if workspace {
		var roots []module.Version
		for _, mm := range l.mains {
			roots = append(roots, module.Version{Path: mm.path})
		}
		g := newMVSGraph(roots)
		return g, l.load(ctx, g, roots, workspacePruning)
	}
	main := module.Version{Path: l.mains[0].path}
	s, err := l.summary(ctx, main)
	if err != nil {
		return nil, err
	}
	mode := unpruned
	if s.pruned {
		mode = pruned
	}
	roots := s.require
	// expandGraph: when a root is not its path's selected version (a
	// go.mod `go mod tidy` would change), the roots move up to the
	// selected versions and the graph is loaded again.
	for attempt := 0; ; attempt++ {
		g := newMVSGraph([]module.Version{main})
		g.require(main, roots)
		if err := l.load(ctx, g, roots, mode); err != nil {
			return g, err
		}
		changed := false
		next := make([]module.Version, len(roots))
		for i, r := range roots {
			next[i] = r
			if v := g.selected[r.Path]; cmpVersion(v, r.Version) > 0 {
				next[i].Version = v
				changed = true
			}
		}
		if !changed || mode == unpruned || attempt == 8 {
			return g, nil
		}
		roots = next
	}
}

// lines are the graph as `go mod graph` prints it, one "from to" line per
// requirement of each loaded module version, the go and toolchain lines
// aside.
func (g *mvsGraph) lines() []string {
	format := func(m module.Version) string {
		if m.Version == "" {
			return m.Path
		}
		return m.Path + "@" + m.Version
	}
	var out []string
	for m, reqs := range g.required {
		for _, r := range reqs {
			out = append(out, format(m)+" "+format(r))
		}
	}
	sort.Strings(out)
	return out
}
