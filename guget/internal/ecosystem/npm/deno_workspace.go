package npm

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// denoFolder is a folder of a deno project: the one of deno.lock, or a
// workspace member.
type denoFolder struct {
	rel string    // from deno.lock's folder, "" for it
	pkg *manifest // its package.json, nil without one
	raw map[string]json.RawMessage
	// config is what its deno.json asks for, as deno.lock writes it, and
	// imports are the npm packages among it that an install adds.
	config  []string
	imports []denoImport
}

type denoImport struct{ name, rng, key string }

// denoConfigKeys are the deno.json fields that change what deno resolves
// or where it locks it; guget leaves such a project to deno.
var denoConfigKeys = []string{"links", "patch", "scopes", "lock", "importMap"}

// denoPathChars are the member paths deno.lock has as they are.
var denoPathChars = regexp.MustCompile(`^[A-Za-z0-9._~@+/-]*$`)

// denoFolders are the folders of the deno project in dir in the order deno
// goes through them: the root, then the members by path.
func denoFolders(dir string, read func(string) ([]byte, error)) ([]*denoFolder, error) {
	members, err := denoMembers(dir, read)
	if err != nil {
		return nil, err
	}
	rels := []string{""}
	for _, m := range members {
		rel, err := filepath.Rel(dir, m)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if !denoPathChars.MatchString(rel) {
			return nil, refuse("guget does not know how deno writes the path %s", rel)
		}
		rels = append(rels, rel)
	}
	slices.SortFunc(rels[1:], func(a, b string) int { return strings.Compare(a+"/", b+"/") })
	var out []*denoFolder
	for _, rel := range rels {
		f := &denoFolder{rel: rel}
		at := filepath.Join(dir, filepath.FromSlash(rel))
		path := filepath.Join(at, "package.json")
		data, err := read(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			if f.pkg, err = parseManifest(path, data); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &f.raw); err != nil {
				return nil, err
			}
		}
		found, err := f.readConfig(at, read)
		if err != nil {
			return nil, err
		}
		if !found && f.pkg == nil {
			return nil, refuse("the workspace member %s has no package.json", rel)
		}
		out = append(out, f)
	}
	return out, nil
}

// name is a file of the folder as a message has it.
func (f *denoFolder) name(file string) string {
	if f.rel == "" {
		return file
	}
	return f.rel + "/" + file
}

