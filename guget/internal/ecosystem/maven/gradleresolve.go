package maven

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// The lock writer resolves each locked configuration of a Java project as
// Gradle's dependency resolution does when it updates locks
// (--update-locks): the declared dependencies and constraints of the
// configurations it extends, and every entry its lock keeps (all but the
// modules being updated) as a plain required version. One version per
// module: the selectors on it, from every dependency and constraint of
// the graph, are taken in Gradle's order (locked first, then exact
// versions highest first, then dynamic ones), each dynamic one reusing a
// version already chosen when it may (Gradle's SelectorStateResolver),
// and the highest version wins. A module moved to another version brings
// that version's dependencies instead; the graph is walked again until no
// selection moves. Metadata is read as Gradle reads it: Gradle Module
// Metadata when the POM says it was published with it (its variants
// matched by Gradle's Java attribute rules), else the POM, whose compile
// scope is the API and compile and runtime scopes the runtime, and whose
// dependencyManagement is a platform's constraints. What Gradle would do
// that the writer does not model is refused (lockRefusal), never guessed.

// lockConf is one configuration the java and java-library plugins create
// and lock: the declaring configurations it resolves, and the attributes
// it asks of a library's variants.
type lockConf struct {
	name  string
	from  []string
	usage string // java-api or java-runtime
	elems string // classes or jar
	jvm   bool   // asks for org.gradle.jvm.version
}

var javaLockConfs = []lockConf{
	{"annotationProcessor", []string{"annotationProcessor"}, "java-runtime", "jar", false},
	{"compileClasspath", []string{"compileOnly", "compileOnlyApi", "implementation", "api"}, "java-api", "classes", true},
	{"runtimeClasspath", []string{"implementation", "api", "runtimeOnly"}, "java-runtime", "jar", true},
	{"testAnnotationProcessor", []string{"testAnnotationProcessor"}, "java-runtime", "jar", false},
	{"testCompileClasspath", []string{"testCompileOnly", "testImplementation", "implementation", "api", "compileOnlyApi"}, "java-api", "classes", true},
	{"testRuntimeClasspath", []string{"testImplementation", "implementation", "api", "testRuntimeOnly", "runtimeOnly"}, "java-runtime", "jar", true},
}

// declaringConfs are the configurations a Java build declares
// dependencies in that the lock writer resolves.
var declaringConfs = map[string]bool{
	"implementation": true, "api": true, "compileOnly": true, "compileOnlyApi": true, "runtimeOnly": true,
	"testImplementation": true, "testCompileOnly": true, "testRuntimeOnly": true,
	"annotationProcessor": true, "testAnnotationProcessor": true,
}

func lockConfNamed(name string) (lockConf, bool) {
	for _, c := range javaLockConfs {
		if c.name == name {
			return c, true
		}
	}
	return lockConf{}, false
}

// lockEdge is one dependency or constraint on a module.
type lockEdge struct {
	key        string // group:artifact
	sel        gradleSelector
	excl       []exclusion
	platform   bool // asks for the module's platform variant
	constraint bool
	fromLock   bool
}

// lockResolver resolves the configurations of one Gradle project.
type lockResolver struct {
	a       *Adapter
	project ecosystem.Project
	r       *mavenResolver // in gradle mode
	// jvm is the Java version the build compiles for, 0 when unknown;
	// minJVM is the lowest Java its Gradle runs on, which an unknown one
	// is at least.
	jvm, minJVM int

	mu       sync.Mutex
	repos    map[string][]string
	meta     map[string]*lockMeta
	listings map[string]*lockListing
}

type lockMeta struct {
	once sync.Once
	gmm  *gmmFile
	pom  *model
	err  error
}

type lockListing struct {
	once     sync.Once
	versions []string
	err      error
}

