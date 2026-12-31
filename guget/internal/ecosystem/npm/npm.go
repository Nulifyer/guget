// Package npm is guget's adapter for the npm registry ecosystem: projects
// installed by npm, bun, pnpm, or yarn. It reads package.json, workspace
// definitions, and every package manager's lockfile directly, and queries
// the registry over HTTP, without running a package manager.
package npm

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// Adapter implements ecosystem.Adapter for npm-registry projects.
type Adapter struct {
	client *registryClient
	osv    *osv.Client
	// picks are npm update's choices for the dependencies Assess saw that
	// it could move in the lockfile alone (lockfileMove).
	picks ecosystem.PickMemo

	mu sync.Mutex
	// members are the projects Load found, by the folder of their
	// workspace's lockfile.
	members map[string][]member
	// outside are those of them Load did not return (outerWorkspace).
	outside []ecosystem.Project

	reachMu sync.Mutex
	// reaches are the answers of reachOf since Load.
	reaches map[reachKey]*reachMemo

	peerTreeMu sync.Mutex
	// peerTrees are those of the projects' lockfiles, by manifest
	// (peerTreeOf).
	peerTrees map[string]peerTreeMemo
	peerMemo  peerMemo
}

// Options configures an Adapter. The zero value uses the real registries.
type Options struct {
	// HTTP performs registry requests; nil uses a default client.
	HTTP HTTPDoer
	// Home is the user's home directory for ~/.npmrc; empty uses os.UserHomeDir.
	Home string
	// Env looks up environment variables for .npmrc and npm_config_*; nil
	// uses os.Getenv.
	Env func(string) string
	// Environ lists the environment as KEY=value pairs, for pnpm's
	// pnpm_config_//<host>/:_authToken variables. nil uses os.Environ when
	// Env is nil too, and an empty environment otherwise.
	Environ func() []string
	// OSV answers advisory queries for registries without npm's bulk
	// advisory endpoint; nil uses the public OSV API over HTTP.
	OSV *osv.Client
}

func New(opts Options) *Adapter {
	a := &Adapter{client: newRegistryClient(opts), osv: opts.OSV}
	if a.osv == nil {
		a.osv = osv.New(osv.Options{HTTP: opts.HTTP})
	}
	return a
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.NPM }

func (a *Adapter) Wants(name string) bool {
	return name == "package.json" || name == "pnpm-workspace.yaml"
}

// workspace is one workspace root and the configuration its members share.
type workspace struct {
	dir      string
	root     *manifest // nil for a pnpm workspace without a root package.json
	pnpm     *yamlNode // pnpm-workspace.yaml, when present
	pnpmPath string
	denoPath string   // the deno.json that names members, when one does
	members  []string // member manifests, excluding the root
	tool     string
	lockPath string
	lock     lockfile
	// ownLocks is set when each member has a lockfile of its own.
	ownLocks bool
}

