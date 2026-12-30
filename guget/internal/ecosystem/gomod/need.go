package gomod

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.NeedRaiser = (*Adapter)(nil)

// RaiseToNeed follows the go command. A go.mod with a requirement below the
// version its own module graph selects is refused ("updates to go.mod
// needed"), with or without a replace of the module, and go mod tidy raises
// it. In a go.work workspace go builds with the highest version any member's
// graph selects and refuses nothing, but each member's go.mod still has to
// stand on its own: go mod tidy, GOWORK=off, and whoever requires the module
// read it alone.
func (a *Adapter) RaiseToNeed(ctx context.Context, projects []ecosystem.Project, name, version string) []ecosystem.Needed {
	out := make([]ecosystem.Needed, len(projects))
	works := map[string][]int{}
	var wg sync.WaitGroup
	for i, p := range projects {
		out[i].Version = version
		if filepath.Base(p.Manifest) != "go.mod" || !semver.IsValid(version) {
			continue
		}
		out[i].Declares = true
		if work := a.workOf(p); work != "" {
			works[work] = append(works[work], i)
		}
		wg.Go(func() {
			if err := a.raiseAlone(ctx, p, name, &out[i]); err != nil {
				out[i].Unchecked = map[string]error{p.Manifest: err}
			}
		})
	}
	wg.Wait()
	for work, members := range works {
		if err := a.usedInWork(ctx, work, projects, members, name, out); err != nil {
			for _, i := range members {
				if out[i].Unchecked == nil {
					out[i].Unchecked = map[string]error{}
				}
				out[i].Unchecked[work] = err
			}
		}
	}
	return out
}

// raiseAlone raises n.Version to the lowest version project's go.mod can
// require name at. The graph is the one of the go.mod as it would be written:
// what only the version required now brings in needs nothing any more.
func (a *Adapter) raiseAlone(ctx context.Context, project ecosystem.Project, name string, n *ecosystem.Needed) error {
	l, _, err := a.graphLoader(project)
	if err != nil {
		return err
	}
	file, main := l.mains[0].file, module.Version{Path: l.mains[0].path}
	if name == main.Path {
		return nil // the edit refuses it
	}
	for _, r := range file.Require {
		if r.Mod.Path == name {
			n.Has = r.Mod.Version
		}
	}
	// selects is the version the graph selects with the go.mod as it is in file.
	selects := func() (*mvsGraph, string, error) {
		delete(l.summaries, main)
		g, err := l.moduleGraph(ctx, false)
		if err != nil {
			return nil, "", err
		}
		return g, g.selected[name], nil
	}
	version, by := n.Version, ""
	was := ""
	if n.Has == "" {
		if _, was, err = selects(); err != nil {
			return err
		}
	}
	for {
		if err := file.AddRequire(name, version); err != nil {
			return err
		}
		g, v, err := selects()
		if err != nil {
			return err
		}
		if cmpVersion(v, version) <= 0 {
			break
		}
		version, by = v, needer(g, module.Version{Path: name, Version: v}, main.Path)
	}
	n.Version, n.By, n.Selected = version, by, was
	return nil
}

// usedInWork sets Used for the members, indexes of projects, that name below
// the version the workspace of the go.work at path selects, once each of them
// requires what it will be written with.
func (a *Adapter) usedInWork(ctx context.Context, path string, projects []ecosystem.Project, members []int, name string, out []ecosystem.Needed) error {
	l, _, err := a.graphLoader(ecosystem.Project{Manifest: path})
	if err != nil {
		return err
	}
	if l.isMain[name] {
		return nil // the workspace's own module is the one used
	}
	paths := map[int]string{}
	for _, i := range members {
		for _, mm := range l.mains {
			if mm.dir != filepath.Dir(projects[i].Manifest) {
				continue
			}
			paths[i] = mm.path
			if err := mm.file.AddRequire(name, out[i].Version); err != nil {
				return err
			}
		}
	}
	g, err := l.moduleGraph(ctx, true)
	if err != nil {
		return err
	}
	used := module.Version{Path: name, Version: g.selected[name]}
	if _, replaced := l.replacement(used); replaced {
		return nil // the replacement is the one used
	}
	for i, member := range paths {
		if cmpVersion(used.Version, out[i].Version) > 0 {
			out[i].Used, out[i].UsedBy, out[i].Workspace = used.Version, needer(g, used, member), path
		}
	}
	return nil
}

// needer names what in g requires m, other than the main module except: a
// version g selects before one it does not, and a workspace member last.
func needer(g *mvsGraph, m module.Version, except string) string {
	var by []module.Version
	for from, reqs := range g.required {
		if from.Path != except && from.Path != m.Path && slices.Contains(reqs, m) {
			by = append(by, from)
		}
	}
	if len(by) == 0 {
		return "the module graph"
	}
	rank := func(v module.Version) int {
		switch {
		case v.Version == "":
			return 2
		case g.selected[v.Path] != v.Version:
			return 1
		}
		return 0
	}
	first := slices.MinFunc(by, func(a, b module.Version) int {
		return cmp.Or(rank(a)-rank(b), strings.Compare(a.Path, b.Path), cmpVersion(a.Version, b.Version))
	})
	return strings.TrimSpace(first.Path + " " + first.Version)
}

// workOf is the go.work that go uses in project's folder, or "": the one GOWORK
// names, the one the project was loaded with, or the nearest one above it,
// which guget may not have been pointed at.
func (a *Adapter) workOf(project ecosystem.Project) string {
	switch env := a.env.get("GOWORK"); env {
	case "off":
		return ""
	case "", "auto":
	default:
		return a.usedBy(env, project)
	}
	if project.WorkspaceRoot != "" {
		return project.WorkspaceRoot
	}
	for dir := filepath.Dir(project.Manifest); ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, "go.work")
		if _, err := os.Stat(path); err == nil {
			return a.usedBy(path, project)
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// usedBy is the go.work at path when it uses project's folder, or cannot be
// read to tell, else "".
func (a *Adapter) usedBy(path string, project ecosystem.Project) string {
	file, _, err := parseWork(path)
	if err != nil {
		return path
	}
	for _, use := range file.Use {
		dir := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(path), dir)
		}
		if filepath.Clean(dir) == filepath.Dir(project.Manifest) {
			return path
		}
	}
	return ""
}
