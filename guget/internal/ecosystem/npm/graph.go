package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Graph is project's resolved dependency graph, read from its lockfile:
// package-lock.json (versions 2 and 3), pnpm-lock.yaml (versions 6 and
// later), yarn.lock (yarn 1 and yarn 2+), bun.lock, or bun.lockb, which
// guget decodes itself into what bun prints as a yarn 1 lockfile. It
// follows each package's dependencies, optional dependencies, and peers
// the way the lockfile resolved them, and includes the workspace packages
// the project links to, with their dependencies. A package installed at
// several places with the same version is one node.
//
// Without a lockfile guget reads a graph from, or with one the project or
// a package it links to has outgrown (Project.LockOutdated), it is guget's
// estimate (estimateGraph). When the registries cannot give one, the
// outdated lockfile's graph stands, with Outdated saying so.
func (a *Adapter) Graph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	if project.Lockfile == "" {
		return a.estimateGraph(ctx, project)
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	b, err := lockfileGraph(data, project)
	var unread *unreadLockError
	outdated := project.LockOutdated
	if err == nil && outdated == "" {
		if outdated = a.linkOutdated(b, filepath.Dir(project.Lockfile)); outdated == "" {
			why := ""
			if b.missing != "" {
				why = "it lacks " + b.missing
			} else if project.Tool == flavorNPM {
				why = unmetRule(b, depRules(filepath.Dir(project.Lockfile), flavorNPM))
			}
			if why != "" {
				outdated = lockIsOutdated(project.Lockfile, why)
			}
		}
	}
	if outdated == "" && err == nil {
		return a.sourced(project, b), nil
	}
	if outdated != "" || errors.As(err, &unread) {
		g, estimateErr := a.estimateGraph(ctx, project)
		if estimateErr == nil || ctx.Err() != nil {
			return g, estimateErr
		}
		if err == nil {
			g = a.sourced(project, b)
			g.Outdated = fmt.Sprintf("%s; guget cannot resolve it: %v", outdated, estimateErr)
			return g, nil
		}
		err = estimateErr
	}
	return ecosystem.Graph{}, fmt.Errorf("%s: %w", project.Lockfile, err)
}

// unmetRule is a dependency in b, read from a package-lock.json, that an
// override now gives another version. npm records no overrides, and
// Load checks only the plain ones. One for packages further below than its
// parent's own is passed over: npm does not always apply it.
func unmetRule(b *graphBuilder, rules []depRule) string {
	if len(rules) == 0 {
		return ""
	}
	nodes := b.graph.Nodes
	for _, n := range nodes {
		for _, e := range n.Requires {
			to := nodes[e.Node]
			spec, ok := ruleFor(rules, n.Name, n.Version, to.Name, e.Spec, nil)
			if !ok || b.local[to.Name+"@"+to.Version] {
				continue
			}
			if s, ok := parseYarnSpec(to.Name, spec); ok && s.name == to.Name && !satisfiesRange(s.rng, to.Version) {
				if _, err := npmsemver.ParseRangeLoose(s.rng); err == nil {
					return "it has " + to.Name + " " + to.Version + " for " + n.Name + ", overridden to " + spec
				}
			}
		}
	}
	return ""
}

// linkOutdated is why the lockfile no longer fits a workspace package the
// graph links to, or "".
func (a *Adapter) linkOutdated(b *graphBuilder, lockDir string) string {
	for key := range b.local {
		name := key[:strings.LastIndex(key, "@")]
		if m, ok := a.memberNamed(name, lockDir); ok && m.project.LockOutdated != "" {
			return m.project.LockOutdated
		}
	}
	return ""
}

// unreadLockError reports a lockfile whose format guget reads no graph
// from, or that does not list the project yet.
type unreadLockError struct{ why string }

func (e *unreadLockError) Error() string { return e.why }

func unread(format string, args ...any) error { return &unreadLockError{fmt.Sprintf(format, args...)} }