func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	// Registry settings and credentials may have changed since the last
	// load; read them again.
	a.client.resetConfig()
	a.reachMu.Lock()
	a.reaches = nil
	a.peerMemo.clear()
	a.reachMu.Unlock()
	var warnings []string
	manifests := map[string]*manifest{}
	load := func(path string) *manifest {
		if m, ok := manifests[path]; ok {
			return m
		}
		m, err := readManifest(path)
		if err != nil {
			warnings = append(warnings, ecosystem.UnreadableWarning(path, err))
		}
		manifests[path] = m
		return m
	}

	var candidates []string
	pnpmFiles := map[string]string{} // dir -> pnpm-workspace.yaml
	for _, file := range files {
		switch filepath.Base(file) {
		case "package.json":
			candidates = append(candidates, file)
		case "pnpm-workspace.yaml":
			pnpmFiles[filepath.Dir(file)] = file
		}
	}

	// root can be inside a workspace: its lockfile, catalogs and members
	// are then read too, as the package managers do from a member's
	// directory. Load returns the projects of root alone.
	outer := outerWorkspace(root, candidates)
	for _, file := range outer {
		if filepath.Base(file) == "package.json" {
			candidates = append(candidates, file)
		} else {
			pnpmFiles[filepath.Dir(file)] = file
		}
	}

	// deno.json names members too. No walk collects it: it is looked for
	// from each package.json up.
	denoRoots := denoWorkspacesOf(candidates)
	for file := range denoRoots {
		if filepath.IsAbs(root) && !within(root, file) {
			outer = append(outer, file)
		}
		if pkg := filepath.Join(filepath.Dir(file), "package.json"); fileExists(pkg) && !slices.Contains(candidates, pkg) {
			candidates = append(candidates, pkg)
		}
	}

	// Workspace roots, found from package.json workspaces fields,
	// pnpm-workspace.yaml files, and deno.json files.
	workspaces := map[string]*workspace{}
	for _, file := range candidates {
		m := load(file)
		if m == nil {
			continue
		}
		if patterns := m.workspaces().Packages; len(patterns) > 0 {
			dir := filepath.Dir(file)
			workspaces[dir] = &workspace{dir: dir, root: m, members: expandWorkspaceGlobs(dir, patterns)}
		}
	}
	for dir, file := range pnpmFiles {
		data, err := os.ReadFile(file)
		if err != nil {
			warnings = append(warnings, ecosystem.UnreadableWarning(file, err))
			continue
		}
		doc := parseYAMLite(data)
		ws := workspaces[dir]
		if ws == nil {
			ws = &workspace{dir: dir}
			if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
				ws.root = load(filepath.Join(dir, "package.json"))
			}
			workspaces[dir] = ws
		}
		ws.pnpm, ws.pnpmPath = doc, file
		if packages := doc.get("packages"); packages != nil {
			ws.members = expandWorkspaceGlobs(dir, packages.items)
		}
	}

	for file, members := range denoRoots {
		dir := filepath.Dir(file)
		ws := workspaces[dir]
		if ws == nil {
			ws = &workspace{dir: dir}
			if pkg := filepath.Join(dir, "package.json"); fileExists(pkg) {
				ws.root = load(pkg)
			}
			workspaces[dir] = ws
		}
		ws.denoPath = file
		for _, m := range members {
			if !slices.Contains(ws.members, m) {
				ws.members = append(ws.members, m)
			}
		}
	}

	// Every manifest is a project: candidates the walk found plus workspace
	// members, which may sit in directories the walk skips (packages/).
	memberOf := map[string]*workspace{}
	all := map[string]bool{}
	for _, file := range candidates {
		all[file] = true
	}
	for _, ws := range workspaces {
		ws.tool, ws.lockPath = detectTool(ws.dir, ws.root)
		if ws.pnpm != nil && ws.tool == "npm" && ws.lockPath == "" {
			ws.tool = "pnpm"
		}
		ws.lock, warnings = openLock(ws.lockPath, warnings)
		ws.ownLocks = a.ownLockfiles(ws.dir, ws.pnpm)
		for _, member := range ws.members {
			if member == filepath.Join(ws.dir, "package.json") {
				continue
			}
			all[member] = true
			// The innermost workspace wins for nested workspaces.
			if prev := memberOf[member]; prev == nil || len(ws.dir) > len(prev.dir) {
				memberOf[member] = ws
			}
		}
	}

	paths := make([]string, 0, len(all))
	for path := range all {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	names := map[string]*manifest{} // package name -> manifest, for workspace links
	for _, path := range paths {
		if m := load(path); m != nil && m.Name != "" {
			names[m.Name] = m
		}
	}

	var projects []ecosystem.Project
	var outside []ecosystem.Project
	members := map[string][]member{}
	yarnrcs := map[string]*yamlNode{}             // .yarnrc.yml path -> document
	overrides := map[string]map[string]override{} // root dir + tool -> overrides
	rules := map[string][]depRule{}               // the same, as the lockfile checks read them
	for _, path := range paths {
		m := load(path)
		if m == nil {
			continue
		}
		dir := filepath.Dir(path)
		ws := memberOf[path]
		project := ecosystem.Project{Ecosystem: ecosystem.NPM, Manifest: path, Name: m.Name}
		// The Node.js versions the project declares it runs on, against
		// which each version's own engines.node is judged.
		if node := nodeEngine(m.Engines); node != "" {
			project.Platforms = []string{nodePlatform + node}
		}
		if project.Name == "" {
			project.Name = filepath.Base(dir)
		}
		var lock lockfile
		lockDir := dir
		switch {
		case ws != nil:
			project.WorkspaceRoot = filepath.Join(ws.dir, "package.json")
			if ws.root == nil && ws.pnpmPath != "" {
				project.WorkspaceRoot = ws.pnpmPath
			} else if ws.root == nil && ws.denoPath != "" {
				project.WorkspaceRoot = ws.denoPath
			}
			project.Tool, project.Lockfile, lock, lockDir = ws.tool, ws.lockPath, ws.lock, ws.dir
			if own := filepath.Join(dir, "pnpm-lock.yaml"); ws.ownLocks && fileExists(own) {
				project.Lockfile = own
				lock, warnings = openLock(own, warnings)
			}
		case workspaces[dir] != nil:
			self := workspaces[dir]
			project.Tool, project.Lockfile, lock = self.tool, self.lockPath, self.lock
			ws = self
		default:
			project.Tool, project.Lockfile = detectTool(dir, m)
			lock, warnings = openLock(project.Lockfile, warnings)
		}
		rel, _ := filepath.Rel(lockDir, dir)
		rel = filepath.ToSlash(rel)
		if rel == "." || lock != nil && filepath.Dir(project.Lockfile) == dir {
			rel = ""
		}
		registries := a.client.projectConfig(project)
		catalogs := catalogSources{ws: ws}
		if a.client.projectFlavor(project) == flavorYarnBerry {
			// Yarn 4.10+ reads catalogs from .yarnrc.yml at the project root,
			// and nowhere else.
			catalogs = catalogSources{yarnrcPath: filepath.Join(lockDir, ".yarnrc.yml")}
			catalogs.yarnrc, warnings = yarnrcAt(yarnrcs, catalogs.yarnrcPath, warnings)
		}
		// pnpm 11 and later read overrides from pnpm-workspace.yaml alone.
		tool := project.Tool
		if pnpm11Like(a.client.configFlavor(project)) {
			tool = flavorPnpm11
		}
		overrideKey := lockDir + "\x00" + tool
		if _, ok := overrides[overrideKey]; !ok {
			overrides[overrideKey] = loadOverrides(lockDir, tool)
		}
		// The tool's save-prefix decides whether a tilde is a hold; it is
		// read once, when a spec needs it.
		var savePrefix *string
		linkedNames := map[string]bool{}
		for _, section := range dependencySections {
			for _, name := range m.order[section] {
				spec := m.sections[section][name]
				dep := ecosystem.Dependency{Name: name, Kind: section, Role: sectionRoles[section], Spec: spec, EffectiveSpec: spec, VersionOwner: path}
				// A pnpm named registry ("work:^2.0.0") serves the package
				// from its own URL, whatever its scope routes to.
				namedSource := ""
				if prefix, rest, ok := specProtocol(spec); ok {
					if url, known := registries.named[prefix]; known && registryPackage(rest) && !strings.Contains(rest, "@") {
						namedSource, dep.EffectiveSpec = url, rest
					}
				}
				if strings.HasPrefix(spec, "catalog:") {
					catalog := strings.TrimPrefix(spec, "catalog:")
					owner, effective := catalogs.entry(catalog, name)
					if owner == "" {
						dep.Edit = ecosystem.EditSupport{Reason: "the catalog entry for " + name + " was not found"}
					} else {
						dep.VersionOwner, dep.EffectiveSpec = owner, effective
						dep.Via, dep.VersionRef = ecosystem.ViaCatalog, catalogRef(catalog, name)
					}
				}
				// A dependency on a sibling workspace member links to it,
				// whether declared with workspace: or with a version range.
				sibling := names[name]
				linked := strings.HasPrefix(spec, "workspace:") || (sibling != nil && ws != nil && memberOf[sibling.path] == ws)
				if linked {
					linkedNames[name] = true
				}
				// yarn 1 applies no resolution to the dependencies of a
				// root without workspaces: each keeps its own spec.
				if !linked && !(ws == nil && a.client.projectFlavor(project) == flavorYarn) {
					applyOverride(&dep, overrides[overrideKey], project)
				}
				if lock != nil {
					dep.Resolved = lock.resolved(rel, m.Name, name, spec)
					if dep.Resolved == "" && dep.EffectiveSpec != spec {
						// yarn locks a catalog or resolution by its range.
						dep.Resolved = lock.resolved(rel, m.Name, name, dep.EffectiveSpec)
					}
					if namedSource != "" {
						if _, version, ok := specProtocol(dep.Resolved); ok {
							dep.Resolved = version
						}
					}
				}
				if linked && sibling != nil {
					dep.Resolved = sibling.Version
				}
				switch {
				case linked:
					dep.Edit = ecosystem.EditSupport{Reason: "workspace link to another project in this workspace"}
				case dep.Edit.Reason == "":
					dep.Edit = editSupport(dep.EffectiveSpec)
					if !dep.Edit.Supported && dep.VersionOwner != path {
						owner, _ := filepath.Rel(dir, dep.VersionOwner)
						dep.Edit.Reason = fmt.Sprintf("%s sets the version: %s", filepath.ToSlash(owner), dep.Edit.Reason)
					}
				}
				if !linked && dep.Edit.Supported && holdOf(dep.EffectiveSpec) != noHold {
					if savePrefix == nil {
						p := a.client.savePrefix(project)
						savePrefix = &p
					}
					dep.Held = held(dep.EffectiveSpec, *savePrefix)
				}
				dep.Held = dep.Held || !linked && dep.Edit.Supported && dep.PeerRange()
				switch {
				case linked:
				case namedSource != "" && dep.EffectiveSpec != "" && dep.Via != ecosystem.ViaOverride:
					dep.Source = namedSource
				case namedSource == "" && registryPackage(dep.EffectiveSpec):
					dep.Source = registries.registryFor(name)
				}
				project.Dependencies = append(project.Dependencies, dep)
			}
		}
		if project.Dependencies == nil {
			project.Dependencies = []ecosystem.Dependency{}
		}
		project.Loads = projectCode(project.Tool, lockDir)
		project.Inputs = a.projectInputs(project, dir, lockDir)
		if lock != nil {
			flavor := a.client.projectFlavor(project)
			if _, ok := rules[overrideKey]; !ok {
				var was map[string]string
				if l, ok := lock.(*pnpmLock); ok {
					was = l.overrides()
				}
				rules[overrideKey] = a.projectRules(project, lockDir, was)
			}
			if why := lockOutdated(project, lock, linkedNames, rules[overrideKey], rel); why != "" && !(flavor == flavorYarn && ws != nil && m.Version == "") {
				// yarn 1 passes over a workspace without a version.
				project.LockOutdated = lockIsOutdated(project.Lockfile, why)
			}
		}
		members[lockDir] = append(members[lockDir], member{project, m.Version, m.optionalPeers()})
		if len(outer) > 0 && !within(root, path) {
			outside = append(outside, project)
			continue
		}
		projects = append(projects, project)
	}
	a.mu.Lock()
	a.members, a.outside = members, outside
	a.mu.Unlock()
	return projects, warnings
}

