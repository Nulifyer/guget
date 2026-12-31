package bunlock

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// npmRegistry is the registry bun writes as "" in a package's entry.
const npmRegistry = "https://registry.npmjs.org"

// Input is a bun.lock and the manifests it should follow.
type Input struct {
	Lock []byte
	// Root is the package.json beside the lockfile.
	Root []byte
	// Members are the package.json of each workspace the lockfile lists,
	// by its path (Members).
	Members map[string][]byte
	// Pins are the versions the edit meant to reach, for Held.
	Pins map[string]string
	// Picks are the versions the user picked, by workspace path and name:
	// the lockfile is what bun add NAME@VERSION there writes, but for the
	// range, which is package.json's own.
	Picks map[string]map[string]string
	// Release is the bun release to write as, "1.3" or "1.4" (also 1.5);
	// empty takes it from package.json's packageManager or the lockfile.
	Release string
	// rehoist hoists and writes the lockfile even when the manifests
	// did not change it, to check the hoister against bun's own output.
	rehoist bool
}

// release is a bun line whose resolver and writer the builder follows.
type release int

const (
	// bun13 is bun 1.3: no dedupe of new packages, no redirect of edges
	// shared with a moved direct dependency, latest even when deprecated,
	// and no hasInstallScript or libc in a package's entry.
	bun13 release = iota
	// bun14 is bun 1.4 and later 1.x.
	bun14
)

// Result is the lockfile bun would write.
type Result struct {
	Lockfile []byte
	Changed  bool
	// Held lists pins the lockfile does not reach: "name stays at version
	// in bun.lock: why", or "goes to" when the version is new there.
	Held []string
}

// Members lists the workspace paths a bun.lock records.
func Members(lock []byte) ([]string, error) {
	l, err := Parse(lock)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, w := range l.Workspaces {
		if w.Path != "" {
			out = append(out, w.Path)
		}
	}
	return out, nil
}

// join adds the workspaces of members that bun.lock does not list, without
// their dependencies yet, and reports whether there were any.
func (l *Lockfile) join(members map[string][]byte) (bool, error) {
	joined := false
	for _, path := range slices.Sorted(maps.Keys(members)) {
		if slices.ContainsFunc(l.Workspaces, func(w *WorkspaceEntry) bool { return w.Path == path }) {
			continue
		}
		m, err := arbor.ParseObject(members[path])
		if err != nil {
			return false, fmt.Errorf("%s/package.json: %w", path, err)
		}
		name := m.String("name")
		if name == "" || l.Packages[name] != nil || m.Has("bin") {
			return false, unsupported("bun.lock does not list workspace %s", path)
		}
		l.Workspaces = append(l.Workspaces, &WorkspaceEntry{Path: path, Name: name, Version: m.String("version")})
		l.Packages[name] = &Package{Name: name, Version: path, Workspace: true}
		l.Keys = append(l.Keys, name)
		joined = true
	}
	if joined {
		slices.SortFunc(l.Workspaces, func(a, b *WorkspaceEntry) int { return strings.Compare(a.Path, b.Path) })
	}
	return joined, nil
}

// node is one package of bun's graph: the root, a workspace, or a
// registry package at a version.
type node struct {
	pkg  *Package // nil for the root
	ws   *WorkspaceEntry
	deps []Dep
	res  []*node
	// optRes are the packages bun.lock's path walk gives an optional
	// peer, which res leaves out, by dependency index.
	optRes map[int]*node
	// optLast is the walk from the package's last key that finds one,
	// which bun 1.3 binds an optional peer to.
	optLast map[int]*node
	// optOut is a walk from one of its keys that ends out of range, which
	// bun 1.4 prefers to the others.
	optOut map[int]*node
	// optTwo marks an optional peer that has two of those.
	optTwo map[int]bool
	// optMiss marks an optional peer that the walk from a key misses.
	optMiss map[int]bool
	// forPeer marks a new package installed for a peer, or that one so
	// installed brought.
	forPeer bool
	// by is the package or project that brought a new package first.
	by *node
	// split marks peers whose path walk differs from key to key; bun
	// keeps one binding for them (bindPeers).
	split map[int]bool
	// last is what the walk from the package's last key gives a split
	// peer, which bun 1.3 keeps.
	last   map[int]*node
	loaded bool
	semver npmsemver.Version
}

func (n *node) name() string {
	if n.pkg == nil {
		return ""
	}
	return n.pkg.Name
}

type graph struct {
	root    *node
	byID    map[string]*node
	byName  map[string][]*node // registry packages, highest version first
	members map[string]*node   // by workspace path
	reg     Registry
	docs    map[string]*Packument
	rel     release
	// overrides are package.json's overrides, name to range.
	overrides map[string]string
	// appended counts the packages resolved in this build.
	appended []*node
	// held are the packages a dependency other than a weak peer reached
	// as the lockfile loaded (bun 1.4).
	held map[*node]bool
	// alive are the packages bun's clean keeps (bun 1.4); nil before it.
	alive map[*node]bool
	// late are the new packages a project's peers brought.
	late map[*node]bool
	// pinned are the packages asked for by exact version, which a later
	// range takes even below its own pick's major.
	pinned map[*node]bool
	// before are the copies of the projects' peers ahead of bindPeers.
	before map[row]*node
	// alt are the locked copies in range of the dependencies that took a
	// new one.
	alt map[row]*node
	// unmet are the new packages' peers that no published version suits.
	unmet map[row]bool
	// resolved are the new packages whose dependencies are.
	resolved map[*node]bool
	// beside are the packages installed for a peer, beside those asking.
	beside map[*node]bool
	// tops are those of them whose own peers are resolved.
	tops map[*node]bool
	// peered is set once a package was installed for a peer.
	peered bool
	// saw has a dependency for each thing the build did of which bun's
	// result is not certain (checkUnsure).
	saw map[sign]row
}

func (g *graph) index(n *node) {
	g.byID[n.pkg.id()] = n
	if n.pkg.Workspace {
		return
	}
	list := g.byName[n.pkg.Name]
	at := len(list)
	for i, o := range list {
		if npmsemver.Compare(n.semver, o.semver) > 0 {
			at = i
			break
		}
	}
	g.byName[n.pkg.Name] = slices.Insert(list, at, n)
}

// lookup resolves name from the package at key as Node does: key's own
// node_modules, then each parent's.
func lookup(keys map[string]*node, key, name string) *node {
	for {
		path := name
		if key != "" {
			path = key + "/" + name
		}
		if n, ok := keys[path]; ok {
			return n
		}
		if key == "" {
			return nil
		}
		key = parentKey(key)
	}
}

// parentKey drops a key's last package name, which may be scoped.
func parentKey(key string) string {
	i := strings.LastIndex(key, "/")
	if i < 0 {
		return ""
	}
	parent := key[:i]
	if strings.HasPrefix(key[strings.LastIndex(parent, "/")+1:], "@") {
		// key[...] is "@scope/name": drop both parts.
		j := strings.LastIndex(parent, "/")
		if j < 0 {
			return ""
		}
		return parent[:j]
	}
	return parent
}