// projectDir is project's folder below its lockfile's, "" for the same.
func projectDir(project ecosystem.Project) string {
	rel, err := filepath.Rel(filepath.Dir(project.Lockfile), filepath.Dir(project.Manifest))
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

// lockfileGraph reads project's graph from data, its lockfile's content.
func lockfileGraph(data []byte, project ecosystem.Project) (*graphBuilder, error) {
	r, err := openLockGraph(data, project)
	if err != nil {
		return nil, err
	}
	direct, err := r.roots(project)
	if err != nil {
		return nil, err
	}
	r.walk(direct)
	return r.graphBuilder, nil
}

// lockReader reads graphs from one lockfile: roots are the direct
// dependencies of one of its projects, to walk from.
type lockReader struct {
	*graphBuilder
	roots func(project ecosystem.Project) ([]graphChild, error)
}

// openLockGraph parses data, the content of project's lockfile.
func openLockGraph(data []byte, project ecosystem.Project) (*lockReader, error) {
	return openLockGraphWith(data, project, readManifest)
}

// openLockGraphWith is openLockGraph with project's package.json, where the
// lockfile leaves the declarations to it, as manifestOf reads it.
func openLockGraphWith(data []byte, project ecosystem.Project, manifestOf func(string) (*manifest, error)) (*lockReader, error) {
	lockDir := filepath.Dir(project.Lockfile)
	switch base := filepath.Base(project.Lockfile); base {
	case "package-lock.json", "npm-shrinkwrap.json":
		return packageLockGraph(data)
	case "pnpm-lock.yaml":
		return pnpmGraph(data, lockDir)
	case "yarn.lock":
		if isYarnBerryLock(project.Lockfile) {
			return berryGraph(data, lockDir)
		}
		return yarnClassicGraph(parseYarnClassicEntries(data), lockDir, flavorYarn, manifestOf)
	case "bun.lock":
		return bunGraph(data)
	case "bun.lockb":
		l, err := parseBunLockb(data)
		if err != nil {
			return nil, err
		}
		return yarnClassicGraph(l.yarnEntries(), lockDir, flavorBun, manifestOf)
	case "deno.lock":
		return denoGraph(data, lockDir)
	default:
		return nil, unread("guget does not read a dependency graph from %s", base)
	}
}

// sourced is b's graph with each package from a registry given the Source
// Load would give its declaration: the registry its scope routes to. A
// workspace package linked in has none, so its name is never sent
// anywhere.
func (a *Adapter) sourced(project ecosystem.Project, b *graphBuilder) ecosystem.Graph {
	graph := b.graph
	graph.From = filepath.Base(project.Lockfile)
	cfg := a.client.projectConfig(project)
	for i, node := range graph.Nodes {
		if b.local[node.Name+"@"+node.Version] {
			continue
		}
		if _, err := npmsemver.Parse(node.Version); err == nil {
			graph.Nodes[i].Source = cfg.registryFor(node.Name)
		}
	}
	return graph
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
	// missing is a dependency, "name range", the lockfile should list and
	// does not: it was written for other declarations.
	missing string
	// needs, when set, collects what each node asks for. Of a package at
	// several places, each has a say.
	needs map[int][]need
	// peers are the ranges a lockfile records apart from the dependencies, by
	// name@version: yarn 4's. Nil when it does not.
	peers map[string]map[string]string
	// hoisted is the location of the copy of a name every project reaches.
	hoisted func(name string) string
}

// graphChild is one dependency of a location: where it resolves, and the
// range the dependent declares for it when the lockfile records one.
type graphChild struct {
	loc, spec string
	// name is the dependent's name for it, and peer and optional how it
	// asks, for need. An optional peer nothing installed has no loc.
	name           string
	peer, optional bool
}

// need is what a locked package asks for: the range it declares, or ""
// when the lockfile does not record it, and the node that serves it, or
// -1.
type need struct {
	graphChild
	to int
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
func (b *graphBuilder) walk(direct []graphChild) []need {
	var roots []need
	note := func(parent int, c graphChild, to int) {
		if b.needs == nil {
			return
		}
		if parent < 0 {
			roots = append(roots, need{c, to})
		} else if !slices.ContainsFunc(b.needs[parent], func(n need) bool { return n.name == c.name && (n.to == to || to < 0) }) {
			b.needs[parent] = append(b.needs[parent], need{c, to})
		}
	}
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
		if it.loc == "" {
			note(it.parent, it.graphChild, -1)
			continue
		}
		idx, expanded := b.seen[it.loc]
		var children []graphChild
		if !expanded {
			name, version, kids, ok := b.expand(it.loc)
			if !ok {
				note(it.parent, it.graphChild, -1)
				continue
			}
			idx = b.node(name, version)
			b.seen[it.loc] = idx
			children = kids
		}
		note(it.parent, it.graphChild, idx)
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
	return roots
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
	PeerDependenciesMeta map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
	OptionalPeers []string `json:"optionalPeers"` // bun's form of the above
}

// child is the dependency on name, resolved at loc.
func (d lockDeps) child(name, loc string) graphChild {
	c := graphChild{loc: loc, spec: d.spec(name), name: name}
	_, c.optional = d.OptionalDependencies[name]
	_, plain := d.Dependencies[name]
	_, dev := d.DevDependencies[name]
	if _, peer := d.PeerDependencies[name]; peer && !plain && !dev && !c.optional {
		c.peer, c.optional = true, d.PeerDependenciesMeta[name].Optional || slices.Contains(d.OptionalPeers, name)
	}
	return c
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
func packageLockGraph(data []byte) (*lockReader, error) {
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
		return nil, unread("package-lock.json version %d has no packages map; run npm install to upgrade it", doc.LockfileVersion)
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
			loc, _ := resolve(from, name)
			out = append(out, deps.child(name, loc))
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
	b.hoisted = func(name string) string { return "node_modules/" + name }
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		rel := projectDir(p)
		project, ok := doc.Packages[rel]
		if !ok {
			return nil, unread("the lockfile has no entry for %q; run npm install", rel)
		}
		return children(rel, project.lockDeps, true), nil
	}}, nil
}

// pnpmGraph walks pnpm-lock.yaml: the project's importer lists its direct
// dependencies with resolved versions; snapshots (version 9) or packages
// (version 6) list each package's dependencies by version, peers included
// in the key. A link: version points at another importer.
func pnpmGraph(data []byte, lockDir string) (*lockReader, error) {
	doc := parseYAMLite(data)
	importers := pnpmImporters(doc)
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
				out = append(out, graphChild{loc: childLoc(dir, name, entry.str("version")), spec: entry.str("specifier"), name: name, optional: section == "optionalDependencies"})
			}
		}
		return out
	}
	// Snapshots record each package's dependencies by resolved version
	// only, so their edges carry no spec, but for the peers packages
	// lists.
	peersOf := func(base string) (ranges *yamlNode, optional func(name string) bool) {
		entry := doc.get("packages", base)
		if entry == nil {
			return &yamlNode{}, nil
		}
		return cmp.Or(entry.get("peerDependencies"), &yamlNode{}), func(name string) bool {
			meta := entry.get("peerDependenciesMeta", name)
			return meta != nil && meta.str("optional") == "true"
		}
	}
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
		peers, optionalPeer := peersOf(base)
		met := map[string]bool{}
		if snap := snapshot(loc); snap != nil {
			for _, section := range []string{"dependencies", "optionalDependencies"} {
				deps := snap.get(section)
				if deps == nil || !deps.isMap {
					continue
				}
				for _, name := range deps.keys {
					c := graphChild{loc: childLoc("", name, deps.values[name].scalar), name: name, optional: section == "optionalDependencies"}
					if peers.get(name) != nil {
						met[name] = true
						c.peer, c.optional, c.spec = true, optionalPeer(name), peers.str(name)
					}
					kids = append(kids, c)
				}
			}
		}
		for _, name := range peers.keys {
			if !met[name] {
				kids = append(kids, graphChild{spec: peers.str(name), name: name, peer: true, optional: optionalPeer(name)})
			}
		}
		return strings.TrimPrefix(base[:at], "/"), base[at+1:], kids, true
	})
	b.local = local
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		rel := projectDir(p)
		key := cmp.Or(rel, ".")
		if importers.get(key) == nil {
			return nil, unread("the lockfile has no importer %q; run pnpm install", key)
		}
		return importerChildren(rel, importers.get(key)), nil
	}}, nil
}

