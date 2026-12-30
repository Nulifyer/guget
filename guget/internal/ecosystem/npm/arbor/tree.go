package arbor

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// ErrUnsupported marks a lockfile or a change guget does not write itself:
// a dependency from git, a tarball URL, or a directory that would have to
// be resolved again, bundled dependencies that would have to change,
// overrides whose result depends on npm's order, or a lockfile older than
// version 2.
var ErrUnsupported = errors.New("not supported")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupported}, args...)...)
}

// edgeType is the kind of dependency an Edge is, as Arborist names them.
type edgeType int

const (
	edgeProd edgeType = iota
	edgeDev
	edgeOptional
	edgePeer
	edgePeerOptional
	edgeWorkspace
)

// Edge is one dependency of a node on a name, resolved through node_modules
// the way Node.js resolves a require.
type Edge struct {
	From *Node
	Name string
	// Spec is what the dependency asks for, after any override; rawSpec,
	// what the manifest asks for.
	Spec, rawSpec string
	Type          edgeType
	// ov is the override set the edge carries: one, or every one npm
	// could have given it.
	ov []*overrideSet
	To *Node
	// at is the edge's place in the order loadEdges adds them, in which npm
	// resolves them.
	at int
	// PeerConflicted marks a peer edge npm gave up on: a warning, not a
	// problem to solve again.
	PeerConflicted bool
}

func (e *Edge) peer() bool     { return e.Type == edgePeer || e.Type == edgePeerOptional }
func (e *Edge) optional() bool { return e.Type == edgeOptional || e.Type == edgePeerOptional }
func (e *Edge) dev() bool      { return e.Type == edgeDev }

// errorKind is Edge.error: "" when the edge is met.
func (e *Edge) errorKind() string {
	switch {
	case e.To == nil:
		if e.optional() {
			return ""
		}
		return "MISSING"
	case e.peer() && e.From == e.To.Parent && !e.From.isTop():
		return "PEER LOCAL"
	case !e.satisfiedBy(e.To), e.overridesConflict():
		return "INVALID"
	}
	return ""
}

func (e *Edge) valid() bool { return e.errorKind() == "" }

// satisfiedBy is Edge.satisfiedBy: n meets the spec after any override,
// or the manifest's own spec when the rule's key range leaves n out.
func (e *Edge) satisfiedBy(n *Node) bool {
	if n.Name != e.Name {
		return false
	}
	if n.HasShrinkwrap || n.InBundle {
		return depValid(n, e.rawSpec, e.From)
	}
	if len(e.ov) == 0 {
		return depValid(n, e.Spec, e.From)
	}
	got := e.satisfiedUnder(n, e.ov[0])
	for _, s := range e.ov[1:] {
		if e.satisfiedUnder(n, s) != got {
			s.troubled("npm's order decides whether %s meets %s", n.Location(), e.From.Location())
		}
	}
	return got
}

func (e *Edge) satisfiedUnder(n *Node, s *overrideSet) bool {
	keySpec := overrideKeySpec(s)
	if keySpec == "" {
		return depValid(n, e.Spec, e.From)
	}
	if depValid(n, e.Spec, e.From) {
		return true
	}
	if !depValid(n, e.rawSpec, e.From) {
		return false
	}
	return !depValid(n, keySpec, e.From)
}

// Node is a package at a place in node_modules, the project root, a
// workspace directory, or a link to one.
type Node struct {
	// Name is the folder name under node_modules (an alias's name, not
	// the package's).
	Name string
	// Pkg is the package's manifest: package.json for the root and
	// workspaces, the lockfile entry for a locked package, the registry's
	// manifest for one guget resolved.
	Pkg *Object

	Parent     *Node
	FsParent   *Node
	Children   map[string]*Node
	FsChildren []*Node
	// dir is the location of a top node other than the root: a workspace
	// directory, relative to the lockfile, slash-separated.
	dir string

	Link   bool
	Target *Node

	Resolved, Integrity                          string
	Dev, Optional, DevOptional, Peer, Extraneous bool
	InBundle, HasShrinkwrap                      bool

	EdgesOut map[string]*Edge
	EdgesIn  map[*Edge]bool
	// ov is the node's override set: one, or every one npm could have
	// given it.
	ov []*overrideSet

	isRoot bool
	// virtual marks a node of a virtual root, where npm loads a package
	// and its peers before placing them.
	virtual bool
	// sourceReference is the node a virtual root stands in for.
	sourceReference *Node
	// gone is set when the node was removed from its tree.
	gone bool
}

