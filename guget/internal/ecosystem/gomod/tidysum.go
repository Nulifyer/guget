package gomod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	goversion "go/version"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// guget writes go.sum as `go mod tidy` would after guget's go.mod edit, and
// only when tidy would leave that go.mod exactly as guget wrote it. It
// follows cmd/go/internal/modload (load.go's loadFromRoots, import.go's
// importFromModules, buildlist.go's tidyPrunedRoots and updatePrunedRoots,
// init.go's keepSums) and cmd/go/internal/modfetch (fetch.go's
// TrimGoSum, WriteGoSum and tidyGoSum), for a module whose go line is 1.21
// or later:
//
//   - The packages are those of "all": the main module's (with tests) and
//     its tools, and every package they import, with the imports of every
//     package's test. A file counts whatever its build tags, unless they
//     need "ignore".
//   - A package belongs to the module whose path is a prefix of its import
//     path and whose tree has the package's directory with a .go file: the
//     go.mod's requirements first, then the whole module graph. Every
//     candidate module is fetched.
//   - Tidy's requirements are the modules of the packages in "all", those
//     that keep a test dependency at its version, and those that keep an
//     import unambiguous; direct are those the main module imports.
//   - go.sum keeps the go.mod hash of every module whose requirements the
//     graph holds and of every package's module, and the zip hash of every
//     module that was a candidate for a package. Kept lines already in
//     go.sum stay as they are; the others come from the module (and the
//     checksum database, where the go command asks it). When nothing is
//     added or dropped, go.sum keeps its bytes; otherwise it is written
//     sorted, one "path version hash" line each.

// tidyRefusal is a change tidy would make to go.mod, or a package error
// that makes tidy fail: go.sum is then left to the go command.
type tidyRefusal struct{ why string }

func (r *tidyRefusal) Error() string { return r.why }

func refuse(format string, args ...any) error {
	return &tidyRefusal{why: fmt.Sprintf(format, args...)}
}

// maxPackageLoads bounds the packages read at once.
const maxPackageLoads = 16

type tidyPkg struct {
	path string
	// mod is the module the package is in; its Path is "" for a standard
	// library package (or an import path with no dot that no module has).
	mod                  module.Version
	std                  bool
	imports, testImports []string
	err                  error
}

type tidyRun struct {
	a       *Adapter
	dir     string
	file    *modfile.File
	data    []byte
	main    string
	l       *graphLoader
	src     *moduleSource
	local   dirFiles
	roots   []module.Version
	rootVer map[string]string // roots and the main module ("")
	g       *mvsGraph

	mainPkgs []string
	// dropped are the requirements the edit removed.
	dropped []string

	mu     sync.Mutex
	goMods map[module.Version][]byte
	pkgs   map[string]*tidyPkg
}

// tidySum is go.sum as go mod tidy writes it for the module in dir whose
// go.mod is data, from oldSum. dropped are the requirements the edit
// removed. A *tidyRefusal says what tidy would do instead.
func (a *Adapter) tidySum(ctx context.Context, dir string, data, oldSum []byte, dropped []string) ([]byte, error) {
	r, err := a.newTidyRun(ctx, dir, data)
	if err != nil {
		return nil, err
	}
	r.dropped = dropped
	return r.run(ctx, oldSum)
}

func (a *Adapter) newTidyRun(ctx context.Context, dir string, data []byte) (*tidyRun, error) {
	r, err := a.newGraphRun(ctx, dir, data, "guget writes go.sum")
	if err != nil {
		return nil, err
	}
	switch {
	case len(r.file.Ignore) > 0:
		return nil, refuse("go.mod has ignore directives")
	case fileExists(filepath.Join(dir, "vendor", "modules.txt")):
		return nil, refuse("vendor/ is written by go mod vendor")
	}
	return r, nil
}

