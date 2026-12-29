// Package cargo is guget's adapter for Rust packages built with Cargo. It
// reads Cargo.toml manifests, workspace definitions, and Cargo.lock
// directly, and asks crates.io's sparse index over HTTP, without running
// cargo.
package cargo

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// DefaultIndex is crates.io's sparse index.
const DefaultIndex = "https://index.crates.io/"

// Options configures an Adapter. The zero value uses the real crates.io
// index and OSV.
type Options struct {
	// HTTP performs index requests; nil uses a default client.
	HTTP ecosystem.HTTPDoer
	// Index is the base URL of crates.io's sparse index; empty uses
	// DefaultIndex.
	Index string
	// API is the base URL of crates.io's web API, for search and crate
	// descriptions; empty uses DefaultAPI.
	API string
	// OSV answers advisory queries; nil uses the public API through HTTP.
	OSV *osv.Client
	// Home is the user's home directory, for ~/.cargo; empty uses
	// os.UserHomeDir.
	Home string
	// Env looks up environment variables (CARGO_HOME,
	// CARGO_REGISTRIES_*); nil uses os.Getenv.
	Env func(string) string
	// Environ lists the environment as KEY=value, to find registries
	// defined only by CARGO_REGISTRIES_<NAME>_INDEX. nil uses os.Environ
	// when Env is nil too, and an empty environment when Env is set.
	Environ func() []string
}

// Adapter implements ecosystem.Adapter for Cargo packages.
type Adapter struct {
	fetch *fetch.Client
	index string
	osv   *osv.Client
	home  string
	env   func(string) string
	// environ lists the environment, for registries defined there only.
	environ func() []string

	// baseHTTP is Options.HTTP, which clients for Cargo's http settings
	// start from.
	baseHTTP ecosystem.HTTPDoer
	// creds holds credentials provider programs gave.
	creds *credentials

	mu         sync.Mutex
	registries map[string]registryInfo // Dependency.Source -> how to reach it
	// clients are the clients for Cargo's http.proxy and http.cainfo
	// settings, by setting.
	clients map[string]*fetch.Client
	// authRequired lists registries whose config.json answered 401.
	authRequired map[string]bool
	// rust holds, by manifest, the rust-versions Load found
	// (rustVersionsOf), and whether a restore has to ask Cargo to weigh
	// them (restoreEnv).
	rust map[string]rustLimit
	// crates holds each crate's index file by request (index, name,
	// credential).
	crates *fetch.Cache[crateFile]

	api string
	// configs holds registries' config.json; apiDocs holds web API answers.
	configs *fetch.Cache[indexConfig]
	apiDocs *fetch.Cache[[]byte]

	// loading holds, while Load runs, the configuration of each directory
	// it read, which every dependency of the directory asks for again;
	// the files do not change during one Load. loadingMu guards it: Load
	// asks for configuration while it holds mu.
	loadingMu sync.Mutex
	loading   map[string]cargoConfig
}

// DefaultAPI is crates.io's web API.
const DefaultAPI = "https://crates.io/"

func New(opts Options) *Adapter {
	a := &Adapter{fetch: fetch.New(fetch.Options{HTTP: opts.HTTP}), index: opts.Index, osv: opts.OSV, home: opts.Home, env: opts.Env,
		registries: map[string]registryInfo{}, crates: fetch.NewCache[crateFile](cacheTTL),
		api: opts.API, configs: fetch.NewCache[indexConfig](cacheTTL), apiDocs: fetch.NewCache[[]byte](cacheTTL),
		baseHTTP: opts.HTTP, creds: newCredentials(), clients: map[string]*fetch.Client{},
		authRequired: map[string]bool{}, rust: map[string]rustLimit{}}
	if a.index == "" {
		a.index = DefaultIndex
	}
	a.index = withSlash(a.index)
	if a.api == "" {
		a.api = DefaultAPI
	}
	a.api = withSlash(a.api)
	if a.osv == nil {
		a.osv = osv.New(osv.Options{HTTP: opts.HTTP})
	}
	a.environ = opts.Environ
	if a.environ == nil {
		a.environ = func() []string { return nil }
		if a.env == nil {
			a.environ = os.Environ
		}
	}
	if a.env == nil {
		a.env = os.Getenv
	}
	if a.home == "" {
		a.home, _ = os.UserHomeDir()
	}
	a.registries[a.index] = registryInfo{index: a.index, cratesIO: true}
	return a
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.Cargo }