func newNode(name string, pkg *Object) *Node {
	if pkg == nil {
		pkg = NewObject()
	}
	return &Node{Name: name, Pkg: pkg, Children: map[string]*Node{}, EdgesOut: map[string]*Edge{}, EdgesIn: map[*Edge]bool{}}
}

// Version is the package's version.
func (n *Node) Version() string {
	if n.Link && n.Target != nil {
		return n.Target.Version()
	}
	return n.Pkg.String("version")
}

// PackageName is the name in the package's manifest.
func (n *Node) PackageName() string {
	if n.Link && n.Target != nil {
		return n.Target.PackageName()
	}
	return n.Pkg.String("name")
}

func (n *Node) isTop() bool { return n.Parent == nil }

func (n *Node) resolveParent() *Node {
	if n.Parent != nil {
		return n.Parent
	}
	return n.FsParent
}

// Location is where the node is, relative to the lockfile: "" for the
// root, node_modules/a/node_modules/b, or a workspace directory.
func (n *Node) Location() string {
	switch {
	case n.isRoot:
		return ""
	case n.Parent != nil:
		if p := n.Parent.Location(); p != "" {
			return p + "/node_modules/" + n.Name
		}
		return "node_modules/" + n.Name
	}
	return n.dir
}

func (n *Node) depth() int {
	if n.isTop() {
		return 0
	}
	return n.Parent.depth() + 1
}

// ancestry is the node and each resolveParent above it.
func (n *Node) ancestry() []*Node {
	var out []*Node
	for p := n; p != nil; p = p.resolveParent() {
		out = append(out, p)
	}
	return out
}

func (n *Node) isDescendantOf(other *Node) bool {
	for p := n; p != nil; p = p.resolveParent() {
		if p == other {
			return true
		}
	}
	return false
}

// resolve finds what name resolves to from n: its own node_modules, then
// each parent's.
func (n *Node) resolve(name string) *Node {
	for p := n; p != nil; p = p.resolveParent() {
		if c := p.Children[name]; c != nil {
			return c
		}
	}
	return nil
}

func (n *Node) root() *Node {
	p := n
	for p.resolveParent() != nil {
		p = p.resolveParent()
	}
	return p
}

// satisfies reports whether n meets e.
func (n *Node) satisfies(e *Edge) bool { return n.Name == e.Name && e.satisfiedBy(n) }

// matches is Node.matches: the same package, by integrity, resolved URL,
// or name and version.
func (n *Node) matches(o *Node) bool {
	if n == o {
		return true
	}
	if n.Name != o.Name {
		return false
	}
	if n.Link {
		return o.Link && n.Target != nil && o.Target != nil && n.Target.matches(o.Target)
	}
	if n.isRoot && o.isRoot {
		return true
	}
	if n.Integrity != "" && o.Integrity != "" {
		return n.Integrity == o.Integrity
	}
	if n.Resolved != "" && o.Resolved != "" {
		return n.Resolved == o.Resolved
	}
	return n.PackageName() != "" && n.PackageName() == o.PackageName() && n.Version() != "" && n.Version() == o.Version()
}