func (a *Adapter) newLockResolver(project ecosystem.Project, jvm, minJVM int) *lockResolver {
	r := a.newMavenResolver(project)
	r.gradle = true
	r.act = &activationContext{env: func(string) string { return "" }}
	return &lockResolver{a: a, project: project, r: r, jvm: jvm, minJVM: minJVM,
		repos: map[string][]string{}, meta: map[string]*lockMeta{}, listings: map[string]*lockListing{}}
}

func (lr *lockResolver) reposOf(key string) []string {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	repos, ok := lr.repos[key]
	if !ok {
		repos = lr.a.reposFor(ecosystem.Dependency{Name: key, Kind: "implementation"}, lr.project, false)
		lr.repos[key] = repos
	}
	return repos
}

// metadata is what Gradle reads of key at version: its Gradle Module
// Metadata when its POM carries the marker and the file is there, else
// its POM in Gradle's reading.
func (lr *lockResolver) metadata(ctx context.Context, key, version string) (*lockMeta, error) {
	id := key + ":" + version
	lr.mu.Lock()
	m := lr.meta[id]
	if m == nil {
		m = &lockMeta{}
		lr.meta[id] = m
	}
	lr.mu.Unlock()
	m.once.Do(func() {
		group, artifact, _ := strings.Cut(key, ":")
		repos := lr.reposOf(key)
		if len(repos) == 0 {
			m.err = refuse("no repository is declared for %s", key)
			return
		}
		if strings.HasSuffix(version, "-SNAPSHOT") {
			m.err = refuse("%s is a snapshot", id)
			return
		}
		p, repo, err := lr.a.getPOM(ctx, repos, lr.r.creds, group, artifact, version)
		switch {
		case err != nil:
			m.err = fmt.Errorf("%s: %w", id, err)
			return
		case p == nil:
			m.err = refuse("%s is in none of the repositories", id)
			return
		}
		if strings.Contains(string(p.data), gmmMarker) {
			f, err := lr.a.moduleFile(ctx, repo, lr.a.credIn(lr.r.creds, repo), gav{group, artifact, version})
			if err != nil {
				m.err = fmt.Errorf("%s: %w", id, err)
				return
			}
			if f != nil {
				m.gmm = f
				return
			}
		}
		m.pom, m.err = lr.r.effective(ctx, gav{group, artifact, version}, repos, map[string]bool{})
		if m.err != nil {
			if _, ok := refusalOf(m.err); !ok && ctx.Err() == nil {
				m.err = fmt.Errorf("%s: %w", id, m.err)
			}
		}
	})
	if m.err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return m, m.err
}

// listing is every version key's repositories list, in order, each once.
// Gradle looks in every repository for a dynamic version and takes the
// highest.
func (lr *lockResolver) listing(ctx context.Context, key string) ([]string, error) {
	lr.mu.Lock()
	l := lr.listings[key]
	if l == nil {
		l = &lockListing{}
		lr.listings[key] = l
	}
	lr.mu.Unlock()
	l.once.Do(func() {
		group, artifact, _ := strings.Cut(key, ":")
		for _, repo := range lr.reposOf(key) {
			versions, _, err := lr.a.metadata(ctx, repo, group, artifact, lr.a.credIn(lr.r.creds, repo))
			if err != nil {
				l.err = fmt.Errorf("%s: %w", key, err)
				return
			}
			for _, v := range versions {
				if !slices.Contains(l.versions, v) {
					l.versions = append(l.versions, v)
				}
			}
		}
	})
	return l.versions, l.err
}

// resolveSelector is the version one selector asks for on its own: an
// exact version as written; a dynamic one as the highest listed version
// it takes (for latest.release, the highest release).
func (lr *lockResolver) resolveSelector(ctx context.Context, key string, sel gradleSelector) (string, error) {
	if !sel.dynamic() {
		return sel.text, nil
	}
	versions, err := lr.listing(ctx, key)
	if err != nil {
		return "", err
	}
	sorted := slices.Clone(versions)
	slices.SortStableFunc(sorted, func(a, b string) int { return gradleCompare(b, a) })
	for _, v := range sorted {
		if !sel.accepts(v) {
			continue
		}
		if sel.kind == selLatest && sel.latest == "release" {
			release, err := lr.isRelease(ctx, key, v)
			if err != nil {
				return "", err
			}
			if !release {
				continue
			}
		}
		return v, nil
	}
	return "", refuse("no version of %s matches %s", key, sel.text)
}