// yarnEntry is one resolution in a yarn.lock.
type yarnEntry struct {
	name, version, resolution string
	deps                      map[string]string // name -> range, dependencies and optionalDependencies
	optional                  map[string]bool   // those of optionalDependencies
	peers                     map[string]string // yarn 4's alone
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
			current = &yarnEntry{deps: map[string]string{}, optional: map[string]bool{}}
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
			name = strings.Trim(name, `"`)
			current.deps[name] = value
			if section == "optionalDependencies:" {
				current.optional[name] = true
			}
		}
	}
	return out
}

// yarnClassicGraph walks a yarn 1 lockfile's entries (or those of a
// bun.lockb, as bun prints it in yarn 1's format) from project's
// package.json. A dependency the lockfile does not list but a workspace
// package provides is that workspace package.
func yarnClassicGraph(entries map[string]*yarnEntry, lockDir, tool string, manifestOf func(string) (*manifest, error)) (*lockReader, error) {
	members, workspaces := workspaceManifests(lockDir)
	look := &yarnLookup{entries: entries, rules: depRules(lockDir, tool), names: map[string]string{}}
	look.index()
	manifestChildren := func(m *manifest) []graphChild {
		var out []graphChild
		unlisted := workspaces && m.Version == "" // yarn 1 passes over it
		for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
			for _, name := range m.order[section] {
				spec := m.sections[section][name]
				loc := name + "@" + spec
				if members[name] == nil {
					// yarn 1 gives the dependencies of a project without
					// workspaces no resolution.
					loc = look.loc(m.Name, m.Version, name, spec, workspaces, section == "optionalDependencies" || unlisted)
				}
				out = append(out, graphChild{loc: loc, spec: spec, name: name, optional: section == "optionalDependencies"})
			}
		}
		return out
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(loc string) (string, string, []graphChild, bool) {
		if entry, ok := entries[loc]; ok && entry.version != "" {
			var kids []graphChild
			for _, name := range sortedKeys(entry.deps) {
				kids = append(kids, graphChild{loc: look.loc(entry.name, entry.version, name, entry.deps[name], true, entry.optional[name]), spec: entry.deps[name], name: name, optional: entry.optional[name]})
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
	look.missing = &b.missing
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		self, err := manifestOf(p.Manifest)
		if err != nil {
			return nil, err
		}
		return manifestChildren(self), nil
	}}, nil
}

// workspaceManifests are the packages of the workspace at root by name,
// the root's own included, and whether it declares workspaces.
func workspaceManifests(root string) (members map[string]*manifest, workspaces bool) {
	members = map[string]*manifest{}
	m, err := readManifest(filepath.Join(root, "package.json"))
	if err != nil {
		return members, false
	}
	members[m.Name] = m
	globs := m.workspaces().Packages
	for _, path := range expandWorkspaceGlobs(root, globs) {
		if member, err := readManifest(path); err == nil && member.Name != "" {
			members[member.Name] = member
		}
	}
	return members, len(globs) > 0
}

// yarnLookup finds the entry a dependency resolves to in a yarn lockfile,
// which keys entries by name and range: the range the workspace's
// resolutions give it, or its own.
type yarnLookup struct {
	entries map[string]*yarnEntry
	rules   []depRule
	names   map[string]string // name -> its one descriptor, "" for several
	missing *string           // the first dependency without an entry
}

func (l *yarnLookup) index() {
	of := map[string]*yarnEntry{}
	for _, descriptor := range slices.Sorted(maps.Keys(l.entries)) {
		name, _ := splitDescriptor(descriptor)
		if e, ok := of[name]; ok {
			if e != l.entries[descriptor] {
				l.names[name] = ""
			}
			continue
		}
		of[name], l.names[name] = l.entries[descriptor], descriptor
	}
}

// loc is the descriptor of name for the dependent parent at version, which
// asks for spec. One the lockfile does not have falls back to the only
// entry of name, and is noted as missing.
func (l *yarnLookup) loc(parent, version, name, spec string, resolutions, optional bool) string {
	want := spec
	if rule, ok := ruleFor(l.rules, parent, version, name, spec, nil); ok && resolutions {
		want = rule
	}
	if descriptor := yarnDescriptor(l.entries, name, want); descriptor != "" {
		return descriptor
	}
	if s, ok := parseYarnSpec(name, strings.TrimPrefix(want, "npm:")); ok && !optional && *l.missing == "" && s.rng != "" {
		*l.missing = name + " " + strings.TrimPrefix(want, "npm:")
	}
	if l.entries[name+"@"+spec] != nil {
		return name + "@" + spec
	}
	return cmp.Or(l.names[name], name+"@"+want)
}

// yarnDescriptor is the key of name's entry for spec, or "". Yarn 2+
// writes a registry range as "npm:^1.0.0".
func yarnDescriptor(entries map[string]*yarnEntry, name, spec string) string {
	for _, descriptor := range []string{name + "@" + spec, name + "@npm:" + spec} {
		if entries[descriptor] != nil {
			return descriptor
		}
	}
	// A folder, a file and a patch are keyed with the project that asks for
	// them too: "a@file:./a::locator=...".
	if scheme, _, ok := strings.Cut(spec, ":"); ok && scheme != "npm" && entries != nil {
		found := ""
		for key := range entries {
			if strings.HasPrefix(key, name+"@"+spec+"::") && (found == "" || key < found) {
				found = key
			}
		}
		return found
	}
	return ""
}

// parseBerryEntries reads a yarn 2+ lockfile into its entries, keyed by
// every descriptor that resolved to them.
func parseBerryEntries(data []byte) map[string]*yarnEntry {
	doc := parseYAMLite(data)
	entries := map[string]*yarnEntry{}
	for _, header := range doc.keys {
		if header == "__metadata" {
			continue
		}
		node := doc.values[header]
		e := &yarnEntry{version: node.str("version"), resolution: node.str("resolution"), deps: map[string]string{}, optional: map[string]bool{}}
		e.name, _ = splitDescriptor(e.resolution)
		for _, section := range []string{"dependencies", "optionalDependencies"} {
			if deps := node.get(section); deps != nil && deps.isMap {
				for _, name := range deps.keys {
					e.deps[name] = deps.values[name].scalar
				}
			}
		}
		if peers := node.get("peerDependencies"); peers != nil && peers.isMap {
			e.peers = map[string]string{}
			for _, name := range peers.keys {
				e.peers[name] = strings.TrimPrefix(peers.values[name].scalar, "npm:")
			}
		}
		if meta := node.get("dependenciesMeta"); meta != nil && meta.isMap {
			for _, name := range meta.keys {
				e.optional[name] = meta.values[name].str("optional") == "true"
			}
		}
		for _, descriptor := range strings.Split(header, ", ") {
			entries[strings.TrimSpace(descriptor)] = e
		}
	}
	return entries
}

// berryGraph walks a yarn 2+ lockfile, whose workspace entries
// ("name@workspace:path") list each workspace's dependencies and whose
// package entries list theirs as "name: npm:range" descriptors.
func berryGraph(data []byte, lockDir string) (*lockReader, error) {
	entries := parseBerryEntries(data)
	// Yarn 2+ writes a registry range as "npm:^1.2.0"; the edge keeps the
	// range as package.json writes it.
	look := &yarnLookup{entries: entries, rules: depRules(lockDir, flavorYarnBerry), names: map[string]string{}}
	look.index()
	yarnrc, _ := yarnrcAt(map[string]*yamlNode{}, filepath.Join(lockDir, ".yarnrc.yml"), nil)
	children := func(e *yarnEntry) []graphChild {
		var out []graphChild
		for _, name := range sortedKeys(e.deps) {
			spec := e.deps[name]
			if catalog, ok := strings.CutPrefix(spec, "catalog:"); ok {
				if node := yamlCatalogEntry(yarnrc, catalog, name); node != nil {
					spec = "npm:" + strings.TrimPrefix(node.scalar, "npm:")
				}
			}
			out = append(out, graphChild{loc: look.loc(e.name, e.version, name, spec, true, e.optional[name]), spec: strings.TrimPrefix(spec, "npm:"), name: name, optional: e.optional[name]})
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
	b.local, b.peers = local, map[string]map[string]string{}
	for _, e := range entries {
		b.peers[e.name+"@"+e.version] = e.peers
	}
	look.missing = &b.missing
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		wsPath := cmp.Or(projectDir(p), ".")
		for _, e := range entries {
			if strings.HasSuffix(e.resolution, "@workspace:"+wsPath) {
				return children(e), nil
			}
		}
		return nil, unread("the lockfile has no workspace %q; run yarn install", wsPath)
	}}, nil
}

// denoGraph walks deno.lock (version 4 and later) from project's
// declarations, which its specifiers map gives a version each. Its npm map
// lists each package's dependencies by name, with the version when the
// lockfile has several, and by "alias@npm:name@version".
func denoGraph(data []byte, lockDir string) (*lockReader, error) {
	var doc struct {
		Version    string            `json:"version"`
		Specifiers map[string]string `json:"specifiers"`
		NPM        map[string]struct {
			Dependencies         []string `json:"dependencies"`
			OptionalDependencies []string `json:"optionalDependencies"`
			OptionalPeers        []string `json:"optionalPeers"`
		} `json:"npm"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, unread("deno.lock: %v", err)
	}
	if doc.Version != "4" && doc.Version != "5" {
		return nil, unread("guget reads no dependency graph from deno.lock version %s", doc.Version)
	}
	only := map[string]string{} // name -> id, for a package at one version
	for id := range doc.NPM {
		name, _ := splitDescriptor(id)
		if _, several := only[name]; several {
			only[name] = ""
			continue
		}
		only[name] = id
	}
	lock := &denoLock{specifiers: doc.Specifiers}
	members, _ := workspaceManifests(lockDir)
	_, others := denoWorkspace(lockDir)
	for _, path := range others {
		if m, err := readManifest(path); err == nil && m.Name != "" {
			members[m.Name] = m
		}
	}
	declared := func(name, spec string) (graphChild, bool) {
		if members[name] != nil {
			return graphChild{loc: "workspace:" + name, spec: spec, name: name}, true
		}
		s, ok := parseYarnSpec(name, spec)
		version := lock.locked(name, spec)
		return graphChild{loc: s.name + "@" + version, spec: spec, name: name}, ok && version != ""
	}
	local := map[string]bool{}
	b := newGraphBuilder(func(id string) (string, string, []graphChild, bool) {
		if name, ok := strings.CutPrefix(id, "workspace:"); ok {
			m := members[name]
			local[m.Name+"@"+m.Version] = true
			var kids []graphChild
			for _, section := range dependencySections {
				for _, dep := range m.order[section] {
					if c, ok := declared(dep, m.sections[section][dep]); ok {
						kids = append(kids, c)
					}
				}
			}
			return m.Name, m.Version, kids, true
		}
		p, ok := doc.NPM[id]
		if !ok {
			return "", "", nil, false
		}
		var kids []graphChild
		for i, list := range [][]string{p.Dependencies, p.OptionalDependencies, p.OptionalPeers} {
			for _, dep := range list {
				c := graphChild{optional: i > 0, peer: i == 2}
				if alias, target, ok := strings.Cut(dep, "@npm:"); ok && alias != "" {
					dep = target
				}
				c.name, c.loc = dep, dep
				if name, version := splitDescriptor(dep); version == "" {
					c.loc = only[dep]
				} else {
					c.name = name
				}
				kids = append(kids, c)
			}
		}
		name, version := splitDescriptor(id)
		return name, denoBase(version), kids, true
	})
	b.local = local
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		var direct []graphChild
		for _, d := range p.Dependencies {
			if c, ok := declared(d.Name, d.EffectiveSpec); ok {
				direct = append(direct, c)
			}
		}
		return direct, nil
	}}, nil
}

// bunGraph walks bun.lock. Its packages map is keyed by install path in
// names: "dep-b" is hoisted, "dep-a/dep-b" is dep-b nested under dep-a, and
// "app/dep-a" is dep-a nested under workspace package app. A dependency
// resolves to the nearest key from its dependent's path up to the top.
func bunGraph(data []byte) (*lockReader, error) {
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
			loc, _ := resolve(parent, name)
			out = append(out, deps.child(name, loc))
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
	b.hoisted = func(name string) string { return name }
	return &lockReader{b, func(p ecosystem.Project) ([]graphChild, error) {
		rel := projectDir(p)
		ws, ok := doc.Workspaces[rel]
		if !ok {
			return nil, unread("the lockfile has no workspace %q; run bun install", rel)
		}
		var prefix []string
		if rel != "" {
			prefix = []string{ws.Name}
		}
		return children(prefix, ws.lockDeps, true), nil
	}}, nil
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
