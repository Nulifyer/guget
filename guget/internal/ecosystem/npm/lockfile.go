package npm

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// lockfileNames maps each lockfile to the package manager that writes it, in
// the order guget prefers them when a directory has several.
var lockfileNames = []struct{ name, tool string }{
	{"bun.lock", "bun"},
	{"pnpm-lock.yaml", "pnpm"},
	{"yarn.lock", "yarn"},
	{"package-lock.json", "npm"},
	{"npm-shrinkwrap.json", "npm"},
	{"deno.lock", "deno"},
	{"bun.lockb", "bun"},
}

// lockfile answers which version a lockfile installed for a declared
// dependency of one project.
type lockfile interface {
	// resolved returns the version installed for dependency name of the
	// project in projectDir (slash-separated, relative to the lockfile's
	// directory; "" for the root) and named projectName, declared as spec.
	resolved(projectDir, projectName, name, spec string) string
}

func readLockfile(path string) (lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch filepath.Base(path) {
	case "package-lock.json", "npm-shrinkwrap.json":
		return parsePackageLock(data)
	case "bun.lock":
		return parseBunLock(data)
	case "pnpm-lock.yaml":
		return parsePnpmLock(data), nil
	case "yarn.lock":
		return parseYarnLock(data), nil
	case "deno.lock":
		return parseDenoLock(data)
	case "bun.lockb":
		l, err := parseBunLockb(data)
		if err != nil {
			return nil, err
		}
		y := &yarnLock{byDescriptor: map[string]string{}}
		for descriptor, entry := range l.yarnEntries() {
			y.add(descriptor, entry.version)
		}
		return y, nil
	}
	return nil, fmt.Errorf("%s is not a lockfile guget reads", filepath.Base(path))
}

// packageLock reads package-lock.json versions 2 and 3, whose packages map is
// keyed by install path.
type packageLock struct {
	packages map[string]packageLockEntry
}

type packageLockEntry struct {
	Version  string `json:"version"`
	Resolved string `json:"resolved"`
	Link     bool   `json:"link"`
	// The dependencies are read for a project's own entry alone (recorded).
	Dependencies         lazyStrings `json:"dependencies"`
	DevDependencies      lazyStrings `json:"devDependencies"`
	OptionalDependencies lazyStrings `json:"optionalDependencies"`
	PeerDependencies     lazyStrings `json:"peerDependencies"`
}

// recorded is what the lockfile says the project in dir declares; ok is
// false when it does not list the project.
func (l *packageLock) recorded(dir string) (out recordedDeps, ok bool) {
	e, ok := l.packages[dir]
	if !ok {
		return nil, false
	}
	out = recordedDeps{}
	for _, section := range []lazyStrings{e.Dependencies, e.DevDependencies, e.OptionalDependencies, e.PeerDependencies} {
		out.add(section.strings())
	}
	return out, true
}