// isRelease reports whether key at version has the status release:
// Gradle gives a POM's module release unless it is a snapshot, and a
// module with Gradle Module Metadata the status it declares.
func (lr *lockResolver) isRelease(ctx context.Context, key, version string) (bool, error) {
	if strings.HasSuffix(version, "-SNAPSHOT") {
		return false, nil
	}
	m, err := lr.metadata(ctx, key, version)
	if err != nil {
		return false, err
	}
	if m.gmm != nil {
		status := attrString(m.gmm.Component.Attributes["org.gradle.status"])
		return status == "" || status == "release", nil
	}
	return true, nil
}

// selectorOrder sorts selectors as Gradle's ModuleSelectors does: locked
// first, then latest.*, then exact before dynamic, exact versions highest
// first; ties keep their order.
func selectorOrder(sels []lockEdge) []lockEdge {
	out := slices.Clone(sels)
	required := func(e lockEdge) string {
		if e.sel.kind == selExact {
			return e.sel.text
		}
		return ""
	}
	slices.SortStableFunc(out, func(l, r lockEdge) int {
		if l.fromLock != r.fromLock {
			if l.fromLock {
				return -1
			}
			return 1
		}
		ll, rl := l.sel.kind == selLatest, r.sel.kind == selLatest
		if ll != rl {
			if ll {
				return -1
			}
			return 1
		}
		if l.sel.dynamic() != r.sel.dynamic() {
			if l.sel.dynamic() {
				return 1
			}
			return -1
		}
		return gradleCompare(required(r), required(l))
	})
	return out
}

// acceptsResult reports whether selector e may take a version another
// selector already resolved to: Gradle reuses it when the selector takes
// it and either may short-circuit (an exact version or a range) or the
// version came from the lock, which a latest.* selector always takes.
func acceptsResult(e lockEdge, version string, fromLock bool) bool {
	if e.sel.kind == selLatest && fromLock {
		return true
	}
	if !fromLock && (e.sel.kind == selPrefix || e.sel.kind == selLatest) {
		return false
	}
	if e.sel.kind == selExact && e.sel.text == "" {
		return true
	}
	return version != "" && e.sel.accepts(version)
}

// choose is the version Gradle selects for key among sels.
func (lr *lockResolver) choose(ctx context.Context, key string, sels []lockEdge) (string, error) {
	if len(sels) == 0 {
		return "", nil
	}
	got, err := lr.chooseOrdered(ctx, key, selectorOrder(sels))
	if err != nil {
		return "", err
	}
	// Dynamic selectors that tie in Gradle's order are taken in the order
	// the graph reached them, which the writer does not follow: refuse
	// when that order would matter.
	ordered := selectorOrder(sels)
	var dyn []int
	for i, e := range ordered {
		if e.sel.dynamic() && !e.fromLock {
			dyn = append(dyn, i)
		}
	}
	if len(dyn) > 1 {
		reversed := slices.Clone(ordered)
		for i, j := 0, len(dyn)-1; i < j; i, j = i+1, j-1 {
			reversed[dyn[i]], reversed[dyn[j]] = reversed[dyn[j]], reversed[dyn[i]]
		}
		other, err := lr.chooseOrdered(ctx, key, reversed)
		if err != nil {
			return "", err
		}
		if other != got {
			return "", refuse("several dynamic versions of %s", key)
		}
	}
	return got, nil
}

