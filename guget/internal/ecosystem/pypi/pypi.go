// Package pypi is guget's adapter for Python projects that install from
// PyPI or another index speaking the JSON simple API: pyproject.toml projects
// managed by uv, Poetry, PDM, or pip, and pip requirements files. It reads
// manifests and uv.lock, poetry.lock, and pdm.lock directly and queries the
// index over HTTP, without running a Python tool.
package pypi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	// Keyring runs the keyring command; nil runs the one on Env's PATH.
	Keyring KeyringRunner
}

// Adapter implements ecosystem.Adapter for Python projects.
type Adapter struct {
	// picks are the newest versions the requirements of Poetry and PDM
	// dependencies allow, as Assess saw them (lockfileMove).
	picks ecosystem.PickMemo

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
	// indexAuth holds, by the same key, a username known without a
	// password and where else the index's tool looks for credentials.
	indexAuth map[string]indexAuth
	// refused holds the indexes that answered 401, for pip's keyring.
	refused map[string]bool
	// flat holds the indexes that are one page of links (uv's flat
	// indexes, PDM's find_links sources).
	flat map[string]string
	// ignoreCodes holds, by clean index URL, the statuses uv's
	// ignore-error-codes reads as "not on this index".
	ignoreCodes map[string][]int
	// netrc is the last .netrc read, until it changes.
	netrc *netrcCache
	// uvCreds is the last uv credential store read, until it changes.
	uvCreds *uvStoreCache
	// keyrings holds keyring answers by command line.
	keyrings   *fetch.Cache[keyringAnswer]
	keyringCmd KeyringRunner
	// pages holds project pages, and "not found" answers, by request.
	pages *fetch.Cache[*projectPage]
	// flatPages holds flat index pages by request.
	flatPages *fetch.Cache[*simpleDoc]
	// plans holds, by manifest, the indexes each loaded project uses.
	plans map[string][]indexRef
	// rules holds, by manifest, how each loaded project's tool picks
	// versions.
	rules map[string]projectRules
	// limits holds, by manifest, what may keep a project's updates from
	// resolving (Blockers).
	limits map[string]*projectLimits
	// loaded holds, by manifest, the projects the last Loads found.
	loaded map[string]ecosystem.Project
	// meta holds package metadata documents by request.
	meta *fetch.Cache[[]byte]
}

// projectRules are a project's settings that change which versions its
// tool would pick.
type projectRules struct {
	// merge is set when the tool searches every index for every package
	// (pip, PDM without respect-source-order, uv's unsafe strategies)
	// rather than stopping at the first index that has it.
	merge bool
	// strategy is a uv project's index-strategy, when set.
	strategy string
	// python is the lowest Python version the project supports, from
	// requires-python; nil when it states none.
	python *Version
	// limit is the release-age limit the tool applies.
	limit uploadLimit
	// confusion warns that the tool takes a package from whichever of PyPI
	// and a private index offers the best version; empty when it does not.
	// Registries shows it on the private indexes. (It belongs among Load's
	// warnings, which the adapter contract keeps for unreadable files.)
	confusion string
}

var (
	_ ecosystem.Adapter        = (*Adapter)(nil)
	_ ecosystem.Restorer       = (*Adapter)(nil)
	_ ecosystem.PackageManager = (*Adapter)(nil)
)