// canReplace reports whether n can take o's place: every dependent of o
// outside what only o needs is met by n.
func (n *Node) canReplace(o *Node, ignorePeers []string) bool {
	if n.Name != o.Name || n.PackageName() != o.PackageName() {
		return false
	}
	if len(o.EdgesOut) > 0 && !sameOverrides(n, o) {
		return false
	}
	depSet := gatherDepSet([]*Node{o}, func(e *Edge) bool { return e.To != o && e.valid() })
	for _, e := range sortedEdgesIn(o) {
		if !o.isTop() && e.From.Parent == o.Parent && e.peer() && slices.Contains(ignorePeers, e.From.Name) {
			continue
		}
		if !depSet[e.From] && !e.satisfiedBy(n) {
			return false
		}
	}
	return true
}

// canDedupe is Node.canDedupe: whether n can go, because what its
// grandparent resolves to meets every dependent of n. explicit is set while
// npm install places a package it names, which wins over a newer copy.
func (n *Node) canDedupe(preferDedupe, explicit bool) bool {
	if n.InBundle {
		return false
	}
	rp := n.resolveParent()
	if rp == nil || rp.resolveParent() == nil {
		return false
	}
	if len(n.EdgesIn) == 0 {
		return true
	}
	other := rp.resolveParent().resolve(n.Name)
	if other == nil {
		return false
	}
	if other.matches(n) {
		return true
	}
	if !other.canReplace(n, nil) {
		return false
	}
	if preferDedupe || versionCompare(other.Version(), n.Version()) == 0 {
		return true
	}
	return explicit || versionCompare(other.Version(), n.Version()) > 0 && !n.isOverridden()
}

// loadDeps makes n's edges from its manifest, in Arborist's order: peers,
// then dependencies, optionalDependencies, and, for a top node,
// devDependencies, a later kind replacing an earlier one of the same name.
func (n *Node) loadDeps() {
	n.loadEdges(n.isTop() && !n.virtual)
}

// loadRegistryDeps is loadDeps for a package from the registry, which is
// made before it has a place in the tree but is never a top node: its
// devDependencies are not edges, as npm builds the node with its parent.
func (n *Node) loadRegistryDeps() {
	n.loadEdges(false)
}

// loadEdges makes n's edges with the specs its manifest asks for; reload
// applies the overrides.
func (n *Node) loadEdges(dev bool) {
	n.EdgesOut = map[string]*Edge{}
	if n.Link {
		return
	}
	add := func(key string, typ edgeType, keep func(name string) bool) {
		names, specs := n.Pkg.Strings(key)
		for _, name := range names {
			if keep != nil && !keep(name) {
				continue
			}
			at := len(n.EdgesOut)
			if cur := n.EdgesOut[name]; cur != nil {
				if cur.Type == edgeWorkspace {
					continue
				}
				at = cur.at
			}
			spec := specs[name]
			n.EdgesOut[name] = &Edge{From: n, Name: name, Spec: spec, rawSpec: spec, Type: typ, at: at}
		}
	}
	meta := n.Pkg.Obj("peerDependenciesMeta")
	optionalPeer := func(name string) bool { return meta.Obj(name).Bool("optional") }
	add("peerDependencies", edgePeer, func(name string) bool { return !optionalPeer(name) })
	add("peerDependencies", edgePeerOptional, optionalPeer)
	add("dependencies", edgeProd, nil)
	add("optionalDependencies", edgeOptional, nil)
	if dev {
		add("devDependencies", edgeDev, nil)
	}
}

// Tree is a project's node_modules tree as its lockfile records it.
type Tree struct {
	Root *Node
	// LockfileVersion is the version the lockfile was written in.
	LockfileVersion int
	// lock is the document as read, for the fields beside packages.
	lock *Object
	// overrides is the root's override set, nil without overrides.
	overrides *overrideSet
	// Folder is the name npm gives a root whose package.json has no name:
	// its folder's, with the scope folder above it when that is one.
	Folder string
}

// Workspace is one workspace of a project: its directory relative to the
// lockfile and its package.json.
type Workspace struct {
	Dir string
	Pkg *Object
}

