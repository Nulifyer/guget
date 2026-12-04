// Package pypi is guget's adapter for Python projects that install from
// PyPI or another index speaking the JSON simple API: pyproject.toml projects
// managed by uv, Poetry, PDM, or pip, and pip requirements files. It reads
// manifests and uv.lock, poetry.lock, and pdm.lock directly and queries the
// index over HTTP, without running a Python tool.
package pypi

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// DefaultIndex is PyPI's simple API.
const DefaultIndex = "https://pypi.org/simple/"

// Options configures an Adapter. The zero value uses PyPI and OSV.
type Options struct {
	// HTTP performs index requests; nil uses a default client.
	HTTP ecosystem.HTTPDoer
	// Index is the simple index base URL used when nothing configures
	// another; empty uses DefaultIndex.
	Index string
	// OSV answers advisory queries; nil uses the public API over HTTP.
	OSV *osv.Client
	// Env looks up environment variables (PIP_INDEX_URL, UV_DEFAULT_INDEX,
	// PDM_PYPI_URL, XDG_CONFIG_HOME, ...); nil uses os.Getenv.
	Env func(string) string
	// Home is the user's home directory, for pip.conf and uv.toml; empty
	// uses os.UserHomeDir.
	Home string
	// SystemConfigDir holds machine-wide pip.conf and uv/uv.toml; empty
	// uses /etc (on Windows, %ProgramData% is read instead).
	SystemConfigDir string
	// GOOS picks the platform whose configuration locations apply; empty
	// uses runtime.GOOS. Tests set it to check another platform's layout.
	GOOS string
}

// Adapter implements ecosystem.Adapter for Python projects.
type Adapter struct {
	fetch  *fetch.Client
	index  string
	osv    *osv.Client
	env    func(string) string
	home   string
	sysdir string
	goos   string

	mu sync.Mutex
	// guesses holds, for a dependency whose lockfile does not say which
	// index served it, every index its project resolves from, in search
	// order. Its Source is the first.
	guesses map[guessKey][]string
	// auth holds the Authorization header for an index whose configured URL
	// carried credentials, or whose tool's settings give some for its name,
	// keyed by the URL without them.
	auth map[string]string
	// netrc is the last .netrc read, until it changes.
	netrc *netrcCache
	// pages holds project pages, and "not found" answers, by request.
	pages *fetch.Cache[*projectPage]
	// plans holds, by manifest, the indexes each loaded project uses.
	plans map[string][]indexRef
	// meta holds package metadata documents by request.
	meta *fetch.Cache[[]byte]
}

var (
	_ ecosystem.Adapter           = (*Adapter)(nil)
	_ ecosystem.LockfileRefresher = (*Adapter)(nil)
	_ ecosystem.PackageManager    = (*Adapter)(nil)
)

func New(opts Options) *Adapter {
	a := &Adapter{
		fetch: fetch.New(fetch.Options{HTTP: opts.HTTP}), index: opts.Index, osv: opts.OSV, env: opts.Env, home: opts.Home, sysdir: opts.SystemConfigDir, goos: opts.GOOS,
		auth: map[string]string{}, pages: fetch.NewCache[*projectPage](pageTTL), guesses: map[guessKey][]string{},
		plans: map[string][]indexRef{}, meta: fetch.NewCache[[]byte](pageTTL),
	}
	a.pages.Keep = isNotFound
	if a.index == "" {
		a.index = DefaultIndex
	}
	if a.osv == nil {
		a.osv = osv.New(osv.Options{HTTP: opts.HTTP})
	}
	if a.env == nil {
		a.env = os.Getenv
	}
	if a.home == "" {
		a.home, _ = os.UserHomeDir()
	}
	if a.sysdir == "" {
		a.sysdir = "/etc"
	}
	if a.goos == "" {
		a.goos = runtime.GOOS
	}
	return a
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.PyPI }

func (a *Adapter) Wants(name string) bool {
	return name == "pyproject.toml" || isRequirementsName(name)
}