// load builds the graph a bun.lock describes.
func load(l *Lockfile) (*graph, error) {
	g := &graph{byID: map[string]*node{}, byName: map[string][]*node{}, members: map[string]*node{}, docs: map[string]*Packument{}, late: map[*node]bool{}, pinned: map[*node]bool{}, resolved: map[*node]bool{}, unmet: map[row]bool{}, saw: map[sign]row{}, before: map[row]*node{}, alt: map[row]*node{}}
	keys := map[string]*node{}
	wsByPath := map[string]*WorkspaceEntry{}
	for _, w := range l.Workspaces {
		wsByPath[w.Path] = w
	}
	if wsByPath[""] == nil {
		return nil, fmt.Errorf("bun.lock has no root workspace")
	}
	for _, key := range l.Keys {
		p := l.Packages[key]
		n := g.byID[p.id()]
		if n == nil {
			n = &node{pkg: p, loaded: true}
			if p.Workspace {
				w := wsByPath[p.Version]
				if w == nil || w.Name != p.Name {
					return nil, fmt.Errorf("bun.lock: workspace %s is not listed", p.Version)
				}
				n.ws = w
				n.deps = w.Deps
				g.members[p.Version] = n
			} else {
				v, err := npmsemver.Parse(p.Version)
				if err != nil {
					return nil, unsupported("%s has version %q", key, p.Version)
				}
				n.semver = v
				n.deps = p.Info.Deps
			}
			g.index(n)
		}
		keys[key] = n
	}
	for path := range wsByPath {
		if path != "" && g.members[path] == nil {
			return nil, unsupported("workspace %s has no package entry", path)
		}
	}
	if err := markBundled(l, keys); err != nil {
		return nil, err
	}
	g.root = &node{ws: wsByPath[""], deps: wsByPath[""].Deps, loaded: true}
	for _, w := range l.Workspaces {
		if w.Path != "" {
			g.root.deps = append(g.root.deps, Dep{Name: w.Name, Range: "workspace:" + w.Path, Behavior: Workspace})
		}
	}
	resolveFrom := func(n *node, key string) error {
		res := make([]*node, len(n.deps))
		for i, d := range n.deps {
			if d.Behavior.isOptionalPeer() && n.pkg != nil && !n.pkg.Workspace {
				// bun binds an optional peer only to a package of the
				// name already in the tree.
				t := lookup(keys, key, d.Name)
				if t == nil {
					if n.optMiss == nil {
						n.optMiss = map[int]bool{}
					}
					n.optMiss[i] = true
				}
				if t != nil {
					if n.optRes == nil {
						n.optRes = map[int]*node{}
					}
					if n.optRes[i] == nil {
						n.optRes[i] = t
					}
					if n.optLast == nil {
						n.optLast = map[int]*node{}
					}
					n.optLast[i] = t
					if !inRange(d, t) {
						if n.optOut == nil {
							n.optOut, n.optTwo = map[int]*node{}, map[int]bool{}
						}
						n.optTwo[i] = n.optTwo[i] || n.optOut[i] != nil && n.optOut[i] != t
						n.optOut[i] = t
					}
				}
				continue
			}
			if d.Behavior&Workspace != 0 {
				res[i] = g.members[strings.TrimPrefix(d.Range, "workspace:")]
				continue
			}
			res[i] = lookup(keys, key, d.Name)
			if res[i] == nil && d.Behavior&Optional == 0 {
				if d.Behavior&Peer != 0 {
					return unsupported("bun.lock does not resolve %s's peer %s", n.label(), d.Name)
				}
				return unsupported("bun.lock does not resolve %s's dependency on %s", n.label(), d.Name)
			}
		}
		if n.res == nil {
			n.res = res
			return nil
		}
		for i := range res {
			if res[i] == n.res[i] {
				continue
			}
			d := n.deps[i]
			if d.Behavior&Peer == 0 || d.Behavior.isOptionalPeer() {
				return unsupported("%s resolves its dependencies differently at %s", n.label(), key)
			}
			if n.split == nil {
				n.split = map[int]bool{}
			}
			n.split[i] = true
		}
		for i := range n.split {
			if n.last == nil {
				n.last = map[int]*node{}
			}
			n.last[i] = res[i]
		}
		return nil
	}
	if err := resolveFrom(g.root, ""); err != nil {
		return nil, err
	}
	for _, key := range l.Keys {
		if err := resolveFrom(keys[key], key); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// markBundled marks the dependencies a package bundles: those whose
// package bun.lock keys under the package's own key as bundled.
func markBundled(l *Lockfile, keys map[string]*node) error {
	bundles := map[*node][]string{}
	for _, key := range l.Keys {
		if !l.Bundled[key] {
			continue
		}
		parent := keys[parentKey(key)]
		if parent == nil || parentKey(key) == "" {
			return unsupported("%s is bundled by no package", key)
		}
		bundles[parent] = append(bundles[parent], key[len(parentKey(key))+1:])
	}
	// Each placement of a package bundles the same.
	seen := map[*node]string{}
	for _, key := range l.Keys {
		n := keys[key]
		if n.pkg.Workspace {
			continue
		}
		var names []string
		for _, d := range n.deps {
			if l.Bundled[key+"/"+d.Name] {
				names = append(names, d.Name)
			}
		}
		sig := strings.Join(names, " ")
		if was, ok := seen[n]; ok && was != sig {
			return unsupported("%s bundles differently at %s", n.label(), key)
		}
		seen[n] = sig
	}
	for n, names := range bundles {
		for _, name := range names {
			if !slices.ContainsFunc(n.deps, func(d Dep) bool { return d.Name == name }) {
				return unsupported("%s bundles %s, which it does not depend on", n.label(), name)
			}
		}
		for i := range n.deps {
			if slices.Contains(names, n.deps[i].Name) {
				n.deps[i].Behavior |= Bundled
			}
		}
		if err := closedBundle(n.label(), n.deps); err != nil {
			return err
		}
	}
	return nil
}

// closedBundle refuses a bundle other packages could reach into: guget
// writes a package that bundles all its dependencies but optional peers,
// and bundles no peer.
func closedBundle(label string, deps []Dep) error {
	for _, d := range deps {
		switch {
		case d.Behavior&Bundled != 0 && d.Behavior&Peer != 0:
			return unsupported("%s bundles its peer %s", label, d.Name)
		case d.Behavior&Bundled == 0 && !d.Behavior.isOptionalPeer():
			return unsupported("%s bundles some of its dependencies", label)
		}
	}
	return nil
}

func (n *node) label() string {
	if n.pkg == nil {
		return "the root"
	}
	return n.pkg.id()
}

// manifestDeps reads a package.json's dependencies as bun lists them.
func manifestDeps(o *arbor.Object, what string, root bool) ([]Dep, error) {
	var deps []Dep
	seen := map[string]bool{}
	seenPeer, seenDev, seenOptional := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, g := range groupKeys {
		obj := o.Obj(g.key)
		if o.Has(g.key) && obj == nil {
			return nil, unsupported("%s %s is not an object", what, g.key)
		}
		if obj == nil {
			continue
		}
		// bun sorts a project's dependencies before it resolves them.
		for _, k := range slices.Sorted(slices.Values(obj.Keys())) {
			s, ok := obj.Get(k).(string)
			if !ok {
				return nil, unsupported("%s %s.%s is not a string", what, g.key, k)
			}
			// bun keeps a name in dependencies and devDependencies, or
			// in one of them and peerDependencies, as two dependencies.
			in := seen
			switch g.b {
			case Peer:
				in = seenPeer
			case Dev:
				in = seenDev
			}
			if in[k] || (g.b == Optional || seenOptional[k]) && (seen[k] || seenDev[k]) {
				return nil, unsupported("%s lists %s in two groups", what, k)
			}
			in[k] = true
			if g.b == Optional {
				seenOptional[k] = true
			}
			deps = append(deps, Dep{Name: k, Range: s, Behavior: g.b})
		}
	}
	if o.Has("peerDependenciesMeta") {
		meta := o.Obj("peerDependenciesMeta")
		if meta == nil {
			return nil, unsupported("%s peerDependenciesMeta is not an object", what)
		}
		for _, k := range meta.Keys() {
			m := meta.Obj(k)
			if m == nil || !seenPeer[k] {
				return nil, unsupported("%s has peerDependenciesMeta for %s", what, k)
			}
			for _, f := range m.Keys() {
				if f != "optional" {
					return nil, unsupported("%s peerDependenciesMeta %s has %s", what, k, f)
				}
			}
			switch m.Get("optional") {
			case true:
				for i := range deps {
					if deps[i].Name == k && deps[i].Behavior == Peer {
						deps[i].Behavior |= Optional
					}
				}
			case false, nil:
			default:
				return nil, unsupported("%s peerDependenciesMeta %s.optional is not a boolean", what, k)
			}
		}
	}
	if !root {
		for _, k := range []string{"overrides", "resolutions"} {
			if o.Has(k) {
				return nil, unsupported("%s has %s", what, k)
			}
		}
	}
	for _, k := range []string{"patchedDependencies", "catalog", "catalogs", "bundleDependencies", "bundledDependencies"} {
		if root && (k == "patchedDependencies" || k == "catalog" || k == "catalogs") {
			continue
		}
		if o.Has(k) {
			return nil, unsupported("%s has %s", what, k)
		}
	}
	return deps, nil
}

// manifestOverrides reads the root package.json's overrides, or its
// resolutions when it has no overrides, as bun does: a package name to
// a range. Anything else is refused.
func manifestOverrides(o *arbor.Object) ([]Dep, error) {
	key := "overrides"
	if !o.Has(key) {
		key = "resolutions"
	} else if o.Has("resolutions") {
		return nil, unsupported("package.json has both overrides and resolutions")
	}
	if !o.Has(key) {
		return nil, nil
	}
	obj := o.Obj(key)
	if obj == nil {
		return nil, unsupported("package.json %s is not an object", key)
	}
	var out []Dep
	for _, k := range obj.Keys() {
		v, ok := obj.Get(k).(string)
		if !ok {
			return nil, unsupported("package.json has scoped %s", key)
		}
		if !packageName(k) {
			return nil, unsupported("package.json %s key %q is not a package name", key, k)
		}
		if _, ok := parseRange(v); !ok || !plain(v) {
			return nil, unsupported("package.json %s %s to %q, not a version range", key, k, v)
		}
		out = append(out, Dep{Name: k, Range: v})
	}
	return out, nil
}

// packageName reports whether s is a plain package name, "name" or
// "@scope/name".
func packageName(s string) bool {
	if !plain(s) || s == "" || strings.ContainsAny(s, " >*:") {
		return false
	}
	scope, name, scoped := strings.Cut(s, "/")
	if scoped {
		return strings.HasPrefix(scope, "@") && len(scope) > 1 && name != "" && !strings.ContainsAny(scope[1:]+name, "@/")
	}
	return !strings.Contains(s, "@") && !strings.HasPrefix(s, ".")
}

// want is the range bun resolves d with: the override of its name, if
// any, for all but a workspace's own edges.
func (g *graph) want(d Dep) string {
	if d.Behavior&Workspace == 0 {
		if r, ok := g.overrides[d.Name]; ok {
			return r
		}
	}
	return d.Range
}

// parseRange reads a range bun resolves from the registry; ok is false
// for anything else (a tag, a path, a URL, an alias).
func parseRange(s string) (npmsemver.Range, bool) {
	if s == "" || strings.TrimSpace(s) != s || strings.ContainsAny(s, ":/") {
		return npmsemver.Range{}, false
	}
	r, err := npmsemver.ParseRange(s)
	return r, err == nil
}

func exactVersion(s string) (npmsemver.Version, bool) {
	v, err := npmsemver.Parse(strings.TrimPrefix(strings.TrimPrefix(s, "="), "v"))
	return v, err == nil && !strings.ContainsAny(s, " <>^~*xX|")
}

func (g *graph) packument(ctx context.Context, name string) (*Packument, error) {
	if doc, ok := g.docs[name]; ok {
		return doc, nil
	}
	doc, err := g.reg.Packument(ctx, name)
	if err != nil {
		return nil, err
	}
	g.docs[name] = doc
	return doc, nil
}

// headVersion is the version the first comparator of a range names in
// full, and whether it asks for that one alone.
func headVersion(rng string) (v npmsemver.Version, exact, ok bool) {
	rng = strings.TrimLeft(rng, " ")
	rest := strings.TrimLeft(rng, "<>=^~ ")
	op := strings.TrimRight(rng[:len(rng)-len(rest)], " ")
	rest = strings.TrimPrefix(rest, "v")
	end := strings.IndexAny(rest, " |")
	if end < 0 {
		end = len(rest)
	}
	v, err := npmsemver.Parse(rest[:end])
	hyphen := strings.HasPrefix(rest[end:], " - ")
	return v, (op == "" || op == "=") && !hyphen, err == nil
}

// namesPrerelease reports whether a range has a pre-release version in it.
func namesPrerelease(rng string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(rng, func(r rune) bool { return r == ' ' || r == '|' }), func(s string) bool {
		s, _, _ = strings.Cut(s, "+")
		return s != "-" && strings.Contains(s, "-")
	})
}

// laterExact reports whether a comparator set has a bare version after its
// first comparator.
func laterExact(rng string) bool {
	for _, set := range strings.Split(rng, "||") {
		f := strings.Fields(set)
		for i := 1; i < len(f); i++ {
			if _, ok := exactVersion(f[i]); ok && strings.Trim(f[i-1], "<>=^~-") != "" {
				return true
			}
		}
	}
	return false
}

// pick is the version bun takes for a range: an exact version, else latest
// when it satisfies, else the highest satisfying release, else, for a range
// that names a pre-release, the highest satisfying one. Such a range takes
// latest only when its first comparator names that version. bun 1.3 takes a
// range whose first comparator is an exact version for that version alone;
// later releases take a deprecated version only when nothing else
// satisfies, and latest for * though it is a pre-release.
func pick(doc *Packument, rng string, rel release) (*Manifest, error) {
	r, _ := parseRange(rng)
	head, headExact, headFull := headVersion(rng)
	if rel == bun13 && laterExact(rng) {
		return nil, unsupported("bun 1.3 reads range %s its own way", rng)
	}
	v, exact := exactVersion(rng)
	if rel == bun13 && headFull && headExact {
		v, exact = head, true
	}
	if exact {
		for _, m := range doc.Versions {
			if mv, err := npmsemver.Parse(m.Version); err == nil && npmsemver.Compare(mv, v) == 0 {
				if m.Hidden {
					return nil, unsupported("a release-age gate holds back %s", m.Version)
				}
				return m, nil
			}
		}
		return nil, nil
	}
	pre := namesPrerelease(rng)
	if strings.Contains(rng, "+") && strings.Contains(rng, "-") {
		return nil, unsupported("range %s has build metadata", rng)
	}
	type cand struct {
		m *Manifest
		v npmsemver.Version
	}
	var cands []cand
	for _, m := range doc.Versions {
		mv, err := npmsemver.Parse(m.Version)
		if err != nil {
			continue
		}
		if mv.IsPrerelease() && !pre {
			continue
		}
		if !r.Satisfies(mv) {
			continue
		}
		if m.Hidden {
			return nil, unsupported("a release-age gate holds back %s", m.Version)
		}
		cands = append(cands, cand{m, mv})
	}
	// Releases first, each kind from the highest.
	slices.SortFunc(cands, func(a, b cand) int {
		if a.v.IsPrerelease() != b.v.IsPrerelease() {
			if a.v.IsPrerelease() {
				return 1
			}
			return -1
		}
		return npmsemver.Compare(b.v, a.v)
	})
	usable := func(m *Manifest) bool { return !m.Deprecated || rel == bun13 }
	if latest := doc.find(doc.Latest); latest != nil && usable(latest) {
		lv, err := npmsemver.Parse(latest.Version)
		switch {
		case err != nil:
		case rng == "*" && rel != bun13:
			if latest.Hidden {
				return nil, unsupported("a release-age gate holds back %s", latest.Version)
			}
			return latest, nil
		case !r.Satisfies(lv) || lv.IsPrerelease() && !pre:
		case !pre || headFull && npmsemver.Compare(lv, head) == 0:
			return latest, nil
		case !headFull && !lv.IsPrerelease() && lv.Minor*lv.Patch == 0 && len(cands) > 0 && cands[0].m != latest:
			// 1 and ^1 name 1.0.0 to bun in different ways.
			return nil, unsupported("range %s names a pre-release and latest is %s", rng, latest.Version)
		}
	}
	for _, c := range cands {
		if usable(c.m) {
			return c.m, nil
		}
	}
	if len(cands) > 0 {
		return cands[0].m, nil
	}
	return nil, nil
}

// resolve finds the package bun binds dependency d to: a package already
// in the graph that satisfies its range (the highest; one resolved in
// this build only from a major at or above the registry's pick), else
// the registry's pick.
func (g *graph) resolve(ctx context.Context, owner *node, d Dep) (*node, error) {
	if !plain(d.Name) || !plain(d.Range) {
		return nil, unsupported("%s needs escaping", d.Name)
	}
	if _, ok := parseRange(d.Range); !ok {
		return nil, unsupported("%s's range %q is not a version range", d.Name, d.Range)
	}
	want := g.want(d)
	r, _ := parseRange(want)
	if g.members[d.Name] != nil || g.memberNamed(d.Name) {
		return nil, unsupported("%s is also a workspace", d.Name)
	}
	doc, err := g.packument(ctx, d.Name)
	if err != nil {
		if d.Behavior&Optional != 0 {
			return nil, unsupported("optional %s: %v", d.Name, err)
		}
		return nil, err
	}
	m, err := pick(doc, want, g.rel)
	if err != nil {
		return nil, err
	}
	if m == nil {
		if d.Behavior&Optional != 0 {
			return nil, unsupported("no version of optional %s matches %s", d.Name, want)
		}
		return nil, fmt.Errorf("no version of %s matches %s", d.Name, want)
	}
	mv, _ := npmsemver.Parse(m.Version)
	_, exact := exactVersion(want)
	pin := func(n *node) (*node, error) {
		if exact {
			g.pinned[n] = true
		}
		return n, nil
	}
	copies := g.byName[d.Name]
	if d.Behavior&Peer == 0 && len(g.late) > 0 {
		// A project's peers come after the dependencies.
		copies = slices.SortedStableFunc(slices.Values(copies), func(a, b *node) int {
			switch {
			case g.late[a] == g.late[b]:
				return 0
			case g.late[a]:
				return 1
			}
			return -1
		})
	}
	if g.rel == bun14 && d.Behavior&Peer == 0 {
		at := row{owner, slices.IndexFunc(owner.deps, func(o Dep) bool { return depKey(o) == depKey(d) })}
		for _, c := range copies {
			if !c.loaded || !r.Satisfies(c.semver) {
				continue
			}
			// Once peers are installed, bun takes the locked copy over a
			// new one another package brought.
			if g.peered && c.semver.Major >= mv.Major && !slices.ContainsFunc(copies, func(o *node) bool {
				return !o.loaded && o.by.isProject() && r.Satisfies(o.semver)
			}) {
				return c, nil
			}
			g.alt[at] = c
			break
		}
	}
	for _, c := range copies {
		if npmsemver.Compare(c.semver, mv) == 0 {
			if g.peered && !c.loaded && d.Behavior&Peer == 0 && slices.ContainsFunc(copies, func(o *node) bool { return o.loaded && r.Satisfies(o.semver) }) {
				g.note(passedLocked, row{owner, slices.IndexFunc(owner.deps, func(o Dep) bool { return depKey(o) == depKey(d) })})
			}
			return pin(c)
		}
		if r.Satisfies(c.semver) && (c.loaded || c.semver.Major >= mv.Major || g.rel == bun13 || g.pinned[c]) {
			if g.rel == bun13 && !c.loaded && !cameBefore(c, owner) {
				return nil, unsupported("bun 1.3 dedupes %s's dependency on %s", owner.pkg.id(), d.Name)
			}
			return c, nil
		}
	}
	if m.Bundled {
		if err := closedBundle(d.Name+"@"+m.Version, m.Info.Deps); err != nil {
			return nil, err
		}
	}
	url := m.Tarball
	if under(url, npmRegistry) {
		url = ""
	}
	info := m.Info
	if g.rel == bun13 {
		info.HasInstallScript, info.Libc = false, 0
	}
	p := &Package{Name: d.Name, Version: m.Version, URL: url, Integrity: m.Integrity, Info: info}
	n := &node{pkg: p, deps: info.Deps, semver: mv}
	n.res, n.by = make([]*node, len(n.deps)), owner
	n.forPeer = g.peered || d.Behavior&Peer != 0
	g.index(n)
	g.appended = append(g.appended, n)
	if d.Behavior&Peer != 0 && (owner.pkg == nil || owner.pkg.Workspace) {
		g.late[n] = true
	}
	return pin(n)
}

func (g *graph) memberNamed(name string) bool {
	for _, m := range g.members {
		if m.pkg.Name == name {
			return true
		}
	}
	return false
}

func under(url, registry string) bool {
	return strings.HasPrefix(url, registry) && (len(url) == len(registry) || url[len(registry)] == '/')
}

// project is a workspace's new manifest: its dependencies and names.
type project struct {
	ws   *WorkspaceEntry
	n    *node
	deps []Dep
	// moves is set for bun 1.3 on a changed workspace: its other
	// dependencies go to the highest copy in their range that bun.lock has
	// or a project before it added.
	moves bool
}

// settle13 compares the projects with the lockfile as bun 1.3 does: a range
// that means the same as before is no change. A workspace without another
// change keeps the text it had, and so does the root when no project has one.
func settle13(projects []*project, joined bool) {
	for _, p := range projects {
		if p.ws.Path != "" && !p.settle() {
			p.moves, joined = true, true
		}
	}
	for _, p := range projects {
		if p.ws.Path == "" && !joined {
			p.settle()
		}
	}
}

// settle gives the project the ranges it had, unless one means another.
func (p *project) settle() bool {
	old := map[string]Dep{}
	for _, d := range p.n.deps {
		if d.Behavior&Workspace == 0 {
			old[depKey(d)] = d
		}
	}
	same := len(old) == len(p.deps)
	for _, d := range p.deps {
		was, ok := old[depKey(d)]
		same = same && ok && was.Behavior == d.Behavior && was.Catalog == d.Catalog && plainRange(was.Range) == plainRange(d.Range)
	}
	if same {
		for i, d := range p.deps {
			p.deps[i] = old[depKey(d)]
		}
	}
	return same
}

// SameRange reports whether bun 1.3, which then writes nothing, takes two
// ranges for one.
func SameRange(a, b string) bool { return plainRange(a) == plainRange(b) }

// plainRange writes a range the way bun 1.3 compares it: =1.0.0 is 1.0.0,
// and ^0.9.0 is ~0.9.0.
func plainRange(s string) string {
	if _, ok := exactVersion(s); ok {
		return strings.TrimPrefix(s, "=")
	}
	if rest, ok := strings.CutPrefix(s, "^0."); ok && !strings.HasPrefix(rest, "0") && strings.Count(rest, ".") == 1 {
		if _, ok := exactVersion("0." + rest); ok {
			return "~0." + rest
		}
	}
	return s
}

// cachedRegistry asks for each document once across builds, and fetches
// a batch of documents in parallel ahead of the resolver, which asks for
// them one at a time.
type cachedRegistry struct {
	reg  Registry
	mu   sync.Mutex
	docs map[string]*Packument
}

func (c *cachedRegistry) Packument(ctx context.Context, name string) (*Packument, error) {
	c.mu.Lock()
	doc, ok := c.docs[name]
	c.mu.Unlock()
	if ok {
		return doc, nil
	}
	doc, err := c.reg.Packument(ctx, name)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.docs[name] = doc
	c.mu.Unlock()
	return doc, nil
}

// prefetchers is how many documents a prefetch asks for at once.
const prefetchers = 16

// prefetch fetches the documents of names not fetched yet, in parallel.
// A failure is left for the resolver's own request to report.
func (c *cachedRegistry) prefetch(ctx context.Context, names []string) {
	var todo []string
	seen := map[string]bool{}
	c.mu.Lock()
	for _, name := range names {
		if _, ok := c.docs[name]; !ok && !seen[name] {
			seen[name] = true
			todo = append(todo, name)
		}
	}
	c.mu.Unlock()
	if len(todo) < 2 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, prefetchers)
	for _, name := range todo {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_, _ = c.Packument(ctx, name)
		}()
	}
	wg.Wait()
}