// Load reads lock, a package-lock.json, into a tree whose root is the
// project root package.json rootPkg, with its workspaces as they are on
// disk.
func Load(lock *Object, rootPkg *Object, workspaces []Workspace) (*Tree, error) {
	version := 0
	if n, ok := lock.Get("lockfileVersion").(interface{ String() string }); ok {
		fmt.Sscan(n.String(), &version)
	}
	if version < 2 {
		return nil, unsupported("package-lock.json version %d has no packages map", version)
	}
	packages := lock.Obj("packages")
	if packages == nil {
		return nil, unsupported("package-lock.json has no packages map")
	}
	t := &Tree{LockfileVersion: version, lock: lock}
	if err := t.readOverrides(rootPkg); err != nil {
		return nil, err
	}
	rootPkg = rootPkg.Clone()
	normalize(rootPkg)
	root := newNode("", rootPkg)
	root.isRoot = true
	if t.overrides != nil {
		root.ov = []*overrideSet{t.overrides}
	}
	t.Root = root

	wsByDir := map[string]Workspace{}
	for _, ws := range workspaces {
		wsByDir[ws.Dir] = ws
	}
	nodes := map[string]*Node{"": root}
	var links []string
	locations := slices.Clone(packages.Keys())
	for _, loc := range locations {
		if loc == "" {
			continue
		}
		entry, ok := packages.Get(loc).(*Object)
		if !ok {
			return nil, fmt.Errorf("package-lock.json entry %q is not an object", loc)
		}
		if entry.Bool("link") {
			links = append(links, loc)
			continue
		}
		n := newNode(nameFromLocation(loc), entry.Clone())
		if !strings.Contains("/"+loc, "/node_modules/") {
			n.dir = loc
			if ws, ok := wsByDir[loc]; ok {
				n.Pkg = ws.Pkg.Clone()
				normalize(n.Pkg)
			}
		}
		n.Resolved = entry.String("resolved")
		n.Integrity = entry.String("integrity")
		n.HasShrinkwrap = entry.Bool("hasShrinkwrap")
		n.InBundle = entry.Bool("inBundle")
		n.Extraneous = entry.Bool("extraneous")
		n.Peer = entry.Bool("peer")
		n.Dev = entry.Bool("dev")
		n.Optional = entry.Bool("optional")
		n.DevOptional = entry.Bool("devOptional") || n.Dev || n.Optional
		// What the entry holds that only the lockfile has, the package
		// does not.
		for _, k := range []string{"resolved", "integrity", "link", "dev", "optional", "devOptional", "peer", "extraneous", "inBundle"} {
			n.Pkg.Delete(k)
		}
		if n.Pkg.String("name") == "" {
			n.Pkg.Set("name", n.Name)
		}
		nodes[loc] = n
	}
	// Place each node under its parent, shallowest first.
	slices.SortFunc(locations, func(a, b string) int { return len(a) - len(b) })
	for _, loc := range locations {
		n := nodes[loc]
		if loc == "" || n == nil {
			continue
		}
		if n.dir != "" {
			fsParent := root
			for d := path.Dir(loc); d != "." && d != ""; d = path.Dir(d) {
				if p := nodes[d]; p != nil && p.dir != "" {
					fsParent = p
					break
				}
			}
			n.FsParent = fsParent
			fsParent.FsChildren = append(fsParent.FsChildren, n)
			continue
		}
		parentLoc := parentLocation(loc)
		parent := nodes[parentLoc]
		if parent == nil {
			return nil, unsupported("package-lock.json entry %q has no parent entry %q", loc, parentLoc)
		}
		n.Parent = parent
		parent.Children[n.Name] = n
	}
	for _, loc := range links {
		entry := packages.Obj(loc)
		target := nodes[entry.String("resolved")]
		if target == nil {
			return nil, unsupported("package-lock.json link %q points at %q, which it does not list", loc, entry.String("resolved"))
		}
		if target.dir == "" {
			return nil, unsupported("package-lock.json link %q points inside node_modules", loc)
		}
		l := newNode(nameFromLocation(loc), target.Pkg)
		l.Link, l.Target = true, target
		parent := nodes[parentLocation(loc)]
		if parent == nil {
			return nil, unsupported("package-lock.json entry %q has no parent entry", loc)
		}
		l.Parent = parent
		parent.Children[l.Name] = l
		nodes[loc] = l
	}
	// Workspaces on disk that the lockfile does not know yet need npm's
	// workspace mapping; leave them to it.
	for _, ws := range workspaces {
		if n := nodes[ws.Dir]; n == nil || n.dir == "" {
			return nil, unsupported("workspace %s is not in package-lock.json yet", ws.Dir)
		}
	}
	t.loadAllDeps()
	// The root's workspace edges: each workspace the lockfile links.
	for _, loc := range links {
		l := nodes[loc]
		if l.Parent == root && l.Target.FsParent != nil && wsByDir[l.Target.dir].Pkg != nil {
			spec := "file:" + l.Target.dir
			root.EdgesOut[l.Name] = &Edge{From: root, Name: l.Name, Spec: spec, rawSpec: spec, Type: edgeWorkspace}
		}
	}
	reload(root)
	if err := t.overrideTrouble(); err != nil {
		return nil, err
	}
	// assertRootOverrides: an override may not change what the root itself
	// asks for.
	for _, e := range sortedEdges(root) {
		if e.Spec != e.rawSpec {
			return nil, unsupported("npm stops: override for %s@%s conflicts with direct dependency", e.Name, e.rawSpec)
		}
	}
	return t, nil
}

