package cargo

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// This file reads a workspace the way Cargo's resolver sees it: its
// members in Cargo's order (Workspace::find_members), and each member's
// dependencies with their features, sources and inherited fields
// (workspace/parser/mod.rs at cargo 0.101.0).

// errLockRefused is a workspace whose Cargo.lock guget leaves to Cargo;
// its text is the why.
type errLockRefused struct{ why string }

func (e *errLockRefused) Error() string { return e.why }

func refuse(format string, args ...any) error {
	return &errLockRefused{fmt.Sprintf(format, args...)}
}

// rawManifest is one Cargo.toml decoded.
type rawManifest struct {
	path string
	doc  map[string]any
}

func (m *rawManifest) table(keys ...string) map[string]any {
	if m == nil {
		return nil
	}
	cur := m.doc
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

func (m *rawManifest) hasPackage() bool   { return m.table("package") != nil }
func (m *rawManifest) hasWorkspace() bool { return m.table("workspace") != nil }

// lockWorkspace is a workspace's root and members, in Cargo's order.
type lockWorkspace struct {
	dir     string
	root    *rawManifest
	members []*rawManifest
	// outside are path packages the workspace depends on that are not
	// members: outside its folder, or excluded from it.
	outside []outsidePkg
}

// outsidePkg is a path package that is not a member, with the root of its
// own workspace when it is that root (nil otherwise).
type outsidePkg struct {
	m, root *rawManifest
}

// readFunc reads a file as the planned changes leave it.
type readFunc func(path string) ([]byte, error)

func decodeManifest(read readFunc, path string) (*rawManifest, error) {
	data, err := read(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &rawManifest{path: path, doc: doc}, nil
}

// loadLockWorkspace finds the members of the workspace whose Cargo.lock
// is in dir: every directory the members globs match, each with the
// path dependencies inside the workspace, then the root package. With lax
// set, for an estimate, it passes over what a write is refused for, and
// path packages in [patch] are among those outside.
func loadLockWorkspace(dir string, read readFunc, lax bool) (*lockWorkspace, error) {
	rootPath := filepath.Join(dir, "Cargo.toml")
	root, err := decodeManifest(read, rootPath)
	if err != nil {
		return nil, err
	}
	ws := &lockWorkspace{dir: dir, root: root}
	hasWS := root.hasWorkspace()
	if !hasWS && !root.hasPackage() {
		return nil, refuse("%s has no [package]", rootPath)
	}
	members := stringList(root.table("workspace")["members"])
	exclude := stringList(root.table("workspace")["exclude"])
	seen := map[string]bool{}
	var outside func(path string) error
	outside = func(path string) error {
		if seen[path] {
			return nil
		}
		seen[path] = true
		mdir := filepath.Dir(path)
		m, err := decodeManifest(read, path)
		if (err != nil || !m.hasPackage()) && lax {
			return nil
		}
		if err != nil || !m.hasPackage() {
			return refuse("path dependency %s is not a package guget reads", relOr(dir, mdir))
		}
		var own *rawManifest
		if m.hasWorkspace() {
			own = m
		} else if inheritsFromWorkspace(m) {
			if own = memberOf(read, path); own == nil && !lax {
				return refuse("path dependency %s inherits from a workspace guget does not find", relOr(dir, mdir))
			}
		}
		ws.outside = append(ws.outside, outsidePkg{m: m, root: own})
		decls, err := memberDecls(m, own, lax)
		if err != nil {
			return err
		}
		for _, d := range decls {
			if d.path == "" || d.dev {
				continue
			}
			next := filepath.Join(d.path, "Cargo.toml")
			if hasWS && within(dir, d.path) && !isExcluded(dir, next, members, exclude) {
				if lax {
					continue
				}
				return refuse("path dependency %s depends on %s in the workspace", relOr(dir, mdir), relOr(dir, d.path))
			}
			if err := outside(filepath.Clean(next)); err != nil {
				return err
			}
		}
		return nil
	}
	patched := func() error {
		if !lax {
			return nil
		}
		for _, entries := range root.table("patch") {
			t, _ := entries.(map[string]any)
			for name, v := range t {
				if d, err := parseDecl(root, root, name, v, "", true); err == nil && d.path != "" {
					if err := outside(filepath.Clean(filepath.Join(d.path, "Cargo.toml"))); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if !hasWS {
		// A package without [workspace] is the only member; its path
		// dependencies are packages of their own.
		seen[rootPath] = true
		ws.members = []*rawManifest{root}
		decls, err := memberDecls(root, root, lax)
		if err != nil {
			return nil, err
		}
		for _, d := range decls {
			if d.path != "" {
				if err := outside(filepath.Clean(filepath.Join(d.path, "Cargo.toml"))); err != nil {
					return nil, err
				}
			}
		}
		return ws, patched()
	}
	var find func(path string, pathDep bool) error
	find = func(path string, pathDep bool) error {
		path = filepath.Clean(path)
		if seen[path] {
			return nil
		}
		mdir := filepath.Dir(path)
		if pathDep && (!within(dir, mdir) || isExcluded(dir, path, members, exclude)) {
			// Not a member: a path package of its own.
			return outside(path)
		}
		if isExcluded(dir, path, members, exclude) {
			return nil
		}
		seen[path] = true
		m := root
		if path != rootPath {
			if m, err = decodeManifest(read, path); err != nil {
				if lax {
					return nil
				}
				return refuse("workspace member %s is unreadable", relOr(dir, mdir))
			}
		}
		if !m.hasPackage() {
			return nil
		}
		if m.hasWorkspace() && path != rootPath {
			if lax {
				return nil
			}
			return refuse("%s is a workspace of its own", relOr(dir, mdir))
		}
		ws.members = append(ws.members, m)
		decls, err := memberDecls(m, root, lax)
		if err != nil {
			return err
		}
		for _, d := range decls {
			if d.path != "" {
				if err := find(filepath.Join(d.path, "Cargo.toml"), true); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, pattern := range members {
		var dirs []string
		if lax {
			dirs = globDirs(dir, strings.Split(strings.TrimSuffix(filepath.ToSlash(pattern), "/"), "/"))
		} else if dirs, err = expandMemberGlob(dir, pattern); err != nil {
			return nil, err
		}
		for _, d := range dirs {
			if err := find(filepath.Join(d, "Cargo.toml"), false); err != nil {
				return nil, err
			}
		}
	}
	if err := find(rootPath, false); err != nil {
		return nil, err
	}
	return ws, patched()
}

func relOr(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// isExcluded is Cargo's WorkspaceRootConfig::is_excluded: under an
// exclude path and not under a members entry as written.
func isExcluded(root, manifest string, members, exclude []string) bool {
	under := func(p string) bool {
		p = filepath.Join(root, filepath.FromSlash(p))
		return manifest == p || strings.HasPrefix(manifest, p+string(filepath.Separator))
	}
	excluded := false
	for _, ex := range exclude {
		excluded = excluded || under(ex)
	}
	for _, m := range members {
		if under(m) {
			return false
		}
	}
	return excluded
}

// expandMemberGlob lists the directories a members entry matches, in the
// sorted order the glob crate walks them. A pattern that matches nothing
// is the path itself, which must then hold a member.
func expandMemberGlob(root, pattern string) ([]string, error) {
	if strings.Contains(pattern, "**") || strings.ContainsAny(pattern, "{}") {
		return nil, refuse("workspace members pattern %q", pattern)
	}
	segments := strings.Split(filepath.ToSlash(pattern), "/")
	dirs := []string{root}
	for _, seg := range segments {
		var next []string
		for _, d := range dirs {
			switch {
			case seg == "" || seg == ".":
				next = append(next, d)
			case seg == "..":
				next = append(next, filepath.Dir(d))
			case !strings.ContainsAny(seg, "*?["):
				next = append(next, filepath.Join(d, seg))
			default:
				entries, err := os.ReadDir(d)
				if err != nil {
					continue
				}
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					names = append(names, e.Name())
				}
				sort.Strings(names)
				for _, name := range names {
					if ok, _ := filepath.Match(seg, name); ok {
						next = append(next, filepath.Join(d, name))
					}
				}
			}
		}
		dirs = next
	}
	var out []string
	for _, d := range dirs {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			out = append(out, filepath.Clean(d))
		}
	}
	if len(out) == 0 {
		return nil, refuse("workspace member %s is missing", pattern)
	}
	return out, nil
}

func stringList(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// memberDecl is one dependency declaration of a member, with what it
// inherits from [workspace.dependencies] filled in.
type memberDecl struct {
	nameInToml      string
	pkg             string
	version         string
	hasVersion      bool
	path            string // absolute directory
	registry        string
	registryIndex   string
	git             string // the source Cargo.lock names, without its commit
	features        []string
	defaultFeatures bool
	optional        bool
	dev             bool
}

// memberDecls lists m's dependencies in Cargo's order: [dependencies],
// [dev-dependencies], [build-dependencies], then each [target.X] table
// in key order with its dependencies, build- and dev-dependencies; each
// table by key.
// memberOf is the root manifest of the workspace the package at path is a
// member of, as Cargo finds it: the nearest folder above with a
// [workspace] whose members list the package and whose exclude does not.
// Nil when that root does not list it, or the package names its root.
func memberOf(read readFunc, path string) *rawManifest {
	m, err := decodeManifest(read, path)
	if err != nil || m.table("package")["workspace"] != nil {
		return nil
	}
	pdir := filepath.Dir(path)
	for d := filepath.Dir(pdir); ; d = filepath.Dir(d) {
		if root, err := decodeManifest(read, filepath.Join(d, "Cargo.toml")); err == nil && root.hasWorkspace() {
			members := stringList(root.table("workspace")["members"])
			exclude := stringList(root.table("workspace")["exclude"])
			if isExcluded(d, path, members, exclude) {
				return nil
			}
			for _, pattern := range members {
				dirs, err := expandMemberGlob(d, pattern)
				if err != nil {
					return nil
				}
				if slices.Contains(dirs, pdir) {
					return root
				}
			}
			return nil
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// inheritsFromWorkspace reports whether m takes a field or a dependency
// from a workspace root ("workspace = true"), lints aside.
func inheritsFromWorkspace(m *rawManifest) bool {
	var walk func(v any) bool
	walk = func(v any) bool {
		t, ok := v.(map[string]any)
		if !ok {
			return false
		}
		if t["workspace"] == true {
			return true
		}
		for _, child := range t {
			if walk(child) {
				return true
			}
		}
		return false
	}
	for key, v := range m.doc {
		if key != "lints" && walk(v) {
			return true
		}
	}
	return false
}

func memberDecls(m, root *rawManifest, lax bool) ([]memberDecl, error) {
	edition := packageField(m, root, "edition")
	var out []memberDecl
	add := func(t map[string]any, dev bool) error {
		names := make([]string, 0, len(t))
		for k := range t {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			d, err := parseDecl(m, root, name, t[name], edition, lax)
			if err != nil && lax {
				continue
			}
			if err != nil {
				return err
			}
			d.dev = dev
			out = append(out, d)
		}
		return nil
	}
	tables := func(prefix map[string]any, kinds ...string) []map[string]any {
		var ts []map[string]any
		for _, k := range kinds {
			if t, ok := prefix[k].(map[string]any); ok {
				ts = append(ts, t)
			}
		}
		return ts
	}
	order := []struct {
		kinds []string
		dev   bool
	}{{[]string{"dependencies"}, false}, {[]string{"dev-dependencies", "dev_dependencies"}, true}, {[]string{"build-dependencies", "build_dependencies"}, false}}
	for _, o := range order {
		for _, t := range tables(m.doc, o.kinds...) {
			if err := add(t, o.dev); err != nil {
				return nil, err
			}
		}
	}
	targets := m.table("target")
	keys := make([]string, 0, len(targets))
	for k := range targets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t, _ := targets[k].(map[string]any)
		targetOrder := []struct {
			kinds []string
			dev   bool
		}{{[]string{"dependencies"}, false}, {[]string{"build-dependencies", "build_dependencies"}, false}, {[]string{"dev-dependencies", "dev_dependencies"}, true}}
		for _, o := range targetOrder {
			for _, dt := range tables(t, o.kinds...) {
				if err := add(dt, o.dev); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// packageField is a [package] string field, or the root's
// [workspace.package] value for field.workspace = true.
func packageField(m, root *rawManifest, field string) string {
	pkg := m.table("package")
	switch v := pkg[field].(type) {
	case string:
		return v
	case map[string]any:
		if v["workspace"] == true && root != nil {
			s, _ := root.table("workspace", "package")[field].(string)
			return s
		}
	}
	return ""
}

func parseDecl(m, root *rawManifest, name string, v any, edition string, lax bool) (memberDecl, error) {
	d := memberDecl{nameInToml: name, defaultFeatures: true}
	base := filepath.Dir(m.path)
	var t map[string]any
	switch v := v.(type) {
	case string:
		d.version, d.hasVersion = v, true
		return d, nil
	case map[string]any:
		t = v
	default:
		return d, refuse("dependency %s of %s is unreadable", name, filepath.Base(base))
	}
	if t["workspace"] == true {
		wsDep := root.table("workspace", "dependencies")[name]
		if wsDep == nil {
			return d, refuse("the workspace does not declare %s", name)
		}
		inherited, err := parseDecl(root, root, name, wsDep, edition, lax)
		if err != nil {
			return d, err
		}
		memberDefault, hasMemberDefault := boolField(t, "default-features", "default_features")
		wsT, _ := wsDep.(map[string]any)
		wsDefault, hasWSDefault := boolField(wsT, "default-features", "default_features")
		if edition >= "2024" && len(edition) == 4 {
			if hasMemberDefault {
				inherited.defaultFeatures = memberDefault
			}
		} else if hasMemberDefault && memberDefault && hasWSDefault && !wsDefault {
			inherited.defaultFeatures = true
		}
		inherited.features = append(inherited.features, stringList(t["features"])...)
		inherited.optional = t["optional"] == true
		inherited.nameInToml = name
		return inherited, nil
	}
	for key := range t {
		switch key {
		case "version", "path", "registry", "package", "features", "default-features", "default_features", "optional", "public":
		case "git", "branch", "tag", "rev":
			if !lax {
				return d, refuse("%s is a git dependency", name)
			}
		default:
			if !lax {
				return d, refuse("dependency %s sets %s", name, key)
			}
		}
	}
	if s, ok := t["version"].(string); ok {
		d.version, d.hasVersion = s, true
	}
	if s, ok := t["path"].(string); ok {
		d.path = filepath.Clean(filepath.Join(base, filepath.FromSlash(s)))
	}
	d.registry, _ = t["registry"].(string)
	d.registryIndex, _ = t["registry-index"].(string)
	if s, ok := t["git"].(string); ok {
		d.git = "git+" + s
		for _, key := range []string{"branch", "tag", "rev"} {
			if at, ok := t[key].(string); ok {
				d.git += "?" + key + "=" + at
				break
			}
		}
	}
	d.pkg, _ = t["package"].(string)
	d.features = stringList(t["features"])
	if b, ok := boolField(t, "default-features", "default_features"); ok {
		d.defaultFeatures = b
	}
	d.optional = t["optional"] == true
	return d, nil
}

func boolField(t map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if b, ok := t[k].(bool); ok {
			return b, true
		}
	}
	return false, false
}

// memberSummary is m as the resolver activates it: source "path+" and its
// directory, all its dependencies, its [features] with implicit features
// for optional dependencies.
func memberSummary(m, root *rawManifest, sourceOf func(d memberDecl) (string, error), lax bool) (*pkgSummary, error) {
	pkg := m.table("package")
	name, _ := pkg["name"].(string)
	if name == "" {
		return nil, refuse("%s has no package name", m.path)
	}
	ver := packageField(m, root, "version")
	if ver == "" {
		ver = "0.0.0"
	}
	v, build, err := splitBuild(ver)
	if err != nil && !lax {
		return nil, refuse("%s version %q", name, ver)
	}
	s := &pkgSummary{name: name, version: ver, v: v, build: build, source: "path+" + filepath.Dir(m.path), member: true}
	s.links, _ = pkg["links"].(string)
	if rv, ok := parseRustVersion(packageField(m, root, "rust-version")); ok {
		s.rust = &rv
	}
	decls, err := memberDecls(m, root, lax)
	if err != nil {
		return nil, err
	}
	for _, d := range decls {
		rd := &resolveDep{nameInToml: d.nameInToml, pkgName: d.nameInToml, features: nonEmpty(d.features),
			defaultFeatures: d.defaultFeatures, optional: d.optional, dev: d.dev, reqText: d.version}
		if d.pkg != "" {
			rd.pkgName = d.pkg
		}
		switch {
		case d.path != "":
			rd.source = "path+" + d.path
		default:
			src, err := sourceOf(d)
			if err != nil {
				return nil, err
			}
			rd.source = src
		}
		if !d.hasVersion {
			rd.any = true
			rd.reqText = "*"
		} else if rd.req, err = parseReq(d.version); err != nil {
			if lax {
				rd.any = true
				s.deps = append(s.deps, rd)
				continue
			}
			return nil, refuse("%s requirement %q", d.nameInToml, d.version)
		}
		s.deps = append(s.deps, rd)
	}
	own := map[string][]string{}
	for k, list := range m.table("features") {
		own[k] = stringList(list)
	}
	s.features = buildFeatures(own, s.deps)
	return s, nil
}

func nonEmpty(list []string) []string {
	var out []string
	for _, s := range list {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