// newGraphRun is a tidyRun that only loads the module graph of the go.mod
// data: one with a module line, a go line of 1.21 or later (what writes
// the refusal names), and no replace or exclude directives.
func (a *Adapter) newGraphRun(ctx context.Context, dir string, data []byte, what string) (*tidyRun, error) {
	name := filepath.Join(dir, "go.mod")
	f, err := modfile.Parse(name, data, nil)
	if err != nil {
		return nil, err
	}
	switch {
	case f.Module == nil || f.Module.Mod.Path == "":
		return nil, refuse("go.mod has no module line")
	case f.Go == nil:
		return nil, refuse("go.mod has no go line")
	case goversion.Compare("go"+f.Go.Version, "go1.21") < 0:
		return nil, refuse("go.mod says go %s; %s for go 1.21 and later", f.Go.Version, what)
	case len(f.Replace) > 0:
		return nil, refuse("go.mod has replace directives")
	case len(f.Exclude) > 0:
		return nil, refuse("go.mod has exclude directives")
	}
	trees := a.trees(ctx)
	r := &tidyRun{a: a, dir: dir, file: f, data: data, main: f.Module.Mod.Path, src: newModuleSource(a, trees),
		local: dirFiles{root: dir, isLocal: true}, rootVer: map[string]string{f.Module.Mod.Path: ""},
		goMods: map[module.Version][]byte{}, pkgs: map[string]*tidyPkg{}}
	for _, req := range f.Require {
		m := req.Mod
		if _, dup := r.rootVer[m.Path]; dup {
			if m.Path == r.main {
				return nil, refuse("go.mod requires its own module")
			}
			return nil, refuse("go.mod requires %s twice", m.Path)
		}
		r.rootVer[m.Path] = m.Version
		r.roots = append(r.roots, m)
	}
	r.l = &graphLoader{a: a, mains: []mainModule{{path: r.main, dir: dir, file: f}}, isMain: map[string]bool{r.main: true},
		work: replaceMap{}, replace: []replaceMap{{}}, exclude: map[module.Version]bool{}, cache: a.env.moduleCacheDir(),
		summaries: map[module.Version]*summaryCall{}, mods: trees.goMods()}
	r.l.onGoMod = func(m module.Version, data []byte) {
		r.mu.Lock()
		r.goMods[m] = data
		r.mu.Unlock()
	}
	return r, nil
}

// graph is the pruned module graph of roots.
func (r *tidyRun) graph(ctx context.Context, roots []module.Version) (*mvsGraph, error) {
	main := module.Version{Path: r.main}
	g := newMVSGraph([]module.Version{main})
	g.require(main, roots)
	if err := r.l.load(ctx, g, roots, pruned); err != nil {
		return nil, err
	}
	return g, nil
}

func selected(g *mvsGraph, path string) string {
	if v, ok := g.selected[path]; ok {
		return v
	}
	return "none"
}

func (r *tidyRun) run(ctx context.Context, oldSum []byte) ([]byte, error) {
	g, err := r.graph(ctx, r.roots)
	if err != nil {
		return nil, err
	}
	r.g = g
	if err := r.checkDropped(); err != nil {
		return nil, err
	}
	if err := r.checkGraph(ctx); err != nil {
		return nil, err
	}
	if err := r.loadPackages(ctx); err != nil {
		return nil, err
	}
	if err := r.checkTidyGoMod(ctx); err != nil {
		return nil, err
	}
	return r.writeSum(ctx, oldSum)
}

// checkDropped refuses a removed requirement that another module of the
// graph still requires: go get path@none would lower that module too,
// which a removal of the line alone does not.
func (r *tidyRun) checkDropped() error {
	for _, p := range r.dropped {
		if v := selected(r.g, p); v != "none" {
			return refuse("%s requires %s; go get %s@none would lower it", requirerOf(r.g, r.main, module.Version{Path: p, Version: v}), p, p)
		}
	}
	return nil
}

