package maven

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// gradle.lockfile records the modules each configuration resolved to, but
// not what requires what, so a locked project's graph has the lockfile's
// modules with the lines their own metadata draws. When the build scripts
// have changed since, each configuration is resolved again: as Gradle's
// --update-locks would for a build the lock writer covers (gradlelock.go),
// else as the estimate for a build without a lockfile is, with the locked
// versions kept where the declarations allow them.

// readLockConfs is what lockfile data locks: each configuration's modules
// and their versions. Lines Gradle would not read are passed over.
func readLockConfs(data string) map[string]map[string]string {
	out := map[string]map[string]string{}
	of := func(conf string) map[string]string {
		if out[conf] == nil {
			out[conf] = map[string]string{}
		}
		return out[conf]
	}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		coord, confs, _ := strings.Cut(line, "=")
		parts := strings.Split(coord, ":")
		for _, conf := range strings.Split(confs, ",") {
			switch {
			case coord == "empty" && conf != "":
				of(conf)
			case len(parts) >= 3:
				of(conf)[parts[0]+":"+parts[1]] = parts[2]
			}
		}
	}
	return out
}

// changesResolution reports whether the build has rules or logic guget
// does not read that can give a module another version than the one
// declared, or leave it out.
func changesResolution(b *gradleBuild, scripts []*script) bool {
	if fileExists(filepath.Join(b.dir, "buildSrc")) || b.settings != nil && len(b.settings.settings().includeBuilds) > 0 {
		return true
	}
	for _, s := range append(slices.Clone(scripts), b.rootScript) {
		if s == nil {
			continue
		}
		for i, t := range s.toks {
			if t.kind != tIdent {
				continue
			}
			switch t.text {
			case "force", "eachDependency", "dependencySubstitution", "substitute", "useVersion", "useTarget", "enforcedPlatform", "replacedBy":
				return true
			case "exclude":
				if s.underBlock(i, "configurations") || s.underBlock(i, "all") {
					return true
				}
			case "apply":
				if s.isIdent(i+1, "from") {
					return true
				}
			}
		}
	}
	return false
}

// lockUnfit are the modules whose lock no longer fits what the project
// declares, and why the first does not. Gradle resolves a module to the highest version asked for, so a
// locked version above the declared one is no difference, and a dependency
// that is gone cannot be told from one a plugin adds.
func lockUnfit(locked map[string]map[string]string, in *gradleGraphInput) (names map[string]bool, why string) {
	names = map[string]bool{}
	unfit := func(name, how string) {
		names[name] = true
		why = cmp.Or(why, how)
	}
	managed := slices.ContainsFunc(in.plugins, func(id string) bool { return id == "io.spring.dependency-management" }) ||
		slices.ContainsFunc(in.deps, func(d ecosystem.Dependency) bool {
			return d.Kind == "plugin" && d.Name == "io.spring.dependency-management"
		})
	for i, d := range in.deps {
		if in.constraints[i] || !strings.Contains(d.Name, ":") {
			continue
		}
		asked, has, version := false, false, ""
		for _, conf := range javaLockConfs {
			lock, ok := locked[conf.name]
			if !ok || !slices.Contains(conf.from, d.Kind) {
				continue
			}
			asked = true
			if v, ok := lock[d.Name]; ok {
				has = true
				if version == "" || compareVersions(v, version) < 0 {
					version = v
				}
			}
		}
		spec := strings.TrimSpace(d.EffectiveSpec)
		switch pinned, strict := pinnedVersion(spec); {
		case !asked:
		case !has:
			unfit(d.Name, "it lacks "+d.Name)
		case managed || spec == "" || !isPlainVersion(version):
		case strict && compareVersions(pinned, version) != 0, isPlainVersion(spec) && compareVersions(version, spec) < 0, rulesOut(spec, version):
			unfit(d.Name, fmt.Sprintf("it has %s %s, not %s", d.Name, version, spec))
		}
	}
	return names, why
}

// lockedModule is one version of a module, and the configurations that
// lock it.
type lockedModule struct {
	key, version string
	confs        map[string]bool
	edges        []gradleEdge
}