func (lr *lockResolver) chooseOrdered(ctx context.Context, key string, sels []lockEdge) (string, error) {
	type reg struct {
		sel      lockEdge
		version  string
		fromLock bool
	}
	var results []reg
	for _, s := range sels {
		found := false
		for _, r := range results {
			if acceptsResult(s, r.version, r.fromLock) {
				results = append(results, reg{s, r.version, r.fromLock})
				found = true
				break
			}
		}
		if found {
			continue
		}
		v, err := lr.resolveSelector(ctx, key, s.sel)
		if err != nil {
			return "", err
		}
		for i, r := range results {
			if r.version == "" || r.version == v || (acceptsResult(r.sel, v, s.fromLock) && gradleCompare(r.version, v) < 0) {
				results[i].version = v
			}
		}
		results = append(results, reg{s, v, s.fromLock})
	}
	best := ""
	for _, r := range results {
		if r.version != "" && (best == "" || gradleCompare(r.version, best) > 0) {
			best = r.version
		}
	}
	if best == "" {
		return "", refuse("nothing gives %s a version", key)
	}
	return best, nil
}

// lockNode is a module in the graph, as a library or as a platform.
type lockNode struct {
	key      string
	platform bool
}

// resolveConf is the modules conf resolves to, by key, from roots: the
// declared dependencies and constraints and the lock's entries.
func (lr *lockResolver) resolveConf(ctx context.Context, conf lockConf, roots []lockEdge) (map[string]string, error) {
	prev := map[string]string{}
	for range maxGradleRounds {
		sels := map[string][]lockEdge{}
		var order []string
		excl := map[lockNode][]exclusion{}
		type item struct {
			n    lockNode
			excl []exclusion
		}
		var queue []item
		var platformAsked, libraryAsked = map[string]bool{}, map[string]bool{}
		add := func(from []exclusion, e lockEdge) {
			group, artifact, _ := strings.Cut(e.key, ":")
			if slices.ContainsFunc(from, func(x exclusion) bool { return x.matches(group, artifact) }) {
				return
			}
			if _, ok := sels[e.key]; !ok {
				order = append(order, e.key)
			}
			sels[e.key] = append(sels[e.key], e)
			if e.constraint {
				return
			}
			if e.platform {
				platformAsked[e.key] = true
			} else {
				libraryAsked[e.key] = true
			}
			n := lockNode{e.key, e.platform}
			below := append(slices.Clone(from), e.excl...)
			old, seen := excl[n]
			if !seen {
				excl[n] = below
				queue = append(queue, item{n, below})
				return
			}
			kept := slices.DeleteFunc(slices.Clone(old), func(x exclusion) bool { return !slices.Contains(below, x) })
			if len(kept) < len(old) {
				excl[n] = kept
				queue = append(queue, item{n, kept})
			}
		}
		for _, e := range roots {
			add(nil, e)
		}
		for len(queue) > 0 {
			batch := queue
			queue = nil
			versions := make([]string, len(batch))
			for i, it := range batch {
				v, ok := prev[it.n.key]
				if !ok {
					var err error
					if v, err = lr.choose(ctx, it.n.key, sels[it.n.key]); err != nil {
						return nil, err
					}
				}
				versions[i] = v
			}
			lr.prefetch(ctx, batch2keys(batch, func(it item) string { return it.n.key }), versions)
			for i, it := range batch {
				deps, cons, err := lr.edges(ctx, it.n.key, versions[i], conf, it.n.platform)
				if err != nil {
					return nil, err
				}
				for _, c := range cons {
					add(it.excl, c)
				}
				for _, d := range deps {
					add(it.excl, d)
				}
			}
		}
		next := map[string]string{}
		for _, key := range order {
			if !platformAsked[key] && !libraryAsked[key] {
				continue // constraints alone bring no module
			}
			v, err := lr.choose(ctx, key, sels[key])
			if err != nil {
				return nil, err
			}
			next[key] = v
		}
		stable := len(next) == len(prev)
		for k, v := range next {
			stable = stable && prev[k] == v
		}
		prev = next
		if stable {
			if err := lr.checkCapabilities(ctx, conf, prev, libraryAsked); err != nil {
				return nil, err
			}
			return prev, nil
		}
	}
	return nil, refuse("the resolution of %s does not settle", conf.name)
}