func New(opts Options) *Adapter {
	a := &Adapter{
		fetch: fetch.New(fetch.Options{HTTP: opts.HTTP, MaxInFlight: maxInFlight}), index: opts.Index, osv: opts.OSV, env: opts.Env, home: opts.Home, sysdir: opts.SystemConfigDir, goos: opts.GOOS,
		auth: map[string]string{}, pages: fetch.NewCache[*projectPage](pageTTL), guesses: map[guessKey][]string{},
		plans: map[string][]indexRef{}, meta: fetch.NewCache[[]byte](pageTTL),
		indexAuth: map[string]indexAuth{}, refused: map[string]bool{}, flat: map[string]string{}, ignoreCodes: map[string][]int{},
		keyrings: fetch.NewCache[keyringAnswer](pageTTL), keyringCmd: opts.Keyring,
		flatPages: fetch.NewCache[*simpleDoc](pageTTL), rules: map[string]projectRules{}, limits: map[string]*projectLimits{}, loaded: map[string]ecosystem.Project{},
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
			warn("%s", ecosystem.UnreadableWarning(path, err))
			return nil
		}
		p, err := parsePyproject(path, data)
		if err != nil {
			warn("%s", ecosystem.UnreadableWarning(path, err))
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
	trees := map[string]*lockTree{}
	readLock := func(path string) lock {
		if l, ok := locks[path]; ok {
			return l
		}
		locks[path] = nil
		data, err := os.ReadFile(path)
		if err != nil {
			warn("%s", ecosystem.UnreadableWarning(path, err))
			return nil
		}
		t, err := readLockTree(path, data)
		if err != nil {
			warn("%s", ecosystem.UnreadableWarning(path, err))
			return nil
		}
		locks[path], trees[path] = t.lock(), t
		return locks[path]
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

	// outdated is Project.LockOutdated for the project of p.
	checks := map[*pyproject]*lockCheck{}
	outdated := func(p, root *pyproject, lockfile string) string {
		t := trees[lockfile]
		if t == nil {
			return ""
		}
		if t.kind != "uv.lock" {
			data, err := os.ReadFile(p.path)
			if err != nil {
				return ""
			}
			return t.outdatedNamed(p, data)
		}
		if root == nil {
			root = p
		}
		c := checks[root]
		if c == nil {
			c = &lockCheck{tree: t, root: root, dir: root.dir, own: map[string]string{}}
			c.load = func(path string) *pyproject {
				if path == root.path || workspaces[root.path] != nil && memberOf[path] == workspaces[root.path] {
					return readPyproject(path)
				}
				return nil
			}
			checks[root] = c
		}
		return c.outdatedUV(p)
	}
	outdatedCompiled := func(in inputs, lockfile string, names ...string) string {
		data, err := os.ReadFile(lockfile)
		if err != nil {
			return ""
		}
		known := map[string]bool{}
		for _, name := range names {
			known[filepath.Base(name)] = true
		}
		return compiledTree(data).outdatedCompiled(in, data, known)
	}
	setOutdated := func(project *ecosystem.Project, why string) {
		if why != "" {
			project.LockOutdated = filepath.Base(project.Lockfile) + " is out of date: " + why
		}
	}

	outputs := compiledOutputs(paths, reqPaths, readPyproject)
	// compiledAlone are the compiled files of a pyproject.toml that are
	// projects of their own, by path: the pyproject.toml.
	compiledAlone := map[string]compiledOutput{}
	ownedReqs := map[string]bool{}
	var projects []ecosystem.Project
	for _, path := range paths {
		p := readPyproject(path)
		if p == nil || !p.meaningful() {
			continue
		}
		project := ecosystem.Project{Ecosystem: ecosystem.PyPI, Manifest: path, Name: p.name}
		if rp := strings.TrimSpace(p.requiresPython); rp != "" {
			project.Platforms = []string{rp}
		}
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
		if outs := outputs[path]; len(outs) > 0 {
			// A pip-compile output of the project is its lockfile when it
			// has none other: the only output, or the one that selects no
			// extras. Every other output is a project of its own, whose
			// lockfile guget writes after an edit of pyproject.toml.
			primary := ""
			if project.Lockfile == "" && ws == nil {
				primary = primaryOutput(outs)
			}
			for _, out := range outs {
				if out.path != primary {
					compiledAlone[out.path] = out
					continue
				}
				ownedReqs[out.path] = true
				project.Tool, project.Lockfile, lk = "pip-tools", out.path, out.pins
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
		refs := a.projectPlan(project.Tool, p, uvCfgs, machine, warn)
		if project.Tool == "pip-tools" {
			// pip-compile's output names the indexes it used, as for a .in file.
			out := outputs[path][slices.IndexFunc(outputs[path], func(o compiledOutput) bool { return o.path == project.Lockfile })]
			refs = a.pipPlan(machine, out.path, out.index, nil)
			for _, e := range out.extraIndexes {
				refs = append(refs, indexRef{url: e, from: out.path})
			}
		}
		rules, ask := a.projectRules(project.Tool, p, uvCfgs, machine)
		if rules.merge {
			refs = privateFirstRefs(refs)
		}
		a.credentialPlan(project.Tool, refs, ask)
		rules.confusion = a.confusionWarning(project.Tool, refs, rules)
		a.setPlan(path, refs, rules)
		ctx := depContext{
			manifest:   path,
			lock:       lk,
			candidates: a.redactAll(urlsOf(refs)),
			named:      func(name string) string { return namedIndexURL(name, p, uvCfgs, machine) },
			sources:    sources,
		}
		if project.Tool == "pdm" {
			ctx.route = func(name string) []string { return a.redactAll(urlsOf(routeRefs(refs, name))) }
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
					warn("%s", ecosystem.UnreadableWarning(file, err))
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
		switch {
		case project.Lockfile == "":
		case project.Tool == "pip-tools":
			run, ok := compiledRun(project.Lockfile)
			setOutdated(&project, outdatedCompiled(compiledInputs(projectInputs(p, wsRoot, project.Tool), run, ok), project.Lockfile, path))
		default:
			setOutdated(&project, outdated(p, wsRoot, project.Lockfile))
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
		if project.Tool == "pdm" {
			inputs = append(inputs, a.pdmConfigFiles(p.dir)...)
		}
		for _, out := range outputs[path] {
			inputs = append(inputs, out.path)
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
			warn("%s", ecosystem.UnreadableWarning(path, err))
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
					warn("%s", ecosystem.UnreadableWarning(txt, err))
				} else {
					out := parseRequirements(compiled, a.env)
					project.Lockfile, project.Tool = txt, "pip-tools"
					setOutdated(&project, outdatedCompiled(treeInputs(tree), txt, tree.inputs...))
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
		var rules projectRules
		var ask keyringAsk
		if project.Tool == "uv" {
			for i, e := range fileExtras {
				refs = append(refs, indexRef{url: e, from: extrasFrom[i]})
			}
			uvCfgs := projectUVConfigs(warn, &pyproject{dir: filepath.Dir(path)}, nil)
			plan := a.uvPlan(machine, uvCfgs, true)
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
			o := a.uvOptionsFor(append(uvCfgs, machine.uv...), true)
			rules = projectRules{merge: merges(o.strategy), limit: o.limit, strategy: o.strategy}
			if rules.merge {
				refs = privateFirstRefs(refs)
			}
			ask = askNever
			if o.keyring {
				ask = askAlways
			}
		} else {
			refs = a.pipPlan(machine, indexFrom, fileIndex, nil)
			for i, e := range fileExtras {
				refs = append(refs, indexRef{url: e, from: extrasFrom[i]})
			}
			refs = privateFirstRefs(refs)
			rules, ask = projectRules{merge: true, limit: a.pipLimit(machine)}, a.pipKeyringAsk(machine)
		}
		a.credentialPlan(project.Tool, refs, ask)
		rules.confusion = a.confusionWarning(project.Tool, refs, rules)
		a.setPlan(path, refs, rules)
		ctx.candidates = a.redactAll(urlsOf(refs))
		// A requirement belongs to the file that declares it, which may be
		// one this file includes; constraints narrow it as pip applies them.
		for _, d := range tree.decls {
			dep := a.dependency(d.decl, d.owner, ctx)
			if c := tree.constraints[normalize(d.name)]; len(c) > 0 && d.url == "" {
				dep.EffectiveSpec = withConstraints(d.spec, c)
				dep.Constraints = withConstraints("", c)
			}
			project.Dependencies = append(project.Dependencies, dep)
		}
		if project.Dependencies == nil {
			project.Dependencies = []ecosystem.Dependency{}
		}
		if out, ok := compiledAlone[path]; ok {
			project.Lockfile, project.LockIncludes = path, []string{out.pyproject}
			if p := readPyproject(out.pyproject); p != nil {
				setOutdated(&project, outdatedCompiled(compiledInputs(projectInputs(p, nil, "pip-tools"), out.run, true), path, out.pyproject))
			}
			if out.pip() {
				project.Tool = "pip-tools"
			}
		}
		inputs := append([]string{path, filepath.Join(filepath.Dir(path), "uv.toml")}, tree.inputs...)
		if strings.HasSuffix(path, ".in") {
			inputs = append(inputs, strings.TrimSuffix(path, ".in")+".txt")
		}
		project.Inputs = uniquePaths(append(inputs, a.configInputs(project.Tool)...))
		projects = append(projects, project)
	}
	a.mu.Lock()
	for _, project := range projects {
		a.loaded[project.Manifest] = project
	}
	a.mu.Unlock()
	return projects, warnings
}

// depContext is what a project's dependencies are resolved against.
type depContext struct {
	manifest string
	lock     lock
	// candidates are the indexes the project resolves from, in the order
	// its tool searches them, without credentials.
	candidates []string
	// route, when set, gives the candidates for one package instead (PDM's
	// include_packages and exclude_packages).
	route   func(name string) []string
	named   func(string) string
	sources map[string]uvSource
	members map[string]*pyproject
}

// guessKey identifies a dependency whose index Load could not tell.
type guessKey struct{ manifest, name, source string }

func (a *Adapter) dependency(d decl, owner string, ctx depContext) ecosystem.Dependency {
	dep := ecosystem.Dependency{Name: d.name, Kind: d.kind, Spec: d.spec, EffectiveSpec: d.spec, VersionOwner: owner, Condition: d.marker}
	reason, local, index := d.reason, d.local, ""
	// A git, path, or URL requirement cannot be rewritten, but its line can
	// be deleted.
	removable := d.local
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
		reason, local, removable = "path dependency", true, true
	case "git":
		reason, local, removable = "git dependency", true, true
	case "url":
		reason, local, removable = "URL dependency", true, true
	case "index":
		if ctx.named != nil {
			index = ctx.named(src.index)
		}
	}
	cands := ctx.candidates
	if ctx.route != nil {
		cands = ctx.route(d.name)
	}
	entry, locked, guessed := lockEntry{}, false, false
	if ctx.lock != nil {
		entry, locked = ctx.lock.resolved(d.name, d.spec)
	}
	apart := resolvedApart(dep) // the lockfile's version is not the one it builds with
	if locked && !apart {
		dep.Resolved = entry.version
	} else if d.pinned != "" && (ctx.lock == nil || apart) {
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
	case len(cands) > 0:
		// Unknown: any of the project's indexes may serve it. Name a
		// private one when there is one, so the row is never taken for a
		// PyPI package; Assess searches them all in order.
		dep.Source = cands[0]
		for _, c := range cands {
			if !publicIndex(c) {
				dep.Source = c
				break
			}
		}
		guessed = len(cands) > 1
	}
	if dep.Source != "" {
		// Remember (or forget, for a reload) every index a guessed
		// dependency may come from.
		gk := guessKey{ctx.manifest, normalize(d.name), dep.Source}
		a.mu.Lock()
		if guessed {
			a.guesses[gk] = cands
		} else {
			delete(a.guesses, gk)
		}
		a.mu.Unlock()
	}
	dep.Role = roleOf(d.kind)
	// ===X is a pin someone wrote on purpose. ==X (and Poetry's bare X) is
	// what pip freeze and the lockfile tools' exports write for every
	// package, so it moves with u like any other requirement.
	// A range narrowed on purpose (~=1.4, ==1.4.*, <2) is a hold. It is
	// judged on the declaration alone: a constraints file limits u
	// whatever the declaration says.
	held := false
	if c, err := parseConstraint(d.spec); err == nil && reason == "" {
		dep.Pinned = c.deliberatePin()
		held = c.held()
		dep.Held = held
	}
	switch {
	case reason != "":
		dep.Edit = ecosystem.EditSupport{Reason: reason, Removable: removable}
	case d.spec == "":
		dep.Edit = ecosystem.EditSupport{Reason: "no version is specified", Removable: true}
	case Versioning{}.Floor(d.spec) == "" && !held:
		dep.Edit = ecosystem.EditSupport{Reason: fmt.Sprintf("%q is not a version guget can rewrite", d.spec), Removable: true}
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
	case p.hasPDM:
		return "pdm", ""
	}
	return "pip", ""
}

// projectPlan lists the indexes a pyproject's tool resolves from, in the
// order it searches them.
func (a *Adapter) projectPlan(tool string, p *pyproject, uvCfgs []uvConfig, machine settings, warn func(string, ...any)) []indexRef {
	switch tool {
	case "uv":
		return a.uvPlan(machine, uvCfgs, false)
	case "poetry":
		return a.poetryPlan(p)
	case "pdm":
		return a.pdmPlan(p, warn)
	}
	return a.pipPlan(machine, "", "", nil)
}

// projectRules reads how a pyproject's tool picks versions, and when it
// asks the keyring for credentials.
func (a *Adapter) projectRules(tool string, p *pyproject, uvCfgs []uvConfig, machine settings) (projectRules, keyringAsk) {
	var rules projectRules
	ask := askNever
	switch tool {
	case "uv":
		o := a.uvOptionsFor(append(append([]uvConfig(nil), uvCfgs...), machine.uv...), false)
		rules.merge, rules.limit, rules.strategy = merges(o.strategy), o.limit, o.strategy
		if o.keyring {
			ask = askAlways
		}
	case "poetry":
		if a.poetryKeyringEnabled() {
			ask = askAlways
		}
	case "pdm":
		rules.merge, ask = !p.pdmRespectOrder, askAlways
	default:
		rules.merge, rules.limit, ask = true, a.pipLimit(machine), a.pipKeyringAsk(machine)
	}
	rules.python = lowerBound(p.requiresPython)
	return rules, ask
}

// pipLimit is pip's uploaded-prior-to: PIP_UPLOADED_PRIOR_TO or pip.conf.
func (a *Adapter) pipLimit(s settings) uploadLimit {
	var l uploadLimit
	if v := firstNonEmpty(a.env("PIP_UPLOADED_PRIOR_TO"), s.pipUploadedPriorTo); v != "" {
		l.cutoff, _ = parsePipCutoff(v, timeNow())
	}
	return l
}

// lowerBound is the lowest version a requires-python specifier (or
// Poetry's python constraint) admits: the highest lower bound of each
// alternative, and the lowest across alternatives. It is nil when the
// specifier has no lower bound or cannot be read.
func lowerBound(spec string) *Version {
	if strings.TrimSpace(spec) == "" {
		return nil
	}
	c, err := parseConstraint(spec)
	if err != nil {
		return nil
	}
	var low *Version
	for _, alt := range c.alts {
		var altLow *Version
		for _, cl := range alt {
			switch cl.op {
			case ">=", ">", "~=", "^", "~", "==", "":
				if cl.any {
					continue
				}
				v := cl.v
				if altLow == nil || CompareVersions(v, *altLow) > 0 {
					altLow = &v
				}
			}
		}
		if altLow == nil {
			return nil
		}
		if low == nil || CompareVersions(*altLow, *low) < 0 {
			low = altLow
		}
	}
	return low
}

// confusionWarning warns about a project whose tool takes a package from
// whichever of PyPI and a private index has the best version, so that a
// package published on PyPI under a private package's name could be
// installed instead (dependency confusion). It is empty when the tool stops
// at the first index that has a package, or every private index is limited
// to named packages.
func (a *Adapter) confusionWarning(tool string, refs []indexRef, rules projectRules) string {
	if !rules.merge {
		return ""
	}
	hasPublic := false
	var private []string
	for _, r := range refs {
		if r.explicit || r.url == "" {
			continue
		}
		src := a.source(r.url)
		switch {
		case publicIndex(src):
			hasPublic = true
		case tool == "pdm" && len(r.include) > 0:
		default:
			private = append(private, displayIndex(src))
		}
	}
	if !hasPublic || len(private) == 0 {
		return ""
	}
	who, fix := "pip", "use one index that serves both, or uv's default first-index strategy"
	switch tool {
	case "pdm":
		who, fix = "PDM", "set respect-source-order = true under [tool.pdm.resolution], or give the private source include_packages"
	case "uv":
		who, fix = "uv's "+rules.strategy+" index strategy", "the default first-index strategy does not"
	}
	return fmt.Sprintf("%s takes each package from whichever of PyPI and %s offers the best version, so a package published on PyPI under a private package's name could be installed instead (dependency confusion); %s",
		who, strings.Join(private, ", "), fix)
}

// setPlan remembers the indexes a manifest's project uses, for Registries
// and for looking up packages it does not declare yet, and its rules.
func (a *Adapter) setPlan(manifest string, refs []indexRef, rules projectRules) {
	a.mu.Lock()
	a.plans[manifest] = refs
	a.rules[manifest] = rules
	for _, r := range refs {
		if r.url == "" {
			continue
		}
		clean := cleanIndex(r.url)
		if len(r.ignoreCodes) > 0 {
			a.ignoreCodes[clean] = r.ignoreCodes
		} else {
			delete(a.ignoreCodes, clean)
		}
		if !r.flat {
			delete(a.flat, clean)
			continue
		}
		page := r.url
		if u, err := url.Parse(r.url); err == nil {
			u.User = nil
			page = u.String()
		}
		a.flat[clean] = page
	}
	a.mu.Unlock()
}

// ignoresCode reports whether index's answer code means it does not have
// the project: a code its uv ignore-error-codes lists, or a 403 from the
// PyTorch index to a request without credentials. That index is files on
// S3, which answers 403 Access Denied for a page that does not exist; uv
// moves on from it for the same reason, and pip moves on from any index
// that fails.
func (a *Adapter) ignoresCode(index string, code int, sent bool) bool {
	if code == http.StatusForbidden && !sent && publicMirror(index) {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.ignoreCodes[index], code)
}

// flatPage is the URL of the page that lists every file of a flat index,
// or "" when index is a simple API.
func (a *Adapter) flatPage(index string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.flat[index]
}

// rulesFor is the rules Load found for project.
func (a *Adapter) rulesFor(project ecosystem.Project) projectRules {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rules[project.Manifest]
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
	clean := cleanIndex(index)
	u, err := url.Parse(index)
	if err != nil || u.User == nil {
		return clean
	}
	user := u.User.Username()
	pass, _ := u.User.Password()
	if user == "" && pass == "" {
		// An empty user part, as ${TOKEN}@ leaves when TOKEN is unset,
		// carries no credentials; .netrc may still have some.
		return clean
	}
	a.mu.Lock()
	if pass == "" {
		// A username alone: the password comes from .netrc, a credential
		// store, or the keyring.
		ia := a.indexAuth[clean]
		ia.user = user
		a.indexAuth[clean] = ia
	} else {
		a.auth[clean] = fetch.BasicAuth(user, pass)
	}
	a.mu.Unlock()
	return clean
}

// cleanIndex is an index URL as a Source: with a trailing slash and
// without credentials.
func cleanIndex(index string) string {
	if !strings.HasSuffix(index, "/") {
		index += "/"
	}
	u, err := url.Parse(index)
	if err != nil || u.User == nil {
		return index
	}
	u.User = nil
	return u.String()
}

// authorization is the Authorization header for index (see credentials).
func (a *Adapter) authorization(ctx context.Context, index string) string {
	h, _ := a.credentials(ctx, index)
	return h
}

// usable reports whether a password or token was found for index. A
// keyring the tool asks only after a 401 counts once it has answered.
func (a *Adapter) usable(index string) bool {
	_, ok := a.credentials(context.Background(), index)
	return ok
}

// credentials is the Authorization header for index, in the order the
// index's tool looks for one (see credentialPlan), and whether it carries
// a password or token. A username found without a password is still sent
// with an empty password, as the tools send it, but does not count.
func (a *Adapter) credentials(ctx context.Context, index string) (string, bool) {
	a.mu.Lock()
	h := a.auth[index]
	ia := a.indexAuth[index]
	refused := a.refused[index]
	a.mu.Unlock()
	if h != "" {
		return h, true
	}
	kr := ia.keyring
	keyringFirst := kr != nil && (kr.tool == "poetry" || kr.tool == "pdm")
	if keyringFirst {
		if h := a.keyringAuth(ctx, *kr, ia.user); h != "" {
			return h, true
		}
	}
	if h := a.netrcAuth(hostOf(index), true); h != "" {
		return h, true
	}
	if ia.uvStore {
		if h := a.uvStoreAuth(index, ia.user); h != "" {
			return h, true
		}
	}
	if kr != nil && !keyringFirst && (!kr.on401 || refused) {
		if h := a.keyringAuth(ctx, *kr, ia.user); h != "" {
			return h, true
		}
	}
	if ia.user != "" {
		return fetch.BasicAuth(ia.user, ""), false
	}
	return "", false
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
