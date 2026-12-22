package maven

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// graphFromPOMs is Graph.From for a tree guget resolved from POM files.
const graphFromPOMs = "POM files"

// maxModelFetches bounds the POMs a Maven Graph fetches at once.
const maxModelFetches = 16

// errBadPOM marks a POM that cannot be read or built into a model, which
// Maven reports as a warning and resolves as having no dependencies.
var errBadPOM = errors.New("invalid POM")

type gav struct{ group, artifact, version string }

func (g gav) String() string { return g.group + ":" + g.artifact + ":" + g.version }

// mavenResolver resolves one project's dependency tree from POM files, as
// Maven 3.9 does for dependency:tree.
type mavenResolver struct {
	a       *Adapter
	creds   map[string]*credential
	repos   []string // the project's repositories, mirrors applied, Central last
	mirrors []mirror
	act     *activationContext
	// reactor holds the build's own modules by group:artifact, and the
	// version each has.
	reactor        map[string]*pomFile
	reactorVersion map[string]string
	// gradle reads POMs as Gradle does for the lock writer (gradlePOM):
	// it activates no profile and refuses what Gradle reads differently.
	gradle bool

	mu     sync.Mutex
	models map[string]*modelEntry
	// failed are the dependencies whose POM could not be fetched, by
	// group:artifact.
	failed map[string]error
}

type modelEntry struct {
	m   *model
	err error
}

func (a *Adapter) newMavenResolver(project ecosystem.Project) *mavenResolver {
	settings := a.mavenSettings()
	argActive, argInactive := mavenArgsProfiles(os.Getenv("MAVEN_ARGS"))
	r := &mavenResolver{
		a: a, creds: a.credsFor(project), mirrors: settings.mirrors,
		act: &activationContext{ids: append(slices.Clone(settings.activeProfiles), argActive...), inactive: argInactive,
			javaVersion: javaVersion(os.Getenv), env: os.Getenv},
		reactor: map[string]*pomFile{}, reactorVersion: map[string]string{}, models: map[string]*modelEntry{}, failed: map[string]error{},
	}
	r.repos = a.reposFor(ecosystem.Dependency{Name: "_:_", Kind: "compile"}, project, false)
	// The build's modules, from its outermost aggregator, as the reactor
	// that -am would give dependency:tree.
	top := a.topAggregator(project.Manifest)
	set := newPomSet(filepath.Dir(top))
	queue, seen := []string{top, project.Manifest}, map[string]bool{}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		p, err := set.load(path)
		if err != nil {
			continue
		}
		if p.artifactID != "" {
			key := p.group() + ":" + p.artifactID
			r.reactor[key] = p
			set.byCoord[key] = p
		}
		for _, m := range p.modules() {
			child := filepath.Join(filepath.Dir(path), filepath.FromSlash(m))
			if !strings.HasSuffix(strings.ToLower(child), ".xml") {
				child = filepath.Join(child, "pom.xml")
			}
			queue = append(queue, child)
		}
	}
	for key, p := range r.reactor {
		r.reactorVersion[key] = set.interpolate(p, p.effectiveVersion())
	}
	return r
}

// declaredRepos are base followed by the repositories a POM declares, with
// settings.xml mirrors applied; Maven 3.9 blocks plain-HTTP repositories
// its mirrors do not replace.
func (r *mavenResolver) declaredRepos(base []string, refs []repoRef) []string {
	out := base
	for _, ref := range refs {
		u := cleanRepoURL(ref.url)
		if u == "" || strings.Contains(u, "${") {
			continue
		}
		if m := matchMirror(r.mirrors, ref.id, u); m != nil {
			u = m.url
		} else if strings.HasPrefix(u, "http:") {
			continue
		}
		if !slices.Contains(out, u) {
			out = append(slices.Clone(out), u)
		}
	}
	return out
}

