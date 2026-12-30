package maven

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A Gradle project's tree without gradle.lockfile is guget's estimate:
// the dependencies its build scripts declare, resolved through the POMs as
// Gradle reads them, with Gradle's conflict rule. Gradle decides the real
// tree by running the build scripts and their plugins, which guget never
// does, so the graph is marked Approximate.
//
// What Gradle does and this follows (Gradle's user guide, "Understanding
// dependency resolution", "Dependency constraints and conflict
// resolution", "Maven POM metadata"):
//   - one version per module (group:artifact): the highest version any
//     edge of the graph asks for, constraints included, unless a strict
//     version or a dependency-management rule forces one
//   - a POM's compile and runtime dependencies are on the runtime
//     classpath; test, provided, system and optional ones are not
//   - a POM's dependencyManagement only fills the versions of its own
//     dependencies; repositories a POM declares are not used
//   - an exclusion removes a module below the dependency that declares it
//     only when every path to the module excludes it
//   - a module published with Gradle Module Metadata (gmm.go) is read from
//     its .module file instead of its POM: the variant that fits the
//     runtime classpath (Android's when the project is an Android one), the
//     module that variant is available at, its dependencies, and its
//     dependency constraints
//   - platform(...), and a dependency asking for a platform, add the
//     platform's managed versions as constraints, which raise a module's
//     version only while the module is in the graph
//
// What it leaves out, which makes it approximate: dependencies and rules
// that plugins and convention plugins add, resolutionStrategy,
// capabilities, component metadata rules, rejected and preferred
// versions, and strict versions below the project's own declarations.

// gradleGraphInput is what Load keeps of a Gradle project for its tree.
type gradleGraphInput struct {
	deps []ecosystem.Dependency
	// projectDeps are the build's own projects this one depends on.
	projectDeps []gradleProjectDep
	// plugins are the ids of the plugins the project applies, with or
	// without a version.
	plugins []string
	// boms are the BOMs dependencyManagement { imports { mavenBom } }
	// names, as group:artifact:version.
	boms []string
	// constraints are the indexes in deps of those in a constraints block,
	// which set a version without bringing the module in.
	constraints map[int]bool
	// platforms are how those of deps that are platforms are declared, by
	// index, and bootBOMs the platforms named by SpringBootPlugin's constant.
	platforms map[int]gradlePlatform
	bootBOMs  []gradlePlatform
	// notApplied are the plugins declared with apply false.
	notApplied map[string]bool
	// given are the script's declarations for other projects.
	given []gradleGiven
	// unread are what else may take part that guget cannot read.
	unread []gradleUnread
	// own is how many of deps, the first ones, the project's scripts declare
	// themselves. The root script's blocks give it the rest.
	own int
	// bare is set for a project without a build script.
	bare bool
}

// gradlePlatform is the configuration a platform is declared in, and whether
// it is an enforcedPlatform, whose versions win over higher ones.
type gradlePlatform struct {
	conf     string
	enforced bool
}

// gradleGiven is a declaration, d, for the projects reach names. It is one of
// deps, or a constraint on them.
type gradleGiven struct {
	deps       []ecosystem.Dependency
	constraint bool
	d          gdecl
	reach      gradleReach
}

// gradleUnread is why guget does not know what is declared in configuration
// conf.
type gradleUnread struct{ conf, why string }

// gradleProjectDep is a project(":path") or projects.x.y dependency.
type gradleProjectDep struct {
	kind string
	// platform is set for platform(project(":x")), and enforced for an
	// enforcedPlatform.
	platform, enforced bool
	// path is the project path (":core:data"), or the type-safe accessor
	// (projects.core.data) for the graph to resolve.
	path, accessor string
}

func (a *Adapter) setGradleInput(ref gradleRef, in *gradleGraphInput) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gradleInputs[ref] = in
}

// gradleInputsOf are the inputs of every project of the build ref belongs
// to, by project path.
func (a *Adapter) gradleInputsOf(build string) map[string]*gradleGraphInput {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]*gradleGraphInput{}
	for ref, in := range a.gradleInputs {
		if ref.dir == build {
			out[ref.path] = in
		}
	}
	return out
}

