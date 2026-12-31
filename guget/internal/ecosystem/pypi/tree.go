package pypi

import (
	"bufio"
	"bytes"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// lockTree is what a lockfile says is installed and what requires what:
// uv.lock, poetry.lock, pdm.lock, or a pip-tools (or uv pip compile)
// output file.
type lockTree struct {
	pkgs   []lockPkg
	byName map[string][]int // by normalized name
	// kind is the lockfile's name, or "" for a compiled requirements file.
	kind string
	// bare is set when the lockfile lists versions without saying what
	// requires what (pip-compile --no-annotate).
	bare bool
	// hash is the content hash Poetry and PDM leave of the pyproject.toml
	// they locked, and groups the groups PDM locked.
	hash   string
	groups []string
	// rootGroups are the dependency groups of a uv workspace whose root is
	// no package of its own.
	rootGroups map[string][]lockEdge
	// python is the Python a compiled file is for, when it says so, and
	// universal is set when that file covers every platform.
	python    *Version
	universal bool
	// pip is set for one pip-compile wrote, rather than uv.
	pip bool
	// leavesOut are packages pip-compile does not write.
	leavesOut map[string]bool
	// extras are the extras asked of each package (knows).
	extras map[int]map[string]bool
}

// lockPkg is one locked version of a package.
type lockPkg struct {
	name, key, version string
	// registry is the index it came from, when the lockfile says so;
	// elsewhere is what it came from instead: "git", "path", or "url".
	registry, elsewhere string
	// dir is where a uv workspace member or a path dependency is, from the
	// lockfile, with slashes.
	dir   string
	edges []lockEdge
	// declares are what a uv local package declared when it was locked;
	// declared is set when the lockfile has that.
	declares []lockDeclared
	declared bool
	// extras are those it was locked with, where the lockfile says so.
	extras []string
	// unasked are those a Poetry lockfile names without the requirements,
	// since nothing asked for them.
	unasked []string
	// direct is set for a compiled requirement that is there for an input
	// file, and inputs are those the lockfile names.
	direct bool
	inputs []string
}

// lockEdge is one dependency a locked package has.
type lockEdge struct {
	name   string
	extras []string
	// extra names the package's own extra that brings the edge in, or is
	// empty for an edge that always applies.
	extra string
	// group is set for an edge of a local package's dependency group.
	group bool
	// to is the package it was locked at, or -1 for every version locked
	// under the name.
	to int
	// spec is the version specifier the package declares for it, or empty
	// when the lockfile gives none or several (one per marker).
	spec string
}

// lockDeclared is one requirement uv.lock records of a local package.
type lockDeclared struct {
	name   string
	extras []string
	// elsewhere is "git", "path" or "url" for one that names no index.
	elsewhere string
}

// locksGroup reports whether the lockfile covers the group d is in:
// pdm.lock says which ones it does.
func (t *lockTree) locksGroup(d declared) bool {
	if len(t.groups) == 0 {
		return true
	}
	group := d.kind
	switch d.kind {
	case "dependencies":
		group = "default"
	case "optional":
		group = d.extra
	}
	return slices.ContainsFunc(t.groups, func(g string) bool { return normalize(g) == normalize(group) })
}

// lock is where each locked version came from, by name.
func (t *lockTree) lock() lock {
	l := lock{}
	for _, p := range t.pkgs {
		if p.name == "" || p.version == "" {
			continue
		}
		known := t.kind == "uv.lock" || t.kind == "poetry.lock"
		e := lockEntry{version: p.version, known: known}
		if known {
			e.registry = p.registry
		}
		l[p.key] = append(l[p.key], e)
	}
	return l
}

func newLockTree(kind string) *lockTree { return &lockTree{kind: kind, byName: map[string][]int{}} }

func (t *lockTree) add(p lockPkg) int {
	p.key = normalize(p.name)
	t.pkgs = append(t.pkgs, p)
	i := len(t.pkgs) - 1
	t.byName[p.key] = append(t.byName[p.key], i)
	return i
}

// readLockTree reads the lockfile at path.
func readLockTree(path string, data []byte) (*lockTree, error) {
	switch base := filepath.Base(path); base {
	case "uv.lock":
		return uvTree(data)
	case "poetry.lock":
		return poetryTree(data)
	case "pdm.lock":
		return pdmTree(data)
	}
	return compiledTree(data), nil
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
	Metadata     *struct {
		RequiresDist []map[string]any            `toml:"requires-dist"`
		RequiresDev  map[string][]map[string]any `toml:"requires-dev"`
	} `toml:"metadata"`
}

// uvElsewhere is what a uv.lock source is when it is no index, and the
// directory of a local one.
func uvElsewhere(source map[string]any) (kind, dir string) {
	for _, k := range []string{"editable", "virtual", "directory"} {
		if p, ok := source[k].(string); ok {
			return "path", path.Clean(filepath.ToSlash(p))
		}
	}
	switch {
	case source["git"] != nil:
		return "git", ""
	case source["url"] != nil:
		return "url", ""
	case source["path"] != nil:
		return "path", ""
	}
	return "", ""
}

func uvTree(data []byte) (*lockTree, error) {
	var doc struct {
		Package  []uvLockPackage `toml:"package"`
		Manifest struct {
			Groups map[string][]map[string]any `toml:"dependency-groups"`
		} `toml:"manifest"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	t := newLockTree("uv.lock")
	for _, p := range doc.Package {
		pkg := lockPkg{name: p.Name, version: p.Version}
		pkg.registry, _ = p.Source["registry"].(string)
		pkg.elsewhere, pkg.dir = uvElsewhere(p.Source)
		t.add(pkg)
	}
	same := func(x, y map[string]any) bool {
		for k, v := range x {
			if y[k] != v {
				return false
			}
		}
		return true
	}
	edges := func(deps []uvLockDep, extra string, group bool) (out []lockEdge) {
		for _, d := range deps {
			for _, i := range t.byName[normalize(d.Name)] {
				if p := doc.Package[i]; (d.Version == "" || p.Version == d.Version) && same(d.Source, p.Source) {
					// uv.lock records only which version each dependency
					// resolved to, not the specifier asking for it.
					out = append(out, lockEdge{name: d.Name, extras: d.Extra, extra: extra, group: group, to: i})
					break
				}
			}
		}
		return out
	}
	declared := func(reqs []map[string]any) (out []lockDeclared) {
		for _, r := range reqs {
			name, _ := r["name"].(string)
			elsewhere, _ := uvElsewhere(r)
			out = append(out, lockDeclared{normalize(name), stringsOf(r["extras"]), elsewhere})
		}
		return out
	}
	for i, p := range doc.Package {
		pkg := &t.pkgs[i]
		pkg.edges = edges(p.Dependencies, "", false)
		for _, extra := range sortedKeys(p.Optional) {
			pkg.edges = append(pkg.edges, edges(p.Optional[extra], extra, false)...)
		}
		for _, group := range sortedKeys(p.Dev) {
			pkg.edges = append(pkg.edges, edges(p.Dev[group], "", true)...)
		}
		if p.Metadata != nil {
			pkg.declared = true
			pkg.declares = declared(p.Metadata.RequiresDist)
			for _, group := range sortedKeys(p.Metadata.RequiresDev) {
				pkg.declares = append(pkg.declares, declared(p.Metadata.RequiresDev[group])...)
			}
		}
	}
	t.rootGroups = map[string][]lockEdge{}
	for group, reqs := range doc.Manifest.Groups {
		for _, r := range reqs {
			name, _ := r["name"].(string)
			t.rootGroups[group] = append(t.rootGroups[group], lockEdge{name: name, extras: stringsOf(r["extras"]), to: -1})
		}
	}
	return t, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// poetryTree reads poetry.lock. A dependency marked optional applies only
// through the [package.extras] entry that names it.
func poetryTree(data []byte) (*lockTree, error) {
	var doc struct {
		Package []struct {
			Name         string              `toml:"name"`
			Version      string              `toml:"version"`
			Dependencies map[string]any      `toml:"dependencies"`
			Extras       map[string][]string `toml:"extras"`
			Source       map[string]any      `toml:"source"`
		} `toml:"package"`
		Metadata struct {
			Hash string `toml:"content-hash"`
		} `toml:"metadata"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	t := newLockTree("poetry.lock")
	t.hash = doc.Metadata.Hash
	for _, p := range doc.Package {
		np := lockPkg{name: p.Name, version: p.Version}
		sourceType, _ := p.Source["type"].(string)
		switch sourceType {
		case "":
			np.registry = DefaultIndex
		case "legacy":
			np.registry, _ = p.Source["url"].(string)
		case "git", "url":
			np.elsewhere = sourceType
		default:
			np.elsewhere = "path" // a directory or a file
		}
		optionalIn := map[string][]string{}
		listed := map[string]bool{}
		for name := range p.Dependencies {
			listed[normalize(name)] = true
		}
		for _, extra := range sortedKeys(p.Extras) {
			asked := len(p.Extras[extra]) == 0
			for _, req := range p.Extras[extra] {
				if r, err := parseRequirement(req); err == nil {
					optionalIn[normalize(r.name)] = append(optionalIn[normalize(r.name)], extra)
					asked = asked || listed[normalize(r.name)] || normalize(r.name) == normalize(p.Name)
				} else if name := strings.Fields(req); len(name) > 0 {
					optionalIn[normalize(name[0])] = append(optionalIn[normalize(name[0])], extra)
					asked = asked || listed[normalize(name[0])]
				}
			}
			if !asked {
				np.unasked = append(np.unasked, normalize(extra))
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
				if c, ok := c.(map[string]any); ok {
					if o, _ := c["optional"].(bool); o {
						optional = true
					}
					extras = append(extras, stringsOf(c["extras"])...)
				}
			}
			if !optional {
				np.edges = append(np.edges, lockEdge{name: name, extras: extras, spec: spec, to: -1})
				continue
			}
			for _, extra := range optionalIn[normalize(name)] {
				np.edges = append(np.edges, lockEdge{name: name, extras: extras, extra: extra, spec: spec, to: -1})
			}
		}
		t.add(np)
	}
	return t, nil
}

// pdmTree reads pdm.lock, where a package locked with extras is a second
// entry listing the extras' dependencies and the package itself. Entries
// of one version merge into one package; an extra entry's edges apply
// through its extras.
func pdmTree(data []byte) (*lockTree, error) {
	var doc struct {
		Package []struct {
			Name         string   `toml:"name"`
			Version      string   `toml:"version"`
			Extras       []string `toml:"extras"`
			Dependencies []string `toml:"dependencies"`
			Git          string   `toml:"git"`
			URL          string   `toml:"url"`
			Path         string   `toml:"path"`
		} `toml:"package"`
		Metadata struct {
			Hash   string   `toml:"content_hash"`
			Groups []string `toml:"groups"`
		} `toml:"metadata"`
	}
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	t := newLockTree("pdm.lock")
	t.hash, t.groups = strings.TrimPrefix(doc.Metadata.Hash, "sha256:"), doc.Metadata.Groups
	at := map[string]int{}
	for _, p := range doc.Package {
		key := normalize(p.Name) + "@" + p.Version
		i, ok := at[key]
		if !ok {
			np := lockPkg{name: p.Name, version: p.Version}
			switch {
			case p.Git != "":
				np.elsewhere = "git"
			case p.URL != "":
				np.elsewhere = "url"
			case p.Path != "":
				np.elsewhere = "path"
			}
			i = t.add(np)
			at[key] = i
		}
		t.pkgs[i].extras = append(t.pkgs[i].extras, p.Extras...)
		for _, line := range p.Dependencies {
			r, err := parseRequirement(line)
			if err != nil || normalize(r.name) == normalize(p.Name) {
				continue
			}
			e := lockEdge{name: r.name, extras: r.extras, spec: r.spec, to: -1}
			if len(p.Extras) == 0 {
				t.pkgs[i].edges = append(t.pkgs[i].edges, e)
			}
			for _, extra := range p.Extras {
				e.extra = extra
				t.pkgs[i].edges = append(t.pkgs[i].edges, e)
			}
		}
	}
	return t, nil
}

var pipAllowsUnsafe = regexp.MustCompile(`(?m)^#\s+pip-compile .*--allow-unsafe`)

// compiledTree reads a pip-tools or uv pip compile output file: each
// pinned requirement, and the "# via" comments under it that name what
// requires it: a package, or an input file ("-r requirements.in", "demo
// (pyproject.toml)").
func compiledTree(data []byte) *lockTree {
	t := newLockTree("")
	if m := pipHeaderPython.FindSubmatch(data); m != nil {
		if v, err := ParseVersion(string(m[1])); err == nil {
			t.python = &v
		}
	}
	if t.pip = bytes.Contains(data, []byte("autogenerated by pip-compile")); t.pip && !pipAllowsUnsafe.Match(data) {
		t.leavesOut = unsafePackages
	}
	t.universal = bytes.Contains(data, []byte("--universal"))
	via := map[int][]string{}
	cur := -1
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
			if cur < 0 || raw == line {
				// A comment at the start of a line is not an annotation.
				cur, inVia = -1, false
				continue
			}
			switch {
			case text == "via":
				inVia = true
			case strings.HasPrefix(text, "via "):
				via[cur] = append(via[cur], strings.TrimSpace(strings.TrimPrefix(text, "via ")))
				inVia = false
			case inVia:
				via[cur] = append(via[cur], text)
			}
		case wasContinued:
		case strings.HasPrefix(line, "-"):
			// An option, or an editable or URL requirement with no version.
			cur, inVia = -1, false
		default:
			cur, inVia = -1, false
			text := strings.TrimSpace(strings.TrimSuffix(line, "\\"))
			text, note, _ := strings.Cut(text, " #")
			r, err := parseRequirement(strings.TrimSpace(text))
			if err != nil {
				continue
			}
			p := lockPkg{name: r.name, extras: r.extras}
			if r.url != "" {
				p.elsewhere = "url"
				if reason, _ := directReferenceReason(r.url); reason == "VCS dependency" {
					p.elsewhere = "git"
				} else if reason == "path dependency" {
					p.elsewhere = "path"
				}
			}
			if c, err := parseConstraint(r.spec); err == nil && c.exactPin() {
				p.version = c.alts[0][0].text
			}
			cur = t.add(p)
			if list, ok := strings.CutPrefix(strings.TrimSpace(note), "via "); ok {
				for _, v := range strings.Split(list, ",") {
					via[cur] = append(via[cur], strings.TrimSpace(v))
				}
			}
		}
	}
	t.bare = len(via) == 0 && len(t.pkgs) > 0
	for i := range t.pkgs {
		for _, v := range via[i] {
			f := strings.Fields(v)
			switch {
			case len(f) == 0:
			case f[0] == "-r" && len(f) > 1:
				t.pkgs[i].direct = true
				t.pkgs[i].inputs = append(t.pkgs[i].inputs, f[1])
			case f[0] == "-c":
				t.pkgs[i].direct = true
			case len(f) > 1:
				// "demo (pyproject.toml)"
				t.pkgs[i].direct = true
				t.pkgs[i].inputs = append(t.pkgs[i].inputs, strings.Trim(strings.Join(f[1:], " "), "()"))
			default:
				if r, err := parseRequirement(f[0]); err == nil {
					// The comment names the dependent but not its specifier.
					// Which extras it asks for is not said either: perhaps
					// all those listed.
					for _, from := range t.byName[normalize(r.name)] {
						t.pkgs[from].edges = append(t.pkgs[from].edges, lockEdge{name: t.pkgs[i].name, extras: t.pkgs[i].extras, to: i})
					}
				}
			}
		}
	}
	return t
}