// prefetch fetches the documents the resolver is about to ask for: deps
// it resolves from a registry, never a workspace's name.
func (g *graph) prefetch(ctx context.Context, deps []Dep) {
	c, ok := g.reg.(*cachedRegistry)
	if !ok {
		return
	}
	var names []string
	for _, d := range deps {
		if _, ok := g.docs[d.Name]; ok || d.Behavior&Workspace != 0 || !plain(d.Name) {
			continue
		}
		if _, ok := parseRange(g.want(d)); !ok || g.members[d.Name] != nil || g.memberNamed(d.Name) {
			continue
		}
		names = append(names, d.Name)
	}
	c.prefetch(ctx, names)
}

// Build writes in.Lock as bun install writes it after the manifests
// changed to in.Root and in.Members. It writes as the bun release that
// package.json's packageManager names; without one, a lockfile of
// version 2 or later is bun 1.4's, and a version 1 lockfile, which bun
// 1.3 and 1.4 both write, is written only when both would write the same.
func Build(ctx context.Context, reg Registry, in Input) (*Result, error) {
	if len(in.Picks) == 0 {
		return buildLock(ctx, reg, in, in.heldPins)
	}
	exact, err := in.exact()
	if err != nil {
		return nil, err
	}
	res, err := buildLock(ctx, reg, exact, in.heldPicks)
	if err != nil {
		return nil, err
	}
	if res.Lockfile, err = in.ranged(res.Lockfile); err != nil {
		return nil, err
	}
	res.Changed = string(res.Lockfile) != string(in.Lock)
	return res, nil
}