// gradleRuntimeKind reports whether a dependency declared in configuration
// kind reaches the runtime classpath: of the main source set, or of an
// Android module's release variant (with any product flavor). Spring
// Boot's plugin adds developmentOnly to the runtime classpath.
func gradleRuntimeKind(kind string, boot bool) bool {
	switch kind {
	case "implementation", "api", "runtimeOnly", "compile", "runtime":
		return true
	case "developmentOnly", "testAndDevelopmentOnly":
		return boot
	}
	for _, suffix := range []string{"Implementation", "Api", "RuntimeOnly"} {
		if prefix, ok := strings.CutSuffix(kind, suffix); ok && prefix != "" {
			lower := strings.ToLower(prefix)
			return lower == "release" || strings.HasSuffix(prefix, "Release")
		}
	}
	return false
}

// gradleAPIKind reports whether a dependency declared in configuration kind of
// a project is on the compile classpath of the projects that use it.
func gradleAPIKind(kind string) bool {
	return kind == "api" || kind == "compileOnlyApi" || kind == "compile" || strings.HasSuffix(kind, "Api") && gradleRuntimeKind(kind, false)
}

// managedKind is the kind of a version the dependency-management plugin sets:
// dependencyManagement { dependencies { dependency "g:a:v" } }.
const managedKind = "dependency"

// cutVersion splits group:artifact:version.
func cutVersion(coord string) (name, version string, ok bool) {
	i := strings.LastIndex(coord, ":")
	if i < 0 {
		return "", "", false
	}
	return coord[:i], coord[i+1:], true
}

// projectAccessor is the type-safe accessor Gradle generates for a
// project path: ":core:data-sync" is projects.core.dataSync.
func projectAccessor(path string) string {
	parts := []string{"projects"}
	for _, seg := range strings.Split(strings.TrimPrefix(path, ":"), ":") {
		var sb strings.Builder
		upper := false
		for i, r := range seg {
			switch {
			case r == '-' || r == '_' || r == '.':
				upper = i > 0
			case upper:
				sb.WriteString(strings.ToUpper(string(r)))
				upper = false
			default:
				sb.WriteRune(r)
			}
		}
		parts = append(parts, sb.String())
	}
	return strings.Join(parts, ".")
}

// projectDeps lists the project dependencies the script declares in its
// dependencies blocks, of the statements takes picks: project(":x"),
// project(path: ":x"), and projects.x.y, also inside platform(...).
func (s *script) projectDeps(takes func(at int) bool) []gradleProjectDep {
	var out []gradleProjectDep
	for i, t := range s.toks {
		if t.kind != tIdent || !s.statementStart(i) || !s.inBlock(i, "dependencies") || excludedConfs[t.text] || !takes(i) {
			continue
		}
		j := i + 1
		if s.isPunct(j, "(") {
			j = s.skipNL(j + 1)
		}
		dep := gradleProjectDep{kind: t.text}
		if (s.isIdent(j, "platform") || s.isIdent(j, "enforcedPlatform")) && s.isPunct(j+1, "(") {
			dep.platform, dep.enforced = true, s.isIdent(j, "enforcedPlatform")
			j = s.skipNL(j + 2)
		}
		switch {
		case s.isIdent(j, "project") && s.isPunct(j+1, "("):
			k := j + 2
			if s.isIdent(k, "path") && (s.isPunct(k+1, ":") || s.isPunct(k+1, "=")) {
				k += 2
			}
			if s.isStr(k) && !s.toks[k].interp && strings.HasPrefix(s.toks[k].text, ":") {
				dep.path = s.toks[k].text
				out = append(out, dep)
			}
		case s.isIdent(j, "projects") && s.isPunct(j+1, "."):
			chain, _ := s.identChain(j)
			dep.accessor = chain
			out = append(out, dep)
		}
	}
	return out
}

// appliedPlugins lists the ids of the plugins the script applies by id:
// in its plugins block, with or without a version, and with apply plugin:.
// Catalog aliases are left to the declarations Load reads.
func (s *script) appliedPlugins() []string { return s.pluginsWhere(func(int) bool { return true }) }

// pluginsWhere are the appliedPlugins of the statements takes picks.
func (s *script) pluginsWhere(takes func(at int) bool) []string {
	var out []string
	for i, t := range s.toks {
		if t.kind != tIdent || !s.statementStart(i) || !takes(i) {
			continue
		}
		switch {
		case s.inBlock(i, "plugins") && (t.text == "id" || t.text == "kotlin"):
			j := i + 1
			if s.isPunct(j, "(") {
				j++
			}
			if !s.isStr(j) || s.toks[j].interp {
				continue
			}
			id := s.toks[j].text
			if t.text == "kotlin" {
				id = "org.jetbrains.kotlin." + id
			}
			out = append(out, id)
		case t.text == "apply" && s.isIdent(i+1, "plugin") && (s.isPunct(i+2, ":") || s.isPunct(i+2, "=")) && s.isStr(i+3):
			out = append(out, s.toks[i+3].text)
		}
	}
	return out
}