// fetchPOM is the POM of g: the build's own module when it has that
// version, else from the first repository that has it. A SNAPSHOT
// version is read through the repository's maven-metadata.xml.
func (r *mavenResolver) fetchPOM(ctx context.Context, g gav, repos []string) (*pomFile, bool, error) {
	key := g.group + ":" + g.artifact
	if p := r.reactor[key]; p != nil && r.reactorVersion[key] == g.version {
		return p, true, nil
	}
	if g.group == "" || g.artifact == "" || g.version == "" || strings.Contains(g.String(), "${") {
		return nil, false, fmt.Errorf("%w: %s has unresolved coordinates", errBadPOM, g)
	}
	p, _, err := r.a.getPOM(ctx, repos, r.creds, g.group, g.artifact, g.version)
	if err != nil && errors.Is(err, errNotFound) && strings.HasSuffix(g.version, "-SNAPSHOT") {
		if p2, err2 := r.snapshotPOM(ctx, g, repos); err2 == nil {
			return p2, false, nil
		}
	}
	return p, false, err
}

// snapshotPOM reads the POM of a SNAPSHOT deployed with timestamps: the
// version directory's maven-metadata.xml names the file.
func (r *mavenResolver) snapshotPOM(ctx context.Context, g gav, repos []string) (*pomFile, error) {
	dir := strings.ReplaceAll(g.group, ".", "/") + "/" + g.artifact + "/" + g.version + "/"
	for _, repo := range repos {
		req := fetch.Request{URL: repo + dir + "maven-metadata.xml", Header: http.Header{"Accept": {"application/xml"}}, MaxBody: maxMetadataSize}
		cctx := r.a.credIn(r.creds, repo).apply(ctx, &req)
		resp, err := r.a.fetch.Do(cctx, req)
		if err != nil {
			continue
		}
		root, err := parseXML(resp.Body)
		if err != nil {
			continue
		}
		value := ""
		for _, sv := range root.path("versioning", "snapshotVersions").all("snapshotVersion") {
			if sv.childText("extension") == "pom" && sv.childText("classifier") == "" {
				value = sv.childText("value")
			}
		}
		if value == "" {
			continue
		}
		if p, _, err := r.a.getPOM(ctx, []string{repo}, r.creds, g.group, g.artifact, value); err == nil {
			// getPOM looks for artifact-value.pom in the value's folder;
			// the file lives in the SNAPSHOT's.
			return p, nil
		}
		u := repo + dir + g.artifact + "-" + value + ".pom"
		req = fetch.Request{URL: u, Header: http.Header{"Accept": {"application/xml"}}, MaxBody: maxMetadataSize}
		cctx = r.a.credIn(r.creds, repo).apply(ctx, &req)
		if resp, err := r.a.fetch.Do(cctx, req); err == nil {
			if p, err := parsePOM(u, resp.Body); err == nil {
				return p, nil
			}
		}
	}
	return nil, errNotFound
}

// parentPOM finds child's parent: for a POM on disk, at <relativePath>
// (../pom.xml by default) when its coordinates and version match, else
// among the build's modules; else from the repositories.
func (r *mavenResolver) parentPOM(ctx context.Context, child *pomFile, local bool, repos []string) (*pomFile, bool, error) {
	pp := child.parent
	if local {
		set := newPomSet("")
		if path := set.parentPath(child); path != "" {
			if q, err := set.load(path); err == nil && q.artifactID == pp.artifactID && q.group() == pp.groupID &&
				(q.effectiveVersion() == pp.version || strings.Contains(q.effectiveVersion()+pp.version, "${")) {
				return q, true, nil
			}
		}
		if q := r.reactor[pp.groupID+":"+pp.artifactID]; q != nil && q != child &&
			(q.effectiveVersion() == pp.version || strings.Contains(q.effectiveVersion()+pp.version, "${")) {
			return q, true, nil
		}
	}
	return r.fetchPOM(ctx, gav{pp.groupID, pp.artifactID, pp.version}, repos)
}