// ranged is lock, written for exact's manifests, with the ranges in's have:
// bun install keeps every package of it.
func (in Input) ranged(lock []byte) ([]byte, error) {
	l, err := Parse(lock)
	if err != nil {
		return nil, err
	}
	root, err := arbor.ParseObject(in.Root)
	if err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	if l.Catalogs, err = manifestCatalogs(root); err != nil {
		return nil, err
	}
	for _, w := range l.Workspaces {
		picks := in.Picks[w.Path]
		if len(picks) == 0 {
			continue
		}
		pkg := root
		if w.Path != "" {
			if pkg, err = arbor.ParseObject(in.Members[w.Path]); err != nil {
				return nil, fmt.Errorf("%s/package.json: %w", w.Path, err)
			}
		}
		deps, err := manifestDeps(pkg, w.Path+"/package.json", w.Path == "")
		if err != nil {
			return nil, err
		}
		for i, d := range w.Deps {
			at := slices.IndexFunc(deps, func(m Dep) bool { return m.Name == d.Name && m.Behavior == d.Behavior })
			if picks[d.Name] != "" && at >= 0 {
				w.Deps[i].Range = deps[at].Range
			}
		}
	}
	return l.Write(), nil
}

// exact is in with each picked dependency at its version alone, as bun add
// writes it: in the workspace's package.json, or for a catalog: range in the
// root's catalog.
func (in Input) exact() (Input, error) {
	out := in
	out.Members = maps.Clone(in.Members)
	root, err := arbor.ParseObject(in.Root)
	if err != nil {
		return in, fmt.Errorf("package.json: %w", err)
	}
	for _, path := range slices.Sorted(maps.Keys(in.Picks)) {
		pkg := root
		if path != "" {
			if pkg, err = arbor.ParseObject(in.Members[path]); err != nil {
				return in, fmt.Errorf("%s/package.json: %w", path, err)
			}
		}
		for name, version := range in.Picks[path] {
			for _, g := range groupKeys {
				rng := pkg.Obj(g.key).String(name)
				if catalog, ok := strings.CutPrefix(rng, "catalog:"); ok {
					setCatalog(root, catalog, name, version)
				} else if _, ok := parseRange(rng); ok {
					pkg.Obj(g.key).Set(name, version)
				}
			}
		}
		if path != "" {
			out.Members[path] = arbor.Stringify(pkg, nil, arbor.Format{})
		}
	}
	out.Root = arbor.Stringify(root, nil, arbor.Format{})
	return out, nil
}