// mavenBoms lists the BOMs the dependency-management plugin imports:
// mavenBom "g:a:v" or mavenBom("g:a:${v}") in dependencyManagement {
// imports { } }, the version looked up as a declaration's is, of the
// statements takes picks.
func (a *Adapter) mavenBoms(b *gradleBuild, gp *gradleProject, s *script, takes func(at int) bool) []string {
	var out []string
	for i, t := range s.toks {
		if t.kind != tIdent || t.text != "mavenBom" || !s.inBlock(i, "imports") || !s.underBlock(i, "dependencyManagement") || !takes(i) {
			continue
		}
		j := i + 1
		if s.isPunct(j, "(") {
			j++
		}
		if !s.isStr(j) {
			continue
		}
		d, ok := s.coordinate(s.toks[j])
		if !ok {
			continue
		}
		version := d.ver.text
		if d.ver.ref != "" {
			version, _, _, _ = a.resolveGradleRef(b, gp, s, d.ver.ref)
		} else if !d.ver.literal {
			continue
		}
		if version != "" {
			out = append(out, d.name+":"+version)
		}
	}
	return out
}

// gradleResolver estimates one Gradle project's runtime tree.
type gradleResolver struct {
	a       *Adapter
	r       *mavenResolver
	project ecosystem.Project
	// android is set for an Android project, whose classpath takes a
	// library's Android variant.
	android bool
	// api is set for a compile classpath, which has only what a library's
	// users compile against.
	api bool
	// constraints is set to draw a line in the graph also from what
	// constrains a module, when the module is in it.
	constraints bool
	// forced are versions nothing else can move: strict declarations and
	// the dependency-management plugin's BOMs. managedExcl are the
	// exclusions those BOMs give a module, which apply below it wherever it
	// is.
	forced      map[string]string
	managedExcl map[string][]exclusion
	// forcedBy names what forces a version of forced, when it is not a
	// declaration.
	forcedBy map[string]string
	// enforcedBy are the enforced platforms that set a version in the graph
	// resolved last, by module.
	enforcedBy map[string]string
	// locked are the versions of the configuration being resolved in an
	// outdated gradle.lockfile, which stay while the declarations allow it.
	locked map[string]string

	mu sync.Mutex
	// failed are the lookups that failed, by group:artifact.
	failed map[string]error
	deps   map[string]moduleEdges // by group:artifact:version, and platform
	repos  map[string][]string    // by group:artifact
}

// gradleEdge is one dependency a module or project asks for, or one
// version a constraint puts on a module.
type gradleEdge struct {
	key  string // group:artifact, or a project path
	spec string // the version asked for
	excl []exclusion
	// platform is set for a dependency on a platform, whose constraints
	// apply instead of its dependencies.
	platform bool
	// enforced is set for an enforced platform, whose versions win.
	enforced bool
	// constraint is set for a constraint the project itself declares, and
	// added for a dependency its plugins add.
	constraint, added bool
	// ask is the version to choose by when that is not spec: what an
	// outdated lockfile has for a module that has not moved.
	ask string
}

// moduleEdges are what one module version brings into the graph.
type moduleEdges struct {
	deps, constraints []gradleEdge
}

// reposOf are the repositories Gradle asks for module key, its content
// filters applied.
func (gr *gradleResolver) reposOf(key string) []string {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	repos, ok := gr.repos[key]
	if !ok {
		repos = gr.a.reposFor(ecosystem.Dependency{Name: key, Kind: "implementation"}, gr.project, false)
		gr.repos[key] = repos
	}
	return repos
}

