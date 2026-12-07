package maven

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toolrun"
)

// Runner runs a command and returns its standard output. An error carries
// what the command printed, so the user can see why it failed.
type Runner func(ctx context.Context, cmd ecosystem.Command) ([]byte, error)

// runCommand runs cmd for real, through toolrun: logged, and stopped with
// every process it started at the tool-timeout limit or when ctx ends.
// toolrun also stops waiting for pipes a Gradle daemon keeps open.
func runCommand(ctx context.Context, cmd ecosystem.Command) ([]byte, error) {
	result := toolrun.Run(ctx, toolrun.Command{Argv: cmd.Argv, Dir: cmd.Dir, Env: cmd.Env}, toolrun.Options{Stdout: true})
	if err := result.Err; err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Maven prints its errors on standard output, Gradle on standard
		// error.
		stderr := []byte(strings.Join(result.Tail, "\n"))
		return nil, fmt.Errorf("%s failed: %v%s", filepath.Base(cmd.Argv[0]), err, outputTail(stderr, result.Stdout))
	}
	return result.Stdout, nil
}

// outputTail is the last lines a failed command printed that say why.
func outputTail(outputs ...[]byte) string {
	var lines []string
	for _, out := range outputs {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			lines = append(lines, line)
		}
	}
	var keep []string
	for _, line := range lines {
		// Maven's error lines, Gradle's "What went wrong" explanation.
		if strings.HasPrefix(line, "[ERROR]") || strings.HasPrefix(line, "> ") || strings.HasPrefix(line, "* What went wrong") {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		keep = lines
	}
	if len(keep) > 8 {
		keep = keep[:8]
	}
	if len(keep) == 0 {
		return ""
	}
	return "\n" + strings.Join(keep, "\n")
}

// Graph is the project's resolved dependency graph. Maven keeps no
// lockfile, so guget resolves the tree from POM files itself, as Maven does
// (mvngraph.go). A Gradle project with
// dependency locking is read from gradle.lockfile, which records every
// locked module but not what requires what; without one, guget runs
// "gradle dependencies" for the runtime classpath and reads its tree. The
// buildscript and settings lockfiles lock the build's own classpath, not
// the project's, so they are not read as its graph.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	g, err := a.graph(ctx, project)
	if err == nil {
		a.graphSources(project, &g)
	}
	return g, err
}

func (a *Adapter) graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if project.Tool == "gradle" {
		if project.Lockfile != "" && filepath.Base(project.Lockfile) == "gradle.lockfile" {
			data, err := os.ReadFile(project.Lockfile)
			if err != nil {
				return ecosystem.Graph{}, err
			}
			return lockfileGraph(project, data), nil
		}
		return a.gradleGraph(ctx, project)
	}
	return a.mavenGraph(ctx, project)
}

// topAggregator is the outermost POM that lists pom as a module, directly
// or through other aggregators, or pom itself.
func (a *Adapter) topAggregator(pom string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := map[string]bool{pom: true}
	for {
		agg, ok := a.aggregators[pom]
		if !ok || agg == "" || seen[agg] {
			return pom
		}
		seen[agg] = true
		pom = agg
	}
}

// graphBuilder collects nodes once per name and version.
type graphBuilder struct {
	g     ecosystem.Graph
	index map[string]int
}

func newGraphBuilder() *graphBuilder {
	return &graphBuilder{g: ecosystem.Graph{Nodes: []ecosystem.GraphNode{}}, index: map[string]int{}}
}

func (b *graphBuilder) node(name, version string) int {
	key := name + "@" + version
	if i, ok := b.index[key]; ok {
		return i
	}
	b.g.Nodes = append(b.g.Nodes, ecosystem.GraphNode{Name: name, Version: version})
	b.index[key] = len(b.g.Nodes) - 1
	return len(b.g.Nodes) - 1
}

// require adds from -> to with the version from asks for, keeping the
// first edge when there are several.
func (b *graphBuilder) require(from, to int, spec string) {
	if from == to {
		return
	}
	for _, r := range b.g.Nodes[from].Requires {
		if r.Node == to {
			return
		}
	}
	b.g.Nodes[from].Requires = append(b.g.Nodes[from].Requires, ecosystem.Edge{Node: to, Spec: spec})
}

// lockfileGraph lists every module gradle.lockfile locks, in any
// configuration, marking those the project declares as direct. The
// lockfile does not say what requires what.
func lockfileGraph(project ecosystem.Project, data []byte) ecosystem.Graph {
	declared := map[string]bool{}
	for _, d := range project.Dependencies {
		declared[d.Name] = true
	}
	b := newGraphBuilder()
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "empty=") {
			continue
		}
		coord, _, _ := strings.Cut(line, "=")
		parts := strings.Split(coord, ":")
		if len(parts) < 3 {
			continue
		}
		name := parts[0] + ":" + parts[1]
		i := b.node(name, parts[2])
		if declared[name] {
			b.g.Nodes[i].Direct = true
		}
	}
	b.g.From = "gradle.lockfile"
	return b.g
}

