package maven

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// gradleBuild is one Gradle build: a settings file's directory with its
// projects, or a lone build file.
type gradleBuild struct {
	dir        string
	settings   *script
	rootScript *script
	rootName   string
	catalogs   map[string]*catalog
	rootProps  *propsFile
	projects   []*gradleProject
	// localPlugins maps the ids of plugins built in this workspace, by an
	// included build or buildSrc, to that build's directory name.
	localPlugins map[string]string
	// inputs are the files every project of the build depends on: the
	// settings and root scripts, catalogs, the root gradle.properties, and
	// the plugin builds' scripts.
	inputs []string
}

// skippedBuildDirs are not searched for plugin builds' sources.
var skippedBuildDirs = map[string]bool{"build": true, ".gradle": true, "node_modules": true, "out": true, "target": true, ".git": true}

// localPlugins finds the plugins that buildSrc and the included builds
// register: ids set in gradlePlugin { plugins { } } blocks of their build
// scripts (literally or through a catalog accessor), and precompiled script
// plugins (src/main/kotlin/x.gradle.kts is plugin x).
func localPlugins(l *gradleLoader, b *gradleBuild, includes []string) (map[string]string, []string) {
	dirs := []string{filepath.Join(b.dir, "buildSrc")}
	for _, inc := range includes {
		dirs = append(dirs, filepath.Join(b.dir, filepath.FromSlash(inc)))
	}
	out := map[string]string{}
	var scripts []string
	const maxFiles = 2000
	seen := 0
	for _, dir := range dirs {
		name := filepath.Base(dir)
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != dir && skippedBuildDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if seen++; seen > maxFiles {
				return filepath.SkipAll
			}
			base := d.Name()
			switch {
			case isBuild(base):
				scripts = append(scripts, path)
				s := l.script(path)
				if s == nil {
					return nil
				}
				ids, accessors := s.registeredPlugins()
				for _, id := range ids {
					out[id] = name
				}
				for _, acc := range accessors {
					catName, rest, _ := strings.Cut(acc, ".")
					if c := b.catalogs[catName]; c != nil {
						if entries, plugin, _ := c.lookup(rest); plugin {
							out[entries[0].group] = name
						}
					}
				}
			case strings.Contains(filepath.ToSlash(path), "/src/main/") && !isSettings(base):
				for _, ext := range []string{".gradle.kts", ".gradle"} {
					if id, ok := strings.CutSuffix(base, ext); ok && id != "" {
						out[id] = name
						break
					}
				}
			}
			return nil
		})
	}
	return out, scripts
}

type gradleProject struct {
	path     string // Gradle project path: ":" for the root, ":app"
	dir      string
	manifest string
	script   *script // nil for a root with only a settings file
	props    *propsFile
	lockfile string
	lock     map[string]string
	// scriptLock is buildscript-gradle.lockfile (and, for the root,
	// settings-gradle.lockfile): the locks of classpath dependencies.
	scriptLock map[string]string
	// bare is set for a project without a build script, which Load does not
	// return.
	bare bool
}

// gradleLoader reads each file once per Load.
type gradleLoader struct {
	scripts  map[string]*script
	props    map[string]*propsFile
	warnings *[]string
}

func (l *gradleLoader) script(path string) *script {
	if s, ok := l.scripts[path]; ok {
		return s
	}
	data, err := os.ReadFile(path)
	var s *script
	if err != nil {
		*l.warnings = append(*l.warnings, ecosystem.UnreadableWarning(path, err))
	} else {
		s = lexScript(path, data)
	}
	l.scripts[path] = s
	return s
}

func (l *gradleLoader) properties(path string) *propsFile {
	if p, ok := l.props[path]; ok {
		return p
	}
	var p *propsFile
	if data, err := os.ReadFile(path); err == nil {
		p = parseProperties(path, data)
	} else if !os.IsNotExist(err) {
		*l.warnings = append(*l.warnings, ecosystem.UnreadableWarning(path, err))
	}
	l.props[path] = p
	return p
}

