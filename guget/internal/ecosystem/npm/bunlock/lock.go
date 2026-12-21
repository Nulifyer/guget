// Package bunlock writes bun.lock as bun install does after a manifest
// edit: it loads the lockfile into bun's package graph, resolves the
// dependencies the manifests changed the way bun's resolver picks
// versions, hoists the graph into node_modules folders as bun's tree
// builder does, and prints it back in bun's text format. It asks a
// Registry for package documents and runs no bun.
//
// It covers registry packages and workspaces. A lockfile or a change it
// does not write exactly as bun does is refused with ErrUnsupported.
package bunlock

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
)

// ErrUnsupported marks a lockfile or a change the writer leaves to bun.
var ErrUnsupported = errors.New("unsupported")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

// Behavior is a dependency's kind, bun's bits.
type Behavior uint8

const (
	Prod      Behavior = 1 << 1
	Optional  Behavior = 1 << 2
	Dev       Behavior = 1 << 3
	Peer      Behavior = 1 << 4
	Workspace Behavior = 1 << 5
	// Bundled marks a dependency its package ships inside its tarball;
	// it orders as its other bits do.
	Bundled Behavior = 1 << 6
)

func (b Behavior) isOptionalPeer() bool { return b&Peer != 0 && b&Optional != 0 }