// build is the effective model of p. project is true for the project's
// own lineage, whose profiles settings.xml and -P name; seen holds the BOMs
// being imported, against cycles.
func (r *mavenResolver) build(ctx context.Context, p *pomFile, local bool, repos []string, project bool, seen map[string]bool) (*model, error) {
	var lineage []*model
	var rawManaged [][]modelDep // each level's own, for gradle
	cur, curLocal := p, local
	for depth := 0; ; depth++ {
		m := readModel(cur, curLocal)
		if r.gradle {
			if err := gradlePOMCheck(m); err != nil {
				return nil, err
			}
			rawManaged = append(rawManaged, slices.Clone(m.managed))
		} else {
			r.act.injectProfiles(m, project && curLocal)
		}
		lineage = append(lineage, m)
		if m.parent == nil {
			break
		}
		if depth >= 32 {
			return nil, fmt.Errorf("%w: the parents of %s go too deep", errBadPOM, p.path)
		}
		// A parent may come from a repository its child declares.
		repos = r.declaredRepos(repos, m.repos)
		next, nextLocal, err := r.parentPOM(ctx, cur, curLocal, repos)
		if err != nil {
			if errors.Is(err, errNotFound) {
				err = fmt.Errorf("%w: parent %s:%s:%s: %v", errBadPOM, m.parent.groupID, m.parent.artifactID, m.parent.version, err)
			}
			return nil, err
		}
		cur, curLocal = next, nextLocal
	}
	m := lineage[len(lineage)-1]
	for i := len(lineage) - 2; i >= 0; i-- {
		inherit(lineage[i], m)
		m = lineage[i]
	}
	r.act.interpolate(m)
	if r.gradle {
		return m, r.gradleImports(ctx, m, rawManaged, repos, seen)
	}
	if err := r.importBOMs(ctx, m, r.declaredRepos(repos, m.repos), seen); err != nil {
		return nil, err
	}
	injectManagement(m)
	return m, nil
}

// importBOMs replaces m's managed dependencies of scope import and type
// pom with the dependencyManagement of the BOMs they name, in order, as
// DefaultDependencyManagementImporter does: m's own entries win, then the
// first BOM to manage a key.
func (r *mavenResolver) importBOMs(ctx context.Context, m *model, repos []string, seen map[string]bool) error {
	var imports []modelDep
	own := m.managed[:0:0]
	for _, d := range m.managed {
		if d.scope == "import" && d.typ == "pom" {
			imports = append(imports, d)
		} else {
			own = append(own, d)
		}
	}
	if len(imports) == 0 {
		return nil
	}
	m.managed = own
	// Fetch the BOMs and their parents together; the merge below then
	// reads them from the cache, in order.
	var wg sync.WaitGroup
	for _, d := range imports {
		g := gav{d.group, d.artifact, d.version}
		if seen[g.String()] {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.prefetch(ctx, g, repos)
		}()
	}
	wg.Wait()
	for _, d := range imports {
		g := gav{d.group, d.artifact, d.version}
		if seen[g.String()] {
			continue // Maven reports the cycle; nothing more to import
		}
		bom, err := r.effective(ctx, g, repos, withSeen(seen, g.String()))
		if err != nil {
			return fmt.Errorf("import of %s: %w", g, err)
		}
		m.managed = mergeDeps(m.managed, bom.managed, false)
	}
	return nil
}

// prefetch fetches g's POM and the parents it names with literal
// versions, so that building g later finds them in the cache. Errors are
// left for the build to report.
func (r *mavenResolver) prefetch(ctx context.Context, g gav, repos []string) {
	for range 32 {
		p, local, err := r.fetchPOM(ctx, g, repos)
		if err != nil || local || p.parent == nil || strings.Contains(p.parent.version, "${") {
			return
		}
		g = gav{p.parent.groupID, p.parent.artifactID, p.parent.version}
	}
}

func withSeen(seen map[string]bool, key string) map[string]bool {
	out := make(map[string]bool, len(seen)+1)
	for k := range seen {
		out[k] = true
	}
	out[key] = true
	return out
}