func parsePackageLock(data []byte) (*packageLock, error) {
	var doc struct {
		LockfileVersion int                         `json:"lockfileVersion"`
		Packages        map[string]packageLockEntry `json:"packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.LockfileVersion < 2 {
		return nil, fmt.Errorf("package-lock.json version %d has no packages map; run npm install to upgrade it", doc.LockfileVersion)
	}
	return &packageLock{packages: doc.Packages}, nil
}

// resolved follows Node's module resolution from the project directory up to
// the root: projectDir/node_modules/name, then each parent's node_modules.
func (l *packageLock) resolved(projectDir, _, name, _ string) string {
	dir := projectDir
	for {
		key := path.Join(dir, "node_modules", name)
		if entry, ok := l.packages[key]; ok {
			if entry.Link {
				if target, ok := l.packages[entry.Resolved]; ok {
					return target.Version
				}
			}
			return entry.Version
		}
		if dir == "" || dir == "." {
			return ""
		}
		dir = path.Dir(dir)
		if dir == "." {
			dir = ""
		}
	}
}

// bunLock reads the text bun.lock. Its packages map is keyed by the package
// name, or by "<dependent>/<name>" for a copy nested under one dependent.
type bunLock struct {
	version    int
	packages   map[string][]json.RawMessage
	workspaces map[string]lockDeps
	overrides  map[string]string
	catalog    map[string]string
	catalogs   map[string]map[string]string
}

// recorded is packageLock's, from the workspaces map.
func (l *bunLock) recorded(dir string) (out recordedDeps, ok bool) {
	ws, ok := l.workspaces[dir]
	if !ok {
		return nil, false
	}
	out = recordedDeps{}
	for _, section := range []looseStrings{ws.Dependencies, ws.DevDependencies, ws.OptionalDependencies, ws.PeerDependencies} {
		out.add(section)
	}
	return out, true
}

func (l *bunLock) catalogSpec(catalog, name string) (string, bool) {
	from := l.catalogs[catalog]
	if catalog == "" || catalog == "default" {
		from = l.catalog
	}
	spec, ok := from[name]
	return spec, ok
}

func parseBunLock(data []byte) (*bunLock, error) {
	var doc struct {
		Version    int                          `json:"lockfileVersion"`
		Workspaces map[string]lockDeps          `json:"workspaces"`
		Overrides  looseStrings                 `json:"overrides"`
		Catalog    map[string]string            `json:"catalog"`
		Catalogs   map[string]map[string]string `json:"catalogs"`
		Packages   map[string][]json.RawMessage `json:"packages"`
	}
	if err := json.Unmarshal(stripJSONCTrailingCommas(data), &doc); err != nil {
		return nil, err
	}
	return &bunLock{version: doc.Version, packages: doc.Packages, workspaces: doc.Workspaces, overrides: doc.Overrides, catalog: doc.Catalog, catalogs: doc.Catalogs}, nil
}

func (l *bunLock) resolved(_, projectName, name, _ string) string {
	keys := []string{name}
	if projectName != "" {
		keys = []string{projectName + "/" + name, name}
	}
	for _, key := range keys {
		entry, ok := l.packages[key]
		if !ok || len(entry) == 0 {
			continue
		}
		var id string
		if json.Unmarshal(entry[0], &id) != nil {
			continue
		}
		// id is "name@version" or "name@workspace:dir"; the name may be scoped.
		at := strings.LastIndex(id, "@")
		if at <= 0 {
			continue
		}
		version := id[at+1:]
		if strings.HasPrefix(version, "workspace:") {
			// A workspace link has no registry version.
			return ""
		}
		return version
	}
	return ""
}

// stripJSONCTrailingCommas removes commas that directly precede a closing
// brace or bracket, outside strings, so bun.lock decodes as JSON.
func stripJSONCTrailingCommas(data []byte) []byte {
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

// pnpmLock reads pnpm-lock.yaml version 6 and later, whose importers map
// records each project's specifier and resolved version.
type pnpmLock struct {
	doc, importers *yamlNode
}

func parsePnpmLock(data []byte) *pnpmLock {
	doc := parseYAMLite(data)
	return &pnpmLock{doc: doc, importers: pnpmImporters(doc)}
}

// pnpmImporters is the importers map of a pnpm-lock.yaml. pnpm 8 writes
// the one project of a lockfile without workspaces at the top level.
func pnpmImporters(doc *yamlNode) *yamlNode {
	if importers := doc.get("importers"); importers != nil || !strings.HasPrefix(doc.str("lockfileVersion"), "6") {
		return importers
	}
	return &yamlNode{isMap: true, keys: []string{"."}, values: map[string]*yamlNode{".": doc}}
}

// recorded is packageLock's, from the project's importer.
func (l *pnpmLock) recorded(dir string) (out recordedDeps, ok bool) {
	if dir == "" {
		dir = "."
	}
	importer := l.importers.get(dir)
	if importer == nil {
		return nil, false
	}
	out = recordedDeps{}
	for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
		deps := importer.get(section)
		if deps == nil || !deps.isMap {
			continue
		}
		for _, name := range deps.keys {
			out[name] = append(out[name], deps.values[name].str("specifier"))
		}
	}
	return out, true
}

func (l *pnpmLock) overrides() map[string]string {
	out := map[string]string{}
	if n := l.doc.get("overrides"); n != nil && n.isMap {
		for _, name := range n.keys {
			out[name] = n.values[name].scalar
		}
	}
	return out
}

func (l *pnpmLock) catalogSpec(catalog, name string) (string, bool) {
	if catalog == "" {
		catalog = "default"
	}
	spec := l.doc.str("catalogs", catalog, name, "specifier")
	return spec, spec != ""
}

func (l *pnpmLock) resolved(projectDir, _, name, _ string) string {
	key := projectDir
	if key == "" {
		key = "."
	}
	importer := l.importers.get(key)
	for _, section := range dependencySections {
		version := importer.str(section, name, "version")
		if version == "" {
			continue
		}
		if strings.HasPrefix(version, "link:") || strings.HasPrefix(version, "file:") {
			return ""
		}
		// Peer-dependency suffixes such as 18.3.1(react@18.3.1) are not
		// part of the version.
		if paren := strings.IndexByte(version, '('); paren > 0 {
			version = version[:paren]
		}
		return version
	}
	return ""
}

// yarnLock reads yarn.lock, both the v1 format and the YAML of Yarn 2 and
// later. Entries are keyed by every "name@range" that resolved to them.
type yarnLock struct {
	byDescriptor map[string]string
	// workspaces are what each project of a yarn 2+ lockfile declares, by
	// its folder; nil for yarn 1, which records none.
	workspaces map[string]recordedDeps
}

func parseYarnLock(data []byte) *yarnLock {
	l := &yarnLock{byDescriptor: map[string]string{}}
	var descriptors []string
	var workspace recordedDeps // the entry's, when it is a project's
	inDeps := false
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if raw[0] != ' ' {
			header := strings.TrimSuffix(strings.TrimSpace(raw), ":")
			descriptors = descriptors[:0]
			workspace, inDeps = nil, false
			if header == "__metadata" {
				l.workspaces = map[string]recordedDeps{}
			}
			for _, part := range strings.Split(header, ",") {
				part = strings.Trim(strings.TrimSpace(part), `"`)
				if part != "" && part != "__metadata" {
					descriptors = append(descriptors, part)
				}
				if _, dir, ok := strings.Cut(part, "@workspace:"); ok && l.workspaces != nil {
					if workspace == nil {
						workspace = recordedDeps{}
					}
					l.workspaces[strings.TrimPrefix(path.Clean(dir), ".")] = workspace
				}
			}
			continue
		}
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(raw, "    ") {
			if workspace != nil && inDeps {
				if name, spec, ok := strings.Cut(line, ": "); ok {
					name = strings.Trim(name, `"`)
					workspace[name] = append(workspace[name], strings.Trim(spec, `"`))
				}
			}
			continue
		}
		if !strings.HasPrefix(raw, "  ") {
			continue
		}
		inDeps = line == "dependencies:"
		var version string
		switch {
		case strings.HasPrefix(line, "version: "):
			version = strings.Trim(strings.TrimPrefix(line, "version: "), `"`)
		case strings.HasPrefix(line, "version "):
			version = strings.Trim(strings.TrimPrefix(line, "version "), `"`)
		default:
			continue
		}
		for _, descriptor := range descriptors {
			l.add(descriptor, version)
		}
	}
	return l
}

