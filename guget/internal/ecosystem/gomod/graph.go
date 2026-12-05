package gomod

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toolrun"
)

// graphFrom is Graph.From: Go keeps no graph in a file, so guget asks the
// go command.
const graphFrom = "go mod graph"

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

// Graph runs `go mod graph`, which only reads, in the project's directory:
// a go.mod's own graph with GOWORK=off, or a go.work's workspace graph. The
// go command fetches the go.mod files it needs through the user's own
// GOPROXY. Nodes are the versions minimal version selection picks, the
// highest of each module path in the graph, as `go list -m all` reports
// them; a node requires the selected version of each module its own go.mod
// asks for. Direct marks the modules a project's go.mod requires without
// "// indirect".
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	dir := filepath.Dir(project.Manifest)
	env := []string{localToolchain}
	var mods []string
	switch filepath.Base(project.Manifest) {
	case "go.mod":
		// -mod=mod lets the go command read a go.mod guget edited before its
		// go.sum was updated; `go mod graph` still writes nothing. The go
		// command refuses it in workspace mode.
		env = append(env, "GOWORK=off", "GOFLAGS=-mod=mod")
		mods = []string{project.Manifest}
	case "go.work":
		wf, _, err := parseWork(project.Manifest)
		if err != nil {
			return ecosystem.Graph{}, err
		}
		for _, use := range wf.Use {
			d := filepath.FromSlash(use.Path)
			if !filepath.IsAbs(d) {
				d = filepath.Join(dir, d)
			}
			mods = append(mods, filepath.Join(d, "go.mod"))
		}
	default:
		return ecosystem.Graph{}, fmt.Errorf("%s is not a go.mod or go.work", project.Manifest)
	}
	run := a.run
	if run == nil {
		run = runCommand
	}
	out, err := run(ctx, ecosystem.Command{Dir: dir, Argv: []string{"go", "mod", "graph"}, Env: env})
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't read the module graph: %w", err)
	}
	direct := map[string]bool{}
	for _, path := range mods {
		f, _, err := parseMod(path)
		if err != nil {
			continue
		}
		for _, r := range f.Require {
			if !r.Indirect {
				direct[r.Mod.Path] = true
			}
		}
	}
	g, err := parseGraph(out, direct)
	if err != nil {
		return g, err
	}
	// Each module gets the Source Load would give its require: the proxy
	// that serves it, or none for a private module, which the proxies and
	// the vulnerability database never hear about.
	for i := range g.Nodes {
		g.Nodes[i].Source = a.env.source(g.Nodes[i].Name)
	}
	return g, nil
}

// parseGraph reads `go mod graph` output: one "from to" edge per line, where
// a main module is a bare path and every other node is path@version. The go
// and toolchain nodes the go command adds for the go version are not
// modules and are left out.
func parseGraph(out []byte, direct map[string]bool) (ecosystem.Graph, error) {
	type node struct{ path, version string }
	split := func(s string) (node, bool) {
		path, version, ok := strings.Cut(s, "@")
		return node{path, version}, ok
	}
	skip := func(n node) bool { return n.path == "go" || n.path == "toolchain" }

	selected := map[string]string{} // path -> highest version in the graph
	edges := map[node][]node{}
	fromMain := map[string]bool{}
	note := func(n node) {
		if v, ok := selected[n.path]; !ok || semver.Compare(n.version, v) > 0 {
			selected[n.path] = n.version
		}
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return ecosystem.Graph{}, fmt.Errorf("unexpected go mod graph line %q", scanner.Text())
		}
		from, fromVersioned := split(fields[0])
		to, toVersioned := split(fields[1])
		if !toVersioned || skip(to) || skip(from) {
			continue
		}
		note(to)
		if !fromVersioned {
			fromMain[to.path] = true
			continue
		}
		note(from)
		edges[from] = append(edges[from], to)
	}
	if err := scanner.Err(); err != nil {
		return ecosystem.Graph{}, err
	}

	paths := make([]string, 0, len(selected))
	for path := range selected {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	index := make(map[string]int, len(paths))
	graph := ecosystem.Graph{Nodes: make([]ecosystem.GraphNode, len(paths)), From: graphFrom}
	for i, path := range paths {
		index[path] = i
		graph.Nodes[i] = ecosystem.GraphNode{Name: path, Version: selected[path], Direct: fromMain[path] && direct[path]}
	}
	for i, path := range paths {
		seen := map[int]bool{}
		// An edge's version is the one the requiring module's go.mod
		// names: under minimal version selection, its minimum.
		for _, to := range edges[node{path, selected[path]}] {
			if j := index[to.path]; !seen[j] {
				seen[j] = true
				graph.Nodes[i].Requires = append(graph.Nodes[i].Requires, ecosystem.Edge{Node: j, Spec: to.version})
			}
		}
		ecosystem.SortEdges(graph.Nodes[i].Requires)
	}
	return graph, nil
}
