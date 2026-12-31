package gomod

import (
	"context"
	"crypto/sha256"
	"errors"
	goversion "go/version"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// An update or add of a module writes go.mod as `go get path@version`
// does (cmd/go/internal/modload/edit.go's editRequirements and
// buildlist.go's updatePrunedRoots, for a go.mod that prunes its graph):
//
//   - The module is required at the version, and every other requirement
//     rises to the version minimal version selection then picks for it,
//     until each is the version the pruned module graph selects.
//   - When the module has a package at its root, go get loads it and what
//     it imports (with any build tags but "ignore", without tests), and
//     requires the module of each such package that go.mod does not
//     require yet, // indirect, at its selected version; then it raises
//     again, until nothing more is added. Guget skips this when it cannot
//     change go.mod (importsAddNothing).
//   - The go line rises to the highest go line of the modules whose
//     requirements the graph has seen on the way, and a toolchain line that
//     it then implies goes.
//
// go.mod and go.sum are then written as go mod tidy leaves them
// (tidysum.go).

// goGet is what go get writes to a go.mod besides its target's own line.
type goGet struct {
	raised map[string]string // the version of each requirement it raises
	added  []module.Version  // the requirements it adds, sorted
	goLine string            // the go line it raises to, or ""
}

// goGetEdit is what `go get target` writes to the go.mod data of the
// module in dir, besides target's own line. A *tidyRefusal says why
// guget cannot match go get there: the go.mod then gets only target's
// line, and WriteLock says what tidy would change.
//
// With dry set it loads no packages: dry counts the edit that would have, and
// the raises are those known without them.
func (a *Adapter) goGetEdit(ctx context.Context, dir string, data []byte, target module.Version, dry *drySteps) (goGet, error) {
	mods, step := a.trees(ctx).goMods(), loneEdit{sha256.Sum256(data), target}
	if mods.isAlone(step) {
		return goGet{}, ctx.Err()
	}
	r, err := a.newGraphRun(ctx, dir, data, "guget raises requirements")
	if err != nil {
		return goGet{}, err
	}
	if target.Path == r.main {
		return goGet{}, refuse("%s is this module's own path", target.Path)
	}
	roots := map[string]string{}
	for _, m := range r.roots {
		roots[m.Path] = m.Version
	}
	roots[target.Path] = target.Version
	for {
		g, err := r.settle(ctx, roots, target)
		if err != nil {
			return goGet{}, err
		}
		if r.importsAddNothing(roots, g, target) {
			if r.goLine != r.file.Go.Version {
				break
			}
			mods.keepAlone(step)
			return goGet{}, nil
		}
		if dry != nil {
			dry.zips++
			break
		}
		added, err := r.rootImports(ctx, roots, g, []string{target.Path})
		if err != nil {
			return goGet{}, err
		}
		if len(added) == 0 {
			break
		}
		for _, m := range added {
			roots[m.Path] = m.Version
		}
	}
	return r.wrote(roots, target.Path), nil
}

// wrote is what go get changes in r's go.mod to end with roots, besides
// target's own line.
func (r *tidyRun) wrote(roots map[string]string, target string) goGet {
	out := goGet{raised: map[string]string{}}
	required := map[string]bool{target: true}
	for _, m := range r.roots {
		required[m.Path] = true
		if v := roots[m.Path]; m.Path != target && v != m.Version {
			out.raised[m.Path] = v
		}
	}
	for p, v := range roots {
		if !required[p] {
			out.added = append(out.added, module.Version{Path: p, Version: v})
		}
	}
	out.added = sortedVersions(out.added)
	if r.goLine != r.file.Go.Version {
		out.goLine = r.goLine
	}
	return out
}

// goGetAll is the go.mod at path, as changes had it on disk, after one go get
// of all of moves. One that the others' requirements go past is not asked for,
// as an update planned after them leaves it (editVersion). Planned one by one,
// the updates can raise more than that: what a version the next one replaces
// needs, or what an update needs that go mod tidy then drops.
func (a *Adapter) goGetAll(ctx context.Context, path string, changes []edit.Change, moves []ecosystem.LockMove) ([]byte, error) {
	disk, err := edit.ReadBefore(changes, path)
	if err != nil {
		return nil, err
	}
	r, err := a.newGraphRun(ctx, filepath.Dir(path), disk, "guget writes go.sum")
	if err != nil {
		return nil, err
	}
	past := map[string]bool{}
again:
	r.goLine = r.file.Go.Version
	roots := map[string]string{}
	for _, m := range r.roots {
		roots[m.Path] = m.Version
	}
	was := maps.Clone(roots)
	var paths []string
	for _, m := range moves {
		if !past[m.Name] {
			roots[m.Name] = m.Version
			paths = append(paths, m.Name)
		}
	}
	for {
		g, err := r.settle(ctx, roots, module.Version{})
		if err != nil {
			return nil, err
		}
		goesPast := false
		for _, m := range moves {
			if past[m.Name] || cmpVersion(roots[m.Name], m.Version) == 0 {
				continue
			}
			if cmpVersion(m.Version, was[m.Name]) < 0 {
				v := roots[m.Name]
				return nil, refuse("%s requires %s %s; go get would lower it", requirerOf(g, r.main, module.Version{Path: m.Name, Version: v}), m.Name, v)
			}
			past[m.Name], goesPast = true, true
		}
		if goesPast {
			goto again
		}
		added, err := r.rootImports(ctx, roots, g, paths)
		if err != nil {
			return nil, err
		}
		if len(added) == 0 {
			break
		}
		for _, m := range added {
			roots[m.Path] = m.Version
		}
	}
	for _, m := range moves {
		if cmpVersion(roots[m.Name], m.Version) < 0 {
			return nil, refuse("%s %s is needed only by an update that go get leaves out", m.Name, m.Version)
		}
	}
	return a.write(path, disk, r.wrote(roots, ""))
}

// write is the go.mod data at path with what get changes.
func (a *Adapter) write(path string, data []byte, get goGet) ([]byte, error) {
	if get.goLine != "" {
		if why := a.goLineHeld(path, get.goLine); why != "" {
			logging.Debug("go get: go line left at its version: %s", why)
			get.goLine = "" // WriteLock says why
		}
	}
	data, err := setVersions(path, data, get.raised)
	if err != nil {
		return nil, err
	}
	if data, err = setGoLine(path, data, get.goLine); err != nil {
		return nil, err
	}
	return addIndirect(path, data, get.added)
}

// settle raises roots, in place, until each is the version the pruned
// graph of roots selects, and r.goLine with them, and returns that graph.
// Without a target it only does that. With one, it refuses when the
// graph selects target higher than asked: go get would lower the modules
// that require more, which guget does not do.
func (r *tidyRun) settle(ctx context.Context, roots map[string]string, target module.Version) (*mvsGraph, error) {
	for {
		list := make([]module.Version, 0, len(roots))
		for p, v := range roots {
			if p == r.main {
				continue
			}
			list = append(list, module.Version{Path: p, Version: v})
		}
		g, err := r.graph(ctx, sortedVersions(list))
		if err != nil {
			return nil, err
		}
		if r.goLine, err = r.graphGo(ctx, g, r.goLine); err != nil {
			return nil, err
		}
		if v := selected(g, target.Path); target.Path != "" && cmpVersion(v, target.Version) > 0 {
			return nil, refuse("%s requires %s %s; go get would lower it", requirerOf(g, r.main, module.Version{Path: target.Path, Version: v}), target.Path, v)
		}
		raised := false
		for p, v := range roots {
			if s := selected(g, p); p != r.main && cmpVersion(s, v) > 0 {
				roots[p] = s
				raised = true
			}
		}
		if !raised {
			return g, nil
		}
	}
}

// importsAddNothing reports whether go.mod gets target's line and nothing
// else whatever target's packages import, so that target's zip need not be
// read: settling raised no requirement, and the graph g has no module that
// roots lacks, so every package found is in a module go.mod already
// requires. An import that is not found refuses the edit, which leaves the
// same go.mod.
func (r *tidyRun) importsAddNothing(roots map[string]string, g *mvsGraph, target module.Version) bool {
	for _, m := range r.roots {
		if m.Path != target.Path && roots[m.Path] != m.Version {
			return false
		}
	}
	required := map[string]bool{r.main: true, target.Path: true}
	for _, m := range r.roots {
		required[m.Path] = true
	}
	for p := range g.selected {
		if !required[p] {
			return false
		}
	}
	return true
}

// rootImports loads the root package of each target, if it has one, and what
// it imports, from roots and g, as go get does, and returns the modules of
// those packages that roots lack, at their selected versions.
func (r *tidyRun) rootImports(ctx context.Context, roots map[string]string, g *mvsGraph, targets []string) ([]module.Version, error) {
	r.rootVer = map[string]string{r.main: ""}
	for p, v := range roots {
		r.rootVer[p] = v
	}
	r.g = g
	r.pkgs = map[string]*tidyPkg{}
	if err := r.loadAll(ctx, targets, false); err != nil {
		return nil, err
	}
	var added []module.Version
	seen := map[string]bool{}
	for _, p := range r.sortedPkgs() {
		var ie *importError
		switch {
		case errors.As(p.err, &ie) && ie.why == "no required module provides it" && slices.Contains(targets, p.path):
			continue // not a package: go get loads none
		case p.err != nil:
			// go get would look the import up, or fail.
			return nil, refuse("%s: %v", p.path, p.err)
		case !r.external(p) || seen[p.mod.Path]:
			continue
		}
		seen[p.mod.Path] = true
		if _, ok := roots[p.mod.Path]; !ok {
			added = append(added, p.mod)
		}
	}
	return added, nil
}

// requirerOf is a module of g that requires m, the main module last.
func requirerOf(g *mvsGraph, main string, m module.Version) string {
	var paths []string
	for from, reqs := range g.required {
		for _, r := range reqs {
			if r == m {
				paths = append(paths, from.Path)
			}
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		if p != main {
			return p
		}
	}
	return main
}

// withRaises is go.mod data after the edit of target that go get makes:
// before is the go.mod on disk, after the edit of target's line alone (or
// before, for a module to add). When guget cannot match go get, after is
// returned as it is, and go.sum is left to restore with what tidy would
// change. dry is goGetEdit's.
func (a *Adapter) withRaises(ctx context.Context, path string, before, after []byte, target module.Version, dry *drySteps) ([]byte, error) {
	get, err := a.goGetEdit(ctx, filepath.Dir(path), before, target, dry)
	if err == nil {
		var out []byte
		if out, err = a.write(path, after, get); err == nil {
			a.trees(ctx).goMods().noteGet(path, target, "")
			return out, nil
		}
	}
	var refusal *tidyRefusal
	switch {
	case errors.As(err, &refusal):
		logging.Debug("go get %s@%s: requirements left as they are: %s", target.Path, target.Version, refusal.why)
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		logging.Debug("go get %s@%s: requirements left as they are: %v", target.Path, target.Version, err)
	}
	if dry == nil {
		a.trees(ctx).goMods().noteGet(path, target, err.Error())
	}
	return after, nil
}

// goLineHeld is why the go line of the go.mod at path cannot rise to
// version, or "": the go.work that uses the module names an older go, which
// go get raises too and guget does not, or GOTOOLCHAIN keeps the go command
// at an older release, which then refuses the module.
func (a *Adapter) goLineHeld(path, version string) string {
	if work := a.workOf(ecosystem.Project{Manifest: path}); work != "" {
		f, _, err := parseWork(work)
		if err != nil {
			return err.Error()
		}
		if f.Go == nil || goversion.Compare("go"+f.Go.Version, "go"+version) < 0 {
			return "go.work needs go raised to " + version
		}
	}
	if has := a.env.fixedToolchain(); has != "" && goversion.Compare("go"+has, "go"+version) < 0 {
		return "go.mod needs go " + version + "; GOTOOLCHAIN has go " + has
	}
	return ""
}

// setGoLine sets the go line's version in place, unless it is "", and drops
// a toolchain line that names that release or an older one, as the go
// command does. Every other byte stays.
func setGoLine(path string, data []byte, version string) ([]byte, error) {
	if version == "" {
		return data, nil
	}
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return nil, err
	}
	if data, err = replaceLastToken(data, f.Go.Syntax, version); err != nil {
		return nil, err
	}
	if f, err = modfile.Parse(path, data, keepVersion); err != nil {
		return nil, err
	}
	if f.Toolchain == nil || goversion.Compare(f.Toolchain.Name, "go"+version) > 0 {
		return data, nil
	}
	line := f.Toolchain.Syntax
	at := statementSpan(data, line, lineEnd(data, line.End.Byte))
	return splice(data, at.start, at.end, ""), nil
}

// addIndirect adds a // indirect requirement for each of mods, as go get
// writes one: sorted into the last block of // indirect requirements, or,
// in a go.mod with no // indirect line, as a require line of its own after
// the last require statement. A go.mod with neither gets its requirements laid
// out again (setRequires).
func addIndirect(path string, data []byte, mods []module.Version) ([]byte, error) {
	for _, m := range mods {
		f, err := modfile.Parse(path, data, keepVersion)
		if err != nil {
			return nil, err
		}
		tokens := []string{modfile.AutoQuote(m.Path), m.Version, "// indirect"}
		nl := newline(data)
		if stmt := lastIndirect(f); stmt != nil {
			data = addToStatement(data, stmt, tokens, nl)
			continue
		}
		var last modfile.Expr
		for _, stmt := range f.Syntax.Stmt {
			switch stmt := stmt.(type) {
			case *modfile.Line:
				if isRequire(stmt.Token) {
					last = stmt
				}
			case *modfile.LineBlock:
				if isRequire(stmt.Token) {
					last = stmt
				}
			}
		}
		indirect := slices.ContainsFunc(f.Require, func(r *modfile.Require) bool { return r.Indirect })
		if last == nil || indirect {
			list := f.Require
			for _, m := range mods {
				if !slices.ContainsFunc(f.Require, func(r *modfile.Require) bool { return r.Mod.Path == m.Path }) {
					list = append(list, &modfile.Require{Mod: m, Indirect: true})
				}
			}
			setRequires(f, list)
			return f.Format()
		}
		at := lineEnd(data, stmtEnd(last))
		data = splice(data, at, at, nl+"require "+strings.Join(tokens, " ")+nl)
	}
	return data, nil
}

// setRequires makes list f's requirements, laid out as the go command of f's
// go line does.
func setRequires(f *modfile.File, list []*modfile.Require) {
	if f.Go != nil && goversion.Compare("go"+f.Go.Version, "go1.27") >= 0 {
		f.SetRequireAtMostTwo(list)
	} else {
		f.SetRequireSeparateIndirect(list)
	}
	f.Cleanup()
}

// setVersions rewrites the version of each requirement in versions, in
// place: every other byte, // indirect included, stays.
func setVersions(path string, data []byte, versions map[string]string) ([]byte, error) {
	if len(versions) == 0 {
		return data, nil
	}
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return nil, err
	}
	var lines []*modfile.Line
	var want []string
	for _, r := range f.Require {
		if v, ok := versions[r.Mod.Path]; ok && v != r.Mod.Version {
			lines, want = append(lines, r.Syntax), append(want, v)
		}
	}
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return lines[order[i]].Start.Byte > lines[order[j]].Start.Byte })
	for _, i := range order {
		if data, err = replaceLastToken(data, lines[i], want[i]); err != nil {
			return nil, err
		}
	}
	return data, nil
}

