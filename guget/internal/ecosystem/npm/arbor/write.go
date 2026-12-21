package arbor

import (
	"encoding/json"
	"path"
	"slices"
	"strconv"
	"strings"
)

// swKeyOrder is the order npm writes a lockfile's leading keys in, at every
// level.
var swKeyOrder = []string{"name", "version", "lockfileVersion", "resolved", "integrity", "requires", "packages", "dependencies"}

// pkgMetaKeys are the manifest fields a lockfile entry keeps, in
// Shrinkwrap's order (the written order is json-stringify-nice's).
var pkgMetaKeys = []string{"version", "dependencies", "peerDependencies", "peerDependenciesMeta", "optionalDependencies",
	"bundleDependencies", "acceptDependencies", "funding", "engines", "os", "cpu", "libc", "_integrity", "license",
	"_hasShrinkwrap", "hasInstallScript", "bin", "deprecated", "workspaces"}

// metaField is metaFieldFromPkg: a field's value, with a license object
// cut to its type, and empty objects and false values left out.
func metaField(pkg *Object, key string) any {
	v := pkg.Get(key)
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		if !x {
			return nil
		}
	case string:
		if x == "" {
			return nil
		}
	case json.Number:
		if x == "0" {
			return nil
		}
	case *Object:
		if key == "license" && x.String("type") != "" {
			return x.String("type")
		}
		if x.Len() == 0 {
			return nil
		}
		return x.Clone()
	case []any:
		if len(x) == 0 {
			return nil
		}
		return cloneValue(x)
	}
	return v
}

// meta is Shrinkwrap.metaFromNode: n's lockfile entry.
func (n *Node) meta() *Object {
	m := NewObject()
	if n.Link {
		if n.Target != nil {
			m.Set("resolved", n.Target.Location())
		}
		m.Set("link", true)
		return m
	}
	for _, key := range pkgMetaKeys {
		if v := metaField(n.Pkg, key); v != nil {
			m.Set(strings.TrimPrefix(key, "_"), v)
		}
	}
	if pname := n.PackageName(); pname != "" && (n.isRoot || pname != n.Name || folderName(n.Location()) != pname) {
		m.Set("name", pname)
	}
	if n.isTop() {
		if dev := n.Pkg.Obj("devDependencies"); dev != nil {
			m.Set("devDependencies", dev.Clone())
		}
	}
	if n.Integrity != "" {
		m.Set("integrity", n.Integrity)
	}
	if n.InBundle {
		m.Set("inBundle", true)
	}
	if n.HasShrinkwrap {
		m.Set("hasShrinkwrap", true)
	}
	if n.hasInstallScript() {
		m.Set("hasInstallScript", true)
	}
	if n.Resolved != "" {
		m.Set("resolved", n.Resolved)
	}
	if n.Extraneous {
		m.Set("extraneous", true)
	} else {
		if n.Peer {
			m.Set("peer", true)
		}
		if n.Dev {
			m.Set("dev", true)
		}
		if n.Optional {
			m.Set("optional", true)
		}
		if n.DevOptional && !n.Dev && !n.Optional {
			m.Set("devOptional", true)
		}
	}
	return m
}

// hasInstallScript is Node.hasInstallScript.
func (n *Node) hasInstallScript() bool {
	if n.Pkg.Bool("hasInstallScript") {
		return true
	}
	scripts := n.Pkg.Obj("scripts")
	for _, k := range []string{"install", "preinstall", "postinstall"} {
		if s, _ := scripts.Get(k).(string); s != "" {
			return true
		}
	}
	return false
}

// folderName is @npmcli/name-from-folder for a location: the last part,
// with its scope when the folder above it is one.
func folderName(loc string) string {
	if loc == "" {
		return ""
	}
	base := path.Base(loc)
	if dir := path.Base(path.Dir(loc)); strings.HasPrefix(dir, "@") {
		return dir + "/" + base
	}
	return base
}

// commit is Shrinkwrap.commit: the lockfile document for the tree, with
// the fields it had beside packages kept.
func (t *Tree) commit() *Object {
	doc := NewObject()
	root := t.Root
	if name := root.PackageName(); name != "" {
		doc.Set("name", name)
	} else if t.Folder != "" {
		doc.Set("name", t.Folder)
	}
	if v := root.Version(); v != "" {
		doc.Set("version", v)
	}
	doc.Set("lockfileVersion", json.Number(strconv.Itoa(t.LockfileVersion)))
	if t.lock.Has("requires") || t.LockfileVersion <= 2 {
		doc.Set("requires", true)
	}
	for _, k := range t.lock.Keys() {
		switch k {
		case "name", "version", "lockfileVersion", "requires", "packages", "dependencies":
			continue
		}
		doc.Set(k, cloneValue(t.lock.Get(k)))
	}
	packages := NewObject()
	if m := root.meta(); m.Len() > 0 {
		packages.Set("", m)
	}
	for _, n := range inventory(root) {
		if n == root || n.gone {
			continue
		}
		loc := n.Location()
		if n.Extraneous && !strings.Contains("/"+loc, "/node_modules/") && (n.FsParent == nil || n.FsParent == root) {
			continue
		}
		packages.Set(loc, n.meta())
	}
	doc.Set("packages", packages)
	if t.LockfileVersion == 2 {
		deps := legacyDependencies(root)
		if deps.Len() > 0 {
			doc.Set("dependencies", deps)
		}
	}
	return doc
}