func (a *Adapter) Wants(name string) bool { return name == "Cargo.toml" }

// workspace is a [workspace] root and the members it owns.
type workspace struct {
	dir  string
	root *manifest
	lock *lockfile
	// lockPath is the root's Cargo.lock, or empty when there is none.
	lockPath string
}

// packages are the manifests of the workspace's members.
func (ws *workspace) packages(memberOf map[string]*workspace) []string {
	var out []string
	for path, of := range memberOf {
		if of == ws {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	noted := map[string]bool{}
	// note adds a warning once, however many projects share its cause.
	note := func(w string) {
		if w != "" && !noted[w] {
			noted[w] = true
			warnings = append(warnings, w)
		}
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	a.loadingMu.Lock()
	a.loading = map[string]cargoConfig{}
	a.loadingMu.Unlock()
	defer func() {
		a.loadingMu.Lock()
		a.loading = nil
		a.loadingMu.Unlock()
	}()
	manifests := map[string]*manifest{}
	load := func(path string) *manifest {
		if m, ok := manifests[path]; ok {
			return m
		}
		m, err := readManifest(path)
		if err != nil {
			if !os.IsNotExist(err) || m != nil {
				warnings = append(warnings, describeErr(path, err))
			}
			m = nil // a garbled manifest is not guessed at
		}
		manifests[path] = m
		return m
	}

	all := map[string]bool{}
	for _, file := range files {
		if filepath.Base(file) == "Cargo.toml" {
			all[filepath.Clean(file)] = true
		}
	}

	// Workspace roots the walk found, their members expanded from disk.
	workspaces := map[string]*workspace{} // root manifest -> workspace
	memberOf := map[string]*workspace{}
	addWorkspace := func(path string) *workspace {
		if ws, ok := workspaces[path]; ok {
			return ws
		}
		m := load(path)
		if m == nil || !m.hasWorkspace {
			workspaces[path] = nil
			return nil
		}
		ws := &workspace{dir: filepath.Dir(path), root: m}
		workspaces[path] = ws
		if lockPath := filepath.Join(ws.dir, "Cargo.lock"); fileExists(lockPath) {
			ws.lockPath = lockPath
			lock, err := readLock(lockPath)
			if err != nil {
				warnings = append(warnings, describeErr(lockPath, err))
			}
			ws.lock = lock
		}
		claim := func(member string) {
			if member == path {
				return
			}
			if prev := memberOf[member]; prev == nil || len(ws.dir) > len(prev.dir) {
				memberOf[member] = ws
			}
		}
		for _, member := range workspaceMembers(path, m, load) {
			claim(member)
		}
		return ws
	}

	candidates := sortedKeys(all)
	for _, path := range candidates {
		if m := load(path); m != nil && m.hasWorkspace {
			addWorkspace(path)
		}
	}
	// A package naming its root with package.workspace, or one whose root
	// lies above the walk, joins the workspace that claims it.
	for _, path := range candidates {
		m := load(path)
		if m == nil || m.hasWorkspace || memberOf[path] != nil {
			continue
		}
		if m.workspacePath != "" {
			rootPath := filepath.Join(filepath.Dir(path), filepath.FromSlash(m.workspacePath), "Cargo.toml")
			if ws := addWorkspace(rootPath); ws != nil {
				memberOf[path] = ws
			}
			continue
		}
		for dir := filepath.Dir(filepath.Dir(path)); ; dir = filepath.Dir(dir) {
			rootPath := filepath.Join(dir, "Cargo.toml")
			if fileExists(rootPath) {
				if ws := addWorkspace(rootPath); ws != nil {
					break // a member or not, the nearest workspace decides
				}
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	for member, ws := range memberOf {
		if within(root, ws.dir) || within(root, member) {
			all[member] = true
		}
	}
	for path, ws := range workspaces {
		if ws != nil && within(root, ws.dir) {
			all[path] = true
		}
	}

	var projects []ecosystem.Project
	var projectLocks []*lockfile
	checks := map[*lockfile]*lockCheck{}
	for _, path := range sortedKeys(all) {
		m := load(path)
		if m == nil || (!m.hasPackage && !m.hasWorkspace) {
			continue
		}
		dir := filepath.Dir(path)
		project := ecosystem.Project{Ecosystem: ecosystem.Cargo, Manifest: path, Name: m.name, Tool: "cargo"}
		if !m.hasPackage || project.Name == "" {
			project.Name = filepath.Base(dir)
		}
		ws := memberOf[path]
		var lock *lockfile
		switch {
		case ws != nil:
			project.WorkspaceRoot = ws.root.path
			project.Lockfile, lock = ws.lockPath, ws.lock
			project.Inputs = a.inputs(path, ws.dir, ws.root.path, false)
		case workspaces[path] != nil:
			ws = workspaces[path]
			project.Lockfile, lock = ws.lockPath, ws.lock
			project.Inputs = a.inputs(path, ws.dir, "", false)
		default:
			project.Inputs = a.inputs(path, dir, "", true)
			if lockPath := filepath.Join(dir, "Cargo.lock"); fileExists(lockPath) {
				project.Lockfile = lockPath
				var err error
				if lock, err = readLock(lockPath); err != nil {
					warnings = append(warnings, describeErr(lockPath, err))
				}
			}
		}
		var wsRoot *manifest
		if ws != nil {
			wsRoot = ws.root
		}
		if text := rustVersionText(m, wsRoot); text != "" {
			project.Platforms = []string{text}
		}
		owner := ""
		if m.hasPackage {
			owner = m.name
		}
		for _, entry := range m.deps {
			project.Dependencies = append(project.Dependencies, a.dependency(m, entry, ws, lock, owner))
		}
		if m.hasWorkspace {
			for _, entry := range m.wsDeps {
				project.Dependencies = append(project.Dependencies, a.dependency(m, entry, nil, lock, ""))
			}
		}
		if project.Dependencies == nil {
			project.Dependencies = []ecosystem.Dependency{}
		}
		if lock != nil {
			c := checks[lock]
			if c == nil {
				member := func(p string) bool { return p == path }
				if ws != nil {
					member = func(p string) bool { return p == ws.root.path || memberOf[p] == ws }
				}
				cfg := a.cargoConfig(filepath.Dir(project.Lockfile))
				c = newLockCheck(lock, wsRoot, cfg.lockBlocker != "" || !m.hasWorkspace && m.patched, member, load)
				checks[lock] = c
			}
			packages := []string{path}
			if !m.hasPackage {
				packages = ws.packages(memberOf)
			}
			if why := c.outdated(packages...); why != "" {
				project.LockOutdated = filepath.Base(project.Lockfile) + " is out of date: " + why
			}
		}
		projects = append(projects, project)
		projectLocks = append(projectLocks, lock)

		lockDir := dir
		if ws != nil {
			lockDir = ws.dir
		}
		a.mu.Lock()
		a.rust[path] = a.workspaceRust(ws, path, lockDir, memberOf, load)
		a.mu.Unlock()
		if project.Lockfile == "" && len(project.Dependencies) > 0 {
			manifest := path
			if ws != nil {
				manifest = ws.root.path
			}
			if rel, err := filepath.Rel(root, manifest); err == nil && within(root, manifest) {
				manifest = filepath.ToSlash(rel)
			}
			note(fmt.Sprintf("%s has no Cargo.lock, so installed versions are unknown; Cargo writes it on the next build, or run cargo generate-lockfile there", manifest))
		}
		cfg := a.cargoConfig(dir)
		for _, w := range cfg.warnings {
			note(w)
		}
		note(httpWarning(cfg))
		for _, dep := range project.Dependencies {
			if dep.Source == "" {
				continue
			}
			if info := a.registryFor(dep.Source); info.cred != nil {
				if keyring := info.cred.unreadable(); keyring != "" {
					note(fmt.Sprintf("%s: guget does not read tokens from %s, so it can't authenticate to it if it requires a token; set CARGO_REGISTRIES_%s_TOKEN with cargo:token among the credential providers, or use cargo:token-from-stdout", info.label, keyring, envName(nameOr(info.cred.name, "NAME"))))
				}
			}
		}
	}
	setLockIncludes(projects, projectLocks, load, memberOf)
	return projects, warnings
}

// workspaceRust is the rust-version of every package in ws (or of the
// standalone package at path) that declares one: the Rust releases the
// workspace says it builds with, which Cargo's resolver weighs when it
// picks versions for the whole workspace. Its versions are nil when no
// package declares one, or when resolver.incompatible-rust-versions =
// "allow" in the configuration that applies in dir: the user told Cargo
// to ignore rust-version.
//
// Cargo's resolver weighs rust-version by default only from resolver 3;
// resolvers 1 and 2 default to "allow". Guget weighs it whatever the
// resolver, as cargo add does when it picks a requirement, since u is the
// newest version the project's platform can use. Where the resolver would
// not weigh it and the configuration does not say, the limit's fallback
// is set, so that a restore asks Cargo to weigh it too.
func (a *Adapter) workspaceRust(ws *workspace, path, dir string, memberOf map[string]*workspace, load func(string) *manifest) rustLimit {
	members := []string{path}
	var root *manifest
	top := load(path)
	if ws != nil {
		root, top = ws.root, ws.root
		members = []string{ws.root.path}
		for member, w := range memberOf {
			if w == ws {
				members = append(members, member)
			}
		}
	}
	setting := a.cargoConfig(dir).incompatibleRustVersions
	if setting == "allow" {
		return rustLimit{}
	}
	var out rustLimit
	for _, member := range members {
		m := load(member)
		if m == nil || !m.hasPackage {
			continue
		}
		if rv, ok := rustVersionOf(m, root); ok {
			out.versions = append(out.versions, rv)
		}
	}
	out.fallback = len(out.versions) > 0 && setting == "" && !honorsRustVersion(top)
	return out
}

// dependency describes one declaration of m. An inherited declaration
// (foo.workspace = true) takes its version and source from the workspace
// root's [workspace.dependencies] entry, which is where it is edited.
func (a *Adapter) dependency(m *manifest, entry *depEntry, ws *workspace, lock *lockfile, owner string) ecosystem.Dependency {
	dep := ecosystem.Dependency{Name: entry.crate(), Kind: entry.kind, Role: role(entry), Spec: entry.version, EffectiveSpec: entry.version, VersionOwner: m.path,
		Condition: entry.target}
	decl, declPath := entry, m.path
	if entry.workspace {
		dep.Spec = "workspace"
		dep.EffectiveSpec = ""
		dep.Via, dep.VersionRef = ecosystem.ViaWorkspace, entry.key
		var inherited *depEntry
		if ws != nil {
			for _, wd := range ws.root.wsDeps {
				if wd.key == entry.key {
					inherited = wd
					break
				}
			}
		}
		if inherited == nil {
			dep.Edit = ecosystem.EditSupport{Reason: "the workspace does not declare " + entry.key}
			return dep
		}
		decl, declPath = inherited, ws.root.path
		dep.Name, dep.EffectiveSpec, dep.VersionOwner = inherited.crate(), inherited.version, ws.root.path
	}
	switch {
	case decl.path != "":
		dep.Edit = ecosystem.EditSupport{Reason: "path dependency", Removable: true}
		dep.Resolved = lock.resolved(owner, dep.Name, fromPath, dep.EffectiveSpec)
	case decl.git != "":
		dep.Edit = ecosystem.EditSupport{Reason: "git dependency", Removable: true}
		dep.Resolved = lock.resolved(owner, dep.Name, fromGit, dep.EffectiveSpec)
	default:
		dep.Source = a.sourceFor(filepath.Dir(declPath), decl)
		dep.Edit = editSupport(dep.EffectiveSpec)
		dep.Pinned = exactPin(dep.EffectiveSpec)
		dep.Held = heldSpec(dep.EffectiveSpec)
		dep.Resolved = lock.resolved(owner, dep.Name, fromRegistry, dep.EffectiveSpec)
	}
	return dep
}

// role is what a declaration is for: its section, or optional when a
// feature turns it on (Cargo's counterpart of an extra).
func role(e *depEntry) ecosystem.Role {
	switch e.kind {
	case "dev-dependencies":
		return ecosystem.RoleDev
	case "build-dependencies":
		return ecosystem.RoleBuild
	case "workspace":
		return ecosystem.RoleManaged
	}
	if e.optional {
		return ecosystem.RoleOptional
	}
	return ecosystem.RoleRuntime
}

// inputs lists the files whose change alters what Load reports for the
// manifest at path: the manifest, the lockfile in lockDir (whether or not
// it exists yet), the workspace root it inherits from, and every Cargo
// configuration file that registry lookups read. A standalone package
// also depends on the Cargo.toml files above it, since creating a
// workspace there would claim it.
func (a *Adapter) inputs(path, lockDir, wsRoot string, standalone bool) []string {
	out := []string{path, filepath.Join(lockDir, "Cargo.lock")}
	if wsRoot != "" {
		out = append(out, wsRoot)
	}
	dir := filepath.Dir(path)
	for d := dir; ; d = filepath.Dir(d) {
		out = append(out, filepath.Join(d, ".cargo", "config.toml"), filepath.Join(d, ".cargo", "config"))
		if standalone && d != dir {
			out = append(out, filepath.Join(d, "Cargo.toml"))
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if home := a.cargoHome(); home != "" {
		for _, name := range []string{"config.toml", "config", "credentials.toml", "credentials"} {
			out = append(out, filepath.Join(home, name))
		}
	}
	// Files the configuration includes, wherever they are.
	for _, file := range a.cargoConfig(dir).files {
		if !slices.Contains(out, file) {
			out = append(out, file)
		}
	}
	return out
}

// Info describes Cargo for display and editors.
func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "Cargo",
		Manifests:   []string{"Cargo.toml"},
		Registries:  map[string]string{"index.crates.io": "crates.io"},
		// u is the newest version the rust-version allows, as cargo
		// update --breaking would take it.
		UpdatePastSpec: true,
	}
}

// PackageURL is the crate's crates.io page, for crates that come from
// crates.io itself; a crate from another registry or a replaced source may
// share a name with an unrelated public crate.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if dep.Source == "" || dep.Name == "" || !a.registryFor(dep.Source).cratesIO {
		return ""
	}
	return "https://crates.io/crates/" + url.PathEscape(dep.Name)
}

// Restore plans each requested project's refreshCommands; workspace
// members that share a lockfile share one step. With Install, cargo fetch
// follows, which downloads every crate the lockfile names into Cargo's
// cache, as a build would, without building anything: no build script
// runs. A project with no Cargo.lock yet gets cargo fetch alone, which
// creates it.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	if req.Install {
		return ecosystem.PerProject(req, func(project ecosystem.Project, edited []int) (ecosystem.RestoreStep, bool) {
			commands, _ := a.refreshCommands(project, edited)
			dir := filepath.Dir(project.Manifest)
			switch {
			case project.Lockfile != "":
				dir = filepath.Dir(project.Lockfile)
			case project.WorkspaceRoot != "":
				dir = filepath.Dir(project.WorkspaceRoot)
			}
			commands = append(commands, ecosystem.Command{Dir: dir, Argv: []string{"cargo", "fetch"}, ShownEnv: a.restoreEnv(project)})
			return ecosystem.InstallStep(project, commands, false), true
		})
	}
	return ecosystem.RestoreLockfiles(req, a.refreshCommands)
}

// refreshCommands re-resolves the workspace's Cargo.lock against its edited
// manifests. cargo update --workspace updates only the workspace's own
// entries, so crates the manifests did not change keep their versions. It
// weighs rust-version as u does (restoreEnv), and the log shows the
// variable that makes it.
func (a *Adapter) refreshCommands(project ecosystem.Project, _ []int) ([]ecosystem.Command, bool) {
	if project.Lockfile == "" {
		return nil, false
	}
	return []ecosystem.Command{{Dir: filepath.Dir(project.Lockfile), Argv: []string{"cargo", "update", "--workspace"}, ShownEnv: a.restoreEnv(project)}}, true
}

// workspaceMembers lists the member manifests of the workspace whose root
// manifest is path, as Cargo finds them: the members globs, and the path
// dependencies of members that lie inside the workspace and are not
// excluded. The root itself is not listed.
func workspaceMembers(path string, m *manifest, load func(string) *manifest) []string {
	dir := filepath.Dir(path)
	var out []string
	listed := map[string]bool{path: true}
	queue := []string{path}
	for _, member := range expandMembers(dir, m.members, m.exclude) {
		if !listed[member] {
			listed[member] = true
			out = append(out, member)
		}
		queue = append(queue, member)
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if seen[current] {
			continue
		}
		seen[current] = true
		cm := load(current)
		if cm == nil {
			continue
		}
		for _, dep := range cm.deps {
			if dep.path == "" {
				continue
			}
			target := filepath.Join(filepath.Dir(current), filepath.FromSlash(dep.path), "Cargo.toml")
			if !within(dir, filepath.Dir(target)) || excluded(dir, filepath.Dir(target), m.exclude) || !fileExists(target) {
				continue
			}
			if !listed[target] {
				listed[target] = true
				out = append(out, target)
			}
			queue = append(queue, target)
		}
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// within reports whether path is dir or beneath it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func withSlash(s string) string {
	if !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}