// moduleDeps are the dependencies and constraints module key at version
// puts on the runtime classpath, as a library or, with platform, as a
// platform: from its Gradle Module Metadata when it has some, else from
// its POM. A module that cannot be found or read brings none, as a failed
// module has none in Gradle's report, and is noted in failed.
func (gr *gradleResolver) moduleDeps(ctx context.Context, key, version string, platform bool) (moduleEdges, error) {
	id := key + ":" + version
	if platform {
		id += ":platform"
	}
	if gr.api {
		id += ":api"
	}
	gr.mu.Lock()
	out, done := gr.deps[id]
	gr.mu.Unlock()
	if done {
		return out, nil
	}
	group, artifact, _ := strings.Cut(key, ":")
	g := gav{group, artifact, version}
	repos := gr.reposOf(key)
	if f := gr.moduleMetadata(ctx, repos, g); f != nil {
		if v := (gmmConsumer{android: gr.android, platform: platform, api: gr.api}).variant(f); v != nil {
			out = gmmEdges(v)
		}
	} else if err := ctx.Err(); err != nil {
		return out, err
	} else {
		m, err := gr.r.effective(ctx, g, repos, map[string]bool{})
		switch {
		case err == nil:
			out = pomEdges(m, platform, gr.api)
		case ctx.Err() != nil:
			return out, ctx.Err()
		case !errors.Is(err, errBadPOM):
			gr.mu.Lock()
			gr.failed[key] = err
			gr.mu.Unlock()
		}
	}
	gr.mu.Lock()
	gr.deps[id] = out
	gr.mu.Unlock()
	return out, nil
}

// gmmEdges are what variant v brings: the module it is available at, or
// its dependencies and constraints.
func gmmEdges(v *gmmVariant) moduleEdges {
	var out moduleEdges
	if at := v.AvailableAt; at != nil {
		out.deps = append(out.deps, gradleEdge{key: at.Group + ":" + at.Module, spec: at.Version})
		return out
	}
	for _, d := range v.Deps {
		e := gradleEdge{key: d.Group + ":" + d.Module, spec: d.spec()}
		for _, x := range d.Excludes {
			e.excl = append(e.excl, exclusion{group: x.Group, artifact: x.Module})
		}
		switch attr(d.Attributes, "org.gradle.category") {
		case "platform", "enforced-platform":
			e.platform = true
			e.enforced = attr(d.Attributes, "org.gradle.category") == "enforced-platform"
		}
		out.deps = append(out.deps, e)
	}
	for _, d := range v.Constraints {
		if spec := d.spec(); spec != "" {
			out.constraints = append(out.constraints, gradleEdge{key: d.Group + ":" + d.Module, spec: spec})
		}
	}
	return out
}

// pomEdges are what POM model m brings to the runtime classpath: its
// compile and runtime dependencies, or with api to a compile classpath,
// which has no runtime ones. As a platform, the versions it manages are
// constraints.
func pomEdges(m *model, platform, api bool) moduleEdges {
	var out moduleEdges
	for _, d := range m.deps {
		switch d.scope {
		case "", "compile":
		case "runtime":
			if api {
				continue
			}
		default:
			continue
		}
		if strings.EqualFold(strings.TrimSpace(d.optional), "true") || d.version == "" || d.typ == "pom" {
			continue
		}
		out.deps = append(out.deps, gradleEdge{key: d.group + ":" + d.artifact, spec: d.version, excl: d.exclusions})
	}
	if platform {
		for _, d := range m.managed {
			if d.version != "" && d.scope != "import" {
				out.constraints = append(out.constraints, gradleEdge{key: d.group + ":" + d.artifact, spec: d.version})
			}
		}
	}
	return out
}

// versionFor turns one requested version into a concrete one: a plain
// version as it is; a range, prefix (1.+), or latest.* selector as the
// highest version the module's repositories list that it accepts.
func (gr *gradleResolver) versionFor(ctx context.Context, key, spec string) string {
	spec = strings.TrimSuffix(strings.TrimSpace(spec), "!!")
	if strict, _, ok := strings.Cut(spec, "!!"); ok {
		spec = strict
	}
	if isPlainVersion(spec) || spec == "" {
		return spec
	}
	group, artifact, _ := strings.Cut(key, ":")
	repos := gr.reposOf(key)
	latest := strings.HasPrefix(strings.ToLower(spec), "latest.") || spec == "+"
	if v := gr.locked[key]; v != "" {
		if ok, _ := (Versioning{}).Matches(spec, v); ok || latest {
			return v
		}
	}
	best := ""
	for _, repo := range repos {
		versions, found, err := gr.a.metadata(ctx, repo, group, artifact, gr.a.credIn(gr.r.creds, repo))
		if err != nil || !found {
			continue
		}
		for _, v := range versions {
			ok := false
			switch {
			case latest:
				ok = isPlainVersion(v) && (strings.EqualFold(spec, "latest.integration") || !strings.HasSuffix(v, "-SNAPSHOT"))
			default:
				ok, _ = (Versioning{}).Matches(spec, v)
			}
			if ok && (best == "" || compareVersions(v, best) > 0) {
				best = v
			}
		}
	}
	return best
}

