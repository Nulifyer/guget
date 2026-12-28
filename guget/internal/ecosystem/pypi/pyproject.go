package pypi

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// decl is one dependency declaration in a manifest.
type decl struct {
	name, kind string
	// spec is the version specifier or Poetry constraint as written.
	spec string
	url  string
	// reason is why the version cannot be edited regardless of the spec:
	// a direct reference, a path, or a hash-pinned line.
	reason string
	// dir is where a Poetry path dependency is.
	dir string
	// local is set for path and workspace dependencies, which come from no
	// index.
	local bool
	// source names the index a Poetry source or uv index entry pins it to.
	source string
	// extras are the extras asked of it.
	extras []string
	// at maps a byte offset in spec to its offset in the file; nil when the
	// spec cannot be located byte for byte.
	at func(int) int
	// pinned is a requirements-file ==X line's version, which pip-compile
	// output uses as a lock.
	pinned string
	// marker is when the requirement applies: its environment marker, or
	// Poetry's markers, python, and platform keys.
	marker string
	// loc is where the declaration sits in a pyproject.toml: the path of
	// its array element, or of its Poetry key.
	loc []string
	// refines are the paths of Poetry keys folded into this declaration,
	// which go with it when it is removed.
	refines [][]string
	// lineStart and lineEnd are the bytes of a requirements file line,
	// continuation lines and line terminator included.
	lineStart, lineEnd int
}

// section is the path of the array or table that holds the declaration;
// empty in a requirements file.
func (d *decl) section() []string {
	if len(d.loc) == 0 {
		return nil
	}
	return d.loc[:len(d.loc)-1]
}

// namedIndex is a package index a manifest configures.
type namedIndex struct {
	name, url, priority string
	isDefault, explicit bool
	// authenticate is a uv index's authenticate setting.
	authenticate string
	// ignoreCodes is a uv index's ignore-error-codes: statuses that mean
	// the index does not have the package, so the search moves on.
	ignoreCodes []int
	// format is "flat" for a uv flat index or "find_links" for a PDM
	// find-links source: one page listing every file.
	format string
	// include and exclude are a PDM source's include_packages and
	// exclude_packages patterns.
	include, exclude []string
	// user and pass are a PDM source's username and password.
	user, pass string
	// from is the file that configures it, when not the manifest.
	from string
}

// uvSource is a [tool.uv.sources] entry.
type uvSource struct {
	kind  string // workspace, path, git, url, or index
	index string
	path  string // of a path source
	// several is set when the source depends on the platform.
	several bool
}

// pyproject is what guget reads from a pyproject.toml.
type pyproject struct {
	path, dir      string
	name           string
	version        string
	hasProject     bool
	hasProjectDeps bool
	hasPoetry      bool
	hasUV          bool
	// hasPDM is set when [tool.pdm] configures PDM itself, not only the
	// pdm-backend build ([tool.pdm.build], [tool.pdm.version]).
	hasPDM bool
	// pdmRespectOrder is [tool.pdm.resolution] respect-source-order.
	pdmRespectOrder bool
	// requiresPython is [project].requires-python, or Poetry's python
	// dependency.
	requiresPython  string
	members         []string // uv workspace member globs
	exclude         []string
	uvSources       map[string]uvSource // by normalized name
	uv              uvConfig            // [tool.uv] index settings
	poetrySources   []namedIndex
	pdmSources      []namedIndex
	dynamicDeps     []string            // requirements files for [project].dependencies
	dynamicOptional map[string][]string // extra -> requirements files
	decls           []decl
	warnings        []string
	// dynamic is set when a build backend adds dependencies.
	dynamic bool
	// unmanaged is [tool.uv] managed = false: uv.lock leaves it out.
	unmanaged bool
	// groupPythons are the markers of the dependency groups uv installs on
	// some Pythons only, by group.
	groupPythons map[string]string
	// limits are specifiers that narrow a package without requiring it
	// (uv's constraint-dependencies), and overrides those that replace
	// every requirement on one (uv's override-dependencies, PDM's
	// resolution.overrides), by normalized name.
	limits    map[string][]string
	overrides map[string]override
}

// override replaces every requirement on a package: with spec, or, when
// gone is set, with none.
type override struct {
	spec string
	gone bool
}

func (p *pyproject) isWorkspaceRoot() bool { return p.members != nil }

// meaningful reports whether the file declares a project or dependencies,
// as opposed to only configuring tools such as ruff or black.
func (p *pyproject) meaningful() bool {
	return p.hasProject || p.hasPoetry || p.isWorkspaceRoot() || len(p.decls) > 0
}