// checkGraph refuses a go.mod whose requirements tidy would raise: one the
// graph selects higher, or a go line below a dependency's.
func (r *tidyRun) checkGraph(ctx context.Context) error {
	roots := append([]module.Version(nil), r.roots...)
	sort.Slice(roots, func(i, j int) bool { return roots[i].Path < roots[j].Path })
	for _, m := range roots {
		if v := selected(r.g, m.Path); cmpVersion(v, m.Version) > 0 {
			return refuse("go.mod needs %s raised to %s", m.Path, v)
		}
	}
	goVersion := r.file.Go.Version
	for m := range r.g.required {
		if m.Version == "" {
			continue
		}
		s, err := r.l.summary(ctx, m)
		if err != nil || s.goVersion == "" || goversion.Compare("go"+s.goVersion, "go1.21") < 0 {
			continue
		}
		if goversion.Compare("go"+s.goVersion, "go"+goVersion) > 0 {
			goVersion = s.goVersion
		}
	}
	if goVersion != r.file.Go.Version {
		return refuse("go.mod needs go raised to %s", goVersion)
	}
	return nil
}

// importError is a package import tidy fails on (an ambiguous or invalid
// one) or adds a requirement for (one no module provides).
type importError struct {
	path, why string
}

func (e *importError) Error() string { return e.path + ": " + e.why }

func isStdPath(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// files is the tree of m: the main module's directory, or the module's.
func (r *tidyRun) files(ctx context.Context, m module.Version) (modFiles, error) {
	if m.Path == r.main && m.Version == "" {
		return r.local, nil
	}
	return r.src.get(ctx, m)
}

// dirIn is the package directory of path in module mpath's tree, when the
// tree has one with a .go file. In a local tree, a directory below
// another go.mod belongs to that module.
func dirIn(files modFiles, path, mpath string) (string, bool, error) {
	var dir string
	switch {
	case path == mpath:
		dir = ""
	case strings.HasPrefix(path, mpath+"/"):
		dir = path[len(mpath)+1:]
	default:
		return "", false, nil
	}
	if files.local() {
		for d := dir; d != ""; d = parentDir(d) {
			if files.isFile(d, "go.mod") {
				return "", false, nil
			}
		}
	}
	ok, err := hasGoFiles(files, dir)
	return dir, ok, err
}

func parentDir(d string) string {
	p := pathpkg.Dir(d)
	if p == "." {
		return ""
	}
	return p
}

// importFrom finds the module of package path: among roots (with the main
// module) first, then in g. The returned dir is the package's directory
// in the module's tree.
func (r *tidyRun) importFrom(ctx context.Context, path string, roots map[string]string, g *mvsGraph) (module.Version, string, modFiles, error) {
	if err := module.CheckImportPath(path); err != nil {
		return module.Version{}, "", nil, &importError{path, "invalid import path"}
	}
	for pass := 0; pass < 2; pass++ {
		var mods []module.Version
		var dirs []string
		var trees []modFiles
		for prefix := path; prefix != "."; prefix = pathpkg.Dir(prefix) {
			if prefix == "go" || prefix == "toolchain" {
				continue
			}
			var v string
			if pass == 0 {
				var ok bool
				if v, ok = roots[prefix]; !ok {
					continue
				}
			} else if v = selected(g, prefix); v == "none" {
				continue
			}
			m := module.Version{Path: prefix, Version: v}
			files, err := r.files(ctx, m)
			if err != nil {
				return module.Version{}, "", nil, err
			}
			dir, ok, err := dirIn(files, path, prefix)
			if err != nil {
				return module.Version{}, "", nil, err
			}
			if ok {
				mods, dirs, trees = append(mods, m), append(dirs, dir), append(trees, files)
			}
		}
		switch {
		case len(mods) > 1:
			return module.Version{}, "", nil, &importError{path, "ambiguous import: found in " + mods[len(mods)-1].Path + " and " + mods[0].Path}
		case len(mods) == 1:
			if mods[0].Path != r.main {
				// The go command reads the module's go.mod for its go line.
				if _, err := r.l.summary(ctx, mods[0]); err != nil {
					return module.Version{}, "", nil, err
				}
			}
			return mods[0], dirs[0], trees[0], nil
		}
	}
	if isStdPath(path) {
		return module.Version{}, "", nil, nil
	}
	return module.Version{}, "", nil, &importError{path, "no required module provides it"}
}

// loadPackages loads "all" and, for each package in it, its test's
// imports, as tidy does.
func (r *tidyRun) loadPackages(ctx context.Context) error {
	mainPkgs, err := mainPackages(r.dir, r.main)
	if err != nil {
		return err
	}
	r.mainPkgs = mainPkgs
	start := append([]string(nil), mainPkgs...)
	for _, t := range r.file.Tool {
		start = append(start, t.Path)
	}
	if err := r.loadAll(ctx, start, true); err != nil {
		return err
	}
	var tests []string
	for _, p := range r.sortedPkgs() {
		if !p.std && p.err == nil && p.mod.Path != r.main {
			tests = append(tests, p.testImports...)
		}
	}
	if err := r.loadAll(ctx, tests, false); err != nil {
		return err
	}
	for _, p := range r.sortedPkgs() {
		if p.err != nil {
			var ie *importError
			if errors.As(p.err, &ie) {
				if ie.why == "no required module provides it" {
					return refuse("no module in go.mod provides %s", ie.path)
				}
				return refuse("%s", ie.Error())
			}
			return refuse("%s: %v", p.path, p.err)
		}
	}
	return nil
}

func (r *tidyRun) sortedPkgs() []*tidyPkg {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*tidyPkg, 0, len(r.pkgs))
	for _, p := range r.pkgs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// loadAll loads paths and every package they import (and, for the main
// module's packages, their tests' imports) not loaded yet. The first
// failure to fetch stops the fetches still running and is returned.
func (r *tidyRun) loadAll(parent context.Context, paths []string, mainTests bool) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxPackageLoads)
	var hardMu sync.Mutex
	var hard error
	var enqueue func(path string)
	enqueue = func(path string) {
		r.mu.Lock()
		if _, ok := r.pkgs[path]; ok {
			r.mu.Unlock()
			return
		}
		p := &tidyPkg{path: path}
		r.pkgs[path] = p
		r.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			err := ctx.Err()
			if err == nil {
				err = r.loadPkg(ctx, p)
			}
			<-sem
			if err != nil {
				hardMu.Lock()
				if hard == nil {
					hard = err
					cancel()
				}
				hardMu.Unlock()
				return
			}
			for _, imp := range p.imports {
				enqueue(imp)
			}
			if mainTests && p.mod.Path == r.main && p.mod.Version == "" {
				for _, imp := range p.testImports {
					enqueue(imp)
				}
			}
		}()
	}
	for _, path := range paths {
		enqueue(path)
	}
	wg.Wait()
	if err := parent.Err(); err != nil {
		return err
	}
	return hard
}