func (t *Tree) readOverrides(rootPkg *Object) error {
	ov := rootPkg.Obj("overrides")
	if ov.Len() == 0 {
		if rootPkg.Has("overrides") && ov == nil {
			return unsupported("overrides is not an object")
		}
		return nil
	}
	set, err := parseOverrides(ov)
	if err != nil {
		return err
	}
	t.overrides = set
	return nil
}

// overrideTrouble is the first case found where npm's overrides depend on
// the order it walks the tree in.
func (t *Tree) overrideTrouble() error {
	if t.overrides != nil && t.overrides.state.trouble != "" {
		return unsupported("%s", t.overrides.state.trouble)
	}
	return nil
}

func (t *Tree) loadAllDeps() {
	for _, n := range inventory(t.Root) {
		n.loadDeps()
	}
}

// nameFromLocation is the folder name at the end of a location:
// node_modules/@s/a gives @s/a.
func nameFromLocation(loc string) string {
	if i := strings.LastIndex(loc, "node_modules/"); i >= 0 {
		return loc[i+len("node_modules/"):]
	}
	base := path.Base(loc)
	if dir := path.Base(path.Dir(loc)); strings.HasPrefix(dir, "@") {
		return dir + "/" + base
	}
	return base
}

func parentLocation(loc string) string {
	i := strings.LastIndex(loc, "node_modules/")
	if i <= 0 {
		return ""
	}
	return strings.TrimSuffix(loc[:i], "/")
}

// inventory is every node of the tree under root, links included, in
// location order.
func inventory(root *Node) []*Node {
	var out []*Node
	var walk func(n *Node)
	walk = func(n *Node) {
		out = append(out, n)
		for _, c := range sortedChildren(n) {
			walk(c)
		}
		for _, c := range n.FsChildren {
			walk(c)
		}
	}
	walk(root)
	slices.SortStableFunc(out, func(a, b *Node) int { return LocaleCompare(a.Location(), b.Location()) })
	return out
}

func sortedChildren(n *Node) []*Node {
	out := make([]*Node, 0, len(n.Children))
	for _, c := range n.Children {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b *Node) int { return LocaleCompare(a.Name, b.Name) })
	return out
}

func sortedEdges(n *Node) []*Edge {
	out := make([]*Edge, 0, len(n.EdgesOut))
	for _, e := range n.EdgesOut {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b *Edge) int { return LocaleCompare(a.Name, b.Name) })
	return out
}