// gradleGraphConfiguration is the configuration whose tree Graph shows:
// the release runtime classpath of an Android module, else the runtime
// classpath of the main source set.
func gradleGraphConfiguration(manifest string) string {
	if data, err := os.ReadFile(manifest); err == nil {
		s := lexScript(manifest, data)
		for _, t := range s.toks {
			if (t.kind == tStr || t.kind == tIdent) && (t.text == "com.android.application" || t.text == "com.android.library") {
				return "releaseRuntimeClasspath"
			}
		}
	}
	return "runtimeClasspath"
}

// gradleGraphCommand is the dependencies task run for project.
func (a *Adapter) gradleGraphCommand(project ecosystem.Project) (ecosystem.Command, string) {
	ref := a.gradleTarget(project)
	task := "dependencies"
	if ref.path != ":" {
		task = ref.path + ":dependencies"
	}
	conf := gradleGraphConfiguration(project.Manifest)
	argv := append(gradleCommand(ref.dir, runtime.GOOS), "-q", "--console=plain", task, "--configuration", conf)
	return ecosystem.Command{Dir: ref.dir, Argv: argv}, conf
}

func (a *Adapter) gradleGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	cmd, conf := a.gradleGraphCommand(project)
	out, err := a.run(ctx, cmd)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't run gradle dependencies: %w", err)
	}
	g := parseGradleTree(out)
	g.From = "gradle dependencies --configuration " + conf
	return g, nil
}

// parseGradleTree reads the tree "gradle dependencies" prints for one
// configuration. Each level indents five characters; an entry reads
// "group:artifact:requested", "group:artifact:requested -> selected",
// "group:artifact -> selected", or "project :path", followed by (*) when
// its subtree was printed earlier, (c) for a constraint, and (n) when it
// was not resolved. Constraints and unresolved entries are left out.
func parseGradleTree(data []byte) ecosystem.Graph {
	b := newGraphBuilder()
	var stack []int // node index at each depth; -1 for a skipped entry
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r ")
		at := strings.Index(line, "+--- ")
		if k := strings.Index(line, `\--- `); k >= 0 && (at < 0 || k < at) {
			at = k
		}
		if at < 0 || at%5 != 0 || strings.Trim(line[:at], "| ") != "" {
			continue
		}
		depth := at / 5
		entry := line[at+5:]
		if depth > len(stack) {
			continue // malformed indentation
		}
		stack = stack[:depth]
		name, version, spec, ok := gradleTreeEntry(entry)
		if !ok {
			stack = append(stack, -1)
			continue
		}
		i := b.node(name, version)
		if depth == 0 {
			b.g.Nodes[i].Direct = true
		} else if parent := stack[depth-1]; parent >= 0 {
			b.require(parent, i, spec)
		}
		stack = append(stack, i)
	}
	return b.g
}

// gradleTreeEntry reads one entry of a dependencies tree: the module, the
// version Gradle selected, and the version its dependent requested
// ("1.0" in "g:a:1.0 -> 1.2"), which is empty when the request names none
// or is a rich version.
func gradleTreeEntry(entry string) (name, version, requestedVersion string, ok bool) {
	for _, mark := range []string{" (c)", " (n)"} {
		if strings.HasSuffix(entry, mark) {
			return "", "", "", false
		}
	}
	entry = strings.TrimSuffix(entry, " (*)")
	entry = strings.TrimSuffix(entry, " FAILED")
	if path, ok := strings.CutPrefix(entry, "project "); ok {
		path, _, _ = strings.Cut(path, " ")
		return path, "", "", true
	}
	requested, selected, arrow := strings.Cut(entry, " -> ")
	if arrow {
		selected, _, _ = strings.Cut(selected, " ")
	}
	// A rich version ({strictly 1.0}) holds no colon-separated parts guget
	// needs; cut it off before splitting.
	if k := strings.Index(requested, ":{"); k >= 0 {
		requested = requested[:k]
	}
	requested, _, _ = strings.Cut(requested, " ")
	parts := strings.Split(requested, ":")
	if len(parts) < 2 {
		return "", "", "", false
	}
	name = parts[0] + ":" + parts[1]
	if len(parts) >= 3 {
		requestedVersion = parts[2]
	}
	switch {
	case arrow:
		version = selected
	case len(parts) >= 3:
		version = parts[2]
	}
	return name, version, requestedVersion, true
}
