package pypi

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// Graph reads the project's resolved graph from its lockfile: uv.lock,
// poetry.lock, pdm.lock, or a pip-tools (or uv pip compile) output file. It
// covers every extra and dependency group the lockfile resolved, on every
// platform, since a lockfile does not record which apply to one machine. A
// project without a lockfile is refused: pip resolves a requirements file
// or a plain pyproject.toml only when it installs.
func (a *Adapter) Graph(_ context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if project.Lockfile == "" {
		return ecosystem.Graph{}, noLockError(project)
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	b := newGraphBuilder()
	switch base := filepath.Base(project.Lockfile); {
	case base == "uv.lock":
		err = b.uvLock(data, filepath.Dir(project.Lockfile), filepath.Dir(project.Manifest))
	case base == "poetry.lock":
		err = b.namedLock(data, project, poetryEdges)
	case base == "pdm.lock":
		err = b.namedLock(data, project, pdmEdges)
	default:
		b.compiled(data, project)
	}
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Lockfile, err)
	}
	a.graphSources(project, b.nodes)
	return ecosystem.Graph{Nodes: b.nodes, From: filepath.Base(project.Lockfile)}, nil
}

// noLockError says why a project without a lockfile has no graph, and what
// creates one.
func noLockError(project ecosystem.Project) error {
	file := filepath.Base(project.Manifest)
	switch project.Tool {
	case "uv":
		if file != "pyproject.toml" {
			return fmt.Errorf("%s has no compiled requirements file; run uv pip compile on it to resolve its dependencies", file)
		}
		return fmt.Errorf("%s has no uv.lock; run uv lock to resolve its dependencies", file)
	case "poetry":
		return fmt.Errorf("%s has no poetry.lock; run poetry lock to resolve its dependencies", file)
	case "pdm":
		return fmt.Errorf("%s has no pdm.lock; run pdm lock to resolve its dependencies", file)
	}
	if file == "pyproject.toml" {
		return fmt.Errorf("pip keeps no lockfile for %s, so there is no resolved tree to read; a uv, Poetry, or PDM lockfile would give one", file)
	}
	return fmt.Errorf("%s is resolved by pip only when it installs, so there is no resolved tree to read; compile it from a .in file with pip-compile or uv pip compile to get one", file)
}

// graphBuilder collects nodes by a package's identity.
type graphBuilder struct {
	nodes []ecosystem.GraphNode
	index map[string]int
	edges map[[2]int]bool
}

func newGraphBuilder() *graphBuilder {
	return &graphBuilder{nodes: []ecosystem.GraphNode{}, index: map[string]int{}, edges: map[[2]int]bool{}}
}

// node is the node for key, added with name and version when new.
func (b *graphBuilder) node(key, name, version string) (int, bool) {
	if i, ok := b.index[key]; ok {
		return i, false
	}
	b.nodes = append(b.nodes, ecosystem.GraphNode{Name: name, Version: version})
	b.index[key] = len(b.nodes) - 1
	return len(b.nodes) - 1, true
}

// edge adds from -> to with the specifier from declares, keeping the first
// edge when there are several.
func (b *graphBuilder) edge(from, to int, spec string) {
	if from == to || b.edges[[2]int{from, to}] {
		return
	}
	b.edges[[2]int{from, to}] = true
	b.nodes[from].Requires = append(b.nodes[from].Requires, ecosystem.Edge{Node: to, Spec: spec})
}

// uvLockDep is one dependency of a uv.lock package. version and source are
// written when the lockfile holds several versions of the package.
type uvLockDep struct {
	Name    string         `toml:"name"`
	Version string         `toml:"version"`
	Source  map[string]any `toml:"source"`
	Extra   []string       `toml:"extra"`
}

type uvLockPackage struct {
	Name         string                 `toml:"name"`
	Version      string                 `toml:"version"`
	Source       map[string]any         `toml:"source"`
	Dependencies []uvLockDep            `toml:"dependencies"`
	Optional     map[string][]uvLockDep `toml:"optional-dependencies"`
	Dev          map[string][]uvLockDep `toml:"dev-dependencies"`
}

