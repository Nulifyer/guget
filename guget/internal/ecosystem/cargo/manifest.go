package cargo

import (
	"cmp"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// manifest is what guget reads from one Cargo.toml.
type manifest struct {
	path       string
	hasPackage bool
	name       string
	// workspacePath is package.workspace, the path of the workspace root a
	// package names explicitly.
	workspacePath string
	// rustVersion is package.rust-version; rustVersionFromWorkspace is
	// rust-version.workspace = true, which takes the root's
	// workspace.package.rust-version, wsRustVersion.
	rustVersion              string
	rustVersionFromWorkspace bool
	wsRustVersion            string
	// edition, resolver and their workspace forms choose Cargo's resolver
	// version, and with it whether it honors rust-version.
	edition              string
	editionFromWorkspace bool
	wsEdition            string
	resolver             string
	wsResolver           string
	hasWorkspace         bool
	// patched is set by a [patch] or [replace] table.
	patched bool
	members []string
	exclude []string
	// deps are the package's dependencies in document order; wsDeps are
	// [workspace.dependencies].
	deps   []*depEntry
	wsDeps []*depEntry
}

// depEntry is one dependency declaration in a manifest.
type depEntry struct {
	key  string // the key it is declared under
	kind string // dependencies, dev-dependencies, build-dependencies, workspace
	// target is the cfg or triple of a [target.X.*] section, empty otherwise.
	target string

	version    string
	hasVersion bool
	// versionAt is the version string as the manifest holds it, for an
	// edit in place.
	versionAt toml.Value

	workspace bool   // foo.workspace = true
	optional  bool   // optional = true: built only when a feature asks
	pkg       string // package = "real-name"
	path      string
	git       string
	gitAt     string // "branch=x", "tag=x" or "rev=x"
	registry  string
	// registryIndex is a registry-index = "..." URL, which Cargo accepts on
	// a dependency in place of a named registry.
	registryIndex string
}

// crate is the name the dependency has in the registry.
func (d *depEntry) crate() string {
	if d.pkg != "" {
		return d.pkg
	}
	return d.key
}

// depSection maps a manifest's dependency table names to the Kind guget
// reports. Cargo still accepts the underscore spellings.
var depSection = map[string]string{
	"dependencies":       "dependencies",
	"dev-dependencies":   "dev-dependencies",
	"dev_dependencies":   "dev-dependencies",
	"build-dependencies": "build-dependencies",
	"build_dependencies": "build-dependencies",
}

func readManifest(path string) (*manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseManifest(path, data)
}

// parseManifest reads a Cargo.toml. A syntax error returns the error with a
// manifest built from the part before it.
func parseManifest(path string, data []byte) (*manifest, error) {
	doc, err := toml.Parse(data)
	m := &manifest{path: path, hasPackage: doc.Has("package"), hasWorkspace: doc.Has("workspace"), patched: doc.Has("patch") || doc.Has("replace")}
	entries := map[string]*depEntry{}
	for _, l := range doc.Values {
		p := l.Path
		switch {
		case len(p) >= 1 && p[0] == "package":
			if len(p) == 2 && p[1] == "name" && l.Kind == toml.String {
				m.name = l.Text
			}
			if len(p) == 2 && p[1] == "workspace" && l.Kind == toml.String {
				m.workspacePath = l.Text
			}
			if len(p) == 2 && p[1] == "rust-version" && l.Kind == toml.String {
				m.rustVersion = l.Text
			}
			if len(p) == 3 && p[1] == "rust-version" && p[2] == "workspace" && l.Kind == toml.Bool {
				m.rustVersionFromWorkspace = l.Bool()
			}
			if len(p) == 2 && p[1] == "edition" && l.Kind == toml.String {
				m.edition = l.Text
			}
			if len(p) == 3 && p[1] == "edition" && p[2] == "workspace" && l.Kind == toml.Bool {
				m.editionFromWorkspace = l.Bool()
			}
			if len(p) == 2 && p[1] == "resolver" && l.Kind == toml.String {
				m.resolver = l.Text
			}
		case len(p) >= 1 && p[0] == "workspace":
			if len(p) == 3 && p[1] == "package" && p[2] == "rust-version" && l.Kind == toml.String {
				m.wsRustVersion = l.Text
			}
			if len(p) == 3 && p[1] == "package" && p[2] == "edition" && l.Kind == toml.String {
				m.wsEdition = l.Text
			}
			if len(p) == 2 && p[1] == "resolver" && l.Kind == toml.String {
				m.wsResolver = l.Text
			}
			if len(p) == 2 && l.Kind == toml.Array {
				switch p[1] {
				case "members":
					m.members = l.Strings
				case "exclude":
					m.exclude = l.Strings
				}
			}
			if len(p) >= 3 && p[1] == "dependencies" {
				addLeaf(entries, &m.wsDeps, "workspace", "", p[2], p[3:], l)
			}
		case len(p) >= 2 && depSection[p[0]] != "":
			addLeaf(entries, &m.deps, depSection[p[0]], "", p[1], p[2:], l)
		case len(p) >= 4 && p[0] == "target" && depSection[p[2]] != "":
			addLeaf(entries, &m.deps, depSection[p[2]], p[1], p[3], p[4:], l)
		}
	}
	return m, err
}

// addLeaf files one value under the dependency it belongs to, creating the
// dependency on first sight so declarations keep document order.
func addLeaf(entries map[string]*depEntry, list *[]*depEntry, kind, target, key string, rest []string, l toml.Value) {
	id := kind + "\x00" + target + "\x00" + key
	e := entries[id]
	if e == nil {
		e = &depEntry{key: key, kind: kind, target: target}
		entries[id] = e
		*list = append(*list, e)
	}
	field := ""
	if len(rest) > 0 {
		field = rest[0]
	}
	if len(rest) > 1 || (len(rest) == 1 && toml.IsIndex(rest[0])) {
		return // features.x, array elements, and the like
	}
	switch {
	case field == "" && l.Kind == toml.String, field == "version" && l.Kind == toml.String:
		e.version, e.hasVersion, e.versionAt = l.Text, true, l
	case field == "optional" && l.Kind == toml.Bool:
		e.optional = l.Bool()
	case field == "workspace" && l.Kind == toml.Bool:
		e.workspace = l.Bool()
	case field == "package" && l.Kind == toml.String:
		e.pkg = l.Text
	case field == "path" && l.Kind == toml.String:
		e.path = cmp.Or(l.Text, ".")
	case field == "git" && l.Kind == toml.String:
		e.git = l.Text
	case (field == "branch" || field == "tag" || field == "rev") && l.Kind == toml.String:
		e.gitAt = field + "=" + l.Text
	case field == "registry" && l.Kind == toml.String:
		e.registry = l.Text
	case field == "registry-index" && l.Kind == toml.String:
		e.registryIndex = l.Text
	}
}

// expandMembers lists the member manifests of the workspace rooted at dir:
// every directory a members glob matches that holds a Cargo.toml and is not
// excluded. Members are read from disk, since the workspace walk skips
// directories such as packages/ and vendor/.
func expandMembers(dir string, members, exclude []string) []string {
	selected := map[string]bool{}
	for _, pattern := range members {
		pattern = strings.TrimPrefix(filepath.ToSlash(pattern), "./")
		pattern = strings.TrimSuffix(pattern, "/")
		for _, d := range globDirs(dir, strings.Split(pattern, "/")) {
			if excluded(dir, d, exclude) {
				continue
			}
			path := filepath.Join(d, "Cargo.toml")
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				selected[path] = true
			}
		}
	}
	out := make([]string, 0, len(selected))
	for path := range selected {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

// excluded reports whether member directory d is under one of the
// workspace's exclude paths, which Cargo matches as path prefixes.
func excluded(root, d string, exclude []string) bool {
	for _, ex := range exclude {
		ex = filepath.Join(root, filepath.FromSlash(ex))
		if d == ex || strings.HasPrefix(d, ex+string(filepath.Separator)) {
			return true
		}
		if ok, _ := filepath.Match(ex, d); ok {
			return true
		}
	}
	return false
}

func globDirs(dir string, segments []string) []string {
	if len(segments) == 0 || (len(segments) == 1 && segments[0] == "") {
		return []string{dir}
	}
	segment, rest := segments[0], segments[1:]
	switch {
	case segment == "" || segment == ".":
		return globDirs(dir, rest)
	case segment == "..":
		return globDirs(filepath.Dir(dir), rest)
	case segment == "**":
		out := globDirs(dir, rest)
		for _, child := range childDirs(dir) {
			out = append(out, globDirs(child, segments)...)
		}
		return out
	case !strings.ContainsAny(segment, "*?["):
		child := filepath.Join(dir, segment)
		if info, err := os.Stat(child); err == nil && info.IsDir() {
			return globDirs(child, rest)
		}
		return nil
	}
	var out []string
	for _, child := range childDirs(dir) {
		if ok, _ := filepath.Match(segment, filepath.Base(child)); ok {
			out = append(out, globDirs(child, rest)...)
		}
	}
	return out
}

func childDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() && name != "target" && !strings.HasPrefix(name, ".") {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out
}

func describeErr(path string, err error) string {
	return ecosystem.UnreadableWarning(path, err)
}