func batch2keys[T any](batch []T, key func(T) string) []string {
	out := make([]string, len(batch))
	for i, it := range batch {
		out[i] = key(it)
	}
	return out
}

// prefetch reads the metadata of keys[i] at versions[i] together.
func (lr *lockResolver) prefetch(ctx context.Context, keys, versions []string) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxModelFetches)
	for i := range keys {
		if versions[i] == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			lr.metadata(ctx, keys[i], versions[i])
		}()
	}
	wg.Wait()
}

// edges are what key at version brings to conf's graph, as a library or a
// platform: its dependencies, and its constraints.
func (lr *lockResolver) edges(ctx context.Context, key, version string, conf lockConf, platform bool) (deps, cons []lockEdge, err error) {
	m, err := lr.metadata(ctx, key, version)
	if err != nil {
		return nil, nil, err
	}
	id := key + ":" + version
	if m.gmm != nil {
		v, err := lr.variant(m.gmm, id, conf, platform)
		if err != nil {
			return nil, nil, err
		}
		if v.AvailableAt != nil {
			return nil, nil, refuse("%s's variant %s is published in another module", id, v.Name)
		}
		for _, d := range v.Deps {
			e, err := gmmEdge(id, d, false)
			if err != nil {
				return nil, nil, err
			}
			deps = append(deps, e)
		}
		for _, d := range v.Constraints {
			e, err := gmmEdge(id, d, true)
			if err != nil {
				return nil, nil, err
			}
			cons = append(cons, e)
		}
		return deps, cons, nil
	}
	pom := m.pom
	if platform {
		for _, d := range pom.deps {
			switch d.scope {
			case "test", "provided", "system":
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(d.optional), "true") {
				return nil, nil, refuse("%s is a platform with dependencies", id)
			}
		}
		for _, d := range pom.managed {
			switch d.scope {
			case "", "compile":
			case "import":
				continue
			default:
				return nil, nil, refuse("%s manages %s:%s in scope %s", id, d.group, d.artifact, d.scope)
			}
			sel, ok := mavenSelector(d.version)
			if !ok {
				return nil, nil, refuse("%s manages %s:%s at %q", id, d.group, d.artifact, d.version)
			}
			cons = append(cons, lockEdge{key: d.group + ":" + d.artifact, sel: sel, constraint: true})
		}
		return nil, cons, nil
	}
	for _, d := range pom.deps {
		switch d.scope {
		case "", "compile":
		case "runtime":
			if conf.usage != "java-runtime" {
				continue
			}
		default:
			continue
		}
		if strings.EqualFold(strings.TrimSpace(d.optional), "true") {
			continue
		}
		if strings.Contains(d.group+d.artifact+d.version, "${") {
			return nil, nil, refuse("%s has a dependency with an unresolved property", id)
		}
		sel := gradleSelector{kind: selExact}
		if d.version != "" {
			var ok bool
			if sel, ok = mavenSelector(d.version); !ok {
				return nil, nil, refuse("%s asks for %s:%s at %q", id, d.group, d.artifact, d.version)
			}
		}
		deps = append(deps, lockEdge{key: d.group + ":" + d.artifact, sel: sel, excl: d.exclusions})
	}
	return deps, nil, nil
}