// add records that descriptor resolved to version.
func (l *yarnLock) add(descriptor, version string) {
	l.byDescriptor[descriptor] = version
	// Yarn 2+ writes name@npm:range for registry packages.
	if at := strings.LastIndex(descriptor, "@npm:"); at > 0 {
		l.byDescriptor[descriptor[:at]+"@"+descriptor[at+len("@npm:"):]] = version
	}
}

func (l *yarnLock) resolved(_, _, name, spec string) string {
	return l.byDescriptor[name+"@"+spec]
}

// denoLock reads deno.lock (version 3 and later), whose specifiers map
// records what each "npm:name@range" resolved to.
type denoLock struct {
	specifiers map[string]string
	version    string
	// workspaces are the "npm:name@range" of each project's package.json,
	// by its folder.
	workspaces map[string][]string
}

func parseDenoLock(data []byte) (*denoLock, error) {
	type declared struct {
		PackageJSON struct {
			Dependencies []string `json:"dependencies"`
		} `json:"packageJson"`
	}
	var doc struct {
		Version    string            `json:"version"`
		Specifiers map[string]string `json:"specifiers"`
		Workspace  struct {
			declared
			Members map[string]declared `json:"members"`
		} `json:"workspace"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	l := &denoLock{specifiers: doc.Specifiers, version: doc.Version, workspaces: map[string][]string{"": doc.Workspace.PackageJSON.Dependencies}}
	for dir, m := range doc.Workspace.Members {
		l.workspaces[path.Clean(dir)] = m.PackageJSON.Dependencies
	}
	return l, nil
}

func (l *denoLock) resolved(_, _, name, spec string) string {
	return denoBase(l.locked(name, spec))
}

// locked is the version, with its peers, a dependency on spec of name has.
// Deno writes a range in a form of its own, "^1.0.0" as "1".
func (l *denoLock) locked(name, spec string) string {
	s, ok := parseYarnSpec(name, spec)
	if !ok {
		return ""
	}
	if v := l.specifiers["npm:"+s.name+"@"+s.rng]; v != "" {
		return v
	}
	if rng, ok := denoRange(s.rng); ok {
		return l.specifiers["npm:"+s.name+"@"+rng]
	}
	return ""
}