// loadPkg finds p's module and reads its imports. A package error is kept
// on p; the error returned is a failure to fetch.
func (r *tidyRun) loadPkg(ctx context.Context, p *tidyPkg) error {
	m, dir, files, err := r.importFrom(ctx, p.path, r.rootVer, r.g)
	var ie *importError
	if errors.As(err, &ie) {
		p.err = err
		return nil
	}
	if err != nil {
		return err
	}
	p.mod = m
	if m.Path == "" {
		p.std = true
		return nil
	}
	p.imports, p.testImports, p.err = scanPackage(files, dir)
	return nil
}

// external reports a package of a module other than the main one.
func (r *tidyRun) external(p *tidyPkg) bool {
	return p.mod.Path != "" && p.mod.Path != r.main
}

// inAll is the packages of "all": the main module's and its tools, what
// they import, and what the main module's tests import.
func (r *tidyRun) inAll() map[string]bool {
	all := map[string]bool{}
	var walk func(path string)
	walk = func(path string) {
		if all[path] {
			return
		}
		all[path] = true
		p := r.pkgs[path]
		if p == nil {
			return
		}
		for _, imp := range p.imports {
			walk(imp)
		}
		if p.mod.Path == r.main && p.mod.Version == "" {
			for _, imp := range p.testImports {
				walk(imp)
			}
		}
	}
	for _, path := range r.mainPkgs {
		walk(path)
	}
	for _, t := range r.file.Tool {
		walk(t.Path)
	}
	return all
}