// denoConfigFile is the deno.json or deno.jsonc in dir, "" for none.
func denoConfigFile(dir string, read func(string) ([]byte, error)) (name string, data []byte, err error) {
	for _, n := range []string{"deno.json", "deno.jsonc"} {
		d, err := read(filepath.Join(dir, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if name != "" {
			return "", nil, refuse("deno.json and deno.jsonc")
		}
		name, data = n, stripJSONCTrailingCommas(stripJSONComments(d))
	}
	return name, data, nil
}

func (f *denoFolder) readConfig(dir string, read func(string) ([]byte, error)) (found bool, err error) {
	name, data, err := denoConfigFile(dir, read)
	if err != nil || name == "" {
		return false, err
	}
	name = f.name(name)
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(data, &cfg); err != nil {
		return false, fmt.Errorf("%s: %w", name, err)
	}
	for _, k := range denoConfigKeys {
		if _, ok := cfg[k]; ok {
			return false, refuse("%s has %s", name, k)
		}
	}
	if _, ok := cfg["workspace"]; ok && f.rel != "" {
		return false, refuse("%s has workspace", name)
	}
	var imports map[string]any
	if raw, ok := cfg["imports"]; ok {
		if err := json.Unmarshal(raw, &imports); err != nil {
			return false, fmt.Errorf("%s: imports: %w", name, err)
		}
	}
	targets := []string{}
	for _, key := range slices.Sorted(maps.Keys(imports)) {
		target, ok := imports[key].(string)
		if !ok {
			return false, fmt.Errorf("%s: imports: %v is not a string", name, imports[key])
		}
		if strings.HasPrefix(target, "catalog:") {
			return false, refuse("%s imports %s from a catalog", name, key)
		}
		targets = append(targets, target)
	}
	installed := len(targets)
	var options struct {
		Source any `json:"jsxImportSource"`
		Types  any `json:"jsxImportSourceTypes"`
		List   any `json:"types"`
	}
	if raw, ok := cfg["compilerOptions"]; ok {
		if err := json.Unmarshal(raw, &options); err != nil {
			return false, fmt.Errorf("%s: compilerOptions: %w", name, err)
		}
	}
	list, _ := options.List.([]any)
	for _, v := range append([]any{options.Source, options.Types}, list...) {
		if target, ok := v.(string); ok {
			targets = append(targets, target)
		}
	}
	for i, target := range targets {
		req, ok, err := denoImportReq(target)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		if !slices.Contains(f.config, req) {
			f.config = append(f.config, req)
		}
		if rest, npm := strings.CutPrefix(req, "npm:"); npm && i < installed {
			n, rng := splitDescriptor(rest)
			f.imports = append(f.imports, denoImport{n, rng, req})
		}
	}
	slices.Sort(f.config)
	return true, nil
}

// denoDeclared is a dependency of a package.json.
type denoDeclared struct {
	name string
	spec yarnSpec
}

// declared are the folder's package.json dependencies on packages, by name,
// with those from root's catalogs. A workspace: one is a member, which
// deno.lock leaves out. Deno installs no optional or peer dependency of a
// project.
func (f *denoFolder) declared(root *denoFolder) ([]denoDeclared, error) {
	if f.pkg == nil {
		return nil, nil
	}
	var out []denoDeclared
	for _, section := range []string{"dependencies", "devDependencies"} {
		for _, name := range f.pkg.order[section] {
			text := f.pkg.sections[section][name]
			if strings.HasPrefix(text, "workspace:") {
				continue
			}
			if catalog, ok := strings.CutPrefix(text, "catalog:"); ok {
				var rng string
				if root.pkg != nil && len(root.pkg.workspaces().Catalog) == 0 && len(root.pkg.workspaces().Catalogs) == 0 {
					rng = root.pkg.Catalogs[catalog][name]
					if catalog == "" || catalog == "default" {
						rng = cmp.Or(root.pkg.Catalogs["default"][name], root.pkg.Catalog[name])
					}
				}
				if rng == "" || validatePackageName(name) != nil {
					return nil, refuse("%s@%s is not in package.json's catalog", name, text)
				}
				out = append(out, denoDeclared{name, yarnSpec{name: name, rng: rng}})
				continue
			}
			spec, ok := parseYarnSpec(name, text)
			if !ok {
				return nil, refuse("%s@%s is not from the registry", name, text)
			}
			out = append(out, denoDeclared{name, spec})
		}
	}
	slices.SortStableFunc(out, func(a, b denoDeclared) int { return strings.Compare(a.name, b.name) })
	return out, nil
}

// denoMembers are the folders of the workspace members that dir's deno.json
// and package.json name.
func denoMembers(dir string, read func(string) ([]byte, error)) ([]string, error) {
	var out []string
	add := func(patterns []string, files ...string) error {
		found := map[string]bool{}
		for _, pattern := range patterns {
			if !strings.ContainsAny(pattern, "*?[]{}!") {
				continue
			}
			if strings.ContainsAny(pattern, "[]{}?") {
				return refuse("guget does not read the workspace member %s", pattern)
			}
			rest, not := strings.CutPrefix(pattern, "!")
			rest = strings.Trim(strings.TrimPrefix(filepath.ToSlash(rest), "./"), "/")
			for _, d := range globDirs(dir, strings.Split(rest, "/")) {
				if not {
					delete(found, d)
				} else if slices.ContainsFunc(files, func(f string) bool { return fileExists(filepath.Join(d, f)) }) {
					found[d] = true
				}
			}
		}
		for _, pattern := range patterns {
			if strings.ContainsAny(pattern, "*?[]{}!") {
				continue
			}
			d := filepath.Join(dir, filepath.FromSlash(pattern))
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				found[d] = true
			}
		}
		for d := range found {
			if d == dir && len(files) == 1 {
				continue // package.json's workspaces may name the root
			}
			if d == dir || !within(dir, d) {
				return refuse("a workspace member is not in the workspace")
			}
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
		return nil
	}
	name, data, err := denoConfigFile(dir, read)
	if err != nil {
		return nil, err
	}
	if name != "" {
		patterns, err := denoWorkspacePatterns(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := add(patterns, "deno.json", "deno.jsonc", "package.json"); err != nil {
			return nil, err
		}
	}
	if data, err := read(filepath.Join(dir, "package.json")); err == nil {
		m, err := parseManifest(filepath.Join(dir, "package.json"), data)
		if err != nil {
			return nil, err
		}
		if err := add(m.workspaces().Packages, "package.json"); err != nil {
			return nil, err
		}
	}
	slices.Sort(out)
	return out, nil
}

// denoWorkspacePatterns are the members a deno.json's workspace names: a
// list, or an object's members.
func denoWorkspacePatterns(data []byte) ([]string, error) {
	var doc struct {
		Workspace json.RawMessage `json:"workspace"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Workspace) == 0 {
		return nil, err
	}
	var list []string
	if json.Unmarshal(doc.Workspace, &list) == nil {
		return list, nil
	}
	var object struct {
		Members []string `json:"members"`
	}
	err := json.Unmarshal(doc.Workspace, &object)
	return object.Members, err
}

// denoWorkspace is the deno.json that makes dir the root of a deno
// workspace, and its members' package.json files. Path is "" when dir is
// none, or has no deno.lock.
func denoWorkspace(dir string) (path string, members []string) {
	if !fileExists(filepath.Join(dir, "deno.lock")) {
		return "", nil
	}
	name, data, err := denoConfigFile(dir, os.ReadFile)
	if err != nil || name == "" {
		return "", nil
	}
	if patterns, err := denoWorkspacePatterns(data); err != nil || len(patterns) == 0 {
		return "", nil
	}
	folders, err := denoMembers(dir, os.ReadFile)
	if err != nil {
		return "", nil
	}
	for _, d := range folders {
		if p := filepath.Join(d, "package.json"); fileExists(p) {
			members = append(members, p)
		}
	}
	return filepath.Join(dir, name), members
}

// denoWorkspacesOf are the deno workspaces that manifests, package.json
// files, are the root or a member of: members by the root's deno.json.
func denoWorkspacesOf(manifests []string) map[string][]string {
	out := map[string][]string{}
	type found struct {
		path    string
		members []string
	}
	seen := map[string]found{}
	for _, m := range manifests {
		if !filepath.IsAbs(m) {
			continue
		}
		for dir := filepath.Dir(m); ; dir = filepath.Dir(dir) {
			ws, ok := seen[dir]
			if !ok {
				ws.path, ws.members = denoWorkspace(dir)
				seen[dir] = ws
			}
			if ws.path != "" && (dir == filepath.Dir(m) || slices.Contains(ws.members, m)) {
				out[ws.path] = ws.members
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return out
}

// denoLinks reports whether the workspace has the package req names at a
// version it allows, other than except: deno then links that member.
// Pre-releases count like any version.
func denoLinks(folders []*denoFolder, name string, req *denoReq, except *denoFolder) bool {
	if req.tag != "" {
		return req.tag == "workspace" && slices.ContainsFunc(folders, func(f *denoFolder) bool { return f != except && f.pkg != nil && f.pkg.Name == name })
	}
	for _, f := range folders {
		if f == except || f.pkg == nil || f.pkg.Name != name {
			continue
		}
		v, ok := parseDenoVersion(f.pkg.Version)
		if ok && (req.allows(v) || slices.ContainsFunc(req.spans, func(s denoSpan) bool { return s.holds(v) })) {
			return true
		}
	}
	return false
}