// buildLock is Build for the manifests as they are. held says what did not
// reach its version, given what each project's dependencies resolved to
// before.
func buildLock(ctx context.Context, reg Registry, in Input, held heldFunc) (*Result, error) {
	l, err := Parse(in.Lock)
	if err != nil {
		return nil, err
	}
	if err := l.checkPlain(); err != nil {
		return nil, err
	}
	if string(l.Write()) != string(in.Lock) {
		return nil, unsupported("bun.lock is not as bun writes it")
	}
	if l.Version < 1 || l.Version > 2 {
		return nil, unsupported("bun.lock is lockfile version %d", l.Version)
	}
	rels, err := releases(in, l)
	if err != nil {
		return nil, err
	}
	cache := &cachedRegistry{reg: reg, docs: map[string]*Packument{}}
	var first *Result
	for _, rel := range rels {
		res, err := build(ctx, cache, in, held, rel)
		if err != nil {
			return nil, err
		}
		if first == nil {
			first = res
			continue
		}
		if string(res.Lockfile) != string(first.Lockfile) {
			return nil, unsupported("bun 1.3 and 1.4 write this change differently; set packageManager to say which bun")
		}
	}
	return first, nil
}

// releases are the bun lines to write as (releases above).
func releases(in Input, l *Lockfile) ([]release, error) {
	name := in.Release
	if name == "" {
		root, err := arbor.ParseObject(in.Root)
		if err != nil {
			return nil, fmt.Errorf("package.json: %w", err)
		}
		if pm, ok := strings.CutPrefix(root.String("packageManager"), "bun@"); ok {
			v, err := npmsemver.Parse(strings.SplitN(pm, "+", 2)[0])
			if err != nil {
				return nil, unsupported("packageManager names bun %s", pm)
			}
			switch {
			case v.Major != 1 || v.Minor < 3:
				return nil, unsupported("packageManager names bun %s; guget writes bun.lock as bun 1.3 and later 1.x do", pm)
			case v.Minor == 3:
				name = "1.3"
			default:
				// bun 1.5 resolves and writes bun.lock as 1.4 does, and a
				// later 1.x is written as 1.5.
				name = "1.4"
			}
		}
	}
	if name == "1.5" {
		name = "1.4"
	}
	switch {
	case name == "1.3" && l.Version >= 2:
		return nil, unsupported("bun 1.3 does not write lockfile version %d", l.Version)
	case name == "1.3":
		return []release{bun13}, nil
	case name == "1.4" || l.Version >= 2:
		return []release{bun14}, nil
	}
	return []release{bun14, bun13}, nil
}

