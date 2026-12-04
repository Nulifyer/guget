package maven

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
		*l.warnings = append(*l.warnings, fmt.Sprintf("couldn't read %s: %v", path, err))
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
		*l.warnings = append(*l.warnings, fmt.Sprintf("couldn't read %s: %v", path, err))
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
				continue // a project with no build script declares nothing
			}
			b.projects = append(b.projects, &gradleProject{path: path, dir: pdir, manifest: manifest, script: l.script(manifest)})
		}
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
	var projects []ecosystem.Project
	for _, b := range builds {
		b.rootProps = l.properties(filepath.Join(b.dir, "gradle.properties"))
		rootManifest := b.projects[0].manifest
		for _, gp := range b.projects {
			gp.props = l.properties(filepath.Join(gp.dir, "gradle.properties"))
			lockPath := filepath.Join(gp.dir, "gradle.lockfile")
			if data, err := os.ReadFile(lockPath); err == nil {
				gp.lockfile, gp.lock = lockPath, parseLockfile(data)
			}
			project := ecosystem.Project{
				Ecosystem: ecosystem.Maven, Manifest: gp.manifest, Tool: "gradle", Lockfile: gp.lockfile,
				Dependencies: []ecosystem.Dependency{},
			}
			project.Inputs = []string{gp.manifest, lockPath, filepath.Join(gp.dir, "gradle.properties"), filepath.Join(b.dir, "gradle.properties")}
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
			// Repositories in the order Gradle prefers them: the project's
			// own, those the root script gives every project, then the
			// settings script's (dependencyResolutionManagement and
			// pluginManagement).
			var repos projectRepos
			for _, s := range []*script{gp.script, b.rootScript, b.settings} {
				if s == nil {
					continue
				}
				libs, plugins := s.repositories()
				for _, r := range libs {
					repos.libs = appendRef(repos.libs, r)
					repos.declaredIn(r, s.path)
				}
				for _, r := range plugins {
					repos.plugins = appendRef(repos.plugins, r)
					repos.declaredIn(r, s.path)
				}
			}
			for _, s := range scripts {
				if s == nil {
					continue
				}
				for _, d := range s.decls() {
					for _, dep := range a.gradleDependencies(b, gp, s, d) {
						project.Dependencies = append(project.Dependencies, dep)
					}
				}
			}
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
			a.setGradleProject(gp.manifest, b.dir, gp.path)
			projects = append(projects, project)
		}
	}
	return projects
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
			*warnings = append(*warnings, fmt.Sprintf("couldn't read %s: %v", path, err))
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
	dep := ecosystem.Dependency{Name: d.name, Kind: d.kind, Role: gradleRole(d.kind), Spec: d.ver.text, EffectiveSpec: d.ver.text, VersionOwner: s.path}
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
			Via: ecosystem.ViaCatalog, VersionRef: catalogRef(e, v),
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
	if v, ok := gp.lock[dep.Name]; ok {
		dep.Resolved = v
	} else if isPlainVersion(dep.EffectiveSpec) {
		dep.Resolved = dep.EffectiveSpec
	}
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
