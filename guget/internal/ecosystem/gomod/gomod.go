// Package gomod is guget's adapter for Go modules. It reads go.mod and
// go.work files with golang.org/x/mod and asks module proxies (the GOPROXY
// protocol) about versions over HTTP. It builds the module graph from
// go.mod files and writes go.sum as go mod tidy would (WriteLock); Restore
// names the go commands a restore runs.
package gomod

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// Kinds of dependency this adapter reports.
const (
	KindRequire  = "require"
	KindIndirect = "indirect"
	// KindReplace is a replace directive of a go.work file.
	KindReplace = "replace"
)

// Adapter implements ecosystem.Adapter for Go modules.
type Adapter struct {
	env    *goEnv
	client *proxyClient
	osv    *osv.Client
	direct bool

	// siteAnswered has the queries (Search) pkg.go.dev answered.
	siteAnswered sync.Map

	treesOnce sync.Once
	ownTrees  *treeStore
}

// Options configures an Adapter. The zero value uses the real environment,
// the configured GOPROXY, and the public OSV API.
type Options struct {
	// HTTP performs proxy requests; nil uses a default client.
	HTTP ecosystem.HTTPDoer
	// Proxy overrides GOPROXY, for tests.
	Proxy string
	// Env looks up environment variables (GOPROXY, GOPRIVATE, GONOPROXY,
	// GONOSUMDB, GOSUMDB, GOAUTH, GOENV, GOROOT, NETRC, HOME). nil uses
	// os.Getenv and also reads the go env file that `go env -w` writes and
	// $GOROOT/go.env, finding GOROOT from the go command on PATH; with a
	// custom Env the go env file is read only when Env names it through
	// GOENV, and go.env only when Env names GOROOT.
	Env func(string) string
	// OSV answers advisory queries; nil uses the public API.
	OSV *osv.Client
	// PkgSite is the pkg.go.dev API's base URL, for tests; "" is PkgSite.
	PkgSite string
	// Direct looks modules no module proxy serves up in their own
	// repositories, as GUGET_GO_LIST=1 in Env does.
	Direct bool

	// authExec runs GOAUTH commands, for tests; nil runs them for real.
	authExec authExec
}

func New(opts Options) *Adapter {
	env := newGoEnv(opts)
	a := &Adapter{env: env, client: newProxyClient(opts.HTTP, env, opts.authExec, opts.PkgSite), osv: opts.OSV, direct: opts.Direct}
	if a.osv == nil {
		a.osv = osv.New(osv.Options{HTTP: opts.HTTP})
	}
	return a
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.Go }

func (a *Adapter) Wants(name string) bool { return name == "go.mod" || name == "go.work" }

// keepVersion accepts any semantic version as written, so a non-canonical
// "v1.2" stays "v1.2" and its bytes can be found again for editing.
func keepVersion(_, v string) (string, error) {
	if !semver.IsValid(v) {
		return "", fmt.Errorf("%q is not a semantic version", v)
	}
	return v, nil
}

func parseMod(path string) (*modfile.File, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return nil, data, err
	}
	return f, data, nil
}

func parseWork(path string) (*modfile.WorkFile, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := modfile.ParseWork(path, data, keepVersion)
	if err != nil {
		return nil, data, err
	}
	return f, data, nil
}

// workspace is one go.work file and the module directories it uses.
type workspace struct {
	path    string
	dir     string
	file    *modfile.WorkFile
	uses    map[string]bool // cleaned module directories
	modules map[string]bool // module paths of the used modules
}