// loadedEdges is n's edges in the order loadEdges adds them: peers first.
func loadedEdges(n *Node) []*Edge {
	out := sortedEdges(n)
	slices.SortStableFunc(out, func(a, b *Edge) int { return a.at - b.at })
	return out
}

func sortedEdgesIn(n *Node) []*Edge {
	out := make([]*Edge, 0, len(n.EdgesIn))
	for e := range n.EdgesIn {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b *Edge) int {
		if c := LocaleCompare(a.From.Location(), b.From.Location()); c != 0 {
			return c
		}
		return LocaleCompare(a.Name, b.Name)
	})
	return out
}

// reload resolves every edge of the tree under root again, after the tree
// changed.
func reload(root *Node) {
	nodes := inventory(root)
	for _, n := range nodes {
		n.EdgesIn = map[*Edge]bool{}
	}
	for _, n := range nodes {
		for _, e := range n.EdgesOut {
			e.To = n.resolve(e.Name)
			if e.To != nil {
				e.To.EdgesIn[e] = true
			}
		}
	}
	computeOverrides(root, nodes)
}

// setParent moves n under parent's node_modules, in place of any node
// there of the same name.
func setParent(n, parent *Node) {
	if n.Parent != nil && n.Parent.Children[n.Name] == n {
		delete(n.Parent.Children, n.Name)
	}
	n.Parent = parent
	if parent != nil {
		if old := parent.Children[n.Name]; old != nil && old != n {
			old.Parent = nil
			markGone(old)
		}
		parent.Children[n.Name] = n
	}
}

// remove takes n and everything under it out of its tree.
func remove(n *Node) {
	if n.Parent != nil && n.Parent.Children[n.Name] == n {
		delete(n.Parent.Children, n.Name)
	}
	if n.FsParent != nil {
		n.FsParent.FsChildren = slices.DeleteFunc(n.FsParent.FsChildren, func(c *Node) bool { return c == n })
	}
	n.Parent, n.FsParent = nil, nil
	markGone(n)
}

func markGone(n *Node) {
	n.gone = true
	for _, c := range n.Children {
		markGone(c)
	}
}

// gatherDepSet is Arborist's gatherDepSet: set and what its edges reach
// through filter, less every node something outside the set depends on.
func gatherDepSet(set []*Node, filter func(*Edge) bool) map[*Node]bool {
	deps := map[*Node]bool{}
	order := []*Node{}
	for _, n := range set {
		if !deps[n] {
			deps[n] = true
			order = append(order, n)
		}
	}
	for i := 0; i < len(order); i++ {
		for _, e := range sortedEdges(order[i]) {
			if e.To != nil && filter(e) && !deps[e.To] {
				deps[e.To] = true
				order = append(order, e.To)
			}
		}
	}
	for changed := true; changed && len(deps) > 0; {
		changed = false
		for _, dep := range order {
			if !deps[dep] {
				continue
			}
			for _, e := range sortedEdgesIn(dep) {
				if !deps[e.From] && filter(e) {
					changed = true
					delete(deps, dep)
					break
				}
			}
		}
	}
	return deps
}

// deepestNestingTarget is the first of start and its parents that has no
// peer dependency on name: a peer cannot go under its own dependent.
func deepestNestingTarget(start *Node, name string) *Node {
	for _, target := range start.ancestry() {
		if target.isRoot || target.resolveParent() == nil {
			return target
		}
		if e := target.EdgesOut[name]; e == nil || !e.peer() {
			return target
		}
	}
	return start
}

// versionCompare compares two versions by semver, unparsable ones as
// equal.
func versionCompare(a, b string) int {
	va, err1 := npmsemver.Parse(a)
	vb, err2 := npmsemver.Parse(b)
	if err1 != nil || err2 != nil {
		return 0
	}
	return npmsemver.Compare(va, vb)
}

func versionGTE(a, b string) bool {
	va, err1 := npmsemver.Parse(a)
	vb, err2 := npmsemver.Parse(b)
	return err1 == nil && err2 == nil && npmsemver.Compare(va, vb) >= 0
}