// uvLock walks uv.lock from the package whose source is the project's
// directory: its dependencies, every extra, and every dependency group.
// A dependency on a package with extras brings in those extras'
// dependencies too, as uv tree shows them.
func (b *graphBuilder) uvLock(data []byte, lockDir, projectDir string) error {
	var doc struct {
		Package []uvLockPackage `toml:"package"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return err
	}
	pkgs := doc.Package
	rel, err := filepath.Rel(lockDir, projectDir)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	root := -1
	for i, p := range pkgs {
		for _, k := range []string{"editable", "virtual", "directory"} {
			if path, ok := p.Source[k].(string); ok && filepath.ToSlash(filepath.Clean(path)) == rel {
				root = i
			}
		}
	}
	if root < 0 {
		return fmt.Errorf("lists no package for %s; run uv lock to bring it up to date", projectDir)
	}
	same := func(x, y map[string]any) bool {
		if x == nil {
			return true
		}
		for k, v := range x {
			if y[k] != v {
				return false
			}
		}
		return true
	}
	resolve := func(d uvLockDep) int {
		for i, p := range pkgs {
			if normalize(p.Name) == normalize(d.Name) && (d.Version == "" || p.Version == d.Version) && same(d.Source, p.Source) {
				return i
			}
		}
		return -1
	}
	type item struct {
		pkg    int
		extras []string
	}
	nodeOf := map[int]int{}
	done := map[int]map[string]bool{}
	var queue []item
	visit := func(from int, d uvLockDep) {
		i := resolve(d)
		if i < 0 || i == root {
			return
		}
		n, ok := nodeOf[i]
		if !ok {
			n, _ = b.node(fmt.Sprint(i), pkgs[i].Name, pkgs[i].Version)
			nodeOf[i] = n
		}
		if from < 0 {
			b.nodes[n].Direct = true
		} else {
			// uv.lock records only which version each dependency
			// resolved to, not the specifier asking for it.
			b.edge(from, n, "")
		}
		queue = append(queue, item{i, d.Extra})
	}
	r := pkgs[root]
	for _, d := range r.Dependencies {
		visit(-1, d)
	}
	for _, group := range [](map[string][]uvLockDep){r.Optional, r.Dev} {
		for _, name := range sortedKeys(group) {
			for _, d := range group[name] {
				visit(-1, d)
			}
		}
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		seen := done[it.pkg]
		first := seen == nil
		if first {
			seen = map[string]bool{}
			done[it.pkg] = seen
		}
		p, from := pkgs[it.pkg], nodeOf[it.pkg]
		if first {
			for _, d := range p.Dependencies {
				visit(from, d)
			}
		}
		for _, extra := range it.extras {
			if seen[extra] {
				continue
			}
			seen[extra] = true
			for _, d := range p.Optional[extra] {
				visit(from, d)
			}
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// lockEdge is one dependency a poetry.lock or pdm.lock package declares.
type lockEdge struct {
	name   string
	extras []string
	// extra names the package's own extra that brings the edge in, or is
	// empty for an edge that always applies.
	extra string
	// spec is the version specifier the package declares for it, or empty
	// when the lockfile gives none or several (one per marker).
	spec string
}

// namedPackage is one [[package]] of poetry.lock or pdm.lock.
type namedPackage struct {
	name, version string
	edges         []lockEdge
}

// namedLock walks a lockfile whose edges name packages without versions
// (poetry.lock, pdm.lock), from the packages the project declares.
func (b *graphBuilder) namedLock(data []byte, project ecosystem.Project, read func([]byte) ([]namedPackage, error)) error {
	pkgs, err := read(data)
	if err != nil {
		return err
	}
	byName := map[string][]int{}
	for i, p := range pkgs {
		byName[normalize(p.name)] = append(byName[normalize(p.name)], i)
	}
	type item struct {
		pkg    int
		extras []string
	}
	nodeOf := map[int]int{}
	done := map[int]map[string]bool{}
	var queue []item
	visit := func(from int, name string, extras []string, spec string) {
		for _, i := range byName[normalize(name)] {
			key := normalize(pkgs[i].name) + "@" + pkgs[i].version
			n, _ := b.node(key, pkgs[i].name, pkgs[i].version)
			nodeOf[i] = n
			if from < 0 {
				b.nodes[n].Direct = true
			} else {
				b.edge(from, n, spec)
			}
			queue = append(queue, item{i, extras})
		}
	}
	rootExtras := declaredExtras(project.Manifest)
	for _, dep := range project.Dependencies {
		if normalize(dep.Name) == "python" || dep.Edit.Reason == "workspace member" {
			continue
		}
		visit(-1, dep.Name, rootExtras[normalize(dep.Name)], "")
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		seen := done[it.pkg]
		first := seen == nil
		if first {
			seen = map[string]bool{}
			done[it.pkg] = seen
		}
		active := map[string]bool{}
		for _, e := range it.extras {
			if !seen[normalize(e)] {
				seen[normalize(e)] = true
				active[normalize(e)] = true
			}
		}
		for _, e := range pkgs[it.pkg].edges {
			if e.extra == "" && first || e.extra != "" && active[normalize(e.extra)] {
				visit(nodeOf[it.pkg], e.name, e.extras, e.spec)
			}
		}
	}
	return nil
}

// poetryEdges reads poetry.lock. A dependency marked optional applies only
// through the [package.extras] entry that names it.
func poetryEdges(data []byte) ([]namedPackage, error) {
	var doc struct {
		Package []struct {
			Name         string              `toml:"name"`
			Version      string              `toml:"version"`
			Dependencies map[string]any      `toml:"dependencies"`
			Extras       map[string][]string `toml:"extras"`
		} `toml:"package"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	var out []namedPackage
	for _, p := range doc.Package {
		np := namedPackage{name: p.Name, version: p.Version}
		optionalIn := map[string][]string{}
		for _, extra := range sortedKeys(p.Extras) {
			for _, req := range p.Extras[extra] {
				if r, err := parseRequirement(req); err == nil {
					optionalIn[normalize(r.name)] = append(optionalIn[normalize(r.name)], extra)
				} else if name := strings.Fields(req); len(name) > 0 {
					optionalIn[normalize(name[0])] = append(optionalIn[normalize(name[0])], extra)
				}
			}
		}
		for _, name := range sortedKeys(p.Dependencies) {
			optional := false
			var extras []string
			constraints := []any{p.Dependencies[name]}
			if list, ok := p.Dependencies[name].([]any); ok {
				constraints = list
			}
			spec := ""
			if len(constraints) == 1 {
				switch c := constraints[0].(type) {
				case string:
					spec = c
				case map[string]any:
					spec, _ = c["version"].(string)
				}
			}
			for _, c := range constraints {
				if t, ok := c.(map[string]any); ok {
					if o, _ := t["optional"].(bool); o {
						optional = true
					}
					if list, ok := t["extras"].([]any); ok {
						for _, e := range list {
							if s, ok := e.(string); ok {
								extras = append(extras, s)
							}
						}
					}
				}
			}
			if !optional {
				np.edges = append(np.edges, lockEdge{name: name, extras: extras, spec: spec})
				continue
			}
			for _, extra := range optionalIn[normalize(name)] {
				np.edges = append(np.edges, lockEdge{name: name, extras: extras, extra: extra, spec: spec})
			}
		}
		out = append(out, np)
	}
	return out, nil
}

// pdmEdges reads pdm.lock, where a package locked with extras is a second
// entry listing the extras' dependencies and the package itself. Entries
// of one version merge into one node; an extra entry's edges apply through
// its extras.
func pdmEdges(data []byte) ([]namedPackage, error) {
	var doc struct {
		Package []struct {
			Name         string   `toml:"name"`
			Version      string   `toml:"version"`
			Extras       []string `toml:"extras"`
			Dependencies []string `toml:"dependencies"`
		} `toml:"package"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	var out []namedPackage
	at := map[string]int{}
	for _, p := range doc.Package {
		key := normalize(p.Name) + "@" + p.Version
		i, ok := at[key]
		if !ok {
			out = append(out, namedPackage{name: p.Name, version: p.Version})
			i = len(out) - 1
			at[key] = i
		}
		for _, line := range p.Dependencies {
			r, err := parseRequirement(line)
			if err != nil || normalize(r.name) == normalize(p.Name) {
				continue
			}
			if len(p.Extras) == 0 {
				out[i].edges = append(out[i].edges, lockEdge{name: r.name, extras: r.extras, spec: r.spec})
				continue
			}
			for _, extra := range p.Extras {
				out[i].edges = append(out[i].edges, lockEdge{name: r.name, extras: r.extras, extra: extra, spec: r.spec})
			}
		}
	}
	return out, nil
}

// declaredExtras reads the extras a pyproject.toml requests of each of its
// dependencies, by normalized name: "requests[socks]" in a PEP 621 or PEP
// 735 list, extras = [...] in a Poetry table.
func declaredExtras(manifest string) map[string][]string {
	out := map[string][]string{}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return out
	}
	var doc map[string]any
	if toml.Decode(data, &doc) != nil {
		return out
	}
	addReq := func(s string) {
		if r, err := parseRequirement(s); err == nil && len(r.extras) > 0 {
			out[normalize(r.name)] = append(out[normalize(r.name)], r.extras...)
		}
	}
	walkStrings := func(v any) {
		list, _ := v.([]any)
		for _, item := range list {
			if s, ok := item.(string); ok {
				addReq(s)
			}
		}
	}
	project, _ := doc["project"].(map[string]any)
	walkStrings(project["dependencies"])
	if opt, ok := project["optional-dependencies"].(map[string]any); ok {
		for _, v := range opt {
			walkStrings(v)
		}
	}
	if groups, ok := doc["dependency-groups"].(map[string]any); ok {
		for _, v := range groups {
			walkStrings(v)
		}
	}
	poetryTable := func(v any) {
		table, _ := v.(map[string]any)
		for name, spec := range table {
			specs := []any{spec}
			if list, ok := spec.([]any); ok {
				specs = list
			}
			for _, s := range specs {
				t, _ := s.(map[string]any)
				list, _ := t["extras"].([]any)
				for _, e := range list {
					if e, ok := e.(string); ok {
						out[normalize(name)] = append(out[normalize(name)], e)
					}
				}
			}
		}
	}
	tool, _ := doc["tool"].(map[string]any)
	poetry, _ := tool["poetry"].(map[string]any)
	poetryTable(poetry["dependencies"])
	poetryTable(poetry["dev-dependencies"])
	if groups, ok := poetry["group"].(map[string]any); ok {
		for _, g := range groups {
			if g, ok := g.(map[string]any); ok {
				poetryTable(g["dependencies"])
			}
		}
	}
	return out
}

// compiled reads a pip-tools or uv pip compile output file: each pinned
// requirement, and the "# via" comments under it that name what requires
// it. A package "via -r" or "via -c" an input file, or one the project
// declares, is direct.
func (b *graphBuilder) compiled(data []byte, project ecosystem.Project) {
	declared := map[string]bool{}
	for _, dep := range project.Dependencies {
		declared[normalize(dep.Name)] = true
	}
	type entry struct {
		name, version string
		via           []string
	}
	var entries []*entry
	var cur *entry
	inVia := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	continued := false
	for sc.Scan() {
		raw := sc.Text()
		line := strings.TrimSpace(raw)
		wasContinued := continued
		continued = strings.HasSuffix(line, "\\")
		switch {
		case line == "":
			inVia = false
		case strings.HasPrefix(line, "#"):
			text := strings.TrimSpace(strings.TrimPrefix(line, "#"))
			if cur == nil || raw == line {
				// A comment at the start of a line is not an annotation.
				cur, inVia = nil, false
				continue
			}
			switch {
			case text == "via":
				inVia = true
			case strings.HasPrefix(text, "via "):
				cur.via = append(cur.via, strings.TrimSpace(strings.TrimPrefix(text, "via ")))
				inVia = false
			case inVia:
				cur.via = append(cur.via, text)
			}
		case wasContinued:
		case strings.HasPrefix(line, "-"):
			// An option, or an editable or URL requirement with no version.
			cur, inVia = nil, false
		default:
			cur, inVia = nil, false
			r, err := parseRequirement(strings.TrimSpace(strings.TrimSuffix(line, "\\")))
			if err != nil {
				continue
			}
			version := ""
			if c, err := parseConstraint(r.spec); err == nil && c.exactPin() {
				version = c.alts[0][0].text
			}
			cur = &entry{name: r.name, version: version}
			entries = append(entries, cur)
		}
	}
	nodeOf := map[string]int{}
	for _, e := range entries {
		n, _ := b.node(normalize(e.name), e.name, e.version)
		nodeOf[normalize(e.name)] = n
	}
	for _, e := range entries {
		n := nodeOf[normalize(e.name)]
		if declared[normalize(e.name)] {
			b.nodes[n].Direct = true
		}
		for _, via := range e.via {
			if strings.HasPrefix(via, "-r ") || strings.HasPrefix(via, "-c ") {
				b.nodes[n].Direct = true
				continue
			}
			name := strings.Fields(via)
			if len(name) == 0 {
				continue
			}
			if r, err := parseRequirement(name[0]); err == nil {
				// A compiled file's "# via" comments name the dependent
				// but not its specifier.
				if from, ok := nodeOf[normalize(r.name)]; ok {
					b.edge(from, n, "")
				}
			}
		}
	}
}