// gmmEdge is a dependency or constraint of a module's variant, refused
// when it asks for more than a plain version.
func gmmEdge(id string, d gmmDep, constraint bool) (lockEdge, error) {
	key := d.Group + ":" + d.Module
	switch {
	case d.Version.Strictly != "" || d.Version.Prefers != "" || len(d.Version.Rejects) > 0:
		return lockEdge{}, refuse("%s asks for %s with a rich version", id, key)
	case len(d.RequestedCapabilities) > 0 || len(d.ThirdParty) > 0:
		// endorseStrictVersions passes on the target's strict versions,
		// and the writer refuses every module with one.
		return lockEdge{}, refuse("%s asks for %s with capabilities or rules", id, key)
	}
	e := lockEdge{key: key, constraint: constraint}
	for name, v := range d.Attributes {
		switch val := attrString(v); {
		case name == "org.gradle.category" && val == "platform" && !constraint:
			e.platform = true
		default:
			return lockEdge{}, refuse("%s asks for %s with attribute %s", id, key, name)
		}
	}
	sel := gradleSelector{kind: selExact}
	if d.Version.Requires != "" {
		var ok bool
		if sel, ok = parseGradleSelector(d.Version.Requires); !ok {
			return lockEdge{}, refuse("%s asks for %s at %q", id, key, d.Version.Requires)
		}
	}
	e.sel = sel
	for _, x := range d.Excludes {
		e.excl = append(e.excl, exclusion{group: x.Group, artifact: x.Module})
	}
	return e, nil
}

// attrString is an attribute's value as text: Gradle Module Metadata
// writes strings, numbers, and booleans.
func attrString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

// checkCapabilities refuses a graph where two modules declare the same
// capability: Gradle reports a conflict there, which a build resolves
// with rules the writer does not read.
func (lr *lockResolver) checkCapabilities(ctx context.Context, conf lockConf, selected map[string]string, library map[string]bool) error {
	owner := map[string]string{}
	for key := range selected {
		owner[key] = key
	}
	for key, version := range selected {
		if !library[key] {
			continue
		}
		m, err := lr.metadata(ctx, key, version)
		if err != nil {
			return err
		}
		if m.gmm == nil {
			continue
		}
		v, err := lr.variant(m.gmm, key+":"+version, conf, false)
		if err != nil {
			return err
		}
		for _, c := range v.Capabilities {
			name := c.Group + ":" + c.Name
			if name == key {
				continue
			}
			if other, ok := owner[name]; ok && other != key {
				return refuse("%s and %s both provide %s", key, other, name)
			}
			owner[name] = key
		}
	}
	return nil
}

// Attribute matching. The Java plugins ask a library's variants for these
// attributes, with these compatibility and disambiguation rules (Gradle's
// JavaEcosystemSupport), and pick a variant as Gradle's
// MultipleCandidateMatcher does. A variant carrying another attribute the
// writer does not know is refused.
const (
	attrCategory    = "org.gradle.category"
	attrUsage       = "org.gradle.usage"
	attrJVM         = "org.gradle.jvm.version"
	attrElements    = "org.gradle.libraryelements"
	attrBundling    = "org.gradle.dependency.bundling"
	attrEnvironment = "org.gradle.jvm.environment"
)

// attrPrecedence is Gradle's disambiguation precedence of the Java
// attributes.
var attrPrecedence = []string{attrCategory, attrUsage, attrJVM, attrElements, attrBundling, attrEnvironment}

// knownExtra are attributes a variant may carry that no rule reads.
var knownExtra = map[string]bool{"org.gradle.status": true, "org.gradle.docstype": true}

type attrReq struct{ name, value string }

// requested is what conf asks of a variant, in its attribute order.
func (lr *lockResolver) requested(conf lockConf, platform bool) []attrReq {
	category := "library"
	if platform {
		category = "platform"
	}
	out := []attrReq{{attrCategory, category}, {attrBundling, "external"}, {attrEnvironment, "standard-jvm"}}
	if conf.jvm {
		out = append(out, attrReq{attrJVM, strconv.Itoa(lr.jvm)})
	}
	return append(out, attrReq{attrElements, conf.elems}, attrReq{attrUsage, conf.usage})
}