// buildFile is the build script in dir, preferring the Kotlin DSL.
func buildFile(dir string) string {
	for _, name := range []string{"build.gradle.kts", "build.gradle"} {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

func isSettings(name string) bool { return name == "settings.gradle" || name == "settings.gradle.kts" }
func isBuild(name string) bool    { return name == "build.gradle" || name == "build.gradle.kts" }

func (a *Adapter) loadGradle(root string, files []string, warnings *[]string) []ecosystem.Project {
	l := &gradleLoader{scripts: map[string]*script{}, props: map[string]*propsFile{}, warnings: warnings}
	var settingsFiles, buildFiles []string
	for _, f := range files {
		switch name := filepath.Base(f); {
		case isSettings(name):
			settingsFiles = append(settingsFiles, f)
		case isBuild(name):
			buildFiles = append(buildFiles, f)
		}
	}
	sort.Strings(settingsFiles)
	sort.Strings(buildFiles)

	var builds []*gradleBuild
	claimed := map[string]bool{} // project directories owned by a build
	for _, sf := range settingsFiles {
		dir := filepath.Dir(sf)
		if claimed[dir] {
			continue // settings.gradle and settings.gradle.kts side by side
		}
		s := l.script(sf)
		if s == nil {
			continue
		}
		b := &gradleBuild{dir: dir, settings: s}
		info := s.settings()
		b.rootName = info.rootName
		rootProject := &gradleProject{path: ":", dir: dir, manifest: buildFile(dir)}
		if rootProject.manifest == "" {
			rootProject.manifest = sf
		} else {
			rootProject.script = l.script(rootProject.manifest)
			b.rootScript = rootProject.script
		}
		claimed[dir] = true
		b.projects = append(b.projects, rootProject)
		var bare []*gradleProject
		for _, path := range info.includes {
			pdir := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(strings.TrimPrefix(path, ":"), ":", "/")))
			if custom, ok := info.projectDir[path]; ok {
				pdir = filepath.Join(dir, filepath.FromSlash(custom))
			}
			if claimed[pdir] {
				continue
			}
			claimed[pdir] = true
			manifest := buildFile(pdir)
			if manifest == "" {
				// It declares nothing itself, but the root script can for it.
				bare = append(bare, &gradleProject{path: path, dir: pdir, manifest: filepath.Join(pdir, "build.gradle"), bare: true})
				continue
			}
			b.projects = append(b.projects, &gradleProject{path: path, dir: pdir, manifest: manifest, script: l.script(manifest)})
		}
		b.projects = append(b.projects, bare...)
		b.catalogs = a.loadCatalogs(dir, info.catalogs, warnings)
		var pluginScripts []string
		b.localPlugins, pluginScripts = localPlugins(l, b, info.includeBuilds)
		b.inputs = append([]string{sf}, pluginScripts...)
		for _, path := range catalogPaths(dir, info.catalogs) {
			b.inputs = appendUnique(b.inputs, path)
		}
		builds = append(builds, b)
	}
	for _, bf := range buildFiles {
		dir := filepath.Dir(bf)
		if claimed[dir] {
			continue
		}
		claimed[dir] = true
		s := l.script(bf)
		if s == nil {
			continue
		}
		b := &gradleBuild{dir: dir, rootScript: s, catalogs: a.loadCatalogs(dir, nil, warnings)}
		var pluginScripts []string
		b.localPlugins, pluginScripts = localPlugins(l, b, nil)
		// A settings file created next to a lone build file makes it a
		// multi-project build.
		b.inputs = append([]string{filepath.Join(dir, "settings.gradle"), filepath.Join(dir, "settings.gradle.kts")}, pluginScripts...)
		for _, path := range catalogPaths(dir, nil) {
			b.inputs = appendUnique(b.inputs, path)
		}
		b.projects = []*gradleProject{{path: ":", dir: dir, manifest: bf, script: s}}
		builds = append(builds, b)
	}

	// The user home's gradle.properties gives every build its credentials,
	// commonly.
	var homeProps *propsFile
	homePropsPath := ""
	if dir := a.gradleUserHomeDir(); dir != "" {
		homePropsPath = filepath.Join(dir, "gradle.properties")
		homeProps = l.properties(homePropsPath)
	}
	warn := warnOnce(warnings)
	// Init scripts run before every build and can add, replace, or remove
	// its repositories; guget does not run them.
	var initScripts []string
	if len(builds) > 0 {
		initScripts = gradleInitScripts(a.gradleUserHomeDir())
		for _, path := range initScripts {
			warn(path + ": Gradle runs this init script for every build, and it can change the repositories a build uses; guget does not read it")
		}
	}
	var projects []ecosystem.Project
	loadWarn := warn
	for _, b := range builds {
		b.rootProps = l.properties(filepath.Join(b.dir, "gradle.properties"))
		rootManifest := b.projects[0].manifest
		proxies := gradleProxies(homeProps, b.rootProps)
		settingsLock := filepath.Join(b.dir, "settings-gradle.lockfile")
		for _, gp := range b.projects {
			if warn = loadWarn; gp.bare {
				warn = func(string) {} // there is no file to name
			}
			gp.props = l.properties(filepath.Join(gp.dir, "gradle.properties"))
			lockPath := filepath.Join(gp.dir, "gradle.lockfile")
			scriptLock := filepath.Join(gp.dir, "buildscript-gradle.lockfile")
			lockPaths := []string{lockPath, scriptLock}
			if gp.path == ":" {
				lockPaths = append(lockPaths, settingsLock)
			}
			var locks []string
			gp.scriptLock = map[string]string{}
			var locked map[string]map[string]string
			for _, path := range lockPaths {
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				locks = append(locks, path)
				switch path {
				case lockPath:
					gp.lockfile, gp.lock = lockPath, parseLockfile(data)
					locked = readLockConfs(string(data))
				default:
					for name, v := range parseLockfile(data) {
						if _, ok := gp.scriptLock[name]; !ok {
							gp.scriptLock[name] = v
						}
					}
				}
			}
			a.setLocks(gp.manifest, locks)
			project := ecosystem.Project{
				Ecosystem: ecosystem.Maven, Manifest: gp.manifest, Tool: "gradle", Lockfile: gp.lockfile,
				Dependencies: []ecosystem.Dependency{}, Platforms: javaPlatform(gradleJavaRelease(b, gp)),
			}
			if project.Lockfile == "" && len(locks) > 0 {
				project.Lockfile = locks[0]
			}
			project.Inputs = []string{gp.manifest, lockPath, filepath.Join(gp.dir, "gradle.properties"), filepath.Join(b.dir, "gradle.properties")}
			project.Inputs = append(project.Inputs, lockPaths[1:]...)
			project.Inputs = append(project.Inputs, initScripts...)
			if b.rootScript != nil {
				project.Inputs = append(project.Inputs, b.rootScript.path)
			}
			for _, path := range b.inputs {
				project.Inputs = appendUnique(project.Inputs, path)
			}
			if homePropsPath != "" {
				project.Inputs = appendUnique(project.Inputs, homePropsPath)
			}
			project.Inputs = slices.Compact(project.Inputs)
			if gp.path == ":" {
				project.Name = b.rootName
				if project.Name == "" {
					project.Name = filepath.Base(b.dir)
				}
			} else {
				project.Name = gp.path[strings.LastIndex(gp.path, ":")+1:]
				project.WorkspaceRoot = rootManifest
			}
			scripts := []*script{gp.script}
			if gp.path == ":" && b.settings != nil {
				scripts = append(scripts, b.settings)
			}
			repos := gradleRepos(b, gp, warn)
			graphIn := &gradleGraphInput{constraints: map[int]bool{}, bare: gp.bare}
			for _, s := range scripts {
				if s == nil {
					continue
				}
				for _, d := range s.decls() {
					reach := s.reach(d.at)
					deps := a.gradleDependencies(b, gp, s, d)
					project.Dependencies = append(project.Dependencies, deps...)
					if reach.others() && !d.plugin {
						if gp.path != ":" {
							// Only the root script's blocks are followed.
							reach = gradleReach{unread: s.place(d.at)}
						}
						graphIn.given = append(graphIn.given, gradleGiven{deps, s.inBlock(d.at, "constraints"), d, reach})
					}
					if reach.root {
						graphIn.declare(s, d, deps)
					}
				}
				own := func(at int) bool { return s.reach(at).root }
				graphIn.projectDeps = append(graphIn.projectDeps, s.projectDeps(own)...)
				graphIn.plugins = append(graphIn.plugins, s.pluginsWhere(own)...)
				graphIn.boms = append(graphIn.boms, a.mavenBoms(b, gp, s, own)...)
			}
			graphIn.own = len(graphIn.deps)
			graphIn.unread = append(graphIn.unread, gp.script.rules(func(at int) bool { return gp.script.reach(at).root })...)
			if gp.path != ":" && b.rootScript != nil {
				graphIn.inherit(a, b, gp.path)
			}
			if locked != nil && !changesResolution(b, scripts) {
				if _, why := lockUnfit(locked, graphIn); why != "" {
					project.LockOutdated = gradleLockfile + " is out of date: " + why
				}
			}
			a.setGradleInput(gradleRef{dir: b.dir, path: gp.path}, graphIn)
			a.setRepos(gp.manifest, repos)
			// The project's script reads the project's properties; the root
			// script and settings read the build's.
			creds := a.gradleCredentials([]*script{gp.script}, gradleProps{home: homeProps, project: gp.props, root: b.rootProps}, warn)
			for u, c := range a.gradleCredentials([]*script{b.rootScript, b.settings}, gradleProps{home: homeProps, project: b.rootProps, root: b.rootProps}, warn) {
				if _, ok := creds[u]; !ok {
					creds[u] = c
				}
			}
			a.setCreds(gp.manifest, creds)
			a.setProxy(gp.manifest, proxies)
			a.setGradleProject(gp.manifest, b.dir, gp.path)
			if gp.bare {
				continue
			}
			projects = append(projects, project)
		}
	}
	return projects
}

