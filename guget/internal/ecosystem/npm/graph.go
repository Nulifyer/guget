package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Graph reads project's resolved dependency graph from its lockfile:
// package-lock.json (versions 2 and 3), pnpm-lock.yaml (versions 6 and
// later), yarn.lock (yarn 1 and yarn 2+), bun.lock, or bun.lockb, which
// bun prints as a yarn 1 lockfile. It follows each package's dependencies,
// optional dependencies, and peers the way the lockfile resolved them, and
// includes the workspace packages the project links to, with their
// dependencies. A package installed at several places with the same
// version is one node.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	if project.Lockfile == "" {
		return ecosystem.Graph{}, fmt.Errorf("%s has no lockfile; run %s install to resolve its dependencies", project.Name, toolName(project.Tool))
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	lockDir := filepath.Dir(project.Lockfile)
	rel, err := filepath.Rel(lockDir, filepath.Dir(project.Manifest))
	if err != nil {
		return ecosystem.Graph{}, err
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		rel = ""
	}
	var g *graphBuilder
	switch base := filepath.Base(project.Lockfile); base {
	case "package-lock.json", "npm-shrinkwrap.json":
		g, err = packageLockGraph(data, rel)
	case "pnpm-lock.yaml":
		g, err = pnpmGraph(data, lockDir, rel)
	case "yarn.lock":
		if isYarnBerryLock(project.Lockfile) {
			g, err = berryGraph(data, lockDir, rel)
		} else {
			g, err = yarnClassicGraph(data, project)
		}
	case "bun.lock":
		g, err = bunGraph(data, rel)
	case "bun.lockb":
		text, perr := printBunLockb(project.Lockfile)
		if perr != nil {
			return ecosystem.Graph{}, fmt.Errorf("bun.lockb is binary and bun could not print it (%v); install bun, or run `bun install --save-text-lockfile` to write bun.lock", perr)
		}
		g, err = yarnClassicGraph(text, project)
	default:
		return ecosystem.Graph{}, fmt.Errorf("guget does not read a dependency graph from %s", base)
	}
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Lockfile, err)
	}
	graph := g.graph
	graph.From = filepath.Base(project.Lockfile)
	// Each package from a registry gets the Source Load would give its
	// declaration: the registry its scope routes to. A workspace package
	// linked in has none, so its name is never sent anywhere.
	cfg := a.client.projectConfig(project)
	for i, node := range graph.Nodes {
		if g.local[node.Name+"@"+node.Version] {
			continue
		}
		if _, err := npmsemver.Parse(node.Version); err == nil {
			graph.Nodes[i].Source = cfg.registryFor(node.Name)
		}
	}
	return graph, nil
}

func toolName(tool string) string {
	if tool == "" {
		return "npm"
	}
	return tool
}

// graphBuilder walks a lockfile from a project's direct dependencies.
// Lockfile-specific code names each installed package by a location (an
// install path, a snapshot key) and says what it is and which locations it
// depends on; the builder turns locations into nodes, one per name and
// version.
type graphBuilder struct {
	graph  ecosystem.Graph
	nodes  map[string]int // name@version -> index
	edges  map[[2]int]bool
	expand func(loc string) (name, version string, children []graphChild, ok bool)
	seen   map[string]int // location -> node, once expanded
	// local are the nodes (name@version) that are workspace packages linked
	// in, not packages installed from a registry.
	local map[string]bool
}

// graphChild is one dependency of a location: where it resolves, and the
// range the dependent declares for it when the lockfile records one.
type graphChild struct {
	loc, spec string
}

func newGraphBuilder(expand func(loc string) (name, version string, children []graphChild, ok bool)) *graphBuilder {
	return &graphBuilder{graph: ecosystem.Graph{Nodes: []ecosystem.GraphNode{}}, nodes: map[string]int{}, edges: map[[2]int]bool{}, expand: expand, seen: map[string]int{}, local: map[string]bool{}}
}