func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	warn := func(path string, err error) {
		warnings = append(warnings, ecosystem.UnreadableWarning(path, err))
	}
	abs := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		return filepath.Clean(p)
	}

	modPaths := map[string]bool{}
	var workspaces []*workspace
	for _, file := range files {
		file = abs(file)
		switch filepath.Base(file) {
		case "go.mod":
			modPaths[file] = true
		case "go.work":
			wf, _, err := parseWork(file)
			if err != nil {
				warn(file, err)
				continue
			}
			ws := &workspace{path: file, dir: filepath.Dir(file), file: wf, uses: map[string]bool{}, modules: map[string]bool{}}
			for _, use := range wf.Use {
				dir := filepath.FromSlash(use.Path)
				if !filepath.IsAbs(dir) {
					dir = filepath.Join(ws.dir, dir)
				}
				dir = filepath.Clean(dir)
				ws.uses[dir] = true
				// The walk skips directories such as packages/ and vendor/,
				// so a used module is read from disk whether or not the walk
				// handed it over.
				gomod := filepath.Join(dir, "go.mod")
				if _, err := os.Stat(gomod); err != nil {
					shown := file
					if rel, err := filepath.Rel(root, file); err == nil && filepath.IsLocal(rel) {
						shown = filepath.ToSlash(rel)
					}
					warnings = append(warnings, fmt.Sprintf("%s uses %s, which has no go.mod", shown, use.Path))
					continue
				}
				modPaths[gomod] = true
			}
			workspaces = append(workspaces, ws)
		}
	}

	paths := make([]string, 0, len(modPaths))
	for p := range modPaths {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	type loaded struct {
		path string
		file *modfile.File
		ws   *workspace
	}
	var mods []loaded
	for _, path := range paths {
		f, _, err := parseMod(path)
		if err != nil {
			warn(path, err)
			continue
		}
		m := loaded{path: path, file: f, ws: workspaceOf(workspaces, filepath.Dir(path))}
		if m.ws != nil && f.Module != nil {
			m.ws.modules[f.Module.Mod.Path] = true
		}
		mods = append(mods, m)
	}

	var projects []ecosystem.Project
	for _, ws := range workspaces {
		projects = append(projects, a.workProject(ws))
	}
	for _, m := range mods {
		projects = append(projects, a.modProject(m.path, m.file, m.ws))
	}
	sort.SliceStable(projects, func(i, j int) bool { return projects[i].Manifest < projects[j].Manifest })
	return projects, warnings
}

// workspaceOf is the go.work that uses dir. When several do, the go command
// would find the nearest one above dir.
func workspaceOf(workspaces []*workspace, dir string) *workspace {
	var best *workspace
	for _, ws := range workspaces {
		if ws.uses[dir] && (best == nil || len(ws.dir) > len(best.dir)) {
			best = ws
		}
	}
	return best
}

// workProject is the go.work file itself. Its only versions are those of
// its replace directives.
func (a *Adapter) workProject(ws *workspace) ecosystem.Project {
	project := ecosystem.Project{
		Ecosystem: ecosystem.Go, Manifest: ws.path, Name: filepath.Base(ws.dir), Tool: "go",
		Dependencies: []ecosystem.Dependency{},
	}
	if sum := filepath.Join(ws.dir, "go.work.sum"); fileExists(sum) {
		project.Lockfile = sum
	}
	project.Platforms = goPlatforms(ws.file.Go, ws.file.Toolchain)
	for _, r := range ws.file.Replace {
		project.Dependencies = append(project.Dependencies, a.replaceDependency(ws.path, r))
	}
	project.Inputs = a.inputs(ws, ws.path, filepath.Join(ws.dir, "go.work.sum"))
	return project
}

// inputs are the files whose change alters what Load reports for a project:
// its own files, the go.work it belongs to and every go.mod that go.work
// uses (their module paths decide which requirements are workspace
// modules), and the go env file and $GOROOT/go.env, which can set GOPROXY
// and GOPRIVATE.
func (a *Adapter) inputs(ws *workspace, own ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		if path != "" && !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	for _, path := range own {
		add(path)
	}
	if ws != nil {
		add(ws.path)
		add(filepath.Join(ws.dir, "go.work.sum"))
		dirs := make([]string, 0, len(ws.uses))
		for dir := range ws.uses {
			dirs = append(dirs, dir)
		}
		sort.Strings(dirs)
		for _, dir := range dirs {
			add(filepath.Join(dir, "go.mod"))
		}
	}
	add(a.env.filePath())
	add(a.env.gorootEnvPath())
	return out
}

