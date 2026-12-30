package maven

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Gradle resolves each classpath of a project on its own, with the
// declarations of the configurations it extends. A version is judged on every
// classpath its declaration is on, since each can install another version.

var _ ecosystem.NeedGrapher = (*Adapter)(nil)

// gradleClasspath is one classpath Gradle resolves.
type gradleClasspath struct {
	where string // as a warning names it
	conf  string // as a lockfile names it
	api   bool
	takes func(kind string) bool // the configurations it extends
}

// gradleClasspaths are the classpaths a declaration in configuration conf is
// on: the runtime one first. known is false for a configuration a plugin or the
// script adds, which guget can only resolve alone.
func gradleClasspaths(conf string, boot bool) (on []gradleClasspath, known bool) {
	is := func(kinds ...string) func(string) bool {
		return func(kind string) bool { return slices.Contains(kinds, kind) }
	}
	runtime := func(kind string) bool { return gradleRuntimeKind(kind, boot) }
	compile := func(kind string) bool {
		return is("compileOnly", "compileOnlyApi", "compile", "implementation", "api")(kind) ||
			runtime(kind) && (strings.HasSuffix(kind, "Implementation") || strings.HasSuffix(kind, "Api"))
	}
	all := []gradleClasspath{
		{"the runtime classpath", "runtimeClasspath", false, runtime},
		{"the compile classpath", "compileClasspath", true, compile},
		{"the test runtime classpath", "testRuntimeClasspath", false, func(kind string) bool {
			return kind != "developmentOnly" && runtime(kind) || is("testImplementation", "testRuntimeOnly")(kind)
		}},
		{"the test compile classpath", "testCompileClasspath", true, func(kind string) bool {
			return kind != "compileOnly" && compile(kind) || is("testImplementation", "testCompileOnly")(kind)
		}},
		{"the annotation processor path", "annotationProcessor", false, is("annotationProcessor")},
		{"the test annotation processor path", "testAnnotationProcessor", false, is("testAnnotationProcessor")},
	}
	for _, c := range all {
		if c.takes(conf) {
			on = append(on, c)
		}
	}
	if len(on) == 0 {
		return []gradleClasspath{{conf, conf, false, is(conf)}}, false
	}
	return on, true
}

// NeedGraphs resolves each classpath of other that the declaration is on, with
// the named version in it.
func (a *Adapter) NeedGraphs(ctx context.Context, named ecosystem.NamedVersion, other ecosystem.Project) (out []ecosystem.NeedGraph) {
	project := named.Project
	var uses []gradleUse
	if named.Dep >= 0 {
		uses = a.gradleUses(project, named.Dep)
	}
	if len(uses) == 0 {
		uses = []gradleUse{{conf: named.Kind, constraint: named.Override, reach: gradleReach{root: true}}}
	}
	to := a.gradleTarget(other)
	itself := other.Manifest == project.Manifest
	here := map[string][]gradleUse{} // by project path
	for _, u := range uses {
		switch {
		case !itself:
			if u.reach.takes(to.path) {
				here[to.path] = append(here[to.path], u)
			}
			continue
		case u.reach.root:
			here[to.path] = append(here[to.path], u)
		}
		for _, path := range a.bareTakers(to.dir, u.reach) {
			here[path] = append(here[path], u)
		}
		if u.reach.unread != "" {
			out = append(out, ecosystem.NeedGraph{Unread: unreadReach(u.reach)})
		}
	}
	for _, path := range slices.Sorted(maps.Keys(here)) {
		p := other
		if path != to.path {
			p = a.bareProject(to.dir, path)
		}
		graphs := a.needGraphs(a.withLocalFiles(withProxy(ctx, a.proxyFor(p)), p), p, here[path], named)
		if path != to.path {
			for i := range graphs {
				graphs[i].Where += " of " + path
			}
		}
		out = append(out, graphs...)
	}
	return out
}

func unreadReach(r gradleReach) string {
	return "guget cannot tell which projects " + r.unread + " is for"
}

// bareProject is the project at path in the build at dir, which has no build
// script.
func (a *Adapter) bareProject(dir, path string) ecosystem.Project {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := ecosystem.Project{Ecosystem: ecosystem.Maven, Tool: "gradle"}
	for manifest, ref := range a.gradle {
		if ref == (gradleRef{dir: dir, path: path}) {
			p.Manifest = manifest
		}
	}
	return p
}