// checkTidyGoMod refuses when go mod tidy would write go.mod otherwise
// than it is: other requirements, other // indirect marks, another
// toolchain line, or another layout.
func (r *tidyRun) checkTidyGoMod(ctx context.Context) error {
	all := r.inAll()
	pkgs := r.sortedPkgs()

	// Tidy's roots: the modules of the packages in "all".
	pathIsRoot := map[string]bool{r.main: true}
	var roots []module.Version
	for _, p := range pkgs {
		if all[p.path] && r.external(p) && !pathIsRoot[p.mod.Path] {
			roots = append(roots, p.mod)
			pathIsRoot[p.mod.Path] = true
		}
	}
	// Then those that keep a package's module at the version loaded, one
	// layer of imports (and tests) at a time.
	type node struct {
		pkg  *tidyPkg
		test bool
	}
	queued := map[node]bool{}
	var queue []node
	for _, p := range pkgs {
		if all[p.path] {
			n := node{pkg: p}
			queue = append(queue, n)
			queued[n] = true
		}
	}
	tidy, err := r.graph(ctx, sortedVersions(roots))
	if err != nil {
		return err
	}
	for len(queue) > 0 {
		prev := queue
		queue = nil
		added := false
		for _, n := range prev {
			p := n.pkg
			if p.mod.Path == "" {
				continue
			}
			imports := p.imports
			if n.test {
				imports = p.testImports
			}
			for _, imp := range imports {
				dep := r.pkgs[imp]
				if dep == nil {
					continue
				}
				if d := (node{pkg: dep}); !queued[d] {
					queue = append(queue, d)
					queued[d] = true
				}
			}
			if !n.test && all[p.path] {
				if t := (node{pkg: p, test: true}); !queued[t] {
					queue = append(queue, t)
					queued[t] = true
				}
			}
			if !pathIsRoot[p.mod.Path] {
				if s := selected(tidy, p.mod.Path); cmpModVersion(s, p.mod.Version) < 0 {
					roots = append(roots, p.mod)
					pathIsRoot[p.mod.Path] = true
					added = true
				}
			}
		}
		if added {
			if tidy, err = r.graph(ctx, sortedVersions(roots)); err != nil {
				return err
			}
		}
	}
	// Then those that keep an import unambiguous.
	for {
		tidyRoots := map[string]string{r.main: ""}
		for _, m := range roots {
			tidyRoots[m.Path] = m.Version
		}
		added := false
		for _, p := range pkgs {
			if p.mod.Path == "" || pathIsRoot[p.mod.Path] {
				continue
			}
			_, _, _, err := r.importFrom(ctx, p.path, tidyRoots, tidy)
			var ie *importError
			if errors.As(err, &ie) && strings.HasPrefix(ie.why, "ambiguous import") {
				roots = append(roots, p.mod)
				pathIsRoot[p.mod.Path] = true
				added = true
			} else if err != nil && !errors.As(err, &ie) {
				return err
			}
		}
		if !added {
			break
		}
		if tidy, err = r.graph(ctx, sortedVersions(roots)); err != nil {
			return err
		}
	}

	// Compare with go.mod's requirements.
	want := map[string]string{}
	for _, m := range roots {
		want[m.Path] = m.Version
	}
	for _, m := range sortedVersions(roots) {
		v, ok := r.rootVer[m.Path]
		switch {
		case !ok:
			return refuse("go.mod needs %s %s added", m.Path, m.Version)
		case v != m.Version:
			if cmpModVersion(v, m.Version) < 0 {
				return refuse("go.mod needs %s raised to %s", m.Path, m.Version)
			}
			return refuse("go.mod needs %s at %s", m.Path, m.Version)
		}
	}
	for _, m := range sortedVersions(r.roots) {
		if _, ok := want[m.Path]; !ok {
			return refuse("go mod tidy would drop %s: no package needs it", m.Path)
		}
	}
	direct := map[string]bool{}
	for _, p := range pkgs {
		if p.mod.Path != r.main || p.mod.Version != "" {
			continue
		}
		for _, imp := range append(append([]string(nil), p.imports...), p.testImports...) {
			if dep := r.pkgs[imp]; dep != nil && r.external(dep) {
				direct[dep.mod.Path] = true
			}
		}
	}
	for _, req := range r.file.Require {
		switch {
		case req.Indirect && direct[req.Mod.Path]:
			return refuse("go.mod needs %s without // indirect", req.Mod.Path)
		case !req.Indirect && !direct[req.Mod.Path]:
			return refuse("go.mod needs %s marked // indirect", req.Mod.Path)
		}
	}

	// Write go.mod as tidy does and compare the bytes.
	f, err := modfile.Parse(filepath.Join(r.dir, "go.mod"), r.data, nil)
	if err != nil {
		return err
	}
	goVersion := f.Go.Version
	toolchain := ""
	if f.Toolchain != nil {
		toolchain = f.Toolchain.Name
	}
	if toolchain == "" || goversion.Compare(toolchain, "go"+goVersion) < 0 {
		toolchain = "go" + goVersion
	}
	if toolchain == "go"+goVersion || goversion.Compare(toolchain, "go1.21") < 0 {
		f.DropToolchainStmt()
	} else if err := f.AddToolchainStmt(toolchain); err != nil {
		return err
	}
	var list []*modfile.Require
	for _, m := range sortedVersions(roots) {
		list = append(list, &modfile.Require{Mod: m, Indirect: !direct[m.Path]})
	}
	f.SetRequireSeparateIndirect(list)
	f.Cleanup()
	out, err := f.Format()
	if err != nil {
		return err
	}
	if !bytes.Equal(out, r.data) {
		return refuse("go mod tidy would rewrite go.mod")
	}
	return nil
}