func (b *graphBuilder) node(name, version string) int {
	key := name + "@" + version
	if i, ok := b.nodes[key]; ok {
		return i
	}
	b.graph.Nodes = append(b.graph.Nodes, ecosystem.GraphNode{Name: name, Version: version})
	b.nodes[key] = len(b.graph.Nodes) - 1
	return len(b.graph.Nodes) - 1
}

// walk adds the direct locations and everything they reach. When a node
// requires another along several paths, the first edge's spec is kept.
func (b *graphBuilder) walk(direct []graphChild) {
	type item struct {
		graphChild
		parent int // -1 for a direct dependency
	}
	queue := make([]item, 0, len(direct))
	for _, c := range direct {
		queue = append(queue, item{c, -1})
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		idx, expanded := b.seen[it.loc]
		var children []graphChild
		if !expanded {
			name, version, kids, ok := b.expand(it.loc)
			if !ok {
				continue
			}
			idx = b.node(name, version)
			b.seen[it.loc] = idx
			children = kids
		}
		if it.parent < 0 {
			b.graph.Nodes[idx].Direct = true
		} else if it.parent != idx && !b.edges[[2]int{it.parent, idx}] {
			b.edges[[2]int{it.parent, idx}] = true
			b.graph.Nodes[it.parent].Requires = append(b.graph.Nodes[it.parent].Requires, ecosystem.Edge{Node: idx, Spec: it.spec})
		}
		for _, child := range children {
			queue = append(queue, item{child, idx})
		}
	}
	for i := range b.graph.Nodes {
		ecosystem.SortEdges(b.graph.Nodes[i].Requires)
	}
}