// workspace is a uv workspace: a root pyproject.toml with
// [tool.uv.workspace] and the lockfile its members share.
type workspace struct {
	root     *pyproject
	lockPath string
	lock     lock
}

func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	parsed := map[string]*pyproject{}
	readPyproject := func(path string) *pyproject {
		if p, ok := parsed[path]; ok {
			return p
		}
		parsed[path] = nil
		data, err := os.ReadFile(path)
		if err != nil {
			warn("couldn't read %s: %v", path, err)
			return nil
		}
		p, err := parsePyproject(path, data)
		if err != nil {
			warn("couldn't read %s: %v", path, err)
			return nil
		}
		p.dir = filepath.Dir(path)
		for _, w := range p.warnings {
			warn("%s: %s", path, w)
		}
		parsed[path] = p
		return p
	}
	locks := map[string]lock{}
	readLock := func(path string) lock {
		if l, ok := locks[path]; ok {
			return l
		}
		locks[path] = nil
		data, err := os.ReadFile(path)
		if err != nil {
			warn("couldn't read %s: %v", path, err)
			return nil
		}
		l, err := parseTOMLLock(path, data)
		if err != nil {
			warn("couldn't read %s: %v", path, err)
			return nil
		}
		locks[path] = l
		return l
	}

	machine := a.readSettings(warn)
	listed := map[string]bool{}
	var reqPaths []string
	for _, file := range files {
		switch base := filepath.Base(file); {
		case base == "pyproject.toml":
			listed[file] = true
		case isRequirementsName(base):
			reqPaths = append(reqPaths, file)
		}
	}

	// uv workspaces: roots among the walked files, and a root above the
	// walk whose members the walk reaches.
	var roots []string
	for path := range listed {
		roots = append(roots, path)
	}
	if abs, err := filepath.Abs(root); err == nil {
		for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
			path := filepath.Join(dir, "pyproject.toml")
			if fileExists(path) {
				if p := readPyproject(path); p != nil && p.isWorkspaceRoot() {
					roots = append(roots, path)
					break // uv workspaces do not nest
				}
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	sort.Strings(roots)
	memberOf := map[string]*workspace{}
	workspaces := map[string]*workspace{}
	for _, path := range roots {
		p := readPyproject(path)
		if p == nil || !p.isWorkspaceRoot() {
			continue
		}
		ws := &workspace{root: p}
		if lockPath := filepath.Join(p.dir, "uv.lock"); fileExists(lockPath) {
			ws.lockPath, ws.lock = lockPath, readLock(lockPath)
		}
		workspaces[path] = ws
		for _, member := range expandMembers(p.dir, p.members, p.exclude) {
			if member == path {
				continue
			}
			if prev := memberOf[member]; prev == nil || len(p.dir) > len(prev.root.dir) {
				memberOf[member] = ws
			}
			if within(root, member) {
				listed[member] = true
			}
		}
	}

	var paths []string
	for path := range listed {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	// Workspace members by normalized name, for { workspace = true } links.
	memberNames := map[*workspace]map[string]*pyproject{}
	for member, ws := range memberOf {
		if p := readPyproject(member); p != nil && p.name != "" {
			if memberNames[ws] == nil {
				memberNames[ws] = map[string]*pyproject{}
			}
			memberNames[ws][normalize(p.name)] = p
		}
	}

	ownedReqs := map[string]bool{}
	var projects []ecosystem.Project
	for _, path := range paths {
		p := readPyproject(path)
		if p == nil || !p.meaningful() {
			continue
		}
		project := ecosystem.Project{Ecosystem: ecosystem.PyPI, Manifest: path, Name: p.name}
		if project.Name == "" {
			project.Name = filepath.Base(p.dir)
		}
		var lk lock
		var ws *workspace
		switch {
		case memberOf[path] != nil:
			ws = memberOf[path]
			project.Tool, project.Lockfile, project.WorkspaceRoot, lk = "uv", ws.lockPath, ws.root.path, ws.lock
		case workspaces[path] != nil:
			ws = workspaces[path]
			project.Tool, project.Lockfile, lk = "uv", ws.lockPath, ws.lock
		default:
			project.Tool, project.Lockfile = detectTool(p)
			if project.Lockfile != "" {
				lk = readLock(project.Lockfile)
			}
		}
		var wsRoot *pyproject
		if ws != nil {
			wsRoot = ws.root
		}
		sources := map[string]uvSource{}
		if wsRoot != nil {
			for name, src := range wsRoot.uvSources {
				sources[name] = src
			}
		}
		for name, src := range p.uvSources {
			sources[name] = src
		}
		uvCfgs := projectUVConfigs(warn, p, wsRoot)
		refs := a.projectPlan(project.Tool, p, uvCfgs, machine)
		a.namedCredentials(project.Tool, refs)
		a.setPlan(path, refs)
		ctx := depContext{
			manifest:   path,
			lock:       lk,
			candidates: a.redactAll(urlsOf(refs)),
			named:      func(name string) string { return namedIndexURL(name, p, uvCfgs, machine) },
			sources:    sources,
		}
		if ws != nil {
			ctx.members = memberNames[ws]
		}
		for _, d := range p.decls {
			project.Dependencies = append(project.Dependencies, a.dependency(d, path, ctx))
		}
		// setuptools reads dependencies from requirements files named in
		// [tool.setuptools.dynamic]; those files own the versions.
		dynamic := func(files []string, kind string) {
			for _, rel := range files {
				file := filepath.Join(p.dir, filepath.FromSlash(rel))
				ownedReqs[file] = true
				data, err := os.ReadFile(file)
				if err != nil {
					warn("couldn't read %s: %v", file, err)
					continue
				}
				f := parseRequirements(data, a.env)
				for _, w := range f.warnings {
					warn("%s: %s", file, w)
				}
				for _, d := range f.decls {
					d.kind = kind
					project.Dependencies = append(project.Dependencies, a.dependency(d, file, ctx))
				}
			}
		}
		dynamic(p.dynamicDeps, "dependencies")
		extras := make([]string, 0, len(p.dynamicOptional))
		for extra := range p.dynamicOptional {
			extras = append(extras, extra)
		}
		sort.Strings(extras)
		for _, extra := range extras {
			dynamic(p.dynamicOptional[extra], "optional")
		}
		if project.Dependencies == nil {
			project.Dependencies = []ecosystem.Dependency{}
		}
		inputs := []string{path}
		for _, cfg := range []*pyproject{p, wsRoot} {
			if cfg == nil {
				continue
			}
			inputs = append(inputs, cfg.path)
			for _, name := range []string{"uv.lock", "poetry.lock", "pdm.lock", "uv.toml"} {
				inputs = append(inputs, filepath.Join(cfg.dir, name))
			}
		}
		for _, rel := range p.dynamicDeps {
			inputs = append(inputs, filepath.Join(p.dir, filepath.FromSlash(rel)))
		}
		for _, files := range p.dynamicOptional {
			for _, rel := range files {
				inputs = append(inputs, filepath.Join(p.dir, filepath.FromSlash(rel)))
			}
		}
		project.Inputs = uniquePaths(append(inputs, a.configInputs(project.Tool)...))
		projects = append(projects, project)
	}

	// A pip-tools input's compiled .txt is its lockfile, not a project.
	sort.Strings(reqPaths)
	for _, path := range reqPaths {
		if strings.HasSuffix(path, ".in") {
			if txt := strings.TrimSuffix(path, ".in") + ".txt"; fileExists(txt) {
				ownedReqs[txt] = true
			}
		}
	}
	for _, path := range reqPaths {
		if ownedReqs[path] {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			warn("couldn't read %s: %v", path, err)
			continue
		}
		tree := a.readRequirementsTree(path, data)
		warnings = append(warnings, tree.warnings...)
		project := ecosystem.Project{Ecosystem: ecosystem.PyPI, Manifest: path, Name: filepath.Base(path), Tool: "pip"}
		ctx := depContext{manifest: path}
		fileIndex, indexFrom := tree.index.url, tree.index.from
		if indexFrom == "" {
			indexFrom = path
		}
		var fileExtras, extrasFrom []string
		for _, e := range tree.extras {
			fileExtras, extrasFrom = append(fileExtras, e.url), append(extrasFrom, e.from)
		}
		if strings.HasSuffix(path, ".in") {
			if txt := strings.TrimSuffix(path, ".in") + ".txt"; fileExists(txt) {
				compiled, err := os.ReadFile(txt)
				if err != nil {
					warn("couldn't read %s: %v", txt, err)
				} else {
					out := parseRequirements(compiled, a.env)
					project.Lockfile, project.Tool = txt, "pip-tools"
					if len(out.compile) > 0 && out.compile[0] == "uv" {
						project.Tool = "uv"
					}
					ctx.lock = lock{}
					for _, d := range out.decls {
						if d.pinned != "" {
							key := normalize(d.name)
							ctx.lock[key] = append(ctx.lock[key], lockEntry{version: d.pinned})
						}
					}
					if fileIndex == "" {
						fileIndex, indexFrom = out.index, txt
					}
					fileExtras = append(fileExtras, out.extras...)
					for range out.extras {
						extrasFrom = append(extrasFrom, txt)
					}
				}
			}
		}
		var refs []indexRef
		if project.Tool == "uv" {
			for i, e := range fileExtras {
				refs = append(refs, indexRef{url: e, from: extrasFrom[i]})
			}
			plan := a.uvPlan(machine, projectUVConfigs(warn, &pyproject{dir: filepath.Dir(path)}, nil), true)
			if fileIndex != "" {
				// The file's --index-url replaces the default index.
				for i := len(plan) - 1; i >= 0; i-- {
					if !plan[i].explicit {
						plan[i] = indexRef{url: fileIndex, from: indexFrom}
						break
					}
				}
			}
			refs = append(refs, plan...)
			a.namedCredentials(project.Tool, refs)
		} else {
			refs = a.pipPlan(machine, indexFrom, fileIndex, nil)
			for i, e := range fileExtras {
				refs = append(refs, indexRef{url: e, from: extrasFrom[i]})
			}
			refs = privateFirstRefs(refs)
		}
		a.setPlan(path, refs)
		ctx.candidates = a.redactAll(urlsOf(refs))
		// A requirement belongs to the file that declares it, which may be
		// one this file includes; constraints narrow it as pip applies them.
		for _, d := range tree.decls {
			dep := a.dependency(d.decl, d.owner, ctx)
			if c := tree.constraints[normalize(d.name)]; len(c) > 0 && d.url == "" {
				dep.EffectiveSpec = withConstraints(d.spec, c)
			}
			project.Dependencies = append(project.Dependencies, dep)
		}
		if project.Dependencies == nil {
			project.Dependencies = []ecosystem.Dependency{}
		}
		inputs := append([]string{path, filepath.Join(filepath.Dir(path), "uv.toml")}, tree.inputs...)
		if strings.HasSuffix(path, ".in") {
			inputs = append(inputs, strings.TrimSuffix(path, ".in")+".txt")
		}
		project.Inputs = uniquePaths(append(inputs, a.configInputs(project.Tool)...))
		projects = append(projects, project)
	}
	return projects, warnings
}

// depContext is what a project's dependencies are resolved against.
type depContext struct {
	manifest string
	lock     lock
	// candidates are the indexes the project resolves from, in the order
	// its tool searches them, without credentials.
	candidates []string
	named      func(string) string
	sources    map[string]uvSource
	members    map[string]*pyproject
}

// guessKey identifies a dependency whose index Load could not tell.
type guessKey struct{ manifest, name, source string }

func (a *Adapter) dependency(d decl, owner string, ctx depContext) ecosystem.Dependency {
	dep := ecosystem.Dependency{Name: d.name, Kind: d.kind, Spec: d.spec, EffectiveSpec: d.spec, VersionOwner: owner}
	reason, local, index := d.reason, d.local, ""
	if d.source != "" && ctx.named != nil {
		index = ctx.named(d.source)
	}
	key := normalize(d.name)
	switch src := ctx.sources[key]; src.kind {
	case "workspace":
		reason, local = "workspace member", true
		if m := ctx.members[key]; m != nil {
			dep.Resolved = m.version
		}
	case "path":
		reason, local = "path dependency", true
	case "git":
		reason, local = "git dependency", true
	case "url":
		reason, local = "URL dependency", true
	case "index":
		if ctx.named != nil {
			index = ctx.named(src.index)
		}
	}
	entry, locked, guessed := lockEntry{}, false, false
	if ctx.lock != nil {
		if entry, locked = ctx.lock.resolved(d.name, d.spec); locked {
			dep.Resolved = entry.version
		}
	} else if d.pinned != "" {
		dep.Resolved = d.pinned
	}
	switch {
	case local:
	case index != "":
		// Pinned to a named index.
		dep.Source = a.source(index)
	case locked && entry.known && entry.registry != "":
		// The lockfile says which index served it.
		dep.Source = a.source(entry.registry)
	case locked && entry.known:
		// The lockfile installs it from git, a path, or a URL.
	case len(ctx.candidates) > 0:
		// Unknown: any of the project's indexes may serve it. Name a
		// private one when there is one, so the row is never taken for a
		// PyPI package; Assess searches them all in order.
		dep.Source = ctx.candidates[0]
		for _, c := range ctx.candidates {
			if !publicIndex(c) {
				dep.Source = c
				break
			}
		}
		guessed = len(ctx.candidates) > 1
	}
	if dep.Source != "" {
		// Remember (or forget, for a reload) every index a guessed
		// dependency may come from.
		gk := guessKey{ctx.manifest, normalize(d.name), dep.Source}
		a.mu.Lock()
		if guessed {
			a.guesses[gk] = ctx.candidates
		} else {
			delete(a.guesses, gk)
		}
		a.mu.Unlock()
	}
	dep.Role = roleOf(d.kind)
	switch {
	case reason != "":
		dep.Edit = ecosystem.EditSupport{Reason: reason}
	case d.spec == "":
		dep.Edit = ecosystem.EditSupport{Reason: "no version is specified"}
	case Versioning{}.Floor(d.spec) == "":
		dep.Edit = ecosystem.EditSupport{Reason: fmt.Sprintf("%q is not a version guget can rewrite", d.spec)}
	case d.at == nil:
		dep.Edit = ecosystem.EditSupport{Reason: "the requirement is written with escape sequences guget does not rewrite"}
	default:
		dep.Edit = ecosystem.EditSupport{Supported: true}
	}
	return dep
}

// detectTool decides which tool installs a standalone pyproject.toml: the
// lockfile present wins, then tool configuration, then pip.
func detectTool(p *pyproject) (tool, lockPath string) {
	for _, candidate := range []struct{ name, tool string }{{"uv.lock", "uv"}, {"poetry.lock", "poetry"}, {"pdm.lock", "pdm"}} {
		path := filepath.Join(p.dir, candidate.name)
		if fileExists(path) {
			return candidate.tool, path
		}
	}
	switch {
	case p.hasUV:
		return "uv", ""
	case p.hasPoetry:
		return "poetry", ""
	}
	return "pip", ""
}

// projectPlan lists the indexes a pyproject's tool resolves from, in the
// order it searches them.
func (a *Adapter) projectPlan(tool string, p *pyproject, uvCfgs []uvConfig, machine settings) []indexRef {
	switch tool {
	case "uv":
		return a.uvPlan(machine, uvCfgs, false)
	case "poetry":
		return a.poetryPlan(p)
	case "pdm":
		return a.pdmPlan(p)
	}
	return a.pipPlan(machine, "", "", nil)
}

// setPlan remembers the indexes a manifest's project uses, for Registries
// and for looking up packages it does not declare yet.
func (a *Adapter) setPlan(manifest string, refs []indexRef) {
	a.mu.Lock()
	a.plans[manifest] = refs
	a.mu.Unlock()
}

// projectUVConfigs gathers the project-level uv settings that apply to p:
// uv.toml beside it, its [tool.uv], then the same at the workspace root.
func projectUVConfigs(warn func(string, ...any), p, root *pyproject) []uvConfig {
	var out []uvConfig
	for _, cfg := range []*pyproject{p, root} {
		if cfg == nil {
			continue
		}
		if c, ok := readUVToml(filepath.Join(cfg.dir, "uv.toml"), warn); ok {
			out = append(out, c)
		}
		out = append(out, cfg.uv)
	}
	return out
}

// namedIndexURL finds an index a dependency names: a uv index or a Poetry
// or PDM source.
func namedIndexURL(name string, p *pyproject, uvCfgs []uvConfig, machine settings) string {
	var lists [][]namedIndex
	for _, c := range append(append([]uvConfig(nil), uvCfgs...), machine.uv...) {
		lists = append(lists, c.indexes)
	}
	lists = append(lists, p.poetrySources, p.pdmSources)
	for _, list := range lists {
		for _, idx := range list {
			if idx.name == name && idx.url != "" {
				return idx.url
			}
		}
	}
	return ""
}

// redactAll turns configured index URLs into Sources, dropping duplicates.
func (a *Adapter) redactAll(indexes []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, idx := range indexes {
		if idx == "" {
			continue
		}
		src := a.source(idx)
		if !seen[src] {
			seen[src] = true
			out = append(out, src)
		}
	}
	return out
}

// source turns a configured index URL into a dependency's Source: the URL
// with a trailing slash and without credentials, which the adapter keeps to
// send as an Authorization header.
func (a *Adapter) source(index string) string {
	if !strings.HasSuffix(index, "/") {
		index += "/"
	}
	u, err := url.Parse(index)
	if err != nil || u.User == nil {
		return index
	}
	user := u.User.Username()
	pass, _ := u.User.Password()
	u.User = nil
	clean := u.String()
	if user == "" && pass == "" {
		// An empty user part, as ${TOKEN}@ leaves when TOKEN is unset,
		// carries no credentials; .netrc may still have some.
		return clean
	}
	a.mu.Lock()
	a.auth[clean] = fetch.BasicAuth(user, pass)
	a.mu.Unlock()
	return clean
}

// authorization is the Authorization header for index: from its URL or
// its tool's settings for its name, else from .netrc for its host.
func (a *Adapter) authorization(index string) string {
	a.mu.Lock()
	h := a.auth[index]
	a.mu.Unlock()
	if h != "" {
		return h
	}
	return a.netrcAuth(hostOf(index), true)
}

func uniquePaths(paths []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// within reports whether path lies under dir (or dir is a file whose
// directory path lies under).
func within(dir, path string) bool {
	absDir, err1 := filepath.Abs(dir)
	absPath, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	if info, err := os.Stat(absDir); err == nil && !info.IsDir() {
		absDir = filepath.Dir(absDir)
	}
	rel, err := filepath.Rel(absDir, absPath)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// expandMembers lists the pyproject.toml of each directory the uv workspace
// member globs match beneath dir, minus the excluded ones.
func expandMembers(dir string, members, exclude []string) []string {
	excluded := map[string]bool{}
	for _, pattern := range exclude {
		for _, d := range globDirs(dir, splitPattern(pattern)) {
			excluded[d] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, pattern := range members {
		for _, d := range globDirs(dir, splitPattern(pattern)) {
			manifest := filepath.Join(d, "pyproject.toml")
			if excluded[d] || seen[manifest] || !fileExists(manifest) {
				continue
			}
			seen[manifest] = true
			out = append(out, manifest)
		}
	}
	sort.Strings(out)
	return out
}

func splitPattern(pattern string) []string {
	pattern = strings.TrimPrefix(filepath.ToSlash(pattern), "./")
	pattern = strings.TrimSuffix(pattern, "/")
	if pattern == "" || pattern == "." {
		return nil
	}
	return strings.Split(pattern, "/")
}

func globDirs(dir string, segments []string) []string {
	if len(segments) == 0 {
		return []string{dir}
	}
	segment, rest := segments[0], segments[1:]
	switch {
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
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			out = append(out, path)
		} else if e.Type()&os.ModeSymlink != 0 {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				out = append(out, path)
			}
		}
	}
	return out
}