func build(ctx context.Context, reg Registry, in Input, held heldFunc, rel release) (*Result, error) {
	l, err := Parse(in.Lock)
	if err != nil {
		return nil, err
	}
	joined, err := l.join(in.Members)
	if err != nil {
		return nil, err
	}
	for _, w := range l.Workspaces {
		if w.Deps, err = l.Catalogs.apply(w.Deps, "bun.lock"); err != nil {
			return nil, err
		}
	}
	g, err := load(l)
	if err != nil {
		return nil, err
	}
	g.reg, g.rel = reg, rel
	was := g.declared()
	if rel == bun14 {
		g.loadPeers14()
	} else {
		// bun 1.3 binds each dependency by the walk from the package's
		// last key.
		for _, n := range g.all() {
			for i, t := range n.last {
				n.res[i] = t
			}
			for i, t := range n.optLast {
				n.res[i] = t
			}
		}
	}
	if rel == bun13 {
		if err := g.checkTags13(); err != nil {
			return nil, err
		}
	}
	if n := g.unreachable(); rel == bun13 && n != nil {
		return nil, unsupported("bun.lock keeps %s, which only an optional peer reaches", n.label())
	}

	// The projects as their manifests now read.
	var projects []*project
	rootPkg, err := arbor.ParseObject(in.Root)
	if err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	rootDeps, err := manifestDeps(rootPkg, "package.json", true)
	if err != nil {
		return nil, err
	}
	cats, err := manifestCatalogs(rootPkg)
	if err != nil {
		return nil, err
	}
	if rootDeps, err = cats.apply(rootDeps, "package.json"); err != nil {
		return nil, err
	}
	// bun resolves every catalog dependency again when a catalog changes.
	catChanged := !cats.equal(l.Catalogs)
	over, err := manifestOverrides(rootPkg)
	if err != nil {
		return nil, err
	}
	// bun.lock lists them sorted by name.
	slices.SortFunc(over, func(a, b Dep) int { return strings.Compare(a.Name, b.Name) })
	g.overrides = map[string]string{}
	for _, d := range over {
		g.overrides[d.Name] = d.Range
	}
	overChanged, err := g.changedOverrides(l.Overrides)
	if err != nil {
		return nil, err
	}
	trust := &trusted{}
	if err := trust.add(rootPkg, "package.json"); err != nil {
		return nil, err
	}
	patch, err := readPatches(rootPkg)
	if err != nil {
		return nil, err
	}
	if err := patch.check(l); err != nil {
		return nil, err
	}
	// bun keeps the root's name as the lockfile has it, even when
	// package.json renames it.
	projects = append(projects, &project{ws: g.root.ws, n: g.root, deps: rootDeps})
	for _, w := range l.Workspaces {
		if w.Path == "" {
			continue
		}
		data, ok := in.Members[w.Path]
		if !ok {
			return nil, unsupported("workspace %s has no package.json", w.Path)
		}
		o, err := arbor.ParseObject(data)
		if err != nil {
			return nil, fmt.Errorf("%s/package.json: %w", w.Path, err)
		}
		if o.String("name") != w.Name || o.String("version") != w.Version {
			return nil, unsupported("workspace %s's name or version changed", w.Path)
		}
		if o.Has("directories") {
			return nil, unsupported("workspace %s has directories", w.Path)
		}
		// bun copies a workspace's bin as package.json has it; guget
		// keeps the lockfile's when package.json still says the same.
		if !sameJSON(o.Get("bin"), w.Bin) {
			return nil, unsupported("workspace %s's bin changed", w.Path)
		}
		deps, err := manifestDeps(o, w.Path+"/package.json", false)
		if err != nil {
			return nil, err
		}
		if deps, err = cats.apply(deps, w.Path+"/package.json"); err != nil {
			return nil, err
		}
		if err := trust.add(o, w.Path+"/package.json"); err != nil {
			return nil, err
		}
		projects = append(projects, &project{ws: w, n: g.members[w.Path], deps: deps})
	}

	// The differ: a dependency whose name, kind, and range are unchanged
	// keeps its package; the rest resolve again.
	type before struct {
		d Dep
		n *node
	}
	type moved struct {
		old, new *node
		by       *WorkspaceEntry
	}
	if l.Version == 1 {
		if err := g.checkTwice(); err != nil {
			return nil, err
		}
	}
	if rel == bun13 {
		asked := make([][]Dep, len(projects))
		for i, p := range projects {
			asked[i] = slices.Clone(p.deps)
		}
		settle13(projects, joined)
		for i, p := range projects {
			// Seen to write the new text when an override changes too.
			if len(overChanged) > 0 && !slices.Equal(asked[i], p.deps) {
				return nil, unsupported("overrides change, and bun 1.3 may keep the ranges of %s", p.n.label())
			}
		}
	}
	var pairs []moved
	var queue []*node
	changed := joined || len(overChanged) > 0
	var direct []Dep
	for _, p := range projects {
		old := map[string]Dep{}
		oldRes := map[string]*node{}
		for i, d := range p.n.deps {
			old[depKey(d)], oldRes[depKey(d)] = d, p.n.res[i]
		}
		for _, d := range p.deps {
			was, ok := old[depKey(d)]
			if !ok || was.Behavior != d.Behavior || was.Range != d.Range || was.Catalog != d.Catalog || catChanged && d.Catalog != "" || g.outOfRange(oldRes[depKey(d)], d) {
				direct = append(direct, d)
			}
		}
	}
	g.prefetch(ctx, direct)
	for _, p := range projects {
		old := map[string]before{}
		var workspaceDeps []Dep
		var workspaceRes []*node
		for i, d := range p.n.deps {
			if d.Behavior&Workspace != 0 {
				workspaceDeps = append(workspaceDeps, d)
				workspaceRes = append(workspaceRes, p.n.res[i])
				continue
			}
			old[depKey(d)] = before{d, p.n.res[i]}
		}
		var deps []Dep
		var res []*node
		for _, d := range p.deps {
			was, ok := old[depKey(d)]
			if ok && was.d.Behavior == d.Behavior && was.d.Range == d.Range && was.d.Catalog == d.Catalog && (!catChanged || d.Catalog == "") && !g.outOfRange(was.n, d) {
				if p.moves && was.n != nil && was.n.pkg != nil && !was.n.pkg.Workspace {
					if r, ok := parseRange(g.want(d)); ok {
						for _, c := range g.byName[was.n.pkg.Name] {
							if r.Satisfies(c.semver) {
								if c != was.n && slices.ContainsFunc(p.deps, func(o Dep) bool { return o.Name == d.Name && o.Behavior != d.Behavior }) {
									return nil, unsupported("bun may give %s another copy of %s", p.n.label(), d.Name)
								}
								was.n = c
								break
							}
						}
					}
				}
				deps = append(deps, d)
				res = append(res, was.n)
				continue
			}
			changed = true
			if d.Behavior&Peer != 0 {
				if d.Behavior.isOptionalPeer() {
					return nil, unsupported("%s's optional peer dependency on %s changed", p.n.label(), d.Name)
				}
				if rel == bun13 && ok && was.d.Behavior == d.Behavior && was.n != nil {
					// bun 1.3 keeps a project's peer on its package,
					// in range or not; bun 1.4 resolves it again as it
					// does any dependency.
					deps = append(deps, d)
					res = append(res, was.n)
					continue
				}
			}
			if strings.HasPrefix(d.Range, "workspace:") {
				return nil, unsupported("%s's dependency on %s changed to a workspace", p.n.label(), d.Name)
			}
			var n *node
			if rel == bun14 && ok && was.d.Behavior == d.Behavior && g.keeps(was.n, d) {
				n = was.n
			} else if n, err = g.resolve(ctx, p.n, d); err != nil {
				return nil, err
			}
			if ok && was.d.Behavior == d.Behavior && was.n != nil && was.n != n && was.n.pkg.Name == n.pkg.Name && !n.pkg.Workspace {
				pairs = append(pairs, moved{was.n, n, p.ws})
			}
			if !n.loaded && n.res != nil && slices.Contains(g.appended, n) {
				queue = append(queue, n)
			}
			deps = append(deps, d)
			res = append(res, n)
		}
		if len(deps) != len(p.n.deps)-len(workspaceDeps) {
			changed = true
		}
		p.n.deps = append(workspaceDeps, deps...)
		p.n.res = append(workspaceRes, res...)
		p.ws.Deps = deps
	}
	if rel == bun13 {
		if err := g.checkTwice(); err != nil {
			return nil, err
		}
		// bun 1.3 moves a workspace's unchanged dependency along with that
		// of the root or a workspace named before it to a higher version
		// when their paths are at most two characters long, and leaves it
		// when they are longer.
		short := func(w *WorkspaceEntry) bool { return w.Path != "" && len(w.Path) <= 2 }
		for _, m := range pairs {
			for _, p := range projects {
				after := p.ws.Path != "" && (m.by.Path == "" || p.ws.Name > m.by.Name)
				if !after || !short(p.ws) && !short(m.by) || npmsemver.Compare(m.new.semver, m.old.semver) < 0 {
					continue
				}
				for i, d := range p.n.deps {
					if r, ok := parseRange(g.want(d)); p.n.res[i] == m.old && ok && r.Satisfies(m.new.semver) {
						return nil, unsupported("bun 1.3 moves %s's %s too", p.n.label(), d.Name)
					}
				}
			}
		}
	}
	if !changed && !in.rehoist {
		return &Result{Lockfile: in.Lock, Held: held.notes(g, was)}, nil
	}

	overridden, err := g.applyOverrides(ctx, overChanged)
	if err != nil {
		return nil, err
	}
	if err := g.resolveNew(ctx, append(queue, overridden...)); err != nil {
		return nil, err
	}
	clear(g.late)
	if rel == bun13 {
		g.rebindProjects13(projects)
	}
	resolvePeers := g.resolvePeers13
	if rel == bun14 {
		resolvePeers = g.resolvePeers14
	}
	if err := resolvePeers(ctx); err != nil {
		return nil, err
	}

	// Edges on the package a direct dependency moved off follow it where
	// their range allows (bun's redirect of moved direct dependencies).
	if len(pairs) > 0 && rel == bun14 {
		newOf := map[*node]*node{}
		for _, p := range pairs {
			if newOf[p.old] == nil {
				newOf[p.old] = p.new
			}
		}
		follows := func(n *node, i int) *node {
			to := newOf[n.res[i]]
			if to == nil || n.deps[i].Behavior&Workspace != 0 {
				return nil
			}
			if r, ok := parseRange(g.want(n.deps[i])); !ok || !r.Satisfies(to.semver) {
				return nil
			}
			return to
		}
		// The packages bun.lock had follow first. A new package's
		// dependency follows down to a new version only when none of
		// them still needs the other.
		needed, reached := map[*node]bool{}, map[*node]bool{}
		var reach func(n *node)
		reach = func(n *node) {
			reached[n] = true
			for i, t := range n.res {
				b := n.deps[i].Behavior
				if t != nil && !reached[t] && !b.isOptionalPeer() && (n.loaded || newOf[t] == nil && b&Peer == 0) && follows(n, i) == nil {
					reach(t)
				}
			}
		}
		reach(g.root)
		for _, loaded := range []bool{true, false} {
			for _, n := range g.all() {
				if n.loaded != loaded {
					continue
				}
				for i, was := range n.res {
					if newOf[was] == nil {
						continue
					}
					to := follows(n, i)
					if n.forPeer && to != nil && n.deps[i].Behavior&Peer == 0 && npmsemver.Compare(to.semver, was.semver) < 0 {
						g.note(peerFollows, row{n, i})
					}
					switch {
					case to == nil:
						needed[was] = needed[was] || loaded && reached[n]
					case loaded || to.loaded || !needed[was] || n.deps[i].Behavior&Peer != 0 || npmsemver.Compare(to.semver, was.semver) > 0:
						if n.deps[i].Behavior.isOptionalPeer() && !inRange(n.deps[i], was) {
							g.note(optionalFollows, row{n, i})
						}
						n.res[i] = to
						delete(g.alt, row{n, i})
					}
				}
			}
		}
	}
	if rel == bun14 {
		g.clean14()
	}
	if err := g.bindPeers(); err != nil {
		return nil, err
	}
	if rel == bun14 {
		if g.dedupe() {
			if len(l.Patched) > 0 {
				return nil, unsupported("bun dedupes the new packages, and keeps patched ones apart")
			}
			g.clean14()
		}
	} else if err := g.checkDedupe(); err != nil {
		return nil, err
	}

	out := &Lockfile{Version: l.Version, ConfigVersion: l.ConfigVersion, Workspaces: l.Workspaces, Packages: map[string]*Package{}, Bundled: map[string]bool{}, Overrides: over, Catalogs: cats}
	h, err := g.hoist(out)
	if err != nil {
		return nil, err
	}
	if rel == bun14 {
		if err := g.checkPeers14(); err != nil {
			return nil, err
		}
		if err := g.checkUnsure(); err != nil {
			return nil, err
		}
	} else if err := g.checkPeers(out); err != nil {
		return nil, err
	}
	if rel == bun13 {
		// bun 1.3 neither reads nor writes these.
		for _, p := range out.Packages {
			p.Info.HasInstallScript, p.Info.Libc = false, 0
		}
	}
	if len(out.Packages) == 0 {
		return nil, unsupported("bun deletes bun.lock when no package is left")
	}
	out.Trusted = trust.found(h, rel)
	out.Patched = patch.found(h)
	data := out.Write()
	return &Result{Lockfile: data, Changed: string(data) != string(in.Lock), Held: held.notes(g, was)}, nil
}