func parsePyproject(path string, data []byte) (*pyproject, error) {
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		return nil, err
	}
	parsed, err := toml.Parse(data)
	if err != nil {
		return nil, err
	}
	p := &pyproject{path: path, uvSources: map[string]uvSource{}, dynamicOptional: map[string][]string{}, limits: map[string][]string{}, overrides: map[string]override{}}
	project, hasProject := doc["project"].(map[string]any)
	p.hasProject = hasProject
	p.name, _ = project["name"].(string)
	p.version, _ = project["version"].(string)
	p.requiresPython, _ = project["requires-python"].(string)
	_, p.hasProjectDeps = project["dependencies"]
	for _, d := range stringsOf(project["dynamic"]) {
		p.dynamic = p.dynamic || d == "dependencies" || d == "optional-dependencies"
	}
	tool, _ := doc["tool"].(map[string]any)

	if uv, ok := tool["uv"].(map[string]any); ok {
		p.hasUV = true
		if ws, ok := uv["workspace"].(map[string]any); ok {
			p.members = append([]string{}, stringsOf(ws["members"])...)
			p.exclude = stringsOf(ws["exclude"])
		}
		if sources, ok := uv["sources"].(map[string]any); ok {
			for name, value := range sources {
				p.uvSources[normalize(name)] = parseUVSource(value)
			}
		}
		p.unmanaged = uv["managed"] == false
		if groups, ok := uv["dependency-groups"].(map[string]any); ok {
			p.groupPythons = map[string]string{}
			for name, value := range groups {
				group, _ := value.(map[string]any)
				spec, _ := group["requires-python"].(string)
				p.groupPythons[normalize(name)] = pythonMarker(spec)
			}
		}
		for _, s := range stringsOf(uv["constraint-dependencies"]) {
			if r, err := parseRequirement(s); err == nil && r.spec != "" && r.marker == "" {
				p.limits[normalize(r.name)] = append(p.limits[normalize(r.name)], r.spec)
			}
		}
		for _, s := range stringsOf(uv["override-dependencies"]) {
			if r, err := parseRequirement(s); err == nil {
				p.overrides[normalize(r.name)] = override{r.spec, holds(r.marker, nil) == no}
			}
		}
		for _, name := range stringsOf(uv["exclude-dependencies"]) {
			p.overrides[normalize(name)] = override{gone: true}
		}
		p.uv = uvConfigFrom(uv)
		p.uv.from = path
	}
	if poetry, ok := tool["poetry"].(map[string]any); ok {
		p.hasPoetry = true
		if p.name == "" {
			p.name, _ = poetry["name"].(string)
		}
		if p.version == "" {
			p.version, _ = poetry["version"].(string)
		}
		if deps, ok := poetry["dependencies"].(map[string]any); ok && p.requiresPython == "" {
			switch py := deps["python"].(type) {
			case string:
				p.requiresPython = py
			case map[string]any:
				p.requiresPython, _ = py["version"].(string)
			}
		}
		for _, entry := range tablesOf(poetry["source"]) {
			url, _ := entry["url"].(string)
			name, _ := entry["name"].(string)
			priority, _ := entry["priority"].(string)
			def, _ := entry["default"].(bool)
			if secondary, _ := entry["secondary"].(bool); secondary && priority == "" {
				priority = "supplemental" // Poetry before 1.5
			}
			p.poetrySources = append(p.poetrySources, namedIndex{name: name, url: url, priority: priority, isDefault: def})
		}
	}
	if pdm, ok := tool["pdm"].(map[string]any); ok {
		for key := range pdm {
			if key != "build" && key != "version" {
				p.hasPDM = true
			}
		}
		for _, entry := range tablesOf(pdm["source"]) {
			p.pdmSources = append(p.pdmSources, pdmSource(entry))
		}
		if res, ok := pdm["resolution"].(map[string]any); ok {
			p.pdmRespectOrder, _ = res["respect-source-order"].(bool)
			overrides, _ := res["overrides"].(map[string]any)
			for name, v := range overrides {
				spec, _ := v.(string)
				if _, err := ParseVersion(spec); err == nil {
					spec = "==" + spec
				}
				p.overrides[normalize(name)] = override{spec: spec}
			}
		}
	}
	if st, ok := tool["setuptools"].(map[string]any); ok {
		if dyn, ok := st["dynamic"].(map[string]any); ok {
			if deps, ok := dyn["dependencies"].(map[string]any); ok {
				p.dynamicDeps = stringsOf(deps["file"])
			}
			if opt, ok := dyn["optional-dependencies"].(map[string]any); ok {
				for extra, value := range opt {
					if t, ok := value.(map[string]any); ok {
						p.dynamicOptional[extra] = stringsOf(t["file"])
					}
				}
			}
		}
	}
	p.decls, p.warnings = pyprojectDecls(parsed.Values, p.hasProjectDeps)
	return p, nil
}