// choose is the version Gradle selects among the versions asked for and
// the constraints on a module: the forced one, else the highest. When no
// repository answers for a range or a dynamic version, the version is the
// first one asked for, as written, so that the tree still shows it.
func (gr *gradleResolver) choose(ctx context.Context, key string, specs, constraints []string) string {
	if v, ok := gr.forced[key]; ok {
		return v
	}
	best, written := "", ""
	for _, spec := range append(slices.Clone(specs), constraints...) {
		if written == "" {
			written = strings.TrimSpace(spec)
		}
		v := gr.versionFor(ctx, key, spec)
		if v != "" && (best == "" || compareVersions(v, best) > 0) {
			best = v
		}
	}
	if v := gr.locked[key]; v != "" && (best == "" || compareVersions(v, best) > 0) {
		if !slices.ContainsFunc(append(slices.Clone(specs), constraints...), func(spec string) bool { return rulesOut(spec, v) }) {
			return v
		}
	}
	if best == "" {
		return written
	}
	return best
}

// rulesOut reports whether spec, a range or a dynamic version, does not
// take version.
func rulesOut(spec, version string) bool {
	ok, known := (Versioning{}).Matches(spec, version)
	return known && !ok && !isPlainVersion(strings.TrimSpace(spec))
}

// resolvedEdge is an edge of the graph being resolved; from is "" for the
// project itself.
type resolvedEdge struct {
	from, to, spec string
	added          bool
}

// maxGradleRounds bounds the passes that repeat while a selection moves.
const maxGradleRounds = 32

// resolve estimates the graph from the root edges, from "" (the project)
// or from one of the build's projects, which are keyed by path and listed
// in projects with their own edges. It repeats, as Gradle's conflict
// resolution does, until no module's selected version moves: a module
// moved to another version asks for that version's dependencies, and
// what only the old version asked for, constraints included, leaves the
// graph.
func (gr *gradleResolver) resolve(ctx context.Context, roots []gradleEdge, projects map[string][]gradleEdge) (ecosystem.Graph, error) {
	selected := map[string]string{}
	var order []string
	var edges, constrained []resolvedEdge
	choose := func(key string, specs, constraints []string, enforced map[string]string) string {
		if v := enforced[key]; v != "" && gr.forced[key] == "" {
			return v
		}
		return gr.choose(ctx, key, specs, constraints)
	}
	for range maxGradleRounds {
		specs := map[string][]string{}
		constraints := map[string][]string{}
		enforced := map[string]string{} // by enforced platforms
		gr.enforcedBy = map[string]string{}
		constrained = nil
		type node struct {
			key                string
			platform, enforced bool
		}
		excl := map[node][]exclusion{}
		reached := map[string]bool{}
		order, edges = nil, nil
		seenEdge := map[resolvedEdge]bool{}
		type item struct {
			node
			excl []exclusion
		}
		var frontier []item
		visit := func(from string, fromExcl []exclusion, e gradleEdge) {
			group, artifact, _ := strings.Cut(e.key, ":")
			if slices.ContainsFunc(fromExcl, func(x exclusion) bool { return x.matches(group, artifact) }) {
				return
			}
			re := resolvedEdge{from, e.key, e.spec, e.added}
			if !seenEdge[re] {
				seenEdge[re] = true
				edges = append(edges, re)
				specs[e.key] = append(specs[e.key], cmp.Or(e.ask, e.spec))
			}
			if !reached[e.key] {
				reached[e.key] = true
				order = append(order, e.key)
			}
			below := append(slices.Clone(fromExcl), e.excl...)
			below = append(below, gr.managedExcl[e.key]...)
			n := node{e.key, e.platform, e.enforced}
			old, ok := excl[n]
			if !ok {
				excl[n] = below
				frontier = append(frontier, item{n, below})
				return
			}
			// A path with fewer exclusions lets more through.
			kept := slices.DeleteFunc(slices.Clone(old), func(x exclusion) bool { return !slices.Contains(below, x) })
			if len(kept) < len(old) {
				excl[n] = kept
				frontier = append(frontier, item{n, kept})
			}
		}
		for _, e := range roots {
			if e.constraint {
				constraints[e.key] = append(constraints[e.key], e.spec)
			} else {
				visit("", nil, e)
			}
		}
		for len(frontier) > 0 {
			batch := frontier
			frontier = nil
			// Projects expand from their declarations; modules from their
			// metadata, fetched together.
			found := make([]moduleEdges, len(batch))
			errs := make([]error, len(batch))
			used := make([]string, len(batch))
			var wg sync.WaitGroup
			sem := make(chan struct{}, maxModelFetches)
			for i, it := range batch {
				if strings.HasPrefix(it.key, ":") {
					for _, e := range projects[it.key] {
						switch {
						case e.constraint:
							found[i].constraints = append(found[i].constraints, e)
						case !it.platform || e.platform:
							found[i].deps = append(found[i].deps, e)
						}
					}
					continue
				}
				v, ok := selected[it.key]
				if !ok {
					v = choose(it.key, specs[it.key], constraints[it.key], enforced)
				}
				if !isPlainVersion(v) {
					continue // a version no repository resolved
				}
				used[i] = v
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					found[i], errs[i] = gr.moduleDeps(ctx, it.key, v, it.platform)
				}()
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				return ecosystem.Graph{}, err
			}
			for i, it := range batch {
				for _, c := range found[i].constraints {
					constrained = append(constrained, resolvedEdge{from: it.key, to: c.key, spec: c.spec})
				}
				if used[i] != "" && used[i] == gr.locked[it.key] {
					// It is as locked, so what it brings in is what the
					// lockfile has, whatever rules led to that.
					for _, e := range found[i].deps {
						if e.ask = gr.locked[e.key]; e.ask != "" {
							visit(it.key, it.excl, e)
						}
					}
					continue
				}
				for _, c := range found[i].constraints {
					constraints[c.key] = append(constraints[c.key], c.spec)
					if it.enforced && isPlainVersion(c.spec) && (enforced[c.key] == "" || compareVersions(c.spec, enforced[c.key]) > 0) {
						enforced[c.key], gr.enforcedBy[c.key] = c.spec, it.key
					}
				}
				for _, e := range found[i].deps {
					visit(it.key, it.excl, e)
				}
			}
		}
		next := map[string]string{}
		for _, key := range order {
			if !strings.HasPrefix(key, ":") {
				next[key] = choose(key, specs[key], constraints[key], enforced)
			}
		}
		stable := len(next) == len(selected)
		for key, v := range next {
			stable = stable && selected[key] == v
		}
		selected = next
		if stable {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return ecosystem.Graph{}, err
	}
	b := newGraphBuilder()
	index := map[string]int{}
	for _, key := range order {
		if strings.HasPrefix(key, ":") {
			index[key] = b.node(key, "")
			b.g.Nodes[index[key]].Local = true
			b.g.Nodes[index[key]].Manifest = gr.a.gradleManifest(gr.project, key)
			continue
		}
		if v := selected[key]; v != "" {
			index[key] = b.node(key, v)
		}
	}
	for _, e := range edges {
		to, ok := index[e.to]
		if !ok {
			continue
		}
		if e.from == "" {
			b.g.Nodes[to].Direct = b.g.Nodes[to].Direct || !e.added
			continue
		}
		if from, ok := index[e.from]; ok {
			b.require(from, to, e.spec)
		}
	}
	if gr.constraints {
		gr.drawConstraints(b, index, constrained)
	}
	return b.g, nil
}