// repoHandler collects the declarations of one Gradle repository handler,
// from one or more scripts, and its exclusiveContent filters.
type repoHandler struct {
	decls   []handlerDecl
	filters []handlerFilter
}

type handlerDecl struct {
	ref  repoRef
	from string
	// exclusive names the exclusiveContent block declaring it, or "".
	exclusive string
}

type handlerFilter struct{ key, rules string }

// add adds the declarations s makes in the given scopes.
func (h *repoHandler) add(s *script, scopes ...repoScope) {
	h.addWhere(s, func(_ int, scope repoScope) bool { return slices.Contains(scopes, scope) })
}

// addWhere adds the declarations of s that takes picks, by a token of them and
// their scope.
func (h *repoHandler) addWhere(s *script, takes func(at int, scope repoScope) bool) {
	if s == nil {
		return
	}
	repos, filters := s.repoDecls()
	key := func(block int) string { return s.path + "\x00" + strconv.Itoa(block) }
	for _, r := range repos {
		if !takes(r.tok, r.scope) {
			continue
		}
		d := handlerDecl{ref: r.ref, from: s.path}
		if r.exclusive >= 0 {
			d.exclusive = key(r.exclusive)
		}
		h.decls = append(h.decls, d)
	}
	for _, f := range filters {
		if takes(s.openBrace(f.block), f.scope) {
			h.filters = append(h.filters, handlerFilter{key(f.block), f.rules})
		}
	}
}

