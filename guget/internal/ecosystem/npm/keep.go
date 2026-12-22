package npm

import (
	"maps"
	"os"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// An estimate that starts from a lockfile keeps what the lockfile has.
// The resolver does not repeat every choice the package manager made: it
// has one copy of each version for the whole workspace, where a lockfile
// can have several, each with peers of its own. So it resolves twice, what
// the lockfile says was declared and what is declared now, and only where
// the two differ does the lockfile's graph change.

// tree is a graph by package rather than by position.
type tree struct {
	r    *resolver
	root string
	pkgs map[string]*treePkg
}

// treePkg is one package, or a project of the workspace, and what it
// depends on: each package by its name, and in that by its key.
type treePkg struct {
	name, version, source string
	deps                  map[string]map[string]string // to the range
}

// linkKey is the key of the project of manifest.
func linkKey(manifest string) string { return "link:" + manifest }

func (p *treePkg) dep(name, key, spec string) {
	if p.deps[name] == nil {
		p.deps[name] = map[string]string{}
	}
	if _, twice := p.deps[name][key]; !twice {
		p.deps[name][key] = spec
	}
}

// newTree is what r resolved, from root.
func newTree(r *resolver, root *resolved) *tree {
	key := func(n *resolved) string {
		if n.project != nil {
			return linkKey(n.project.project.Manifest)
		}
		return n.name + "@" + n.version
	}
	t := &tree{r: r, root: key(root), pkgs: map[string]*treePkg{}}
	for _, n := range slices.Concat(slices.Collect(maps.Values(r.nodes)), []*resolved{root}) {
		p := &treePkg{name: n.name, version: n.version, deps: map[string]map[string]string{}}
		if n.project == nil {
			p.source = n.source
		}
		for _, d := range n.deps {
			p.dep(d.to.name, key(d.to), d.spec)
		}
		t.pkgs[key(n)] = p
	}
	return t
}

// before resolves what the lockfile says projects declared when it was
// written.
func (r *resolver) before(self *member, projects []*member) (*resolver, *resolved, bool) {
	b := &resolver{a: r.a, ctx: r.ctx, cfg: r.cfg, tool: r.tool, lockDir: r.lockDir, single: r.single, members: r.members,
		also: map[string][]string{}, past: true, lookups: r.lookups}
	b.locked = readLocked(self.project, projects, r.tool, true)
	if b.locked.overrides != nil {
		tool := r.tool
		for _, key := range slices.Sorted(maps.Keys(b.locked.overrides)) {
			b.rules = appendRule(b.rules, tool, key, b.locked.overrides[key])
		}
		b.locked.loosen(b.rules)
	}
	root, err := b.settle(self, projects)
	return b, root, err == nil
}

// lockedTrees are the lockfile's graph of project, and of every project
// that shares it.
func (r *resolver) lockedTrees(project ecosystem.Project) (own, all *tree) {
	read := func(g []ecosystem.GraphNode, local map[string]bool) *tree {
		t := &tree{r: r, root: linkKey(project.Manifest), pkgs: map[string]*treePkg{}}
		key := func(n ecosystem.GraphNode) string {
			id := n.Name + "@" + n.Version
			if m := r.members[n.Name]; local[id] && m != nil {
				return linkKey(m.project.Manifest)
			}
			return id
		}
		root := &treePkg{deps: map[string]map[string]string{}}
		t.pkgs[t.root] = root
		for _, n := range g {
			p := t.pkgs[key(n)]
			if p == nil {
				p = &treePkg{name: n.Name, version: n.Version, deps: map[string]map[string]string{}}
				t.pkgs[key(n)] = p
			}
			if _, err := npmsemver.Parse(n.Version); err == nil && !local[n.Name+"@"+n.Version] {
				p.source = r.cfg.registryFor(n.Name)
			}
			for _, e := range n.Requires {
				p.dep(g[e.Node].Name, key(g[e.Node]), e.Spec)
			}
			if n.Direct {
				root.dep(n.Name, key(n), "")
			}
		}
		return t
	}
	all = read(r.locked.nodes, r.locked.local)
	delete(all.pkgs, all.root) // direct dependencies of any project
	own = &tree{root: linkKey(project.Manifest), pkgs: map[string]*treePkg{}}
	if data, err := os.ReadFile(project.Lockfile); err == nil {
		if b, err := lockfileGraph(data, project); err == nil {
			own = read(b.graph.Nodes, b.local)
		}
	}
	return own, all
}

// over lays what changed from before to t over what the lockfile has. bun
// also mends a dependency its lockfile has out of range.
func (t *tree) over(before *tree, own, all *tree) *tree {
	out := &tree{r: t.r, root: t.root, pkgs: map[string]*treePkg{}}
	for _, from := range []*tree{all, own} {
		maps.Copy(out.pkgs, from.pkgs)
	}
	for key, now := range t.pkgs {
		locked := out.pkgs[key]
		if locked == nil {
			out.pkgs[key] = now
			continue
		}
		was := before.pkgs[key]
		if was == nil {
			if key == t.root {
				out.pkgs[key] = now
			}
			continue
		}
		p := *locked
		p.name, p.version = now.name, now.version
		p.deps = maps.Clone(locked.deps)
		for name, to := range now.deps {
			if !sameKeys(to, was.deps[name]) || t.r.tool == flavorBun && out.unmet(locked.deps[name]) && !t.unmet(to) {
				p.deps[name] = to
			}
		}
		for name := range was.deps {
			if now.deps[name] == nil {
				delete(p.deps, name)
			}
		}
		out.pkgs[key] = &p
	}
	out.dropPeers(own)
	return out
}

// unmet reports whether one of to is a version its range does not allow.
func (t *tree) unmet(to map[string]string) bool {
	for key, spec := range to {
		p := t.pkgs[key]
		if p == nil || spec == "" {
			continue
		}
		s, ok := parseYarnSpec(p.name, spec)
		if !ok || s.name != p.name {
			continue
		}
		if _, err := npmsemver.ParseRangeLoose(s.rng); err == nil && !satisfiesRange(s.rng, p.version) {
			return true
		}
	}
	return false
}

// dropPeers drops the optional peers that were there because something
// else needed them and nothing does any more. bun keeps them.
func (t *tree) dropPeers(own *tree) {
	if t.r.tool == flavorBun {
		return
	}
	soft := map[string]map[string]bool{} // by package, the optional peers
	for i, needs := range t.r.locked.needs {
		n := t.r.locked.nodes[i]
		for _, d := range needs {
			if d.peer && d.optional && d.to >= 0 {
				key := n.Name + "@" + n.Version
				if soft[key] == nil {
					soft[key] = map[string]bool{}
				}
				soft[key][t.r.locked.nodes[d.to].Name] = true
			}
		}
	}
	if len(soft) == 0 {
		return
	}
	firm := func(t *tree) map[string]bool {
		seen := map[string]bool{t.root: true}
		for queue := []string{t.root}; len(queue) > 0; queue = queue[1:] {
			p := t.pkgs[queue[0]]
			if p == nil {
				continue
			}
			for name, to := range p.deps {
				if soft[queue[0]][name] {
					continue
				}
				for key := range to {
					if !seen[key] {
						seen[key] = true
						queue = append(queue, key)
					}
				}
			}
		}
		return seen
	}
	had := func(seen map[string]bool, t *tree, name string) bool {
		for key := range seen {
			if p := t.pkgs[key]; p != nil && p.name == name {
				return true
			}
		}
		return false
	}
	before, now := firm(own), firm(t)
	for key, names := range soft {
		p := t.pkgs[key]
		if p == nil {
			continue
		}
		for name := range names {
			for to := range p.deps[name] {
				// npm installs an optional peer when another version of it
				// is in the way, which it no longer is.
				if before[to] && !now[to] || !before[to] && had(before, own, name) && !had(now, t, name) {
					kept := *p
					kept.deps = maps.Clone(p.deps)
					delete(kept.deps, name)
					t.pkgs[key], p = &kept, &kept
					break
				}
			}
		}
	}
}

func sameKeys(a, b map[string]string) bool {
	return maps.EqualFunc(a, b, func(string, string) bool { return true })
}

// graph is what the root reaches.
func (t *tree) graph() ecosystem.Graph {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{}, From: "package.json and package metadata", Approximate: true}
	at := map[string]int{}
	var order []string
	reach := func(key string) int {
		i, seen := at[key]
		if !seen {
			i = len(order)
			at[key] = i
			order = append(order, key)
		}
		return i
	}
	root := t.pkgs[t.root]
	for _, name := range slices.Sorted(maps.Keys(root.deps)) {
		for _, key := range slices.Sorted(maps.Keys(root.deps[name])) {
			reach(key)
		}
	}
	direct := len(order)
	failed := map[string]error{}
	for i := 0; i < len(order); i++ {
		p := t.pkgs[order[i]]
		if err := t.r.failed[p.name]; err != nil && (p.version == "" || t.r.locked.at(p.name, p.version) < 0) {
			failed[p.name] = err
		}
		out := ecosystem.GraphNode{Name: p.name, Version: p.version, Source: p.source, Direct: i < direct}
		for _, name := range slices.Sorted(maps.Keys(p.deps)) {
			for _, key := range slices.Sorted(maps.Keys(p.deps[name])) {
				if key != order[i] {
					out.Requires = append(out.Requires, ecosystem.Edge{Node: reach(key), Spec: p.deps[name][key]})
				}
			}
		}
		ecosystem.SortEdges(out.Requires)
		g.Nodes = append(g.Nodes, out)
	}
	g.Incomplete = ecosystem.Incompletion(failed)
	return g
}