// drawConstraints adds the constraints between nodes of b as requirements,
// where they ask for more than what is there, and what forces a version.
func (gr *gradleResolver) drawConstraints(b *graphBuilder, index map[string]int, constrained []resolvedEdge) {
	for key, by := range gr.forcedBy {
		if to, ok := index[key]; ok {
			name, version, bom := cutVersion(by)
			if !bom {
				name = by
			}
			from := b.node(name, version)
			if !bom {
				b.g.Nodes[from].Local, b.g.Nodes[from].Manifest = true, gr.project.Manifest
			}
			b.require(from, to, gr.forced[key])
		}
	}
	for _, c := range constrained {
		from, ok := index[c.from]
		to, brought := index[c.to]
		if !ok || !brought {
			continue
		}
		at := slices.IndexFunc(b.g.Nodes[from].Requires, func(e ecosystem.Edge) bool { return e.Node == to })
		if at < 0 {
			b.require(from, to, c.spec)
		} else if e := &b.g.Nodes[from].Requires[at]; isPlainVersion(c.spec) && (e.Spec == "" || isPlainVersion(e.Spec) && compareVersions(c.spec, e.Spec) > 0) {
			e.Spec = c.spec
		}
	}
}

// gradleTree is what the trees of one Gradle project resolve from.
type gradleTree struct {
	*gradleResolver
	self *gradleGraphInput
	// inputs are the build's projects by path, and accessors their paths by
	// type-safe accessor.
	inputs    map[string]*gradleGraphInput
	accessors map[string]string
	// boot is set for Spring Boot's plugin, and stdlib is what Kotlin's
	// plugins add.
	boot   bool
	stdlib []ecosystem.Dependency
	// boms are the BOMs the dependency-management plugin applies. managed is
	// set when a project applies that plugin, and bootBOM is Spring Boot's
	// own BOM at the version of its plugin.
	boms    []string
	managed bool
	bootBOM string
}