// resolve lists the handler's repositories with exclusiveContent applied:
// Gradle (ExclusiveContentRepositorySpec) gives the repositories inside
// forRepository the filter's includes, and every other repository of the
// handler, whenever declared, the matching excludes.
func (h *repoHandler) resolve(pr *projectRepos) []repoRef {
	var out []repoRef
	for _, d := range h.decls {
		r := d.ref
		for _, f := range h.filters {
			rules := f.rules
			if f.key != d.exclusive {
				rules = excludeRules(rules)
			}
			if rules != "" {
				r.content = appendRules(r.content, rules)
			}
		}
		out = appendRef(out, r)
		pr.declaredIn(r, d.from)
	}
	return out
}

func appendRules(content, rules string) string {
	if content == "" {
		return rules
	}
	return content + "\n" + rules
}

// gradleRepos chooses the repositories Gradle asks for gp's dependencies
// (DefaultDependencyManagementServices.createRepositoriesSupplier in Gradle
// 8): the project's own, declared by its script and by the root script's
// allprojects and subprojects blocks, unless it has none or
// repositoriesMode is PREFER_SETTINGS or FAIL_ON_PROJECT_REPOS; then the
// settings' dependencyResolutionManagement repositories. Plugins come from
// pluginManagement's, and buildscript classpath dependencies from the
// buildscript block's alone.
func gradleRepos(b *gradleBuild, gp *gradleProject, warn func(string)) projectRepos {
	var pr projectRepos
	var project, settings, plugins, script repoHandler
	if gp.path != ":" {
		root := b.rootScript
		project.addWhere(root, func(at int, scope repoScope) bool {
			return scope == scopeAll || scope == scopeChildren || scope == scopeProject && root.reach(at).takes(gp.path)
		})
	}
	project.add(gp.script, scopeProject, scopeAll)
	script.add(gp.script, scopeScript)
	mode := "PREFER_PROJECT"
	if b.settings != nil {
		settings.add(b.settings, scopeProject, scopeAll, scopeChildren, scopeSettings)
		plugins.add(b.settings, scopePlugins)
		if gp.path == ":" {
			script.add(b.settings, scopeScript)
		}
		mode = b.settings.repositoriesMode()
	}
	projectLibs := project.resolve(&pr)
	switch {
	case mode == "PREFER_PROJECT" && len(projectLibs) > 0:
		pr.libs = projectLibs
	default:
		if mode == "FAIL_ON_PROJECT_REPOS" && len(projectLibs) > 0 {
			warn(fmt.Sprintf("%s declares repositories, but %s sets repositoriesMode to FAIL_ON_PROJECT_REPOS, so Gradle fails the build; guget uses the settings' repositories", gp.manifest, b.settings.path))
		}
		pr.from = nil
		pr.libs = settings.resolve(&pr)
	}
	pr.plugins = plugins.resolve(&pr)
	pr.script = script.resolve(&pr)
	return pr
}