// cmpModVersion is gover.ModCompare for a module: "none" is lowest.
func cmpModVersion(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "none":
		return -1
	case b == "none":
		return 1
	}
	return cmpVersion(a, b)
}

func sortedVersions(list []module.Version) []module.Version {
	out := append([]module.Version(nil), list...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return semver.Compare(out[i].Version, out[j].Version) < 0
	})
	return out
}

func modKey(m module.Version) module.Version {
	return module.Version{Path: m.Path, Version: m.Version + "/go.mod"}
}

// keep is the go.sum lines tidy keeps, by module and version (with
// "/go.mod" for a go.mod's).
func (r *tidyRun) keep() map[module.Version]bool {
	keep := map[module.Version]bool{}
	for _, p := range r.sortedPkgs() {
		if p.std || module.CheckImportPath(p.path) != nil {
			continue
		}
		keep[modKey(p.mod)] = true
		if p.mod.Path != "" {
			if v, ok := r.rootVer[p.mod.Path]; ok && v == p.mod.Version {
				for prefix := p.path; prefix != "."; prefix = pathpkg.Dir(prefix) {
					if v, ok := r.rootVer[prefix]; ok && v != "none" {
						keep[module.Version{Path: prefix, Version: v}] = true
					}
				}
				continue
			}
		}
		for prefix := p.path; prefix != "."; prefix = pathpkg.Dir(prefix) {
			if v := selected(r.g, prefix); v != "none" {
				keep[module.Version{Path: prefix, Version: v}] = true
			}
		}
	}
	for m := range r.g.required {
		keep[modKey(m)] = true
	}
	for m := range keep {
		if strings.TrimSuffix(m.Version, "/go.mod") == "" {
			delete(keep, m)
		}
	}
	return keep
}

// parseGoSum reads go.sum as the go command does for tidy: a line that is
// not three fields is skipped, as is the hash of an empty go.mod an old
// bug wrote.
func parseGoSum(data []byte) map[module.Version][]string {
	out := map[module.Version][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] == "h1:G7mAYYxgmS0lVkHyy2hEOLQCFB0DlQFTMLWggykrydY=" {
			continue
		}
		m := module.Version{Path: f[0], Version: f[1]}
		out[m] = append(out[m], f[2])
	}
	return out
}