func openLock(path string, warnings []string) (lockfile, []string) {
	if path == "" {
		return nil, warnings
	}
	lock, err := readLockfile(path)
	if err != nil {
		return nil, append(warnings, ecosystem.UnreadableWarning(path, err))
	}
	return lock, warnings
}

// detectTool decides which package manager installs the project in dir:
// the packageManager field wins, then the lockfile present, then npm.
func detectTool(dir string, m *manifest) (tool, lockPath string) {
	if m != nil && m.PackageManager != "" {
		tool = m.PackageManager
		if at := strings.IndexByte(tool, '@'); at > 0 {
			tool = tool[:at]
		}
	}
	for _, candidate := range lockfileNames {
		path := filepath.Join(dir, candidate.name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if tool == "" || tool == candidate.tool {
			return candidate.tool, path
		}
	}
	if tool == "" {
		tool = "npm"
	}
	return tool, ""
}

// catalogSources is where a project's catalog: specs resolve: a yarn 2+
// project's .yarnrc.yml, or its workspace's pnpm-workspace.yaml and root
// package.json.
type catalogSources struct {
	ws         *workspace
	yarnrc     *yamlNode
	yarnrcPath string
}

func (s catalogSources) entry(catalog, pkg string) (owner, spec string) {
	if s.yarnrcPath != "" {
		if node := yamlCatalogEntry(s.yarnrc, catalog, pkg); node != nil && node.scalar != "" {
			return s.yarnrcPath, node.scalar
		}
		return "", ""
	}
	return catalogEntry(s.ws, catalog, pkg)
}

// yamlCatalogEntry finds pkg in the catalog block of a pnpm-workspace.yaml
// or .yarnrc.yml: catalog (or catalogs.default) for the default catalog,
// catalogs.<name> otherwise.
func yamlCatalogEntry(doc *yamlNode, catalog, pkg string) *yamlNode {
	if doc == nil {
		return nil
	}
	if catalog == "" || catalog == "default" {
		if node := doc.get("catalog", pkg); node != nil {
			return node
		}
		return doc.get("catalogs", "default", pkg)
	}
	return doc.get("catalogs", catalog, pkg)
}

// yarnrcAt reads and caches a .yarnrc.yml; a missing file is nil.
func yarnrcAt(cache map[string]*yamlNode, path string, warnings []string) (*yamlNode, []string) {
	if doc, ok := cache[path]; ok {
		return doc, warnings
	}
	data, err := os.ReadFile(path)
	var doc *yamlNode
	switch {
	case err == nil:
		doc = parseYAMLite(data)
	case !os.IsNotExist(err):
		warnings = append(warnings, ecosystem.UnreadableWarning(path, err))
	}
	cache[path] = doc
	return doc, warnings
}

// applyOverride points dep at a top-level override of its package, which
// decides what installs whatever the dependency's own spec says.
func applyOverride(dep *ecosystem.Dependency, overrides map[string]override, project ecosystem.Project) {
	// A peer range states compatibility; overriding the installed copy does
	// not change what the project should declare.
	if dep.Kind == "peerDependencies" || (!registryPackage(dep.Spec) && !strings.HasPrefix(dep.Spec, "catalog:")) {
		return
	}
	ov, ok := overrides[dep.Name]
	if !ok {
		return
	}
	// npm refuses (EOVERRIDE) to override a dependency of the root package
	// unless the two specs are equal; when they are, UpdateVersion changes
	// both. When they differ npm cannot install, so the spec is left alone.
	if project.Tool == "npm" && ov.owner == project.Manifest && ov.spec != dep.Spec {
		return
	}
	dep.VersionOwner, dep.EffectiveSpec, dep.Edit = ov.owner, ov.spec, ecosystem.EditSupport{}
	dep.Via, dep.VersionRef = ecosystem.ViaOverride, ov.path[len(ov.path)-1]
}

// catalogEntry resolves "catalog:<name>" for package pkg against the
// workspace's catalogs: pnpm-workspace.yaml first, then the root package.json.
// It returns the file that owns the entry and its spec.
func catalogEntry(ws *workspace, catalog, pkg string) (owner, spec string) {
	if ws == nil {
		return "", ""
	}
	if node := yamlCatalogEntry(ws.pnpm, catalog, pkg); node != nil && node.scalar != "" {
		return ws.pnpmPath, node.scalar
	}
	if ws.root != nil {
		if value, ok := ws.root.catalog(catalog)[pkg]; ok {
			return ws.root.path, value
		}
	}
	return "", ""
}

// registryPackage reports whether spec names a version of a registry package
// (as opposed to a workspace link, alias, git, file, or URL dependency).
func registryPackage(spec string) bool {
	if spec == "" || spec == "*" || spec == "latest" {
		return true
	}
	for _, prefix := range []string{"workspace:", "catalog:", "npm:", "file:", "link:", "git", "http:", "https:", "github:", "portal:", "patch:"} {
		if strings.HasPrefix(spec, prefix) {
			return false
		}
	}
	if _, _, ok := specProtocol(spec); ok {
		// Any other protocol, such as a pnpm named registry ("work:^1.0.0")
		// or jsr:, names no version of the default registry's package.
		return false
	}
	if strings.Contains(spec, "/") && !strings.ContainsAny(spec, "<>=^~ ") {
		return false // user/repo GitHub shorthand
	}
	return true
}

// specProtocol splits a spec that starts with a protocol or named-registry
// prefix, "work:^2.0.0", into "work" and "^2.0.0".
func specProtocol(spec string) (prefix, rest string, ok bool) {
	prefix, rest, ok = strings.Cut(spec, ":")
	if !ok || prefix == "" || !isLetter(prefix[0]) {
		return "", "", false
	}
	for i := 1; i < len(prefix); i++ {
		if c := prefix[i]; !isLetter(c) && !(c >= '0' && c <= '9') && c != '.' && c != '_' && c != '-' {
			return "", "", false
		}
	}
	return prefix, rest, true
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func editSupport(spec string) ecosystem.EditSupport {
	switch {
	case strings.HasPrefix(spec, "workspace:"):
		return ecosystem.EditSupport{Reason: "workspace link to another project in this workspace"}
	case !registryPackage(spec):
		return ecosystem.EditSupport{Reason: fmt.Sprintf("%q does not name a registry version", spec), Removable: true}
	}
	if _, ok := npmsemver.RangeStyle(spec); !ok && holdOf(spec) == noHold {
		return ecosystem.EditSupport{Reason: fmt.Sprintf("%q is not a single version guget can rewrite", spec), Removable: true}
	}
	// A hold guget cannot rewrite (">=3.0.0 <3.3.0") still moves inside
	// itself in the lockfile; going past it is refused.
	return ecosystem.EditSupport{Supported: true}
}