// gradleInitScripts are the init scripts Gradle runs for every build from
// the Gradle user home: init.gradle(.kts) and init.d/*.gradle(.kts).
func gradleInitScripts(home string) []string {
	if home == "" {
		return nil
	}
	var out []string
	for _, name := range []string{"init.gradle", "init.gradle.kts"} {
		if path := filepath.Join(home, name); fileExists(path) {
			out = append(out, path)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(home, "init.d"))
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".gradle") || strings.HasSuffix(e.Name(), ".gradle.kts")) {
			out = append(out, filepath.Join(home, "init.d", e.Name()))
		}
	}
	return out
}

// loadCatalogs reads the build's version catalogs: gradle/libs.versions.toml
// as libs, plus those the settings script names.
func (a *Adapter) loadCatalogs(dir string, named map[string]string, warnings *[]string) map[string]*catalog {
	paths := catalogPaths(dir, named)
	if !fileExists(paths["libs"]) && named["libs"] == "" {
		delete(paths, "libs")
	}
	out := map[string]*catalog{}
	for name, path := range paths {
		c, err := loadCatalog(name, path)
		if err != nil {
			*warnings = append(*warnings, ecosystem.UnreadableWarning(path, err))
			continue
		}
		out[name] = c
	}
	return out
}

// catalogPaths are the build's catalog files by name: the default
// gradle/libs.versions.toml, whether or not it exists yet, and those the
// settings script names.
func catalogPaths(dir string, named map[string]string) map[string]string {
	paths := map[string]string{"libs": filepath.Join(dir, "gradle", "libs.versions.toml")}
	for name, rel := range named {
		paths[name] = filepath.Join(dir, filepath.FromSlash(rel))
	}
	return paths
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// gradleDependencies turns one declaration into dependencies: one, or a
// bundle's libraries, or none when an accessor names no catalog entry.
func (a *Adapter) gradleDependencies(b *gradleBuild, gp *gradleProject, s *script, d gdecl) []ecosystem.Dependency {
	if d.accessor != "" {
		return a.catalogDependencies(b, gp, d)
	}
	dep := ecosystem.Dependency{Name: d.name, Kind: d.kind, Role: gradleRole(d.kind), Spec: d.ver.text, EffectiveSpec: d.ver.text, VersionOwner: s.path, Pinned: d.strict}
	reason := d.ver.reason
	switch {
	case d.ver.none:
		reason = "version managed by a platform or plugin"
	case d.ver.literal:
		reason = versionReason(d.ver.text)
	case d.ver.ref != "":
		value, owner, why, key := a.resolveGradleRef(b, gp, s, d.ver.ref)
		dep.EffectiveSpec, reason = value, why
		dep.Via, dep.VersionRef = ecosystem.ViaProperty, key
		if strings.HasPrefix(d.ver.ref, "catalog:") {
			dep.Via = ecosystem.ViaCatalog
		}
		if owner != "" {
			dep.VersionOwner = owner
		}
	}
	a.finishGradleDep(&dep, b, gp, d.plugin, reason)
	return []ecosystem.Dependency{dep}
}

func (a *Adapter) catalogDependencies(b *gradleBuild, gp *gradleProject, d gdecl) []ecosystem.Dependency {
	name, rest, ok := strings.Cut(d.accessor, ".")
	c := b.catalogs[name]
	if !ok || c == nil {
		return nil
	}
	entries, plugin, _ := c.lookup(rest)
	if d.plugin && !plugin {
		return nil
	}
	var out []ecosystem.Dependency
	for _, e := range entries {
		v := c.version(e)
		dep := ecosystem.Dependency{
			Name: e.coordinate(), Kind: d.kind, Role: gradleRole(d.kind), Spec: d.accessor, EffectiveSpec: v.value, VersionOwner: c.path,
			Via: ecosystem.ViaCatalog, VersionRef: catalogRef(e, v), Pinned: v.strict,
		}
		a.finishGradleDep(&dep, b, gp, plugin, v.reason)
		out = append(out, dep)
	}
	return out
}

func (a *Adapter) finishGradleDep(dep *ecosystem.Dependency, b *gradleBuild, gp *gradleProject, plugin bool, reason string) {
	if reason == "" {
		reason = versionReason(dep.EffectiveSpec)
	}
	if reason != "" {
		dep.Edit.Reason = reason
	} else {
		dep.Edit.Supported = true
	}
	lock := gp.lock
	if dep.Kind == "classpath" {
		lock = gp.scriptLock
	}
	if v, ok := lock[dep.Name]; ok {
		dep.Resolved = v
	} else if v := (Versioning{}).Floor(dep.EffectiveSpec); v != "" && !prefixSpec(dep.EffectiveSpec) {
		// A prefix's floor is no version the build resolved.
		dep.Resolved = v
	}
	dep.Pinned = dep.Pinned || pinnedSpec(dep.EffectiveSpec)
	dep.Held = !dep.Pinned && heldSpec(dep.EffectiveSpec)
	group, _, _ := strings.Cut(dep.Name, ":")
	dep.Source = a.repoFor(group)
	if plugin {
		dep.Source = a.pluginRepoFor(dep.Name)
		if build, ok := b.localPlugins[dep.Name]; ok {
			dep.Source = ""
			dep.Edit = ecosystem.EditSupport{Reason: "plugin built in this workspace (" + build + ")"}
		} else if dep.EffectiveSpec == "" && dep.Resolved == "" {
			dep.Edit = ecosystem.EditSupport{Reason: "no version; applied from the build classpath"}
		}
	}
}

// resolveGradleRef follows a version reference to its value and the file
// whose edit changes it: a catalog [versions] entry, a variable or extra
// property in the script or the root script, or gradle.properties.
// key names the entry that holds the version: the [versions] key or the
// variable or property name.
func (a *Adapter) resolveGradleRef(b *gradleBuild, gp *gradleProject, s *script, ref string) (value, owner, reason, key string) {
	const expression = "version comes from a build script expression"
	if rest, ok := strings.CutPrefix(ref, "catalog:"); ok {
		name, accessor, _ := strings.Cut(rest, ":")
		key = strings.TrimPrefix(accessor, "versions.")
		c := b.catalogs[name]
		if c == nil {
			return "", "", expression, key
		}
		_, _, v := c.lookup(accessor)
		if v == nil {
			return "", "", "the catalog has no " + accessor, key
		}
		if v.key != "" {
			key = v.key
		}
		return v.value, c.path, v.reason, key
	}
	name := strings.TrimPrefix(ref, "var:")
	value, owner, reason = a.resolveGradleVar(b, gp, s, name)
	return value, owner, reason, name
}

// catalogRef is the catalog entry holding a library's version: its
// version.ref, or its own alias when the version is inline.
func catalogRef(e *catEntry, v catVersion) string {
	switch {
	case e.ref == "":
		return e.alias
	case v.key != "":
		return v.key
	}
	return e.ref
}

func (a *Adapter) resolveGradleVar(b *gradleBuild, gp *gradleProject, s *script, name string) (value, owner, reason string) {
	const expression = "version comes from a build script expression"
	defFrom := func(sc *script, extOnly bool) (string, string, string, bool) {
		if sc == nil {
			return "", "", "", false
		}
		d, ok := sc.defs()[name]
		if !ok || d.delegated || (extOnly && !d.ext) {
			return "", "", "", false
		}
		t := sc.toks[d.tok]
		if t.interp {
			return "", "", expression, true
		}
		return t.text, sc.path, versionReason(t.text), true
	}
	if v, o, r, ok := defFrom(s, false); ok {
		return v, o, r
	}
	if s != b.rootScript {
		if v, o, r, ok := defFrom(b.rootScript, true); ok {
			return v, o, r
		}
	}
	for _, p := range []*propsFile{gp.props, b.rootProps} {
		if p == nil {
			continue
		}
		if e, ok := p.entries[name]; ok {
			reason := versionReason(e.value)
			if !e.editable {
				reason = "the property value spans lines or uses escapes"
			}
			return e.value, p.path, reason
		}
	}
	return "", "", expression
}

func (in *gradleGraphInput) add(dep ecosystem.Dependency, constraint bool) {
	if constraint {
		in.constraints[len(in.deps)] = true
	}
	in.deps = append(in.deps, dep)
}

// declare adds the declaration d of s, which names deps.
func (in *gradleGraphInput) declare(s *script, d gdecl, deps []ecosystem.Dependency) {
	for _, dep := range deps {
		if d.kind == "platform" {
			if in.platforms == nil {
				in.platforms = map[int]gradlePlatform{}
			}
			in.platforms[len(in.deps)] = gradlePlatform{d.conf, d.enforced}
		}
		if d.plugin && s.notApplied(d.at) {
			if in.notApplied == nil {
				in.notApplied = map[string]bool{}
			}
			in.notApplied[dep.Name] = true
		}
		in.add(dep, s.inBlock(d.at, "constraints"))
	}
	if d.kind != "platform" || len(deps) > 0 && deps[0].EffectiveSpec != "" {
		return
	}
	if strings.HasSuffix(d.accessor, "SpringBootPlugin.BOM_COORDINATES") {
		in.bootBOMs = append(in.bootBOMs, gradlePlatform{d.conf, d.enforced})
		return
	}
	in.unread = append(in.unread, gradleUnread{d.conf, "guget cannot read the platform at " + s.place(d.at)})
}

// inherit adds what the root script gives the project at path.
func (in *gradleGraphInput) inherit(a *Adapter, b *gradleBuild, path string) {
	s := b.rootScript
	for _, d := range s.decls() {
		if d.plugin {
			continue
		}
		switch reach := s.reach(d.at); {
		case reach.takes(path):
			in.declare(s, d, a.gradleDependencies(b, b.projects[0], s, d))
		case reach.unread != "":
			in.unread = append(in.unread, gradleUnread{d.conf, unreadReach(reach)})
		}
	}
	takes := func(at int) bool { return s.reach(at).takes(path) }
	in.projectDeps = append(in.projectDeps, s.projectDeps(takes)...)
	in.plugins = append(in.plugins, s.pluginsWhere(takes)...)
	in.unread = append(in.unread, s.rules(func(at int) bool { return takes(at) || s.reach(at).unread != "" })...)
	in.boms = append(in.boms, a.mavenBoms(b, b.projects[0], s, takes)...)
}

// rules are the first resolutionStrategy and the first applied script among the
// statements takes picks. Both can set any version, and guget reads neither.
func (s *script) rules(takes func(at int) bool) (out []gradleUnread) {
	if s == nil {
		return nil
	}
	seen := map[string]bool{}
	for i, t := range s.toks {
		what := ""
		switch {
		case t.kind != tIdent || s.underBlock(i, "buildscript"):
		case t.text == "resolutionStrategy":
			what = "the resolutionStrategy at "
		case t.text == "apply" && (s.isIdent(i+1, "from") || s.isPunct(i+1, "(") && s.isIdent(i+2, "from")):
			what = "the script applied at "
		}
		if what != "" && !seen[what] && takes(i) {
			seen[what] = true
			out = append(out, gradleUnread{"", "guget does not read " + what + s.place(i)})
		}
	}
	return out
}

// notApplied reports whether the plugin declaration at token i ends in apply
// false.
func (s *script) notApplied(i int) bool {
	for i++; i < len(s.toks) && s.toks[i].kind != tNL; i++ {
		if s.isIdent(i, "apply") && (s.isIdent(i+1, "false") || s.isPunct(i+1, "(") && s.isIdent(i+2, "false")) {
			return true
		}
	}
	return false
}