func (a *Adapter) newGradleTree(project ecosystem.Project) *gradleTree {
	ref := a.gradleTarget(project)
	t := &gradleTree{inputs: a.gradleInputsOf(ref.dir), accessors: map[string]string{}, gradleResolver: &gradleResolver{
		a: a, r: a.newMavenResolver(project), project: project, failed: map[string]error{},
		forced: map[string]string{}, forcedBy: map[string]string{}, managedExcl: map[string][]exclusion{}, deps: map[string]moduleEdges{}, repos: map[string][]string{},
	}}
	if t.self = t.inputs[ref.path]; t.self == nil {
		t.self = &gradleGraphInput{deps: project.Dependencies}
	}
	for path := range t.inputs {
		t.accessors[projectAccessor(path)] = path
	}
	// Plugins and their versions, from the project, then the root project
	// and settings, where a build commonly declares them with apply false.
	applied := map[string]bool{}
	for _, id := range t.self.plugins {
		applied[id] = true
	}
	pluginVersion := map[string]string{}
	for _, in := range []*gradleGraphInput{t.self, t.inputs[":"]} {
		if in == nil {
			continue
		}
		for _, d := range in.deps {
			if d.Kind != "plugin" {
				continue
			}
			if in == t.self && !in.notApplied[d.Name] {
				applied[d.Name] = true
			}
			if _, ok := pluginVersion[d.Name]; !ok && isPlainVersion(d.EffectiveSpec) {
				pluginVersion[d.Name] = d.EffectiveSpec
			}
		}
	}
	t.boot = applied["org.springframework.boot"]
	for id := range applied {
		t.android = t.android || strings.Contains(id, "android")
	}
	for _, d := range t.self.deps {
		t.android = t.android || strings.HasPrefix(d.Name, "androidx.")
	}
	// The dependency-management plugin manages every module, direct or
	// not, as Maven's dependencyManagement does: Spring Boot's BOM when
	// Spring Boot's plugin is applied, and the BOMs it imports.
	t.managed = applied["io.spring.dependency-management"]
	if v := pluginVersion["org.springframework.boot"]; v != "" {
		t.bootBOM = "org.springframework.boot:spring-boot-dependencies:" + v
	}
	if t.managed {
		if t.boot && t.bootBOM != "" {
			t.boms = append(t.boms, t.bootBOM)
		}
		t.boms = append(t.boms, t.self.boms...)
	}
	// Kotlin's plugins add the standard library at the plugin's version.
	for _, id := range []string{"org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.android"} {
		if v := pluginVersion[id]; applied[id] && v != "" {
			t.stdlib = append(t.stdlib, ecosystem.Dependency{Name: "org.jetbrains.kotlin:kotlin-stdlib", Kind: "implementation", EffectiveSpec: v})
			break
		}
	}
	return t
}

// manage reads the BOMs that decide versions for the whole project. What
// an outdated lockfile has was decided by them already.
func (t *gradleTree) manage(ctx context.Context) {
	if t.managed {
		for _, d := range t.self.deps {
			// dependencyManagement { dependencies { dependency "g:a:v" } }
			if _, ok := t.forced[d.Name]; d.Kind == managedKind && !ok && t.locked[d.Name] == "" && isPlainVersion(d.EffectiveSpec) {
				t.forced[d.Name], t.forcedBy[d.Name] = d.EffectiveSpec, "dependencyManagement"
			}
		}
	}
	for _, coord := range t.boms {
		for _, d := range t.bomManaged(ctx, coord) {
			key := d.group + ":" + d.artifact
			if _, ok := t.forced[key]; !ok && t.locked[key] == "" {
				t.forced[key], t.forcedBy[key] = d.version, coord
				t.managedExcl[key] = d.exclusions
			}
		}
	}
}