// resolveNew resolves the dependencies other than peers of the packages in
// queue, breadth first, and of those they bring.
func (g *graph) resolveNew(ctx context.Context, queue []*node) error {
	done := g.resolved
	fetched := 0
	for len(queue) > 0 {
		if fetched == 0 {
			// Ahead of each wave, the documents its dependencies need.
			var deps []Dep
			for _, q := range queue {
				for _, d := range q.deps {
					if d.Behavior&Peer == 0 {
						deps = append(deps, d)
					}
				}
			}
			g.prefetch(ctx, deps)
			fetched = len(queue)
		}
		fetched--
		n := queue[0]
		queue = queue[1:]
		if done[n] {
			continue
		}
		done[n] = true
		for i, d := range n.deps {
			if d.Behavior&Peer != 0 {
				continue
			}
			r, err := g.resolve(ctx, n, d)
			if err != nil {
				return err
			}
			n.res[i] = r
			if !r.loaded && !done[r] {
				queue = append(queue, r)
			}
		}
	}
	return nil
}

// unreachable returns a package of the loaded graph that no edge but an
// optional peer reaches, which bun 1.3 keeps: bun 1.4 keeps it too while
// it stays so, which the builder does not follow.
func (g *graph) unreachable() *node {
	seen := map[*node]bool{}
	var walk func(n *node)
	walk = func(n *node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		for _, r := range n.res {
			walk(r)
		}
	}
	walk(g.root)
	for _, m := range g.memberList() {
		walk(m)
	}
	var out *node
	for _, n := range g.byID {
		if !seen[n] && (out == nil || n.label() < out.label()) {
			out = n
		}
	}
	return out
}

// keeps reports whether a dependency whose range changed stays on n, the
// package it had, though bun.lock may hold a higher one in the range.
func (g *graph) keeps(n *node, d Dep) bool {
	if n == nil || n.pkg == nil || n.pkg.Workspace || n.pkg.Name != d.Name {
		return false
	}
	r, ok := parseRange(g.want(d))
	return ok && r.Satisfies(n.semver)
}

// cameBefore reports whether c was in the tree before owner asked for its
// name, whatever order the registry answered in: a project brought it, or a
// package that brought owner.
func cameBefore(c, owner *node) bool {
	if c.by.isProject() {
		return true
	}
	for n := owner; n != nil; n = n.by {
		if n == c.by {
			return true
		}
	}
	return false
}

// outside reports whether d has a version range and n is not in it.
func outside(d Dep, n *node) bool {
	_, ok := parseRange(d.Range)
	return ok && !inRange(d, n)
}

// checkTwice refuses a project with a dependency and a peer of one name
// that no one copy suits: bun 1.3 places a copy each, under one key.
func (g *graph) checkTwice() error {
	for _, n := range append([]*node{g.root}, g.memberList()...) {
		for _, d := range n.deps {
			if d.Behavior&Peer == 0 {
				continue
			}
			for i, o := range n.deps {
				if o.Name == d.Name && o.Behavior&(Peer|Workspace) == 0 && n.res[i] != nil && (outside(d, n.res[i]) || outside(o, n.res[i])) {
					return unsupported("%s has %s in two ranges", n.label(), d.Name)
				}
			}
		}
	}
	return nil
}

// outOfRange reports whether a kept dependency's package no longer
// satisfies its range, which bun resolves again.
func (g *graph) outOfRange(n *node, d Dep) bool {
	if n == nil || n.pkg == nil || n.pkg.Workspace || d.Behavior&(Optional|Peer) != 0 {
		return false
	}
	if g.want(d) == "*" && g.rel == bun14 {
		return false // bun takes a pre-release for it
	}
	r, ok := parseRange(g.want(d))
	return ok && !r.Satisfies(n.semver)
}