// topEntriesChanged reports whether the lockfile's entries for the root
// and the workspaces, as read, differ from what their package.json files
// say now. The tree is loaded with the edited files, so an edit that
// changes only those entries, such as an added package the tree already
// has, shows only here; npm writes them.
func (t *Tree) topEntriesChanged(f Format) bool {
	orig, cur := t.lock.Obj("packages"), t.commit().Obj("packages")
	top := func(loc string) bool { return !strings.Contains("/"+loc, "/node_modules/") }
	for _, loc := range cur.Keys() {
		if top(loc) && string(Stringify(cur.Obj(loc), nil, f)) != string(Stringify(orig.Obj(loc), nil, f)) {
			return true
		}
	}
	for _, loc := range orig.Keys() {
		if top(loc) && !cur.Has(loc) {
			return true
		}
	}
	return false
}

// legacyDependencies is the dependencies tree a version 2 lockfile keeps
// for npm 6 (Shrinkwrap's buildLegacyLockfile), under root.
func legacyDependencies(root *Node) *Object {
	deps := NewObject()
	for _, kid := range sortedChildren(root) {
		deps.Set(kid.Name, legacyEntry(kid, []*Node{root}))
	}
	return deps
}

func legacyEntry(n *Node, ancestors []*Node) *Object {
	lock := NewObject()
	target := n
	if n.Link && n.Target != nil {
		target = n.Target
	}
	// The spec npm 6 would say this came from: the shallowest valid
	// dependent's.
	var from *Edge
	for _, e := range sortedEdgesIn(n) {
		if !e.valid() {
			continue
		}
		if from == nil || strings.Count(e.From.Location(), "node_modules") < strings.Count(from.From.Location(), "node_modules") {
			from = e
		}
	}
	p := parsedSpec{kind: specRange}
	if from != nil {
		p = parseSpec(n.Name, from.Spec)
	}
	switch {
	case n.Link && n.Target != nil:
		lock.Set("version", "file:"+n.Target.Location())
	case p.kind == specFile || p.kind == specRemote:
		lock.Set("version", from.Spec)
	case p.kind == specGit:
		lock.Set("version", n.Resolved)
		lock.Set("from", from.Spec)
	case n.PackageName() != "" && n.PackageName() != n.Name:
		lock.Set("version", "npm:"+n.PackageName()+"@"+n.Version())
	case n.Version() != "":
		lock.Set("version", n.Version())
	}
	if n.InBundle {
		lock.Set("bundled", true)
	}
	if n.Resolved != "" && !n.Link && p.kind != specGit && p.kind != specFile && p.kind != specDirectory && p.kind != specRemote {
		lock.Set("resolved", n.Resolved)
	}
	if n.Integrity != "" {
		lock.Set("integrity", n.Integrity)
	}
	if n.Extraneous {
		lock.Set("extraneous", true)
	} else if !n.Link {
		if n.Peer {
			lock.Set("peer", true)
		}
		if n.DevOptional && !n.Dev && !n.Optional {
			lock.Set("devOptional", true)
		}
		if n.Dev {
			lock.Set("dev", true)
		}
		if n.Optional {
			lock.Set("optional", true)
		}
	}
	if len(target.EdgesOut) > 0 {
		// npm leaves peers out but keeps requires, empty for a package
		// whose dependencies are all peers.
		req := NewObject()
		for _, e := range sortedEdgesByLoad(target) {
			if e.peer() {
				continue
			}
			req.Set(e.Name, e.Spec)
		}
		lock.Set("requires", req)
	}
	kids := sortedChildren(target)
	if len(kids) > 0 {
		sub := NewObject()
		next := append(slices.Clone(ancestors), target)
		for _, kid := range kids {
			if slices.Contains(ancestors, kid) {
				continue
			}
			sub.Set(kid.Name, legacyEntry(kid, next))
		}
		if sub.Len() > 0 {
			lock.Set("dependencies", sub)
		}
	}
	return lock
}

// sortedEdgesByLoad is n's edges by name; npm writes requires sorted anyway.
func sortedEdgesByLoad(n *Node) []*Edge { return sortedEdges(n) }