// cmpBehavior is bun's order for hoisting a package's dependencies:
// workspaces, then dev, optional, prod, peer.
func cmpBehavior(l, r Behavior) int {
	if l == r {
		return 0
	}
	l, r = l&^Bundled, r&^Bundled
	if l == r {
		return 0
	}
	// An optional peer orders with the peers, not the optional
	// dependencies.
	has := func(b, bit Behavior) bool {
		if bit == Optional {
			return b&Optional != 0 && b&Peer == 0
		}
		return b&bit != 0
	}
	for _, bit := range []Behavior{Workspace, Dev, Optional, Prod, Peer} {
		if has(l, bit) != has(r, bit) {
			if has(l, bit) {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Dep is one declared dependency: its name, its range as written, and its
// kind.
type Dep struct {
	Name, Range string
	Behavior    Behavior
	// Catalog is the "catalog:" literal a workspace's dependency names,
	// whose entry Range then holds.
	Catalog string
}

// literal is the range as the manifest writes it.
func (d Dep) literal() string {
	if d.Catalog != "" {
		return d.Catalog
	}
	return d.Range
}

// Catalogs are a project's catalogs: the default one and named groups,
// each name to range.
type Catalogs struct {
	Default []Dep
	Groups  []CatalogGroup
}

// CatalogGroup is a named catalog.
type CatalogGroup struct {
	Name    string
	Entries []Dep
}

// Bin is a package's bin as bun stores it: one file (File), one named
// file (Names/Paths of length 1), a map, or a directory (Dir).
type Bin struct {
	File  string
	Dir   string
	Names []string
	Paths []string
	// Map distinguishes a one-entry map ({ "a": "x" }) written with the
	// map form from a named file; bun writes both alike on one line.
	set bool
}

func (b Bin) none() bool { return !b.set }

// Info is a package's entry details, what bun's line keeps of its
// manifest.
type Info struct {
	Deps             []Dep
	OS, CPU          uint16
	Libc             uint8
	HasInstallScript bool
	Bin              Bin
}

// Package is one entry of the packages object: a registry package at a
// version, or a workspace link.
type Package struct {
	Name string
	// Version is the npm version, or the workspace path for a workspace.
	Version   string
	Workspace bool
	// URL is the tarball URL, "" for one under the npm registry.
	URL       string
	Integrity string
	Info      Info
}

func (p *Package) id() string {
	if p.Workspace {
		return p.Name + "@workspace:" + p.Version
	}
	return p.Name + "@" + p.Version
}

// WorkspaceEntry is one project of the workspaces object.
type WorkspaceEntry struct {
	Path    string // "" for the root
	Name    string
	Version string
	// Bin is the workspace's bin as package.json has it: a string, or an
	// object of strings in its own order; nil for none.
	Bin  any
	Deps []Dep
}

// Lockfile is a parsed bun.lock.
type Lockfile struct {
	Version       int
	ConfigVersion int
	// NoConfigVersion is set for a lockfile without configVersion (bun
	// 1.2), which bun 1.3 and later read as 0 and write so.
	NoConfigVersion bool
	Workspaces      []*WorkspaceEntry
	// Trusted is trustedDependencies as bun.lock lists it; nil for none,
	// empty for "[]".
	Trusted []string
	// Patched is patchedDependencies, name@version to the patch's path,
	// in its order.
	Patched []Dep
	// Catalogs are bun.lock's catalog and catalogs, in its order.
	Catalogs Catalogs
	// Overrides are bun.lock's overrides, name to range, in its order.
	Overrides []Dep
	// Keys are the packages object's keys in order, with the package
	// each holds.
	Keys     []string
	Packages map[string]*Package
	// Bundled are the keys of packages their dependent bundles.
	Bundled map[string]bool
}

// stripTrailingCommas removes commas that directly precede a closing
// brace or bracket, outside strings, so bun.lock decodes as JSON.
func stripTrailingCommas(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\n' || data[j] == '\r' || data[j] == '\t') {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// plain reports whether s needs no escape in JSON and is ASCII, so bun
// writes it as it is.
func plain(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

var groupKeys = []struct {
	key string
	b   Behavior
}{
	{"dependencies", Prod},
	{"devDependencies", Dev},
	{"optionalDependencies", Optional},
	{"peerDependencies", Peer},
}

// Parse reads a bun.lock.
func Parse(data []byte) (*Lockfile, error) {
	v, err := arbor.Parse(stripTrailingCommas(data))
	if err != nil {
		return nil, fmt.Errorf("bun.lock: %w", err)
	}
	doc, ok := v.(*arbor.Object)
	if !ok {
		return nil, errors.New("bun.lock is not an object")
	}
	l := &Lockfile{Packages: map[string]*Package{}, Bundled: map[string]bool{}}
	for _, key := range doc.Keys() {
		switch key {
		case "lockfileVersion", "configVersion", "workspaces", "packages", "trustedDependencies", "patchedDependencies", "overrides", "catalog", "catalogs":
		default:
			return nil, unsupported("bun.lock has %s", key)
		}
	}
	l.Version, err = intField(doc, "lockfileVersion")
	if err != nil {
		return nil, err
	}
	if doc.Has("configVersion") {
		if l.ConfigVersion, err = intField(doc, "configVersion"); err != nil {
			return nil, err
		}
	} else {
		l.NoConfigVersion = true
	}
	ws := doc.Obj("workspaces")
	if ws == nil {
		return nil, errors.New("bun.lock has no workspaces")
	}
	for _, path := range ws.Keys() {
		w, err := parseWorkspace(path, ws.Obj(path))
		if err != nil {
			return nil, err
		}
		l.Workspaces = append(l.Workspaces, w)
	}
	if doc.Has("trustedDependencies") {
		l.Trusted, err = stringList(doc.Get("trustedDependencies"))
		if err != nil {
			return nil, err
		}
		if l.Trusted == nil {
			l.Trusted = []string{}
		}
	}
	if doc.Has("catalog") {
		if l.Catalogs.Default, err = catalogEntries(doc.Get("catalog"), "catalog"); err != nil {
			return nil, err
		}
	}
	if doc.Has("catalogs") {
		o := doc.Obj("catalogs")
		if o == nil {
			return nil, errors.New("bun.lock: catalogs is not an object")
		}
		for _, k := range o.Keys() {
			e, err := catalogEntries(o.Get(k), "catalogs."+k)
			if err != nil {
				return nil, err
			}
			l.Catalogs.Groups = append(l.Catalogs.Groups, CatalogGroup{Name: k, Entries: e})
		}
	}
	if doc.Has("patchedDependencies") {
		o := doc.Obj("patchedDependencies")
		if o == nil {
			return nil, errors.New("bun.lock: patchedDependencies is not an object")
		}
		for _, k := range o.Keys() {
			v, ok := o.Get(k).(string)
			if !ok {
				return nil, errors.New("bun.lock: a patchedDependencies path is not a string")
			}
			l.Patched = append(l.Patched, Dep{Name: k, Range: v})
		}
	}
	if doc.Has("overrides") {
		o := doc.Obj("overrides")
		if o == nil {
			return nil, errors.New("bun.lock: overrides is not an object")
		}
		for _, k := range o.Keys() {
			v, ok := o.Get(k).(string)
			if !ok {
				return nil, unsupported("bun.lock has scoped overrides")
			}
			l.Overrides = append(l.Overrides, Dep{Name: k, Range: v})
		}
	}
	pkgs := doc.Obj("packages")
	if pkgs == nil {
		return nil, errors.New("bun.lock has no packages")
	}
	for _, key := range pkgs.Keys() {
		arr, ok := pkgs.Get(key).([]any)
		if !ok {
			return nil, fmt.Errorf("bun.lock: package %s is not an array", key)
		}
		p, bundled, err := parsePackage(key, arr)
		if err != nil {
			return nil, err
		}
		if bundled {
			l.Bundled[key] = true
		}
		l.Keys = append(l.Keys, key)
		l.Packages[key] = p
	}
	return l, nil
}

func intField(o *arbor.Object, key string) (int, error) {
	n, err := strconv.Atoi(fmt.Sprint(o.Get(key)))
	if err != nil {
		return 0, fmt.Errorf("bun.lock: %s is not a number", key)
	}
	return n, nil
}

func parseWorkspace(path string, o *arbor.Object) (*WorkspaceEntry, error) {
	if o == nil {
		return nil, fmt.Errorf("bun.lock: workspace %q is not an object", path)
	}
	w := &WorkspaceEntry{Path: path}
	var optionalPeers []string
	for _, key := range o.Keys() {
		switch key {
		case "name":
			w.Name = o.String(key)
		case "version":
			w.Version = o.String(key)
		case "dependencies", "devDependencies", "optionalDependencies", "peerDependencies":
			deps, err := stringMap(o.Obj(key))
			if err != nil {
				return nil, fmt.Errorf("bun.lock: workspace %q %s: %w", path, key, err)
			}
			b := groupBehavior(key)
			for _, d := range deps {
				w.Deps = append(w.Deps, Dep{Name: d[0], Range: d[1], Behavior: b})
			}
		case "bin":
			if path == "" {
				return nil, unsupported("workspace %q has %s", path, key)
			}
			switch b := o.Get(key).(type) {
			case string:
				w.Bin = b
			case *arbor.Object:
				if _, err := stringMap(b); err != nil || b.Len() == 0 {
					return nil, unsupported("workspace %q has a bin that is not a string map", path)
				}
				w.Bin = b
			default:
				return nil, unsupported("workspace %q has a bin that is not a string map", path)
			}
		case "optionalPeers":
			names, err := stringList(o.Get(key))
			if err != nil {
				return nil, err
			}
			optionalPeers = names
		default:
			return nil, unsupported("workspace %q has %s", path, key)
		}
	}
	markOptionalPeers(w.Deps, optionalPeers)
	return w, nil
}

func groupBehavior(key string) Behavior {
	for _, g := range groupKeys {
		if g.key == key {
			return g.b
		}
	}
	return 0
}

func markOptionalPeers(deps []Dep, names []string) {
	for i := range deps {
		if deps[i].Behavior&Peer != 0 && slices.Contains(names, deps[i].Name) {
			deps[i].Behavior |= Optional
		}
	}
}

func stringMap(o *arbor.Object) ([][2]string, error) {
	if o == nil {
		return nil, errors.New("not an object")
	}
	var out [][2]string
	for _, k := range o.Keys() {
		s, ok := o.Get(k).(string)
		if !ok {
			return nil, fmt.Errorf("%s is not a string", k)
		}
		out = append(out, [2]string{k, s})
	}
	return out, nil
}

func stringList(v any) ([]string, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, errors.New("bun.lock: a list is not an array")
	}
	var out []string
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, errors.New("bun.lock: a list holds a non-string")
		}
		out = append(out, s)
	}
	return out, nil
}

// splitID splits "name@resolution", the name possibly scoped.
func splitID(id string) (name, res string, ok bool) {
	at := strings.Index(id[min(1, len(id)):], "@")
	if at < 0 {
		return "", "", false
	}
	at++
	return id[:at], id[at+1:], true
}

// parsePackage reads one entry of the packages object, and whether its
// key's dependent bundles it.
func parsePackage(key string, arr []any) (*Package, bool, error) {
	if len(arr) == 0 {
		return nil, false, fmt.Errorf("bun.lock: package %s is empty", key)
	}
	id, _ := arr[0].(string)
	name, res, ok := splitID(id)
	if !ok {
		return nil, false, fmt.Errorf("bun.lock: package %s has no name@version", key)
	}
	p := &Package{Name: name}
	if path, ok := strings.CutPrefix(res, "workspace:"); ok {
		if len(arr) != 1 {
			return nil, false, unsupported("workspace package %s has more than its path", key)
		}
		p.Workspace, p.Version = true, path
		return p, false, nil
	}
	for _, prefix := range []string{"file:", "link:", "git+", "github:", "root:", "http:", "https:"} {
		if strings.HasPrefix(res, prefix) {
			return nil, false, unsupported("%s is not from a registry (%s)", key, id)
		}
	}
	if len(arr) != 4 {
		return nil, false, unsupported("%s is not from a registry (%s)", key, id)
	}
	p.Version = res
	url, ok1 := arr[1].(string)
	info, ok2 := arr[2].(*arbor.Object)
	integrity, ok3 := arr[3].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil, false, fmt.Errorf("bun.lock: package %s is malformed", key)
	}
	p.URL, p.Integrity = url, integrity
	var err error
	var bundled bool
	if p.Info, bundled, err = parseInfo(key, info); err != nil {
		return nil, false, err
	}
	return p, bundled, nil
}

// parseInfo reads a package's info object, and whether it says the
// package is bundled.
func parseInfo(key string, o *arbor.Object) (info Info, bundled bool, err error) {
	var optionalPeers []string
	info.OS, info.CPU = osAll, cpuAll
	for _, k := range o.Keys() {
		switch k {
		case "dependencies", "optionalDependencies", "peerDependencies":
			deps, err := stringMap(o.Obj(k))
			if err != nil {
				return info, false, fmt.Errorf("bun.lock: %s %s: %w", key, k, err)
			}
			for _, d := range deps {
				info.Deps = append(info.Deps, Dep{Name: d[0], Range: d[1], Behavior: groupBehavior(k)})
			}
		case "optionalPeers":
			names, err := stringList(o.Get(k))
			if err != nil {
				return info, false, err
			}
			optionalPeers = names
		case "os":
			m, err := parseNegatable(o.Get(k), osNames)
			if err != nil {
				return info, false, fmt.Errorf("bun.lock: %s os: %w", key, err)
			}
			info.OS = m
		case "cpu":
			m, err := parseNegatable(o.Get(k), cpuNames)
			if err != nil {
				return info, false, fmt.Errorf("bun.lock: %s cpu: %w", key, err)
			}
			info.CPU = m
		case "libc":
			s := o.String(k)
			for i, n := range libcNames {
				if n == s {
					info.Libc = uint8(1) << (libcBits[i])
				}
			}
			if info.Libc == 0 {
				return info, false, fmt.Errorf("bun.lock: %s libc %q", key, s)
			}
		case "hasInstallScript":
			info.HasInstallScript = o.Bool(k)
		case "bin":
			b, err := parseBin(o.Get(k))
			if err != nil {
				return info, false, fmt.Errorf("bun.lock: %s bin: %w", key, err)
			}
			info.Bin = b
		case "binDir":
			s, ok := o.Get(k).(string)
			if !ok {
				return info, false, fmt.Errorf("bun.lock: %s binDir is not a string", key)
			}
			info.Bin = Bin{Dir: s, set: true}
		case "bundled":
			if o.Get(k) != true {
				return info, false, fmt.Errorf("bun.lock: %s bundled is not true", key)
			}
			bundled = true
		default:
			return info, false, unsupported("%s has %s", key, k)
		}
	}
	markOptionalPeers(info.Deps, optionalPeers)
	slices.SortStableFunc(info.Deps, func(a, b Dep) int { return strings.Compare(a.Name, b.Name) })
	return info, bundled, nil
}

func parseBin(v any) (Bin, error) {
	switch x := v.(type) {
	case string:
		return Bin{File: x, set: true}, nil
	case *arbor.Object:
		b := Bin{set: true}
		for _, k := range x.Keys() {
			s, ok := x.Get(k).(string)
			if !ok {
				return b, errors.New("a value is not a string")
			}
			b.Names = append(b.Names, k)
			b.Paths = append(b.Paths, s)
		}
		if len(b.Names) == 0 {
			return b, errors.New("empty")
		}
		return b, nil
	}
	return Bin{}, errors.New("not a string or an object")
}

// catalogEntries reads a catalog object, name to range, in its order.
func catalogEntries(v any, what string) ([]Dep, error) {
	o, ok := v.(*arbor.Object)
	if !ok {
		return nil, unsupported("%s is not an object", what)
	}
	var out []Dep
	for _, k := range o.Keys() {
		r, ok := o.Get(k).(string)
		if !ok {
			return nil, unsupported("%s.%s is not a string", what, k)
		}
		out = append(out, Dep{Name: k, Range: r})
	}
	return out, nil
}