// sortedKeys returns the keys of several string maps, sorted, without
// duplicates.
func sortedKeys(maps ...map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range maps {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// lockDeps are the dependency maps a lockfile records for one package.
type lockDeps struct {
	Dependencies         looseStrings `json:"dependencies"`
	DevDependencies      looseStrings `json:"devDependencies"`
	OptionalDependencies looseStrings `json:"optionalDependencies"`
	PeerDependencies     looseStrings `json:"peerDependencies"`
}

// names lists the dependency names, including devDependencies when dev is
// set (a project or a linked workspace package, whose dev dependencies are
// installed).
func (d lockDeps) names(dev bool) []string {
	maps := []map[string]string{d.Dependencies, d.OptionalDependencies, d.PeerDependencies}
	if dev {
		maps = append(maps, d.DevDependencies)
	}
	return sortedKeys(maps...)
}

// spec is the range the lockfile records for name, from the first map that
// lists it.
func (d lockDeps) spec(name string) string {
	for _, m := range []map[string]string{d.Dependencies, d.OptionalDependencies, d.PeerDependencies, d.DevDependencies} {
		if r, ok := m[name]; ok {
			return r
		}
	}
	return ""
}

// packageLockGraph walks package-lock.json's packages map. Each dependency
// resolves the way Node's require does: the nearest node_modules/<name>
// from the dependent's install path up to the root. A link entry (a
// workspace package) stands for its target.
func packageLockGraph(data []byte, rel string) (*graphBuilder, error) {
	var doc struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			lockDeps
			Name     string `json:"name"`
			Version  string `json:"version"`
			Resolved string `json:"resolved"`
			Link     bool   `json:"link"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.LockfileVersion < 2 {
		return nil, fmt.Errorf("package-lock.json version %d has no packages map; run npm install to upgrade it", doc.LockfileVersion)
	}
	project, ok := doc.Packages[rel]
	if !ok {
		return nil, fmt.Errorf("the lockfile has no entry for %q; run npm install", rel)
	}
	resolve := func(from, name string) (string, bool) {
		for dir := from; ; {
			key := path.Join(dir, "node_modules", name)
			if _, ok := doc.Packages[key]; ok {
				return key, true
			}
			if dir == "" {
				return "", false
			}
			if dir = path.Dir(dir); dir == "." {
				dir = ""
			}
		}
	}
	children := func(from string, deps lockDeps, dev bool) []graphChild {
		var out []graphChild
		for _, name := range deps.names(dev) {
			if loc, ok := resolve(from, name); ok {
				out = append(out, graphChild{loc, deps.spec(name)})
			}
		}
		return out
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		entry := doc.Packages[loc]
		name := entry.Name
		if name == "" {
			name = loc[strings.LastIndex(loc, "node_modules/")+len("node_modules/"):]
		}
		if entry.Link {
			target, ok := doc.Packages[entry.Resolved]
			if !ok {
				return "", "", nil, false
			}
			local[name+"@"+target.Version] = true
			return name, target.Version, children(entry.Resolved, target.lockDeps, true), true
		}
		return name, entry.Version, children(loc, entry.lockDeps, false), true
	})
	b.local = local
	b.walk(children(rel, project.lockDeps, true))
	return b, nil
}

// pnpmGraph walks pnpm-lock.yaml: the project's importer lists its direct
// dependencies with resolved versions; snapshots (version 9) or packages
// (version 6) list each package's dependencies by version, peers included
// in the key. A link: version points at another importer.
func pnpmGraph(data []byte, lockDir, rel string) (*graphBuilder, error) {
	doc := parseYAMLite(data)
	importers := doc.get("importers")
	key := rel
	if key == "" {
		key = "."
	}
	if importers.get(key) == nil {
		return nil, fmt.Errorf("the lockfile has no importer %q; run pnpm install", key)
	}
	snapshot := func(id string) *yamlNode {
		for _, n := range []*yamlNode{doc.get("snapshots", id), doc.get("packages", id), doc.get("packages", "/"+id)} {
			if n != nil {
				return n
			}
		}
		return nil
	}
	// childLoc names what dependency name, locked at version, resolves to
	// for a package or importer at dir.
	childLoc := func(dir, name, version string) string {
		if target, ok := strings.CutPrefix(version, "link:"); ok {
			return "importer:" + path.Clean(path.Join(dir, target))
		}
		if version == "" || (version[0] >= '0' && version[0] <= '9') {
			return name + "@" + version
		}
		return version // an alias, locked as realname@version
	}
	importerChildren := func(dir string, node *yamlNode) []graphChild {
		var out []graphChild
		for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
			deps := node.get(section)
			if deps == nil || !deps.isMap {
				continue
			}
			for _, name := range deps.keys {
				entry := deps.values[name]
				out = append(out, graphChild{childLoc(dir, name, entry.str("version")), entry.str("specifier")})
			}
		}
		return out
	}
	// Snapshots record each package's dependencies by resolved version
	// only, so their edges carry no spec.
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		if dir, ok := strings.CutPrefix(loc, "importer:"); ok {
			node := importers.get(dir)
			if dir == "" {
				node = importers.get(".")
			}
			m, err := readManifest(filepath.Join(lockDir, filepath.FromSlash(dir), "package.json"))
			if node == nil || err != nil {
				return "", "", nil, false
			}
			local[m.Name+"@"+m.Version] = true
			return m.Name, m.Version, importerChildren(dir, node), true
		}
		base := loc
		if paren := strings.IndexByte(base, '('); paren > 0 {
			base = base[:paren]
		}
		at := strings.LastIndexByte(base, '@')
		if at <= 0 {
			return "", "", nil, false
		}
		var kids []graphChild
		if snap := snapshot(loc); snap != nil {
			for _, section := range []string{"dependencies", "optionalDependencies"} {
				deps := snap.get(section)
				if deps == nil || !deps.isMap {
					continue
				}
				for _, name := range deps.keys {
					kids = append(kids, graphChild{loc: childLoc("", name, deps.values[name].scalar)})
				}
			}
		}
		return strings.TrimPrefix(base[:at], "/"), base[at+1:], kids, true
	})
	b.local = local
	b.walk(importerChildren(rel, importers.get(key)))
	return b, nil
}

// yarnEntry is one resolution in a yarn.lock.
type yarnEntry struct {
	name, version, resolution string
	deps                      map[string]string // name -> range, dependencies and optionalDependencies
}

// parseYarnClassicEntries reads a yarn 1 lockfile into its entries, keyed
// by every "name@range" descriptor that resolved to them.
func parseYarnClassicEntries(data []byte) map[string]*yarnEntry {
	out := map[string]*yarnEntry{}
	var current *yarnEntry
	section := ""
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if raw == "" || strings.HasPrefix(strings.TrimSpace(raw), "#") {
			continue
		}
		if raw[0] != ' ' {
			current = &yarnEntry{deps: map[string]string{}}
			section = ""
			header := strings.TrimSuffix(strings.TrimSpace(raw), ":")
			for _, part := range strings.Split(header, ",") {
				descriptor := strings.Trim(strings.TrimSpace(part), `"`)
				if descriptor == "" {
					continue
				}
				out[descriptor] = current
				if current.name == "" {
					current.name, _ = splitDescriptor(descriptor)
				}
			}
			continue
		}
		if current == nil {
			continue
		}
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "    ") {
			section = ""
			key, value := splitYarnrcLine(line)
			switch key {
			case "version":
				current.version = value
			case "dependencies:", "optionalDependencies:":
				section = key
			}
			continue
		}
		if section != "" {
			name, value := splitYarnrcLine(line)
			current.deps[strings.Trim(name, `"`)] = value
		}
	}
	return out
}