// goPlatforms are a go.mod's or go.work's go and toolchain lines as written
// ("go 1.21", "toolchain go1.22.3"): the Go releases the project builds
// with, against which a dependency's own go line is judged.
func goPlatforms(goLine *modfile.Go, toolchain *modfile.Toolchain) []string {
	var out []string
	if goLine != nil && goLine.Version != "" {
		out = append(out, "go "+goLine.Version)
	}
	if toolchain != nil && toolchain.Name != "" {
		out = append(out, "toolchain "+toolchain.Name)
	}
	return out
}

func (a *Adapter) replaceDependency(owner string, r *modfile.Replace) ecosystem.Dependency {
	if r.New.Version == "" {
		return ecosystem.Dependency{
			Name: r.Old.Path, Kind: KindReplace, VersionOwner: owner,
			Edit: ecosystem.EditSupport{Reason: "replaced by " + r.New.Path},
		}
	}
	dep := ecosystem.Dependency{
		Name: r.New.Path, Kind: KindReplace, Spec: r.New.Version, EffectiveSpec: r.New.Version,
		Resolved: r.New.Version, VersionOwner: owner, Source: a.env.source(r.New.Path),
	}
	dep.Edit = versionEditSupport(r.New.Version)
	return dep
}

func (a *Adapter) modProject(path string, f *modfile.File, ws *workspace) ecosystem.Project {
	dir := filepath.Dir(path)
	project := ecosystem.Project{
		Ecosystem: ecosystem.Go, Manifest: path, Name: filepath.Base(dir), Tool: "go",
		Dependencies: []ecosystem.Dependency{},
	}
	if f.Module != nil && f.Module.Mod.Path != "" {
		project.Name = f.Module.Mod.Path
	}
	if sum := filepath.Join(dir, "go.sum"); fileExists(sum) {
		project.Lockfile = sum
	}
	if ws != nil {
		project.WorkspaceRoot = ws.path
	}
	project.Platforms = goPlatforms(f.Go, f.Toolchain)
	for _, req := range f.Require {
		v := req.Mod.Version
		dep := ecosystem.Dependency{
			Name: req.Mod.Path, Kind: KindRequire, Spec: v, EffectiveSpec: v, Resolved: v, VersionOwner: path,
		}
		if req.Indirect {
			dep.Kind, dep.Role = KindIndirect, ecosystem.RoleIndirect
		}
		switch reason := replacedReason(req.Mod, f, ws); {
		case ws != nil && ws.modules[req.Mod.Path]:
			dep.Edit = ecosystem.EditSupport{Reason: "workspace module"}
		case reason != "":
			dep.Edit = ecosystem.EditSupport{Reason: reason}
		default:
			dep.Source = a.env.source(req.Mod.Path)
			dep.Edit = versionEditSupport(v)
		}
		project.Dependencies = append(project.Dependencies, dep)
	}
	project.Inputs = a.inputs(ws, path, filepath.Join(dir, "go.sum"))
	return project
}

// replacedReason says how a replace directive redirects mod, or "" when
// none does. A go.work replace wins over the module's own.
func replacedReason(mod module.Version, f *modfile.File, ws *workspace) string {
	if ws != nil {
		if r := findReplace(ws.file.Replace, mod); r != nil {
			return describeReplace(r) + " in go.work"
		}
	}
	if r := findReplace(f.Replace, mod); r != nil {
		return describeReplace(r)
	}
	return ""
}

func findReplace(replaces []*modfile.Replace, mod module.Version) *modfile.Replace {
	var wildcard *modfile.Replace
	for _, r := range replaces {
		if r.Old.Path != mod.Path {
			continue
		}
		if r.Old.Version == mod.Version {
			return r
		}
		if r.Old.Version == "" {
			wildcard = r
		}
	}
	return wildcard
}

func describeReplace(r *modfile.Replace) string {
	if r.New.Version == "" {
		return "replaced by " + r.New.Path
	}
	return "replaced by " + r.New.Path + " " + r.New.Version
}

