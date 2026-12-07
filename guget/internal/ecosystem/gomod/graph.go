package gomod

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toolrun"
)

// Runner runs a command and returns its standard output. An error carries
// what the command wrote to standard error.
type Runner func(ctx context.Context, c ecosystem.Command) ([]byte, error)

// runCommand runs c with guget's environment plus c.Env, through toolrun:
// logged, and stopped with every process it started at the tool-timeout
// limit or when ctx ends.
func runCommand(ctx context.Context, c ecosystem.Command) ([]byte, error) {
	result := toolrun.Run(ctx, toolrun.Command{Argv: c.Argv, Dir: c.Dir, Env: c.Env}, toolrun.Options{Stdout: true})
	var exit *exec.ExitError
	switch err := result.Err; {
	case err == nil:
		return result.Stdout, nil
	case errors.As(err, &exit):
		if msg := strings.TrimSpace(strings.Join(result.Tail, "\n")); msg != "" {
			return nil, fmt.Errorf("%s: %s", strings.Join(c.Argv, " "), msg)
		}
		return nil, fmt.Errorf("%s: %w", strings.Join(c.Argv, " "), err)
	default:
		return nil, err
	}
}

// Graph builds the project's module graph from go.mod files, as `go mod
// graph` would print it (see modgraph.go): a go.mod's own graph, as with
// GOWORK=off, or a go.work's workspace graph. Nodes are the versions
// minimal version selection picks, as `go list -m all` reports them; a node
// requires the selected version of each module its own go.mod asks for,
// and an edge keeps the version that go.mod names. Direct marks the
// modules a main module's go.mod requires without "// indirect". Graph
// writes nothing and runs nothing.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	l, workspace, err := a.graphLoader(project)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	mg, err := l.moduleGraph(ctx, workspace)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't read the module graph: %w", err)
	}
	direct := map[string]bool{}
	for _, mm := range l.mains {
		for _, r := range mm.file.Require {
			if !r.Indirect {
				direct[r.Mod.Path] = true
			}
		}
	}
	g := graphFromMVS(mg, direct)
	// Each module gets the Source Load would give its require: the proxy
	// that serves it, or none for a private module, which the proxies and
	// the vulnerability database never hear about.
	for i := range g.Nodes {
		g.Nodes[i].Source = a.env.source(g.Nodes[i].Name)
	}
	return g, nil
}

// graphLoader reads project's main modules: its go.mod, or each module
// its go.work uses. workspace is true for a go.work.
func (a *Adapter) graphLoader(project ecosystem.Project) (l *graphLoader, workspace bool, err error) {
	dir := filepath.Dir(project.Manifest)
	l = &graphLoader{a: a, isMain: map[string]bool{}, work: replaceMap{}, exclude: map[module.Version]bool{},
		cache: a.env.moduleCacheDir(), summaries: map[module.Version]*summaryCall{}}
	addMain := func(path string) error {
		f, _, err := parseMod(path)
		if err != nil {
			return err
		}
		if f.Module == nil {
			return fmt.Errorf("%s has no module line", path)
		}
		mdir := filepath.Dir(path)
		l.mains = append(l.mains, mainModule{path: f.Module.Mod.Path, dir: mdir, file: f})
		l.isMain[f.Module.Mod.Path] = true
		l.replace = append(l.replace, replacesOf(mdir, f.Replace))
		for _, x := range f.Exclude {
			l.exclude[x.Mod] = true
		}
		return nil
	}
	switch filepath.Base(project.Manifest) {
	case "go.mod":
		if err := addMain(project.Manifest); err != nil {
			return nil, false, err
		}
	case "go.work":
		workspace = true
		wf, _, err := parseWork(project.Manifest)
		if err != nil {
			return nil, false, err
		}
		l.work = replacesOf(dir, wf.Replace)
		for _, use := range wf.Use {
			d := filepath.FromSlash(use.Path)
			if !filepath.IsAbs(d) {
				d = filepath.Join(dir, d)
			}
			if err := addMain(filepath.Join(d, "go.mod")); err != nil {
				return nil, false, err
			}
		}
		if len(l.mains) == 0 {
			return nil, false, fmt.Errorf("%s uses no modules", project.Manifest)
		}
	default:
		return nil, false, fmt.Errorf("%s is not a go.mod or go.work", project.Manifest)
	}
	return l, workspace, nil
}

// graphFromMVS turns a module graph into a Graph: one node per path at its
// selected version, the main modules aside, sorted by path.
func graphFromMVS(mg *mvsGraph, direct map[string]bool) ecosystem.Graph {
	paths := make([]string, 0, len(mg.selected))
	for path, v := range mg.selected {
		if v != "" && v != "none" {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	index := make(map[string]int, len(paths))
	graph := ecosystem.Graph{Nodes: make([]ecosystem.GraphNode, len(paths)), From: graphFrom}
	for i, path := range paths {
		index[path] = i
		graph.Nodes[i] = ecosystem.GraphNode{Name: path, Version: mg.selected[path], Direct: direct[path]}
	}
	for i, path := range paths {
		seen := map[int]bool{}
		for _, r := range mg.required[module.Version{Path: path, Version: mg.selected[path]}] {
			if j, ok := index[r.Path]; ok && !seen[j] {
				seen[j] = true
				graph.Nodes[i].Requires = append(graph.Nodes[i].Requires, ecosystem.Edge{Node: j, Spec: r.Version})
			}
		}
		ecosystem.SortEdges(graph.Nodes[i].Requires)
	}
	return graph
}