// roots are what the project declares in the configurations wants names,
// and the same for each project of the build that this brings in, whose
// runtime classpath it is.
func (t *gradleTree) roots(wants func(kind string) bool) (roots []gradleEdge, projects map[string][]gradleEdge) {
	projects = map[string][]gradleEdge{}
	linked := func(kind string) bool { return gradleRuntimeKind(kind, t.boot) }
	if t.api {
		linked = gradleAPIKind
	}
	var declared func(in *gradleGraphInput, extra []ecosystem.Dependency, wants func(string) bool) []gradleEdge
	expand := func(path string) {
		if _, ok := projects[path]; ok {
			return
		}
		projects[path] = nil // against cycles
		if in := t.inputs[path]; in != nil {
			projects[path] = declared(in, nil, linked)
		}
	}
	declared = func(in *gradleGraphInput, extra []ecosystem.Dependency, wants func(string) bool) []gradleEdge {
		var out []gradleEdge
		for i, d := range append(slices.Clone(in.deps), extra...) {
			switch {
			case d.Kind == "platform":
				// The platform shows in the tree; its constraints do not.
				if p := in.platforms[i]; p.conf == "" || wants(p.conf) {
					if p.enforced && isPlainVersion(d.EffectiveSpec) {
						t.forced[d.Name] = d.EffectiveSpec
					}
					out = append(out, gradleEdge{key: d.Name, spec: d.EffectiveSpec, platform: true, enforced: p.enforced})
				}
			case in.constraints[i]:
				if wants(d.Kind) {
					out = append(out, gradleEdge{key: d.Name, spec: d.EffectiveSpec, constraint: true})
				}
			case wants(d.Kind):
				if in == t.self && t.managed && i < len(in.deps) && isPlainVersion(d.EffectiveSpec) {
					// The dependency-management plugin lets the project's own
					// declaration decide.
					t.forced[d.Name] = d.EffectiveSpec
					delete(t.forcedBy, d.Name)
				}
				if v, ok := pinnedVersion(d.EffectiveSpec); ok && d.Pinned {
					t.forced[d.Name] = v
					delete(t.forcedBy, d.Name)
				}
				out = append(out, gradleEdge{key: d.Name, spec: d.EffectiveSpec})
			}
		}
		for _, p := range in.bootBOMs {
			if name, version, ok := cutVersion(t.bootBOM); ok && wants(p.conf) {
				out = append(out, gradleEdge{key: name, spec: version, platform: true, enforced: p.enforced})
			}
		}
		for _, pd := range in.projectDeps {
			path := pd.path
			if path == "" {
				path = t.accessors[pd.accessor]
			}
			if path == "" || !wants(pd.kind) {
				continue
			}
			out = append(out, gradleEdge{key: path, platform: pd.platform, enforced: pd.enforced})
			expand(path)
		}
		return out
	}
	return declared(t.self, t.stdlib, wants), projects
}

// finish completes g: Incomplete says which modules could not be read, and
// err is set when none the project declares could.
func finish(g *ecosystem.Graph, failed map[string]error) error {
	direct, read := false, false
	var first error
	for _, n := range g.Nodes {
		if !n.Direct || n.Local {
			continue
		}
		direct = true
		if err := failed[n.Name]; err == nil {
			read = true
		} else if first == nil {
			first = fmt.Errorf("%s: %w", n.Name, err)
		}
	}
	if direct && !read {
		return fmt.Errorf("couldn't resolve the dependency tree: %w", first)
	}
	g.Incomplete = ecosystem.Incompletion(failed)
	return nil
}

// gradleGraph estimates project's runtime tree (see the top of the file).
func (a *Adapter) gradleGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	t := a.newGradleTree(project)
	t.manage(ctx)
	roots, projects := t.roots(func(kind string) bool { return gradleRuntimeKind(kind, t.boot) })
	g, err := t.resolve(ctx, roots, projects)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't resolve the dependency tree: %w", err)
	}
	if err := finish(&g, t.failed); err != nil {
		return ecosystem.Graph{}, err
	}
	g.From = filepath.Base(project.Manifest) + " and POM files"
	g.Approximate = true
	return g, nil
}

// bomManaged are the dependencies a BOM manages with a version, the first
// for each module; none when it cannot be read.
func (gr *gradleResolver) bomManaged(ctx context.Context, coord string) []modelDep {
	parts := strings.Split(coord, ":")
	if len(parts) != 3 {
		return nil
	}
	m, err := gr.r.effective(ctx, gav{parts[0], parts[1], parts[2]}, gr.reposOf(parts[0]+":"+parts[1]), map[string]bool{})
	if err != nil {
		return nil
	}
	var out []modelDep
	seen := map[string]bool{}
	for _, d := range m.managed {
		key := d.group + ":" + d.artifact
		if !seen[key] && d.version != "" {
			seen[key] = true
			out = append(out, d)
		}
	}
	return out
}