func versionEditSupport(v string) ecosystem.EditSupport {
	if !semver.IsValid(v) {
		return ecosystem.EditSupport{Reason: fmt.Sprintf("%q is not a semantic version", v)}
	}
	return ecosystem.EditSupport{Supported: true}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// localToolchain keeps the go command from downloading a toolchain the
// go.mod asks for: guget runs it without asking first.
const localToolchain = "GOTOOLCHAIN=local"

// Restore plans each requested project's refreshCommands; workspace
// members that share a lockfile share one step. With Install, a module
// that does not vendor then runs go mod download, which fills the module
// cache with every module its build needs, as a build would; no code runs.
// A vendored module builds from its vendor folder, which the refresh
// already writes.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	if req.Install {
		return ecosystem.PerProject(req, func(project ecosystem.Project, edited []int) (ecosystem.RestoreStep, bool) {
			commands, ok := a.refreshCommands(project, edited)
			dir := filepath.Dir(project.Manifest)
			if !ok || filepath.Base(project.Manifest) != "go.mod" || vendored(dir) {
				return ecosystem.LockfileStep(project, commands), ok
			}
			var env []string
			if project.WorkspaceRoot != "" {
				// As tidy does: the module's own requirements.
				env = []string{"GOWORK=off"}
			}
			commands = append(commands, ecosystem.Command{Dir: dir, Argv: []string{"go", "mod", "download"}, Env: append([]string{localToolchain}, env...)})
			return ecosystem.InstallStep(project, commands, false), true
		})
	}
	return ecosystem.RestoreLockfiles(req, a.refreshCommands)
}

// refreshCommands brings a module's go.sum (and any requirements the new
// version raises) in line with go.mod with `go mod tidy`, then re-vendors
// when the module or its workspace vendors its dependencies. A go.work
// project has a command only when the workspace is vendored: otherwise
// building the workspace updates go.work.sum.
//
// `go mod tidy` drops a requirement no package of the module imports, which
// would undo adding a module the code does not use yet. So the changed
// requirements no .go file imports are then fetched with `go get
// path@version`, which is how the go command itself adds a module: it
// records the module and its go.sum lines, marked // indirect until code
// imports it. `go mod download` alone is not enough: it records only go.mod
// checksums, and the build then fails for want of the module's own.
//
// A module with requirements and no go.sum yet gets the same commands, which
// create go.sum.
func (a *Adapter) refreshCommands(project ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	dir := filepath.Dir(project.Manifest)
	command := func(dir string, extraEnv []string, argv ...string) ecosystem.Command {
		return ecosystem.Command{Dir: dir, Argv: argv, Env: append([]string{localToolchain}, extraEnv...)}
	}
	switch filepath.Base(project.Manifest) {
	case "go.work":
		if !vendored(dir) {
			return nil, false
		}
		return []ecosystem.Command{command(dir, nil, "go", "work", "vendor")}, true
	case "go.mod":
	default:
		return nil, false
	}
	if project.Lockfile == "" && !hasRequirements(project) {
		return nil, false
	}
	commands := []ecosystem.Command{command(dir, nil, "go", "mod", "tidy")}
	if get := a.unimported(project, changed); len(get) > 0 {
		// GOWORK=off: like tidy, resolve the module on its own.
		commands = append(commands, command(dir, []string{"GOWORK=off"}, append([]string{"go", "get"}, get...)...))
	}
	if vendored(dir) {
		// In a workspace, `go mod vendor` refuses to run; the module's own
		// vendor directory is the one GOWORK=off builds use.
		var env []string
		if project.WorkspaceRoot != "" {
			env = []string{"GOWORK=off"}
		}
		commands = append(commands, command(dir, env, "go", "mod", "vendor"))
	}
	if project.WorkspaceRoot != "" {
		if wsDir := filepath.Dir(project.WorkspaceRoot); vendored(wsDir) {
			commands = append(commands, command(wsDir, nil, "go", "work", "vendor"))
		}
	}
	return commands, true
}

func hasRequirements(project ecosystem.Project) bool {
	for _, dep := range project.Dependencies {
		if dep.Kind == KindRequire || dep.Kind == KindIndirect {
			return true
		}
	}
	return false
}