// effective is the effective model of g, kept per resolver. Two
// goroutines may build the same model at once; the first to finish is
// kept. Neither waits on the other, so BOMs that import each other, which
// seen catches within one build, cannot leave two builds waiting forever.
// Their fetches are shared through the adapter's POM cache.
func (r *mavenResolver) effective(ctx context.Context, g gav, repos []string, seen map[string]bool) (*model, error) {
	key := g.String()
	r.mu.Lock()
	e := r.models[key]
	r.mu.Unlock()
	if e != nil {
		return e.m, e.err
	}
	e = &modelEntry{}
	var p *pomFile
	var local bool
	p, local, e.err = r.fetchPOM(ctx, g, repos)
	if e.err == nil {
		e.m, e.err = r.build(ctx, p, local, repos, false, seen)
	}
	if ctx.Err() != nil {
		return e.m, e.err // not kept: a later caller may still succeed
	}
	r.mu.Lock()
	if first := r.models[key]; first != nil {
		e = first
	} else {
		r.models[key] = e
	}
	r.mu.Unlock()
	return e.m, e.err
}

// treeNode is one artifact placed in the tree.
type treeNode struct {
	key    string // conflict key
	index  int    // in the graph
	parent *treeNode
	// excl are the exclusions on the path to it, its own included: they
	// apply to everything below it.
	excl  []exclusion
	repos []string
	g     gav
	model *model
	// scope is the scope the dependency has where it was placed.
	scope string
	// moved is the artifact a relocation moved it to.
	moved *gav
}

func (n *treeNode) above(key string) bool {
	for p := n; p != nil; p = p.parent {
		if p.key == key {
			return true
		}
	}
	return false
}

// occurrence is a dependency some node's POM asks for.
type occurrence struct {
	dep       modelDep
	requested string // the version its POM asks for
	parent    *treeNode
}

// resolveRange picks the version a range resolves to: the highest one the
// repositories list that it contains, as Maven's version range resolution
// and nearest-wins selection leave it.
func (r *mavenResolver) resolveRange(ctx context.Context, d modelDep, repos []string) (string, bool) {
	ranges, ok := parseVersionRanges(d.version)
	if !ok {
		return "", false
	}
	best := ""
	for _, repo := range repos {
		versions, found, err := r.a.metadata(ctx, repo, d.group, d.artifact, r.a.credIn(r.creds, repo))
		if err != nil || !found {
			continue
		}
		for _, v := range versions {
			for _, rg := range ranges {
				if rg.contains(v) && (best == "" || compareVersions(v, best) > 0) {
					best = v
				}
			}
		}
	}
	return best, best != ""
}