func attrCompatible(name, req, got string) bool {
	if req == got {
		return true
	}
	switch name {
	case attrUsage:
		return req == "java-api" && (got == "java-runtime" || got == "java-api-jars" || got == "java-runtime-jars") ||
			req == "java-runtime" && got == "java-runtime-jars"
	case attrElements:
		return (req == "classes" || req == "resources" || req == "classes+resources") && got == "jar"
	case attrBundling:
		return req == "external" && (got == "embedded" || got == "shadowed") || req == "embedded" && got == "shadowed"
	case attrEnvironment:
		return true
	case attrJVM:
		r, err1 := strconv.Atoi(req)
		g, err2 := strconv.Atoi(got)
		return err1 == nil && err2 == nil && g <= r
	}
	return false
}

// attrDisambiguate is the values a rule keeps of vals for attribute name,
// asked for req ("" when not asked), or nil when it keeps them all.
func attrDisambiguate(name, req string, vals []string) []string {
	has := func(v string) bool { return slices.Contains(vals, v) }
	pick := func(v ...string) []string {
		for _, x := range v {
			if has(x) {
				return []string{x}
			}
		}
		return nil
	}
	var out []string
	switch name {
	case attrUsage:
		switch req {
		case "", "java-runtime":
			out = pick("java-runtime-jars", "java-runtime")
		case "java-api":
			out = pick("java-api-jars", "java-api", "java-runtime-jars", "java-runtime")
		default:
			out = pick(req)
		}
	case attrElements:
		if req == "" {
			out = pick("jar")
		} else {
			out = pick(req)
		}
	case attrBundling:
		switch {
		case req != "" && has(req):
			out = []string{req}
		case req == "":
			out = pick("external", "embedded")
		case req == "external":
			out = pick("embedded")
		}
	case attrEnvironment:
		out = pick(req, "standard-jvm")
	case attrJVM:
		best := -1
		for _, v := range vals {
			if n, err := strconv.Atoi(v); err == nil && n > best {
				best = n
			}
		}
		if best >= 0 {
			out = []string{strconv.Itoa(best)}
		}
	case attrCategory:
		if req == "" {
			out = pick("library")
		}
	}
	if out == nil && req != "" && has(req) {
		out = []string{req}
	}
	return out
}

