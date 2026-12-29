package gomod

import (
	"context"
	"crypto/sha256"
	"errors"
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
//
// go.sum is then written as go mod tidy writes it (tidysum.go), which also
// checks the go line and everything else tidy would change.

// goGetEdit is what `go get target` writes to the go.mod data of the
// module in dir, besides target's own line: the other requirements it
// raises, by path, and the ones it adds, sorted. A *tidyRefusal says why
// guget cannot match go get there: the go.mod then gets only target's
// line, and WriteLock says what tidy would change.
//
// With dry set it loads no packages: dry counts the edit that would have, and
// the raises are those known without them.
func (a *Adapter) goGetEdit(ctx context.Context, dir string, data []byte, target module.Version, dry *drySteps) (map[string]string, []module.Version, error) {
	mods, step := a.trees(ctx).goMods(), loneEdit{sha256.Sum256(data), target}
	if mods.isAlone(step) {
		return nil, nil, ctx.Err()
	}
	r, err := a.newGraphRun(ctx, dir, data, "guget raises requirements")
	if err != nil {
		return nil, nil, err
	}
	if target.Path == r.main {
		return nil, nil, refuse("%s is this module's own path", target.Path)
	}
	roots := map[string]string{}
	for _, m := range r.roots {
		roots[m.Path] = m.Version
	}
	roots[target.Path] = target.Version
	for {
		g, err := r.settle(ctx, roots, target)
		if err != nil {
			return nil, nil, err
		}
		if r.importsAddNothing(roots, g, target) {
			mods.keepAlone(step)
			return nil, nil, nil
		}
		if dry != nil {
			dry.zips++
			break
		}
		added, err := r.rootImports(ctx, roots, g, target)
		if err != nil {
			return nil, nil, err
		}
		if len(added) == 0 {
			break
		}
		for _, m := range added {
			roots[m.Path] = m.Version
		}
	}
	raised := map[string]string{}
	required := map[string]bool{target.Path: true}
	for _, m := range r.roots {
		required[m.Path] = true
		if v := roots[m.Path]; m.Path != target.Path && v != m.Version {
			raised[m.Path] = v
		}
	}
	var added []module.Version
	for p, v := range roots {
		if !required[p] {
			added = append(added, module.Version{Path: p, Version: v})
		}
	}
	return raised, sortedVersions(added), nil
}

// settle raises roots, in place, until each is the version the pruned
// graph of roots selects, and returns that graph. It refuses when the
// graph selects target higher than asked: go get would lower the modules
// that require more, which guget does not do.
func (r *tidyRun) settle(ctx context.Context, roots map[string]string, target module.Version) (*mvsGraph, error) {
	for {
		list := make([]module.Version, 0, len(roots))
		for p, v := range roots {
			list = append(list, module.Version{Path: p, Version: v})
		}
		g, err := r.graph(ctx, sortedVersions(list))
		if err != nil {
			return nil, err
		}
		if v := selected(g, target.Path); cmpVersion(v, target.Version) > 0 {
			return nil, refuse("%s requires %s %s; go get would lower it", requirerOf(g, r.main, module.Version{Path: target.Path, Version: v}), target.Path, v)
		}
		raised := false
		for p, v := range roots {
			if s := selected(g, p); cmpVersion(s, v) > 0 {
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

// rootImports loads target's root package, if it has one, and what it
// imports, from roots and g, as go get does, and returns the modules of
// those packages that roots lack, at their selected versions.
func (r *tidyRun) rootImports(ctx context.Context, roots map[string]string, g *mvsGraph, target module.Version) ([]module.Version, error) {
	r.rootVer = map[string]string{r.main: ""}
	for p, v := range roots {
		r.rootVer[p] = v
	}
	r.g = g
	r.pkgs = map[string]*tidyPkg{}
	if err := r.loadAll(ctx, []string{target.Path}, false); err != nil {
		return nil, err
	}
	var ie *importError
	if p := r.pkgs[target.Path]; p != nil && errors.As(p.err, &ie) && ie.why == "no required module provides it" {
		return nil, nil // not a package: go get loads none
	}
	var added []module.Version
	seen := map[string]bool{}
	for _, p := range r.sortedPkgs() {
		switch {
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
	raised, added, err := a.goGetEdit(ctx, filepath.Dir(path), before, target, dry)
	if err == nil {
		var out []byte
		if out, err = setVersions(path, after, raised); err == nil {
			if out, err = addIndirect(path, out, added); err == nil {
				return out, nil
			}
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
	return after, nil
}

// addIndirect adds a // indirect requirement for each of mods, as go get
// writes one: sorted into the last block of // indirect requirements, or,
// in a go.mod with no // indirect line, as a require line of its own after
// the last require statement.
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
			return nil, refuse("go.mod has no block of // indirect requirements to add %s to", m.Path)
		}
		at := lineEnd(data, stmtEnd(last))
		data = splice(data, at, at, nl+"require "+strings.Join(tokens, " ")+nl)
	}
	return data, nil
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

// Raised are the requirements a go.mod change raises or adds besides
// name's: the ones go get raises or adds with it.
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
		case cmpVersion(r.Mod.Version, v) > 0:
			out = append(out, ecosystem.Raise{Name: r.Mod.Path, Version: r.Mod.Version})
		}
	}
	return out
}