// writeSum is go.sum after tidy: the kept lines of oldSum, and the new ones
// with hashes from the modules guget read, checked against the checksum
// database where the go command checks them.
func (r *tidyRun) writeSum(ctx context.Context, oldSum []byte) ([]byte, error) {
	keep := r.keep()
	old := parseGoSum(oldSum)

	// Every hash guget computed must match the one go.sum has.
	computed := map[module.Version]string{}
	for m, h := range r.src.fetched() {
		computed[m] = h
	}
	r.mu.Lock()
	for m, data := range r.goMods {
		h, err := goModHash(data)
		if err != nil {
			r.mu.Unlock()
			return nil, err
		}
		computed[modKey(m)] = h
	}
	r.mu.Unlock()
	for m, h := range computed {
		if have := old[m]; len(have) > 0 && !hasH1(have, h) {
			return nil, fmt.Errorf("%s %s: checksum mismatch: the module has %s, go.sum has %s", m.Path, m.Version, h, strings.Join(have, ", "))
		}
	}

	dropped := false
	for m := range old {
		if !keep[m] {
			dropped = true
			break
		}
	}
	var added []module.Version
	for m := range keep {
		if _, ok := old[m]; !ok {
			added = append(added, m)
		}
	}
	if !dropped && len(added) == 0 {
		return oldSum, nil
	}
	module.Sort(added)
	fresh := map[module.Version]string{}
	for _, m := range added {
		h, ok := computed[m]
		if !ok {
			var err error
			if h, err = r.hashOf(ctx, m); err != nil {
				return nil, err
			}
		}
		fresh[m] = h
	}
	if err := r.checkSumDB(ctx, added, fresh); err != nil {
		return nil, err
	}

	lines := map[module.Version][]string{}
	for m, hs := range old {
		if keep[m] {
			lines[m] = hs
		}
	}
	for m, h := range fresh {
		lines[m] = append(lines[m], h)
	}
	mods := make([]module.Version, 0, len(lines))
	for m := range lines {
		mods = append(mods, m)
	}
	module.Sort(mods)
	var buf bytes.Buffer
	for _, m := range mods {
		hs := append([]string(nil), lines[m]...)
		sort.Strings(hs)
		for i, h := range hs {
			if i > 0 && hs[i-1] == h {
				continue
			}
			fmt.Fprintf(&buf, "%s %s %s\n", m.Path, m.Version, h)
		}
	}
	return buf.Bytes(), nil
}

func hasH1(hashes []string, h string) bool {
	any := false
	for _, have := range hashes {
		if !strings.HasPrefix(have, "h1:") {
			continue
		}
		any = true
		if have == h {
			return true
		}
	}
	return !any
}

// hashOf computes the hash of a kept line guget did not read the module
// for while loading.
func (r *tidyRun) hashOf(ctx context.Context, key module.Version) (string, error) {
	if v, ok := strings.CutSuffix(key.Version, "/go.mod"); ok {
		data, _, err := r.l.goModData(ctx, module.Version{Path: key.Path, Version: v})
		if err != nil {
			return "", err
		}
		return goModHash(data)
	}
	return r.src.zipHash(ctx, key)
}

// checkSumDB checks the new hashes against the checksum database, for the
// modules the go command checks there. A lookup of a go.mod's line asks
// for "version/go.mod"; both come from one record.
func (r *tidyRun) checkSumDB(ctx context.Context, added []module.Version, fresh map[module.Version]string) error {
	var keys []module.Version
	for _, key := range added {
		if r.a.env.checksSumDB(key.Path) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	db, err := r.a.dialSumDB(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxGraphFetches)
	for i, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			lines, err := db.lookup(key)
			if err != nil {
				errs[i] = err
				return
			}
			if !contains(lines, key.Path+" "+key.Version+" "+fresh[key]) {
				errs[i] = fmt.Errorf("%s %s: checksum mismatch: the module has %s, %s has %s", key.Path, key.Version, fresh[key], db.name, strings.Join(lines, "; "))
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