// variant is the variant of f that conf gets, as a library or a platform.
func (lr *lockResolver) variant(f *gmmFile, id string, conf lockConf, platform bool) (*gmmVariant, error) {
	req := lr.requested(conf, platform)
	jvmUnknown := lr.jvm == 0 && conf.jvm
	attrs := make([]map[string]string, len(f.Variants))
	for i, v := range f.Variants {
		attrs[i] = map[string]string{}
		for name, val := range v.Attributes {
			attrs[i][name] = attrString(val)
		}
	}
	// Compatible candidates, and how many asked attributes each matches.
	var compatible []int
	matched := map[int]int{}
	for i := range f.Variants {
		ok, n := true, 0
		for _, r := range req {
			got, present := attrs[i][r.name]
			if !present {
				continue
			}
			if r.name == attrJVM && jvmUnknown {
				// Any Java the build's Gradle runs on takes this one.
				g, err := strconv.Atoi(got)
				if err != nil || g > lr.minJVM {
					return nil, refuse("%s has variants for Java %s; the build's Java version is unknown", id, got)
				}
				n++
				continue
			}
			if !attrCompatible(r.name, r.value, got) {
				ok = false
				break
			}
			n++
		}
		if ok {
			compatible = append(compatible, i)
			matched[i] = n
		}
	}
	pickOne := func(set []int) (*gmmVariant, error) {
		if len(set) == 1 {
			return &f.Variants[set[0]], nil
		}
		if len(set) == 0 {
			return nil, refuse("%s has no variant for %s", id, conf.name)
		}
		return nil, refuse("%s has several variants for %s", id, conf.name)
	}
	if len(compatible) <= 1 {
		return pickOne(compatible)
	}
	// The candidate matching the most asked attributes wins when it has
	// every attribute the others have.
	longest := compatible[0]
	for _, i := range compatible {
		if matched[i] > matched[longest] {
			longest = i
		}
	}
	superset := true
	for _, i := range compatible {
		if i == longest {
			continue
		}
		n := 0
		for _, r := range req {
			if _, ok := attrs[i][r.name]; !ok {
				continue
			}
			n++
			if _, ok := attrs[longest][r.name]; !ok {
				superset = false
			}
		}
		if n == matched[longest] {
			superset = false
		}
	}
	if superset {
		return &f.Variants[longest], nil
	}
	remaining := slices.Clone(compatible)
	valuesOf := func(set []int, name string) []string {
		var vals []string
		for _, i := range set {
			if v, ok := attrs[i][name]; ok && !slices.Contains(vals, v) {
				vals = append(vals, v)
			}
		}
		return vals
	}
	keepOnly := func(name string, keep []string) {
		remaining = slices.DeleteFunc(remaining, func(i int) bool {
			v, ok := attrs[i][name]
			return !ok || !slices.Contains(keep, v)
		})
	}
	reqValue := map[string]string{}
	for _, r := range req {
		reqValue[r.name] = r.value
	}
	for _, name := range attrPrecedence {
		r, asked := reqValue[name]
		if !asked {
			continue
		}
		vals := valuesOf(compatible, name)
		if len(vals) <= 1 {
			continue
		}
		if name == attrJVM && jvmUnknown {
			r = ""
		}
		if keep := attrDisambiguate(name, r, vals); keep != nil && len(keep) < len(vals) {
			keepOnly(name, keep)
		}
		if len(remaining) <= 1 {
			break
		}
	}
	if len(remaining) == 0 {
		return pickOne(compatible)
	}
	if len(remaining) == 1 {
		return &f.Variants[remaining[0]], nil
	}
	// Gradle reads the attributes no one asked for only now, to part
	// candidates the asked ones leave tied.
	for _, i := range remaining {
		for name := range attrs[i] {
			if !slices.Contains(attrPrecedence, name) && !knownExtra[name] {
				return nil, refuse("%s has a variant with attribute %s", id, name)
			}
		}
	}
	// Attributes the candidates carry that were not asked for: known ones
	// in precedence order, then the others.
	var extra []string
	for _, name := range attrPrecedence {
		if _, asked := reqValue[name]; asked {
			continue
		}
		for i := range f.Variants {
			if _, ok := attrs[i][name]; ok {
				extra = append(extra, name)
				break
			}
		}
	}
	var unknown []string
	for i := range f.Variants {
		for name := range attrs[i] {
			if _, asked := reqValue[name]; !asked && !slices.Contains(attrPrecedence, name) && !slices.Contains(unknown, name) {
				unknown = append(unknown, name)
			}
		}
	}
	slices.Sort(unknown)
	for _, name := range extra {
		vals := valuesOf(remaining, name)
		if len(vals) == 0 {
			continue
		}
		if keep := attrDisambiguate(name, "", vals); keep != nil {
			keepOnly(name, keep)
		}
		if len(remaining) <= 1 {
			break
		}
	}
	if len(remaining) > 1 {
		// No rule reads the unknown attributes; a candidate without one
		// that others carry is preferred.
		for _, name := range append(slices.Clone(extra), unknown...) {
			with := 0
			for i := range f.Variants {
				if _, ok := attrs[i][name]; ok {
					with++
				}
			}
			if with > 0 && with != len(f.Variants) {
				remaining = slices.DeleteFunc(remaining, func(i int) bool { _, ok := attrs[i][name]; return ok })
				if len(remaining) == 0 {
					break
				}
			}
		}
	}
	if len(remaining) == 0 {
		return pickOne(compatible)
	}
	return pickOne(remaining)
}