var _ ecosystem.Raiser = (*Adapter)(nil)

// Raised are the requirements a go.mod change moves, adds or drops besides
// name's: the ones go get raises or adds with it, the go line it raises, and
// what go mod tidy adds and drops (name's too). One goes back below where a
// step raised it when tidy drops what needed that (goGetAll).
func (a *Adapter) Raised(change edit.Change, name string) []ecosystem.Raise {
	if filepath.Base(change.Path) != "go.mod" || change.Delete {
		return nil
	}
	before, err1 := modfile.Parse(change.Path, change.Before, keepVersion)
	after, err2 := modfile.Parse(change.Path, change.After, keepVersion)
	if err1 != nil || err2 != nil {
		return nil
	}
	was := map[string]string{}
	for _, r := range before.Require {
		was[r.Mod.Path] = r.Mod.Version
	}
	var out []ecosystem.Raise
	for _, r := range after.Require {
		v, ok := was[r.Mod.Path]
		switch {
		case r.Mod.Path == name:
		case !ok:
			out = append(out, ecosystem.Raise{Name: r.Mod.Path, Version: r.Mod.Version, Added: true})
		case r.Mod.Version != v:
			out = append(out, ecosystem.Raise{Name: r.Mod.Path, Version: r.Mod.Version})
		}
		delete(was, r.Mod.Path)
	}
	for _, r := range before.Require {
		if _, dropped := was[r.Mod.Path]; dropped {
			delete(was, r.Mod.Path)
			out = append(out, ecosystem.Raise{Name: r.Mod.Path, Dropped: true})
		}
	}
	if before.Go != nil && after.Go != nil && before.Go.Version != after.Go.Version {
		out = append(out, ecosystem.Raise{Name: "go", Version: after.Go.Version})
	}
	return out
}