// stringsOf reads a TOML string or array of strings.
func stringsOf(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func tablesOf(v any) []map[string]any {
	var out []map[string]any
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if t, ok := item.(map[string]any); ok {
				out = append(out, t)
			}
		}
	case []map[string]any:
		out = v
	case map[string]any:
		out = append(out, v)
	}
	return out
}

func parseUVSource(v any) uvSource {
	tables := tablesOf(v)
	if len(tables) == 0 {
		return uvSource{}
	}
	// Several entries select a source by platform marker; the first
	// describes the dependency well enough to decide whether it is local.
	t := tables[0]
	src := uvSource{several: len(tables) > 1}
	switch {
	case t["workspace"] == true:
		src.kind = "workspace"
	case t["path"] != nil:
		src.kind = "path"
		src.path, _ = t["path"].(string)
	case t["git"] != nil:
		src.kind = "git"
	case t["url"] != nil:
		src.kind = "url"
	case t["index"] != nil:
		src.kind = "index"
		src.index, _ = t["index"].(string)
	}
	return src
}

// pyprojectDecls lists the dependency declarations of a pyproject.toml in
// document order.
func pyprojectDecls(scalars []toml.Value, hasProjectDeps bool) ([]decl, []string) {
	var out []decl
	var warnings []string
	type poetryEntry struct {
		at      int // index in out of the placeholder
		name    string
		kind    string
		rest    [][]string
		scalars []toml.Value
		loc     []string
	}
	var entries []*poetryEntry
	byKey := map[string]*poetryEntry{}
	projectDeps := map[string][]int{} // [project].dependencies by normalized name

	for _, s := range scalars {
		if s.Kind == toml.Array {
			continue // its elements follow
		}
		path := s.Path
		kind := ""
		switch {
		case len(path) == 3 && toml.HasPrefix(path, "project", "dependencies") && toml.IsIndex(path[2]):
			kind = "dependencies"
		case len(path) == 4 && toml.HasPrefix(path, "project", "optional-dependencies") && toml.IsIndex(path[3]):
			kind = "optional"
		case len(path) == 3 && path[0] == "dependency-groups" && toml.IsIndex(path[2]):
			kind = path[1]
		case len(path) == 4 && toml.HasPrefix(path, "tool", "uv", "dev-dependencies") && toml.IsIndex(path[3]):
			kind = "dev"
		case len(path) == 5 && toml.HasPrefix(path, "tool", "pdm", "dev-dependencies") && toml.IsIndex(path[4]):
			kind = path[3]
		case len(path) == 3 && toml.HasPrefix(path, "build-system", "requires") && toml.IsIndex(path[2]):
			kind = "build-system"
		}
		if kind != "" {
			if s.Kind != toml.String {
				continue
			}
			d, err := pep508Decl(s.Text, kind, s.Body)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: %v", strings.Join(path[:len(path)-1], "."), err))
				if d.name == "" {
					continue
				}
			}
			if path[0] == "project" && kind == "dependencies" {
				projectDeps[normalize(d.name)] = append(projectDeps[normalize(d.name)], len(out))
			}
			d.loc = append([]string(nil), path...)
			out = append(out, d)
			continue
		}

		prefix := 0
		switch {
		case toml.HasPrefix(path, "tool", "poetry", "dependencies") && len(path) > 3:
			kind, prefix = "dependencies", 3
		case toml.HasPrefix(path, "tool", "poetry", "dev-dependencies") && len(path) > 3:
			kind, prefix = "dev", 3
		case toml.HasPrefix(path, "tool", "poetry", "group") && len(path) > 5 && path[4] == "dependencies":
			kind, prefix = path[3], 5
		default:
			continue
		}
		name := path[prefix]
		if kind == "dependencies" && strings.EqualFold(name, "python") {
			continue
		}
		key := strings.Join(path[:prefix+1], "\x00")
		e := byKey[key]
		if e == nil {
			e = &poetryEntry{at: len(out), name: name, kind: kind, loc: append([]string(nil), path[:prefix+1]...)}
			byKey[key] = e
			entries = append(entries, e)
			out = append(out, decl{})
		}
		e.rest = append(e.rest, path[prefix+1:])
		e.scalars = append(e.scalars, s)
	}

	skip := map[int]bool{}
	for _, e := range entries {
		d := decl{name: e.name, kind: e.kind, loc: e.loc}
		var version *toml.Value
		keys := map[string]string{}
		multiple := false
		var alternatives []string
		for i, rest := range e.rest {
			s := e.scalars[i]
			switch {
			case len(rest) == 0 && s.Kind == toml.String:
				version = &e.scalars[i]
			case len(rest) > 0 && toml.IsIndex(rest[0]):
				multiple = true
				if len(rest) == 2 && rest[1] == "version" {
					alternatives = append(alternatives, s.Text)
				}
				if len(rest) == 3 && rest[1] == "extras" {
					d.extras = append(d.extras, s.Text)
				}
			case len(rest) == 2 && rest[0] == "extras":
				d.extras = append(d.extras, s.Text)
			case len(rest) == 1 && rest[0] == "version":
				version = &e.scalars[i]
			case len(rest) == 1:
				keys[rest[0]] = s.Text
			}
		}
		if version != nil {
			d.spec = version.Text
			if version.Body >= 0 {
				base := version.Body
				d.at = func(k int) int { return base + k }
			}
		}
		d.source = keys["source"]
		var conditions []string
		for _, key := range []string{"markers", "python", "platform"} {
			if value := keys[key]; value != "" {
				if key != "markers" {
					value = key + " " + value
				}
				conditions = append(conditions, value)
			}
		}
		d.marker = strings.Join(conditions, " and ")
		switch {
		case multiple:
			// Constraints chosen by marker: the union describes what may
			// be installed, but no single one can be rewritten.
			d.spec, d.at = strings.Join(alternatives, " || "), nil
			d.reason = "declared with several constraints"
		case keys["path"] != "":
			d.reason, d.local, d.dir = "path dependency", true, keys["path"]
		case keys["git"] != "":
			d.reason, d.local = "git dependency", true
		case keys["url"] != "":
			d.reason, d.local = "URL dependency", true
		}
		if hasProjectDeps && e.kind == "dependencies" {
			// Poetry 2 takes [project].dependencies as the declaration; an
			// entry here only refines one of them (its source, a path), so
			// it is folded into that row rather than listed twice.
			if idx := projectDeps[normalize(e.name)]; len(idx) > 0 {
				for _, i := range idx {
					out[i].refines = append(out[i].refines, e.loc)
					out[i].extras = append(out[i].extras, d.extras...)
					if d.source != "" {
						out[i].source = d.source
					}
					if d.local && out[i].reason == "" {
						out[i].reason, out[i].local, out[i].dir = d.reason, true, d.dir
					}
				}
				skip[e.at] = true
				continue
			}
			if version == nil {
				skip[e.at] = true
				continue
			}
		}
		if d.spec != "" && d.reason == "" {
			if _, err := parseConstraint(d.spec); err != nil {
				d.reason = fmt.Sprintf("%q is not a version constraint guget understands", d.spec)
			}
		}
		out[e.at] = d
	}
	if len(skip) > 0 {
		kept := out[:0]
		for i, d := range out {
			if !skip[i] {
				kept = append(kept, d)
			}
		}
		out = kept
	}
	return out, warnings
}