// resolve collects root's dependency tree as maven-resolver 1.9 does with
// Maven 3.9's session: breadth first, the nearest occurrence of each
// artifact winning and the first one declared among the nearest; test,
// provided, and optional dependencies of dependencies left out; exclusions
// applying to everything below the dependency that declares them; and the
// root's dependencyManagement setting the version, scope, optional flag,
// and exclusions of every dependency below the direct ones
// (ClassicDependencyManager). Each node requires the winning version of
// every artifact its POM asks for and the resolver keeps, with the version
// the POM asks for as the edge's spec.
func (r *mavenResolver) resolve(ctx context.Context, root *model) (ecosystem.Graph, error) {
	b := newGraphBuilder()
	managed := map[string]modelDep{}
	for _, d := range root.managed {
		if _, ok := managed[d.conflictKey()]; !ok {
			managed[d.conflictKey()] = d
		}
	}
	rootRepos := r.declaredRepos(r.repos, root.repos)
	winners := map[string]*treeNode{}
	var level []occurrence
	for _, d := range root.deps {
		level = append(level, occurrence{dep: d, requested: d.version})
	}
	for depth := 1; len(level) > 0; depth++ {
		var placed []*treeNode
		for _, o := range level {
			d := o.dep
			if depth >= 2 {
				// Selection reads the dependency as its POM declares it.
				if d.scope == "test" || d.scope == "provided" || strings.EqualFold(strings.TrimSpace(d.optional), "true") {
					continue
				}
				if slices.ContainsFunc(o.parent.excl, func(e exclusion) bool { return e.matches(d.group, d.artifact) }) {
					continue
				}
				if md, ok := managed[d.conflictKey()]; ok {
					if md.version != "" {
						d.version = md.version
					}
					if md.scope != "" {
						d.scope = md.scope
					}
					for _, e := range md.exclusions {
						if !slices.Contains(d.exclusions, e) {
							d.exclusions = append(d.exclusions, e)
						}
					}
				}
			}
			repos := rootRepos
			if o.parent != nil {
				repos = o.parent.repos
			}
			version := d.version
			if strings.ContainsAny(version, "[(") {
				if v, ok := r.resolveRange(ctx, d, repos); ok {
					version = v
				}
			}
			key := d.conflictKey()
			if w := winners[key]; w != nil {
				// Another occurrence: its dependent requires the winner,
				// unless that would close a cycle.
				if o.parent != nil && !o.parent.above(key) {
					b.require(o.parent.index, w.index, o.requested)
				}
				continue
			}
			n := &treeNode{key: key, parent: o.parent, repos: repos, g: gav{d.group, d.artifact, version}, scope: d.scope}
			n.index = b.node(d.group+":"+d.artifact, version)
			if o.parent == nil {
				b.g.Nodes[n.index].Direct = true
			} else {
				n.excl = slices.Clone(o.parent.excl)
				b.require(o.parent.index, n.index, o.requested)
			}
			n.excl = append(n.excl, d.exclusions...)
			if mkey := d.group + ":" + d.artifact; r.reactor[mkey] != nil && r.reactorVersion[mkey] == version {
				b.g.Nodes[n.index].Local = true
			}
			winners[key] = n
			placed = append(placed, n)
		}
		if err := r.loadModels(ctx, placed); err != nil {
			return ecosystem.Graph{}, err
		}
		for _, n := range placed {
			if to := n.moved; to != nil {
				// dependency:tree shows the artifact it moved to.
				node := &b.g.Nodes[n.index]
				delete(b.index, node.Name+"@"+node.Version)
				node.Name, node.Version = to.group+":"+to.artifact, to.version
				b.index[node.Name+"@"+node.Version] = n.index
			}
		}
		var next []occurrence
		for _, n := range placed {
			if n.model == nil {
				continue
			}
			for _, d := range n.model.deps {
				next = append(next, occurrence{dep: d, requested: d.version, parent: n})
			}
		}
		level = next
	}
	return b.g, nil
}

// loadModels reads the effective models of nodes, several at once. A POM
// that is missing or invalid leaves its node without dependencies, as
// Maven does with a warning; one that is missing or not answered for is
// noted in failed.
func (r *mavenResolver) loadModels(ctx context.Context, nodes []*treeNode) error {
	sem := make(chan struct{}, maxModelFetches)
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		if n.scope == "system" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			g := n.g
			for range 4 {
				m, err := r.effective(ctx, g, n.repos, map[string]bool{})
				if err != nil {
					switch {
					case errors.Is(err, errBadPOM):
					case ctx.Err() != nil:
						errs[i] = ctx.Err()
					default:
						r.mu.Lock()
						r.failed[n.g.group+":"+n.g.artifact] = err
						r.mu.Unlock()
					}
					return
				}
				// A relocated artifact resolves as the one it moved to.
				if rel := m.relocation; rel != nil {
					to := g
					for j, v := range []*string{&to.group, &to.artifact, &to.version} {
						if rel[j] != "" {
							*v = rel[j]
						}
					}
					if to != g {
						g = to
						continue
					}
				}
				n.model = m
				n.repos = r.declaredRepos(n.repos, m.repos)
				if g != n.g {
					n.moved = &g
				}
				break
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (a *Adapter) mavenGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	r := a.newMavenResolver(project)
	set := newPomSet("")
	p, err := set.load(project.Manifest)
	if err != nil {
		return ecosystem.Graph{}, err
	}
	root, err := r.build(ctx, p, true, r.repos, true, map[string]bool{})
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't build the model of %s: %w", filepath.Base(project.Manifest), err)
	}
	g, err := r.resolve(ctx, root)
	if err != nil {
		return ecosystem.Graph{}, fmt.Errorf("couldn't resolve the dependency tree: %w", err)
	}
	if err := finish(&g, r.failed); err != nil {
		return ecosystem.Graph{}, err
	}
	g.From = graphFromPOMs
	return g, nil
}