// yarnClassicGraph walks a yarn 1 lockfile (or bun.lockb's yarn 1 print)
// from project's package.json. A dependency the lockfile does not list but
// a workspace package provides is that workspace package.
func yarnClassicGraph(data []byte, project ecosystem.Project) (*graphBuilder, error) {
	entries := parseYarnClassicEntries(data)
	members := map[string]*manifest{} // workspace package name -> manifest
	if project.WorkspaceRoot != "" || project.Lockfile != "" {
		root := filepath.Dir(project.Lockfile)
		if m, err := readManifest(filepath.Join(root, "package.json")); err == nil {
			members[m.Name] = m
			for _, path := range expandWorkspaceGlobs(root, m.workspaces().Packages) {
				if member, err := readManifest(path); err == nil && member.Name != "" {
					members[member.Name] = member
				}
			}
		}
	}
	self, err := readManifest(project.Manifest)
	if err != nil {
		return nil, err
	}
	manifestChildren := func(m *manifest) []graphChild {
		var out []graphChild
		for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
			for _, name := range m.order[section] {
				spec := m.sections[section][name]
				out = append(out, graphChild{name + "@" + spec, spec})
			}
		}
		return out
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		if entry, ok := entries[loc]; ok && entry.version != "" {
			var kids []graphChild
			for _, name := range sortedKeys(entry.deps) {
				kids = append(kids, graphChild{name + "@" + entry.deps[name], entry.deps[name]})
			}
			return entry.name, entry.version, kids, true
		}
		name, _ := splitDescriptor(loc)
		if m := members[name]; m != nil {
			local[m.Name+"@"+m.Version] = true
			return m.Name, m.Version, manifestChildren(m), true
		}
		return "", "", nil, false
	})
	b.local = local
	b.walk(manifestChildren(self))
	return b, nil
}

// berryGraph walks a yarn 2+ lockfile, whose workspace entries
// ("name@workspace:path") list each workspace's dependencies and whose
// package entries list theirs as "name: npm:range" descriptors.
func berryGraph(data []byte, lockDir, rel string) (*graphBuilder, error) {
	doc := parseYAMLite(data)
	entries := map[string]*yarnEntry{}
	var project *yarnEntry
	wsPath := rel
	if wsPath == "" {
		wsPath = "."
	}
	for _, header := range doc.keys {
		if header == "__metadata" {
			continue
		}
		node := doc.values[header]
		e := &yarnEntry{version: node.str("version"), resolution: node.str("resolution"), deps: map[string]string{}}
		e.name, _ = splitDescriptor(e.resolution)
		for _, section := range []string{"dependencies", "optionalDependencies"} {
			if deps := node.get(section); deps != nil && deps.isMap {
				for _, name := range deps.keys {
					e.deps[name] = deps.values[name].scalar
				}
			}
		}
		for _, descriptor := range strings.Split(header, ", ") {
			entries[strings.TrimSpace(descriptor)] = e
		}
		if strings.HasSuffix(e.resolution, "@workspace:"+wsPath) {
			project = e
		}
	}
	if project == nil {
		return nil, fmt.Errorf("the lockfile has no workspace %q; run yarn install", wsPath)
	}
	// Yarn 2+ writes a registry range as "npm:^1.2.0"; the edge keeps the
	// range as package.json writes it.
	children := func(e *yarnEntry) []graphChild {
		var out []graphChild
		for _, name := range sortedKeys(e.deps) {
			out = append(out, graphChild{name + "@" + e.deps[name], strings.TrimPrefix(e.deps[name], "npm:")})
		}
		return out
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		e, ok := entries[loc]
		if !ok {
			name, rng := splitDescriptor(loc)
			if e, ok = entries[name+"@npm:"+rng]; !ok {
				return "", "", nil, false
			}
		}
		version := e.version
		if _, dir, isWS := strings.Cut(e.resolution, "@workspace:"); isWS {
			if m, err := readManifest(filepath.Join(lockDir, filepath.FromSlash(dir), "package.json")); err == nil {
				version = m.Version
			}
			local[e.name+"@"+version] = true
		}
		return e.name, version, children(e), true
	})
	b.local = local
	b.walk(children(project))
	return b, nil
}