// pep508Decl reads a PEP 508 requirement string whose text starts at file
// offset body, or -1 when it cannot be located.
func pep508Decl(text, kind string, body int) (decl, error) {
	r, err := parseRequirement(text)
	d := decl{name: r.name, kind: kind, spec: r.spec, url: r.url, marker: r.marker, extras: r.extras}
	if err != nil {
		d.reason = fmt.Sprintf("%q is not a requirement guget understands", text)
		return d, err
	}
	if r.url != "" {
		d.reason, d.local = directReferenceReason(r.url)
	}
	if body >= 0 {
		base := body + r.specStart
		d.at = func(k int) int { return base + k }
	}
	return d, nil
}

// directReferenceReason describes a requirement on a URL rather than an
// index version.
func directReferenceReason(url string) (string, bool) {
	lower := strings.ToLower(url)
	switch {
	case strings.HasPrefix(lower, "git+"), strings.HasPrefix(lower, "hg+"), strings.HasPrefix(lower, "svn+"), strings.HasPrefix(lower, "bzr+"):
		return "VCS dependency", true
	case strings.HasPrefix(lower, "file:"), !strings.Contains(lower, "://"):
		return "path dependency", true
	}
	return "URL dependency", true
}

var pythonClause = regexp.MustCompile(`^(~=|===?|!=|<=?|>=?)\s*([\w.*]+)$`)

// pythonMarker is a requires-python specifier as an environment marker, or
// "" when it has a clause that has none.
func pythonMarker(spec string) string {
	var out string
	for _, clause := range strings.Split(spec, ",") {
		m := pythonClause.FindStringSubmatch(strings.TrimSpace(clause))
		if m == nil {
			return ""
		}
		out = bothMarkers(out, "python_full_version "+m[1]+" '"+m[2]+"'")
	}
	return out
}