// lockedModules are the modules of locked, with what each requires as its
// metadata says.
func (gr *gradleResolver) lockedModules(ctx context.Context, locked map[string]map[string]string, platforms map[string]bool) ([]*lockedModule, error) {
	byID := map[string]*lockedModule{}
	var out []*lockedModule
	for _, conf := range sortedNames(locked) {
		for _, key := range sortedKeys(locked[conf]) {
			id := key + ":" + locked[conf][key]
			m := byID[id]
			if m == nil {
				m = &lockedModule{key: key, version: locked[conf][key], confs: map[string]bool{}}
				byID[id] = m
				out = append(out, m)
			}
			m.confs[conf] = true
		}
	}
	slices.SortFunc(out, func(a, b *lockedModule) int { return strings.Compare(a.key+":"+a.version, b.key+":"+b.version) })
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxModelFetches)
	for _, m := range out {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if found, err := gr.moduleDeps(ctx, m.key, m.version, platforms[m.key]); err == nil {
				m.edges = found.deps
			}
		}()
	}
	wg.Wait()
	return out, ctx.Err()
}

func sortedNames[T any](m map[string]T) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// declares are the modules the project declares, and which are platforms.
func (t *gradleTree) declares() (platforms, declared map[string]bool) {
	platforms, declared = map[string]bool{}, map[string]bool{}
	for i, d := range t.self.deps {
		platforms[d.Name] = d.Kind == "platform"
		declared[d.Name] = declared[d.Name] || !t.self.constraints[i]
	}
	return platforms, declared
}

// gradleLockGraph is the graph of a project with the gradle.lockfile data.
func (a *Adapter) gradleLockGraph(ctx context.Context, project ecosystem.Project, data string) (ecosystem.Graph, error) {
	locked := readLockConfs(data)
	t := a.newGradleTree(project)
	platforms, declared := t.declares()
	modules, err := t.lockedModules(ctx, locked, platforms)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	b := newGraphBuilder()
	b.g.From = gradleLockfile
	if len(t.failed) < len(modules) {
		b.g.From += " and POM files"
	}
	if project.LockOutdated == "" {
		t.addLocked(b, modules, declared, func(string) bool { return true })
		b.g.Incomplete = ecosystem.Incompletion(t.failed)
		return b.g, nil
	}

	if now := a.resolveLocked(ctx, project, data, locked, t.self); now != nil {
		t.failed = map[string]error{}
		if modules, err = t.lockedModules(ctx, now, platforms); err != nil {
			return ecosystem.Graph{}, err
		}
		b = newGraphBuilder()
		t.addLocked(b, modules, declared, func(string) bool { return true })
		return outdatedGraph(project, b.g, t.failed), nil
	}

	// What locked modules' metadata says of versions that move is not
	// what the project resolves to.
	old := t.failed
	t.failed = map[string]error{}
	resolved := map[string]bool{}
	for _, conf := range javaLockConfs {
		entries, ok := locked[conf.name]
		if !ok {
			continue
		}
		resolved[conf.name] = true
		t.locked = entries
		clear(t.forced)
		clear(t.forcedBy)
		t.manage(ctx)
		roots, projects := t.roots(func(kind string) bool { return slices.Contains(conf.from, kind) })
		roots = slices.DeleteFunc(roots, func(e gradleEdge) bool {
			// Which configuration a platform is declared in, the lockfile
			// knows.
			return e.platform && entries[e.key] == "" && slices.ContainsFunc(modules, func(m *lockedModule) bool { return m.key == e.key })
		})
		roots = append(roots, addedModules(modules, conf.name, roots, declared)...)
		g, err := t.resolve(ctx, roots, projects)
		if err != nil {
			return ecosystem.Graph{}, err
		}
		b.merge(g)
	}
	for name, err := range old {
		if _, ok := t.failed[name]; !ok && slices.ContainsFunc(b.g.Nodes, func(n ecosystem.GraphNode) bool { return n.Name == name }) {
			t.failed[name] = err
		}
	}
	if err := finish(&b.g, t.failed); err != nil {
		b = newGraphBuilder()
		t.addLocked(b, modules, declared, func(string) bool { return true })
		b.g.From = gradleLockfile
		b.g.Outdated = fmt.Sprintf("%s; guget cannot resolve it: %v", project.LockOutdated, err)
		return b.g, nil
	}
	t.addLocked(b, modules, declared, func(conf string) bool { return !resolved[conf] })
	return outdatedGraph(project, b.g, t.failed), nil
}

func outdatedGraph(project ecosystem.Project, g ecosystem.Graph, failed map[string]error) ecosystem.Graph {
	g.From = filepath.Base(project.Manifest) + ", " + gradleLockfile + ", and POM files"
	g.Approximate = true
	g.Incomplete = ecosystem.Incompletion(failed)
	return g
}