// needGraphs are the graphs of project's classpaths that uses, which declare
// named, are on.
func (a *Adapter) needGraphs(ctx context.Context, project ecosystem.Project, uses []gradleUse, named ecosystem.NamedVersion) (out []ecosystem.NeedGraph) {
	t := a.newGradleTree(project)
	t.constraints = true
	if named.Dep >= 0 {
		for _, dep := range append([]int{named.Dep}, named.Along...) {
			t.move(named.Project.Dependencies[dep], named.Version)
		}
	}
	var locked map[string]map[string]string
	if filepath.Base(project.Lockfile) == gradleLockfile {
		data, err := os.ReadFile(project.Lockfile)
		if err != nil {
			return []ecosystem.NeedGraph{{Err: err}}
		}
		locked = readLockConfs(string(data))
	}
	platforms, declared := t.declares()
	modules, err := t.lockedModules(ctx, locked, platforms)
	if err != nil {
		return []ecosystem.NeedGraph{{Err: err}}
	}
	done := map[string]bool{}
	for _, u := range uses {
		if t.managed && !u.constraint {
			// The dependency-management plugin lets the project's own
			// declaration decide.
			continue
		}
		on, known := gradleClasspaths(u.conf, t.boot)
		for _, c := range on {
			if done[c.conf] {
				continue
			}
			done[c.conf] = true
			g := ecosystem.NeedGraph{Where: c.where}
			t.api, t.locked = c.api, maps.Clone(locked[c.conf])
			delete(t.locked, named.Name)
			clear(t.forced)
			clear(t.forcedBy)
			t.manage(ctx)
			roots, projects := t.roots(c.takes)
			roots = append(roots, addedModules(modules, c.conf, roots, declared)...)
			if named.Dep < 0 {
				roots = append(roots, gradleEdge{key: named.Name, spec: named.Version, constraint: named.Override})
			}
			if g.Graph, g.Err = t.resolve(ctx, roots, projects); g.Err == nil {
				failed := map[string]error{}
				for _, n := range g.Graph.Nodes {
					if err := t.failed[n.Name]; err != nil && n.Name != named.Name {
						failed[n.Name] = err
					}
				}
				g.Err = finish(&g.Graph, failed)
				g.Set, g.SetBy = t.setBy(g.Graph, named.Name)
				t.drawOwn(&g.Graph, c, named)
				g.Unread = t.unread(c, projects)
				if g.Unread == "" {
					g.Unread = g.Graph.Incomplete
				}
				if g.Unread == "" && !known {
					g.Unread = "guget does not know what configuration " + u.conf + " extends"
				}
			} else {
				g.Err = errors.Join(g.Err, ctx.Err())
			}
			out = append(out, g)
		}
	}
	return out
}

// move has every project of the build declare named at version where it is the
// same declaration, or takes its version from the same variable or catalog
// entry.
func (t *gradleTree) move(named ecosystem.Dependency, version string) {
	self := t.self
	moved := func(in *gradleGraphInput) *gradleGraphInput {
		out := *in
		out.deps = slices.Clone(in.deps)
		for i, d := range out.deps {
			if named.VersionRef != "" {
				d.Kind = named.Kind
			}
			if sameDeclaration(d, named, named.EffectiveSpec) {
				out.deps[i].EffectiveSpec = version
			}
		}
		return &out
	}
	t.self = moved(self)
	for path, in := range t.inputs {
		if in == self {
			t.inputs[path] = t.self
		} else {
			t.inputs[path] = moved(in)
		}
	}
}

// setBy is the version that an enforced platform or the dependency-management
// plugin sets for module name in g, the graph resolved last, and which does.
func (t *gradleTree) setBy(g ecosystem.Graph, name string) (version string, by ecosystem.GraphNode) {
	at := slices.IndexFunc(g.Nodes, func(n ecosystem.GraphNode) bool { return n.Name == name })
	key := t.forcedBy[name]
	if bom, _, ok := cutVersion(key); ok {
		key = bom
	}
	if t.forced[name] == "" {
		key = t.enforcedBy[name]
	}
	from := slices.IndexFunc(g.Nodes, func(n ecosystem.GraphNode) bool { return key != "" && n.Name == key })
	if at < 0 || from < 0 {
		return "", by
	}
	by = g.Nodes[from]
	if strings.HasPrefix(by.Name, ":") {
		by.Name = filepath.Base(filepath.Dir(by.Manifest)) + "/" + filepath.Base(by.Manifest)
	}
	return g.Nodes[at].Version, by
}

// drawOwn adds the project's other declarations of named on classpath c as
// requirements of the build script that has them.
func (t *gradleTree) drawOwn(g *ecosystem.Graph, c gradleClasspath, named ecosystem.NamedVersion) {
	to := slices.IndexFunc(g.Nodes, func(n ecosystem.GraphNode) bool { return n.Name == named.Name })
	if to < 0 {
		return
	}
	for i, d := range t.self.deps {
		conf := d.Kind
		if p, ok := t.self.platforms[i]; ok {
			conf = p.conf
		}
		version, strict := pinnedVersion(d.EffectiveSpec)
		if !strict {
			version = d.EffectiveSpec
		}
		if d.Name != named.Name || version == named.Version || !c.takes(conf) || !isPlainVersion(version) {
			continue
		}
		path := t.a.gradleTarget(t.project).path
		if i >= t.self.own {
			path = ":"
		}
		manifest := t.a.gradleManifest(t.project, path)
		g.Nodes = append(g.Nodes, ecosystem.GraphNode{
			Name: filepath.Base(manifest), Local: true, Manifest: manifest,
			Requires: []ecosystem.Edge{{Node: to, Spec: version}},
		})
	}
}

// unread is what guget could not read of the declarations on classpath c, or of
// those of projects, which it brings in.
func (t *gradleTree) unread(c gradleClasspath, projects map[string][]gradleEdge) string {
	for _, u := range t.self.unread {
		if u.conf == "" || c.takes(u.conf) {
			return u.why
		}
	}
	linked := func(kind string) bool { return gradleRuntimeKind(kind, t.boot) }
	if c.api {
		linked = gradleAPIKind
	}
	for _, path := range slices.Sorted(maps.Keys(projects)) {
		if in := t.inputs[path]; in != nil {
			for _, u := range in.unread {
				if linked(u.conf) {
					return u.why
				}
			}
		}
	}
	return ""
}