// bunGraph walks bun.lock. Its packages map is keyed by install path in
// names: "dep-b" is hoisted, "dep-a/dep-b" is dep-b nested under dep-a, and
// "app/dep-a" is dep-a nested under workspace package app. A dependency
// resolves to the nearest key from its dependent's path up to the top.
func bunGraph(data []byte, rel string) (*graphBuilder, error) {
	var doc struct {
		Workspaces map[string]struct {
			lockDeps
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"workspaces"`
		Packages map[string][]json.RawMessage `json:"packages"`
	}
	if err := json.Unmarshal(stripJSONCTrailingCommas(data), &doc); err != nil {
		return nil, err
	}
	ws, ok := doc.Workspaces[rel]
	if !ok {
		return nil, fmt.Errorf("the lockfile has no workspace %q; run bun install", rel)
	}
	resolve := func(parent []string, name string) (string, bool) {
		for k := len(parent); k >= 0; k-- {
			key := strings.Join(append(append([]string{}, parent[:k]...), name), "/")
			if _, ok := doc.Packages[key]; ok {
				return key, true
			}
		}
		return "", false
	}
	children := func(parent []string, deps lockDeps, dev bool) []graphChild {
		var out []graphChild
		for _, name := range deps.names(dev) {
			if loc, ok := resolve(parent, name); ok {
				out = append(out, graphChild{loc, deps.spec(name)})
			}
		}
		return out
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		entry := doc.Packages[loc]
		var id string
		if len(entry) == 0 || json.Unmarshal(entry[0], &id) != nil {
			return "", "", nil, false
		}
		name, version := splitDescriptor(id)
		segments := bunKeySegments(loc)
		if dir, isWS := strings.CutPrefix(version, "workspace:"); isWS {
			member, ok := doc.Workspaces[dir]
			if !ok {
				return "", "", nil, false
			}
			local[name+"@"+member.Version] = true
			return name, member.Version, children(segments, member.lockDeps, true), true
		}
		var deps lockDeps
		for _, field := range entry[1:] {
			if len(field) > 0 && field[0] == '{' {
				_ = json.Unmarshal(field, &deps)
				break
			}
		}
		return name, version, children(segments, deps, false), true
	})
	b.local = local
	var prefix []string
	if rel != "" {
		prefix = []string{ws.Name}
	}
	b.walk(children(prefix, ws.lockDeps, true))
	return b, nil
}

// bunKeySegments splits a bun.lock packages key into package names,
// keeping each scoped name whole: "@a/b/c" is ["@a/b", "c"].
func bunKeySegments(key string) []string {
	parts := strings.Split(key, "/")
	var out []string
	for i := 0; i < len(parts); i++ {
		if strings.HasPrefix(parts[i], "@") && i+1 < len(parts) {
			out = append(out, parts[i]+"/"+parts[i+1])
			i++
			continue
		}
		out = append(out, parts[i])
	}
	return out
}