// unimported lists "path@version" for the changed requirements that no
// package of the module imports, which `go mod tidy` would drop.
func (a *Adapter) unimported(project ecosystem.Project, changed []int) []string {
	if len(changed) == 0 {
		return nil
	}
	f, _, err := parseMod(project.Manifest)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, i := range changed {
		if i < 0 || i >= len(project.Dependencies) {
			continue
		}
		dep := project.Dependencies[i]
		if (dep.Kind != KindRequire && dep.Kind != KindIndirect) || !semver.IsValid(dep.Spec) || seen[dep.Name] ||
			dep.Edit.Reason == "workspace module" {
			continue
		}
		seen[dep.Name] = true
		if usesOf(filepath.Dir(project.Manifest), f, dep.Name) == "" {
			out = append(out, dep.Name+"@"+dep.Spec)
		}
	}
	return out
}

// vendored reports whether dir holds vendor/modules.txt, which the go
// command checks against go.mod (or go.work) on every build.
func vendored(dir string) bool {
	return fileExists(filepath.Join(dir, "vendor", "modules.txt"))
}

// Info describes Go modules for display and for editors.
func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "Go",
		Manifests:   []string{"go.mod", "go.work"},
		Registries:  map[string]string{"proxy.golang.org": "goproxy"},
	}
}

// PackageURL is the module's page on pkg.go.dev, for public modules only:
// those the go command checks against sum.golang.org, or fetches through the
// public proxy. pkg.go.dev knows nothing of private modules, and the same
// path there may be someone else's.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if dep.Source == "" || !a.env.public(dep.Name, a.env.route(dep.Name).first()) {
		return ""
	}
	return "https://pkg.go.dev/" + dep.Name
}

// Versioning is Go's module version rules: semantic versions with a leading
// "v". A go.mod names one exact version, so the spec is its own floor.
type Versioning struct{}

func (a *Adapter) Versioning() ecosystem.Versioning { return Versioning{} }

func (Versioning) Compare(a, b string) (int, bool) {
	if !semver.IsValid(a) || !semver.IsValid(b) {
		return 0, false
	}
	return semver.Compare(a, b), true
}

func (Versioning) Floor(spec string) string {
	if !semver.IsValid(spec) {
		return ""
	}
	return spec
}

func (Versioning) Rewrite(_, version string) (string, bool) { return version, true }

// Matches follows what `go get -u` would move a requirement to without
// changing the module path: under minimal version selection the version a
// go.mod names is a minimum, so a version matches when it is at least the
// spec, has the spec's major version, and is +incompatible exactly when the
// spec is. A prerelease, which includes a pseudo-version, matches only a
// spec that is itself a prerelease, as `go get -u` offers prereleases only
// then. ok is false when either is not a semantic version.
func (Versioning) Matches(spec, version string) (bool, bool) {
	if !semver.IsValid(spec) || !semver.IsValid(version) {
		return false, false
	}
	switch {
	case semver.Compare(version, spec) < 0,
		semver.Major(version) != semver.Major(spec),
		(semver.Build(version) == "+incompatible") != (semver.Build(spec) == "+incompatible"),
		semver.Prerelease(version) != "" && semver.Prerelease(spec) == "":
		return false, true
	}
	return true, true
}

// Prerelease is true for a semantic-version prerelease, which includes
// every pseudo-version.
func (Versioning) Prerelease(version string) bool {
	return semver.IsValid(version) && semver.Prerelease(version) != ""
}

// Release reads the numbers of a semantic version; a pseudo-version gives
// the release it is a prerelease of (v1.2.4-0.2023... is 1.2.4).
func (Versioning) Release(version string) (int, int, int, bool) {
	if !semver.IsValid(version) {
		return 0, 0, 0, false
	}
	core := strings.TrimPrefix(semver.Canonical(version), "v")
	core, _, _ = strings.Cut(core, "-")
	core, _, _ = strings.Cut(core, "+")
	var n [3]int
	for i, part := range strings.SplitN(core, ".", 3) {
		v, err := strconv.Atoi(part)
		if err != nil {
			return 0, 0, 0, false
		}
		n[i] = v
	}
	return n[0], n[1], n[2], true
}

var (
	_ ecosystem.Adapter  = (*Adapter)(nil)
	_ ecosystem.Restorer = (*Adapter)(nil)
)