// all lists every node in the graph: the root, then the packages.
func (g *graph) all() []*node {
	out := []*node{g.root}
	seen := map[*node]bool{g.root: true}
	for _, n := range g.byID {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// checkDedupe refuses, for bun 1.3, a graph where a new package's
// dependency binds to whichever version bun resolved first, which depends
// on the order the registry answers in: a dependency that more than one
// version of its name satisfies.
func (g *graph) checkDedupe() error {
	for _, n := range g.appended {
		for i, d := range n.deps {
			if n.res[i] == nil || d.Behavior&Peer != 0 {
				continue
			}
			r, ok := parseRange(g.want(d))
			if !ok {
				continue
			}
			sat := 0
			for _, c := range g.byName[d.Name] {
				if r.Satisfies(c.semver) {
					sat++
				}
			}
			if sat > 1 {
				return unsupported("bun 1.3 dedupes %s's dependency on %s", n.pkg.id(), d.Name)
			}
		}
	}
	return nil
}

// bindPeers binds each required peer as bun does before it places one.
// bun 1.4 binds it to the highest version of the name the graph has
// that satisfies the peer's range, else keeps the package bun.lock gave
// it; bun 1.3 keeps that package.
func (g *graph) bindPeers() error {
	for _, n := range g.all() {
		for i, d := range n.deps {
			if d.Behavior&Peer == 0 {
				continue
			}
			if n.isProject() {
				g.before[row{n, i}] = n.res[i]
			}
			if _, ok := g.overrides[d.Name]; ok {
				// Which copies such a peer keeps, and where, is not
				// known for every tree.
				return unsupported("%s's peer %s is overridden", n.label(), d.Name)
			}
			if d.Behavior.isOptionalPeer() {
				continue
			}
			if g.rel == bun13 && n.res[i] != nil {
				continue
			}
			if c := g.highestSatisfying(d); c != nil {
				if g.rel == bun14 && n.res[i] != c && outside(d, n.res[i]) && n.loaded && !n.isProject() && g.newCopies(d.Name) > 1 {
					g.note(unmetMoves, row{n, i})
				}
				n.res[i] = c
				continue
			}
			if n.split[i] {
				return unsupported("%s's peer %s has no copy in range", n.label(), d.Name)
			}
			if n.res[i] == nil && !g.unmet[row{n, i}] && !(n.loaded && g.rel == bun14) {
				return unsupported("bun installs %s's peer %s", n.label(), d.Name)
			}
		}
	}
	return nil
}

// newCopies counts the versions of name this build resolved.
func (g *graph) newCopies(name string) int {
	k := 0
	for _, c := range g.byName[name] {
		if !c.loaded {
			k++
		}
	}
	return k
}

func (g *graph) highestSatisfying(d Dep) *node {
	r, ok := parseRange(d.Range)
	if !ok {
		return nil
	}
	// A pre-release satisfies a range that names one of its version, as
	// in node-semver.
	for _, c := range g.byName[d.Name] {
		if g.alive != nil && !g.alive[c] {
			continue
		}
		if r.Satisfies(c.semver) {
			return c
		}
	}
	return nil
}

// checkPeers refuses, for bun 1.3, what the builder cannot write as bun
// 1.3 does: a peer bound to a workspace; and a peer of a package no copy
// above its key serves, which bun 1.3 prints as optional.
func (g *graph) checkPeers(l *Lockfile) error {
	keys := map[string]*node{}
	for _, key := range l.Keys {
		keys[key] = g.byID[l.Packages[key].id()]
	}
	for _, n := range g.live() {
		for i, d := range n.deps {
			if d.Behavior&Peer != 0 && n.res[i] != nil && n.res[i].pkg != nil && n.res[i].pkg.Workspace {
				return unsupported("%s's peer %s is a workspace", n.label(), d.Name)
			}
		}
	}
	for _, key := range l.Keys {
		n := keys[key]
		for _, d := range n.deps {
			if d.Behavior&Peer != 0 && !d.Behavior.isOptionalPeer() && lookup(keys, key, d.Name) == nil {
				return unsupported("bun 1.3 lists %s's peer %s as optional", n.label(), d.Name)
			}
		}
	}
	return nil
}

// bundleScope is the key of the package whose bundle holds key, or ""
// for none.
func bundleScope(l *Lockfile, key string) string {
	for k := key; ; {
		p := parentKey(k)
		if p == "" {
			return ""
		}
		if l.Bundled[k] {
			return p
		}
		k = p
	}
}

// declared is the version each project's dependencies resolve to, by
// project and name.
func (g *graph) declared() map[*node]map[string]string {
	out := map[*node]map[string]string{}
	for _, n := range g.projects() {
		out[n] = map[string]string{}
		for i, d := range n.deps {
			if t := n.res[i]; t != nil && t.pkg != nil {
				out[n][d.Name] = t.pkg.Version
			}
		}
	}
	return out
}

// projects are the root and the workspaces.
func (g *graph) projects() []*node { return append([]*node{g.root}, g.memberList()...) }

// heldFunc is the version the project at path is to reach for name, or "".
type heldFunc func(path, name string) string

func (in Input) heldPins(_, name string) string     { return in.Pins[name] }
func (in Input) heldPicks(path, name string) string { return in.Picks[path][name] }

// notes lists the dependencies of the projects that do not resolve to the
// version they are to reach. was is what each resolved to before the edit
// (declared).
func (want heldFunc) notes(g *graph, was map[*node]map[string]string) []string {
	if want == nil {
		return nil
	}
	var out []string
	for _, n := range g.projects() {
		for i, d := range n.deps {
			want := want(n.ws.Path, d.Name)
			if want == "" || n.res[i] == nil || n.res[i].pkg.Workspace || n.res[i].pkg.Version == want {
				continue
			}
			why := "bun resolves " + d.Range + " to it"
			if r := g.want(d); r != d.Range {
				why = "overrides set it to " + r
			}
			does := "goes to"
			if was[n][d.Name] == n.res[i].pkg.Version {
				does = "stays at"
			}
			out = append(out, fmt.Sprintf("%s %s %s in bun.lock: %s", d.Name, does, n.res[i].pkg.Version, why))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (g *graph) memberList() []*node {
	var paths []string
	for p := range g.members {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var out []*node
	for _, p := range paths {
		out = append(out, g.members[p])
	}
	return out
}

// sameJSON reports whether a and b, values as arbor parses them, print
// the same: a missing value is nil.
func sameJSON(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return string(arbor.Stringify(a, nil, arbor.Format{})) == string(arbor.Stringify(b, nil, arbor.Format{}))
}

// depKey tells a project's dependencies apart: by name, and by group
// where dependencies, devDependencies, and peerDependencies share a name.
func depKey(d Dep) string {
	switch {
	case d.Behavior&Peer != 0:
		return d.Name + "\x00peer"
	case d.Behavior&Dev != 0:
		return d.Name + "\x00dev"
	}
	return d.Name
}

// checkTags13 refuses, for bun 1.3, projects whose dist-tag dependencies
// on one name ("latest") hold two versions: bun 1.3 was seen to resolve
// some of them again from the registry's tag on an unrelated change.
func (g *graph) checkTags13() error {
	held := map[string]*node{}
	projects := []*node{g.root}
	for _, path := range slices.Sorted(maps.Keys(g.members)) {
		projects = append(projects, g.members[path])
	}
	for _, p := range projects {
		for i, d := range p.deps {
			t := p.res[i]
			if t == nil || t.pkg == nil || t.pkg.Workspace || !distTag(d.Range) {
				continue
			}
			if o := held[d.Name]; o != nil && o != t {
				return unsupported("bun 1.3 may resolve %s@%s again: projects hold %s and %s", d.Name, d.Range, o.pkg.Version, t.pkg.Version)
			}
			held[d.Name] = t
		}
	}
	return nil
}

// distTag reports whether a range names a dist-tag, such as latest.
func distTag(r string) bool {
	if r == "" || !(r[0] >= 'a' && r[0] <= 'z' || r[0] >= 'A' && r[0] <= 'Z') {
		return false
	}
	for i := 0; i < len(r); i++ {
		c := r[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	_, ok := parseRange(r)
	return !ok
}