// resolveLocked is what each configuration of the lockfile resolves to
// now, with what no longer fits updated, or nil for a build the lock writer
// does not cover or a repository that fails.
func (a *Adapter) resolveLocked(ctx context.Context, project ecosystem.Project, data string, locked map[string]map[string]string, in *gradleGraphInput) map[string]map[string]string {
	lock, err := parseGradleLock([]byte(data))
	if err != nil {
		return nil
	}
	ref := a.gradleTarget(project)
	inputs, err := a.gradleLockInputs(project, ref, os.ReadFile)
	if err != nil {
		return nil
	}
	version, err := wrapperVersion(ref.dir)
	if err != nil {
		return nil
	}
	lock.confs = slices.DeleteFunc(lock.confs, func(c string) bool { _, ok := lockConfNamed(c); return !ok })
	update, _ := lockUnfit(locked, in)
	now, err := a.newLockResolver(project, inputs.jvm, minJVMOf(version)).resolveAll(ctx, lock, inputs.decls, update)
	if err != nil {
		return nil
	}
	for conf, entries := range locked {
		if _, ok := now[conf]; !ok {
			now[conf] = entries
		}
	}
	return now
}

// addLocked adds the modules of the configurations in takes, with a line
// from one to another it requires when one configuration has both, and the
// projects of the build the project depends on, which no lockfile names.
func (t *gradleTree) addLocked(b *graphBuilder, modules []*lockedModule, declared map[string]bool, in func(conf string) bool) {
	at := map[string][]*lockedModule{}
	index := map[*lockedModule]int{}
	for _, m := range modules {
		confs := map[string]bool{}
		for conf := range m.confs {
			if in(conf) {
				confs[conf] = true
			}
		}
		if len(confs) == 0 {
			continue
		}
		m := &lockedModule{key: m.key, version: m.version, confs: confs, edges: m.edges}
		index[m] = b.node(m.key, m.version)
		b.g.Nodes[index[m]].Direct = b.g.Nodes[index[m]].Direct || declared[m.key]
		at[m.key] = append(at[m.key], m)
	}
	for _, key := range sortedNames(at) {
		for _, m := range at[key] {
			for _, e := range m.edges {
				for _, to := range at[e.key] {
					if shares(m.confs, to.confs) {
						b.require(index[m], index[to], e.spec)
					}
				}
			}
		}
	}
	roots, projects := t.roots(func(kind string) bool {
		return gradleRuntimeKind(kind, t.boot) || slices.ContainsFunc(javaLockConfs, func(c lockConf) bool { return in(c.name) && slices.Contains(c.from, kind) })
	})
	local := func(path string) int {
		i := b.node(path, "")
		b.g.Nodes[i].Local = true
		b.g.Nodes[i].Manifest = t.a.gradleManifest(t.project, path)
		return i
	}
	for _, e := range roots {
		if strings.HasPrefix(e.key, ":") {
			b.g.Nodes[local(e.key)].Direct = true
		}
	}
	for _, path := range sortedNames(projects) {
		for _, e := range projects[path] {
			if strings.HasPrefix(e.key, ":") {
				b.require(local(path), local(e.key), "")
			}
			for _, to := range at[e.key] {
				b.require(local(path), index[to], e.spec)
			}
		}
	}
}

func shares(a, b map[string]bool) bool {
	for conf := range a {
		if b[conf] {
			return true
		}
	}
	return false
}

// addedModules are the modules conf locks that neither roots nor another of its
// modules requires: a plugin adds them, or the project did when it was
// locked.
func addedModules(modules []*lockedModule, conf string, roots []gradleEdge, declared map[string]bool) []gradleEdge {
	required := map[string]bool{}
	for _, e := range roots {
		required[e.key] = true
	}
	for _, m := range modules {
		if m.confs[conf] {
			for _, e := range m.edges {
				required[e.key] = true
			}
		}
	}
	var out []gradleEdge
	for _, m := range modules {
		if m.confs[conf] && !required[m.key] {
			out = append(out, gradleEdge{key: m.key, spec: m.version, added: !declared[m.key]})
		}
	}
	return out
}

// merge adds g's nodes and edges to b's.
func (b *graphBuilder) merge(g ecosystem.Graph) {
	at := make([]int, len(g.Nodes))
	for i, n := range g.Nodes {
		at[i] = b.node(n.Name, n.Version)
		b.g.Nodes[at[i]].Direct = b.g.Nodes[at[i]].Direct || n.Direct
		b.g.Nodes[at[i]].Local = b.g.Nodes[at[i]].Local || n.Local
		b.g.Nodes[at[i]].Manifest = cmp.Or(b.g.Nodes[at[i]].Manifest, n.Manifest)
	}
	for i, n := range g.Nodes {
		for _, e := range n.Requires {
			b.require(at[i], at[e.Node], e.Spec)
		}
	}
}
