package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// DefaultRegistry is npm's public registry.
const DefaultRegistry = "https://registry.npmjs.org/"

// HTTPDoer sends HTTP requests; it is ecosystem.HTTPDoer.
type HTTPDoer = ecosystem.HTTPDoer

// timeNow is the clock release-age gates are measured against; tests replace
// it.
var timeNow = time.Now

type registryClient struct {
	fetch *fetch.Client
	home  string
	env   func(string) string
	// environ lists the environment, for pnpm_config_//host/:_authToken
	// variables, whose names cannot be known in advance.
	environ func() []string
	// runHelper runs a pnpm token helper.
	runHelper func(ctx context.Context, program string) (string, error)

	mu      sync.Mutex
	configs map[string]*registryConfig // dir + flavor -> configuration
	berry   map[string]bool            // manifest -> uses yarn 2+
	pnpm    map[string]string          // manifest -> pnpm configuration flavor
	// yarnGate is yarnGates by manifest.
	yarnGate map[string]yarnGates
	// docs holds package documents by request (registry, name, abbreviated
	// or full, credential).
	docs *fetch.Cache[*packument]
	// docKeys are the keys in docs by docID: cachedDoc asks for hundreds
	// on each check of a project's peers, and building one takes a parsed
	// URL.
	docKeys sync.Map
	// fetched counts the documents read, so that what was worked out from
	// them knows when there are more.
	fetched atomic.Int64
	// manifests holds version manifests and full documents read whole,
	// for the lockfiles guget writes (lockRegistry).
	manifests *fetch.Cache[*arbor.Object]
	// bunDocs holds package documents with only what bun reads of them
	// (bunlock.DocumentPick).
	bunDocs *fetch.Cache[*arbor.Object]
}

// packument is the part of a package document guget reads. The abbreviated
// document the install endpoint serves has no publish times; the full one,
// fetched only when a release-age gate or Package needs them, has Time and
// the package's description, license, and repository.
type packument struct {
	Name     string                      `json:"name"`
	DistTags map[string]string           `json:"dist-tags"`
	Versions map[string]packumentVersion `json:"versions"`
	// Time maps each version (and "created", "modified") to its publish
	// time. An unpublished package has an "unpublished" object here.
	Time map[string]json.RawMessage `json:"time"`
	// The fields below come only in the full document.
	Description string          `json:"description"`
	License     json.RawMessage `json:"license"`
	Homepage    json.RawMessage `json:"homepage"`
	Repository  json.RawMessage `json:"repository"`
	Author      json.RawMessage `json:"author"`
	Maintainers json.RawMessage `json:"maintainers"`

	index packumentIndex
}

// packumentVersion is one version's manifest in a package document. Both
// document forms carry its dependencies; the full one also has its own
// description, license, and repository.
type packumentVersion struct {
	Deprecated json.RawMessage `json:"deprecated"`
	// The dependency fields are read as looseStrings when asked for: few
	// callers read them, and those of one version.
	Dependencies         lazyStrings `json:"dependencies"`
	OptionalDependencies lazyStrings `json:"optionalDependencies"`
	PeerDependencies     lazyStrings `json:"peerDependencies"`
	PeerDependenciesMeta map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
	// BundleDependencies and BundledDependencies name the dependencies the
	// tarball has inside it.
	BundleDependencies  json.RawMessage `json:"bundleDependencies"`
	BundledDependencies json.RawMessage `json:"bundledDependencies"`
	// Engines is the version's engines field; both document forms carry
	// it.
	Engines     json.RawMessage `json:"engines"`
	Description string          `json:"description"`
	License     json.RawMessage `json:"license"`
	Homepage    json.RawMessage `json:"homepage"`
	Repository  json.RawMessage `json:"repository"`
	Author      json.RawMessage `json:"author"`
}

// nodeEngine is the engines.node range of an engines field, or empty when
// it has none or the field is not an object of strings.
func nodeEngine(engines json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(engines, &fields) != nil {
		return ""
	}
	var node string
	if json.Unmarshal(fields["node"], &node) != nil {
		return ""
	}
	return strings.TrimSpace(node)
}

// nodePlatform prefixes engines.node in Project.Platforms.
const nodePlatform = "node "

// nodeFloor is what a project declares about Node.js: its engines.node as
// written, and the oldest Node.js version that range allows.
type nodeFloor struct {
	declared string
	oldest   npmsemver.Version
	// of names the project when it is another one (nodeFor).
	of string
}

// projectNode reads the project's engines.node from its Platforms ("node
// >=18"). It is nil when the project declares none, the range does not
// parse, or it allows every version from 0.0.0 (no floor to check).
func projectNode(project ecosystem.Project) *nodeFloor {
	for _, p := range project.Platforms {
		declared, ok := strings.CutPrefix(p, nodePlatform)
		if !ok {
			continue
		}
		r, err := npmsemver.ParseRange(declared)
		if err != nil {
			return nil
		}
		oldest, ok := r.MinVersion()
		if !ok || (oldest.Major == 0 && oldest.Minor == 0 && oldest.Patch == 0) {
			return nil
		}
		return &nodeFloor{declared: declared, oldest: oldest}
	}
	return nil
}

// compat is whether a version whose engines.node is engine runs on every
// Node.js the project declares: it must allow the oldest one, as
// npm-pick-manifest requires of the Node.js in use. A version with no
// engines.node, or one that does not parse, is unknown.
func (f *nodeFloor) compat(version, engine string) (ecosystem.Compatibility, string) {
	if f == nil || engine == "" {
		return ecosystem.CompatUnknown, ""
	}
	r, err := npmsemver.ParseRange(engine)
	if err != nil {
		return ecosystem.CompatUnknown, ""
	}
	if r.Satisfies(f.oldest) {
		return ecosystem.Compatible, ""
	}
	return ecosystem.Incompatible, fmt.Sprintf("%s needs Node.js %s, but %s's engines.node (%s) includes %s.", version, engine, cmp.Or(f.of, "this project"), f.declared, f.oldest)
}

// deprecation is the version's deprecation message, or empty.
func (v packumentVersion) deprecation() string {
	var message string
	if len(v.Deprecated) > 0 && json.Unmarshal(v.Deprecated, &message) == nil {
		return message
	}
	return ""
}

// isDeprecated reports whether npm treats the version as deprecated: its
// deprecated field is truthy, as a non-empty message or true.
func (v packumentVersion) isDeprecated() bool {
	var flag bool
	return v.deprecation() != "" || (json.Unmarshal(v.Deprecated, &flag) == nil && flag)
}

// looseStrings is a JSON object of strings that skips values of any other
// type, and reads anything but an object as empty, so that one malformed
// field does not make a whole package document unreadable.
type looseStrings map[string]string

func (l *looseStrings) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		*l = nil
		return nil
	}
	out := make(looseStrings, len(raw))
	for key, value := range raw {
		var text string
		if json.Unmarshal(value, &text) == nil {
			out[key] = text
		}
	}
	*l = out
	return nil
}

// lazyStrings is a looseStrings field kept as its JSON text until read.
type lazyStrings []byte

func (l *lazyStrings) UnmarshalJSON(data []byte) error {
	*l = append((*l)[:0], data...)
	return nil
}

// strings is the field as looseStrings reads it; nil when absent.
func (l lazyStrings) strings() looseStrings {
	if l == nil {
		return nil
	}
	var out looseStrings
	_ = out.UnmarshalJSON(l)
	return out
}

// publishTime is when version was published, from the full document's time
// map; zero when unknown.
func (d *packument) publishTime(version string) time.Time {
	var text string
	if json.Unmarshal(d.Time[version], &text) != nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return t
}

func newRegistryClient(opts Options) *registryClient {
	c := &registryClient{fetch: fetch.New(fetch.Options{HTTP: opts.HTTP}), home: opts.Home, env: opts.Env, environ: opts.Environ,
		runHelper: runTokenHelper, configs: map[string]*registryConfig{}, berry: map[string]bool{}, pnpm: map[string]string{}, yarnGate: map[string]yarnGates{},
		docs: fetch.NewCache[*packument](docTTL), manifests: fetch.NewCache[*arbor.Object](docTTL),
		bunDocs: fetch.NewCache[*arbor.Object](docTTL)}
	if c.env == nil {
		c.env = os.Getenv
		if c.environ == nil {
			c.environ = os.Environ
		}
	}
	if c.environ == nil {
		c.environ = func() []string { return nil }
	}
	if c.home == "" {
		c.home, _ = os.UserHomeDir()
	}
	return c
}

const (
	// docTTL is how long a fetched document is reused.
	docTTL = 15 * time.Minute
	// maxDocument bounds one package document; full documents of packages
	// with thousands of versions run to tens of megabytes.
	maxDocument = 256 << 20
)

// docRequest is the request for name's document: full asks for the complete
// document with publish times instead of the abbreviated one.
func docRequest(registry, auth, name string, full bool) fetch.Request {
	// Scoped names keep their @ and encode the slash: @scope%2fname.
	escaped := strings.Replace(url.PathEscape(name), "%40", "@", 1)
	accept := "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8"
	if full {
		accept = "application/json"
	}
	return fetch.Request{URL: registry + escaped, Auth: auth, Header: http.Header{"Accept": {accept}}, MaxBody: maxDocument}
}

// packument fetches the document for name from registry once per registry
// and credential, however many callers ask concurrently. A document is
// reused for docTTL; a failure is not kept, so the next caller asks again.
//
// A failure reads as every ecosystem words it, naming the registry's host
// and not the package, which the caller names: "host: 500 Internal Server
// Error", "host: 401 Unauthorized (credentials missing)", "host:
// unreadable answer for name".
func (c *registryClient) packument(ctx context.Context, cfg *registryConfig, registry, name string, full bool) (*packument, error) {
	auth := cfg.authFor(registry, name)
	doc, err := fetch.Get(ctx, c.fetch, c.docs, docRequest(registry, auth, name, full), func(resp *fetch.Response) (*packument, error) {
		doc, err := decodePackument(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("%s: unreadable answer for %s", fetch.Host(registry), name)
		}
		c.fetched.Add(1)
		return doc, nil
	})
	if err != nil {
		return nil, accessProblem(err, auth != "")
	}
	return doc, nil
}

// accessProblem is a 401 or 403 as every ecosystem words it: "host: 401
// Unauthorized (credentials missing)" when none were sent, "(credentials
// refused)" when they were. Other errors are returned as they are.
func accessProblem(err error, sent bool) error {
	var fe *fetch.Error
	if !errors.As(err, &fe) || fe.StatusCode != http.StatusUnauthorized && fe.StatusCode != http.StatusForbidden {
		return err
	}
	noted := *fe
	noted.Reason += " (credentials missing)"
	if sent {
		noted.Reason = fe.Reason + " (credentials refused)"
	}
	return &noted
}

// resetConfig forgets the configuration read from .npmrc, .yarnrc,
// .yarnrc.yml, and bunfig.toml, so the next lookup reads them again.
func (c *registryClient) resetConfig() {
	c.mu.Lock()
	c.configs = map[string]*registryConfig{}
	c.berry = map[string]bool{}
	c.pnpm = map[string]string{}
	c.yarnGate = map[string]yarnGates{}
	c.mu.Unlock()
}

// docID is what docRequest makes a request of.
type docID struct {
	registry, auth, name string
	full                 bool
}

// cachedDoc returns a document already fetched for name from registry with
// auth, or nil. It does not wait for a fetch in flight.
func (c *registryClient) cachedDoc(registry, auth, name string) *packument {
	for _, full := range []bool{false, true} {
		id := docID{registry, auth, name, full}
		key, ok := c.docKeys.Load(id)
		if !ok {
			key, _ = c.docKeys.LoadOrStore(id, fetch.Key(docRequest(registry, auth, name, full)))
		}
		if doc, ok := c.docs.Peek(key.(string)); ok && doc != nil {
			return doc
		}
	}
	return nil
}

// bulkAdvisory is one entry of the registry's bulk advisory response.
type bulkAdvisory struct {
	Title              string `json:"title"`
	URL                string `json:"url"`
	Severity           string `json:"severity"`
	VulnerableVersions string `json:"vulnerable_versions"`
}

// advisories asks a registry's bulk advisory endpoint, which npm audit uses,
// about the given versions of each package in one request.
func (c *registryClient) advisories(ctx context.Context, registry, auth string, versions map[string][]string) (map[string][]bulkAdvisory, error) {
	// The endpoint answers each package on its own, so a command's memo
	// keeps each package's answer, for the same versions, apart.
	memo := fetch.MemoFrom(ctx)
	key := func(name string) string {
		return "npm-advisories\x00" + registry + "\x00" + fetch.CredentialID(registry, auth) + "\x00" + name + "\x00" + strings.Join(versions[name], "\x00")
	}
	out := map[string][]bulkAdvisory{}
	if memo != nil {
		asked := map[string][]string{}
		for name, list := range versions {
			if kept, ok := memo.Kept(key(name)); ok {
				if found := kept.([]bulkAdvisory); found != nil {
					out[name] = found
				}
				continue
			}
			asked[name] = list
		}
		if len(asked) == 0 {
			return out, nil
		}
		found, err := c.askAdvisories(ctx, registry, auth, asked)
		if err != nil {
			return nil, err
		}
		for name := range asked {
			memo.Keep(key(name), found[name])
			if found[name] != nil {
				out[name] = found[name]
			}
		}
		return out, nil
	}
	return c.askAdvisories(ctx, registry, auth, versions)
}

func (c *registryClient) askAdvisories(ctx context.Context, registry, auth string, versions map[string][]string) (map[string][]bulkAdvisory, error) {
	body, err := json.Marshal(versions)
	if err != nil {
		return nil, err
	}
	resp, err := c.fetch.Do(ctx, fetch.Request{
		Method: http.MethodPost, URL: registry + "-/npm/v1/security/advisories/bulk", Auth: auth, Body: body,
		Header: http.Header{"Content-Type": {"application/json"}},
	})
	if err != nil {
		return nil, accessProblem(err, auth != "") // the context's error, or "host: reason"
	}
	var out map[string][]bulkAdvisory
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("%s: unreadable advisories answer", fetch.Host(registry))
	}
	return out, nil
}

// noAdvisoryEndpoint reports whether a registry answered the bulk advisory
// request as one that does not offer it, as Verdaccio, GitHub Packages,
// and most private registries do, rather than failing at it.
func noAdvisoryEndpoint(err error) bool {
	switch fetch.StatusCode(err) {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	}
	return false
}

// maxConcurrentFetches bounds simultaneous registry requests.
const maxConcurrentFetches = 16

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	type job struct{ i, j int }
	var jobs []job
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source != "" {
				jobs = append(jobs, job{i, j})
			}
		}
	}
	sem := make(chan struct{}, maxConcurrentFetches)
	var wg sync.WaitGroup
	now := timeNow()
	// Every dependency on the same document under the same gate shares one
	// version list: a package can have thousands of versions, and nothing
	// in the list depends on the project beyond the gate.
	// Projects that declare engines.node share one list per range.
	type listKey struct {
		doc  *packument
		gate *releaseGate
		name string
		node string
	}
	var listMu sync.Mutex
	lists := map[listKey][]ecosystem.PublishedVersion{}
	sharedList := func(doc *packument, name string, gate *releaseGate, node *nodeFloor) []ecosystem.PublishedVersion {
		key := listKey{doc: doc, gate: gate, name: name}
		if node != nil {
			key.node = node.declared
		}
		listMu.Lock()
		defer listMu.Unlock()
		list, ok := lists[key]
		if !ok {
			list = publishedList(doc, name, gate, now, node)
			lists[key] = list
		}
		return list
	}
	unread := a.fetchBeside(ctx, projects, sem)
	for _, jb := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if err := ctx.Err(); err != nil {
			// Cancelled: start nothing more.
			out[jb.i][jb.j].Err = err.Error()
			continue
		}
		wg.Add(1)
		go func(jb job) {
			defer wg.Done()
			defer func() { <-sem }()
			project := projects[jb.i]
			dep := project.Dependencies[jb.j]
			cfg := a.client.projectConfig(project)
			// Publish times come only in the full document, which can be
			// megabytes; fetch it only when a gate could hide a version.
			gate := cfg.gateFor(dep.Name)
			doc, err := a.client.packument(ctx, cfg, dep.Source, dep.Name, gate != nil)
			if err != nil {
				out[jb.i][jb.j].Err = err.Error()
				return
			}
			for _, other := range project.Dependencies {
				doc.peerAsks(other.Name) // for Blockers, which must answer at once
			}
			assessFromPackument(&out[jb.i][jb.j], dep, doc)
			out[jb.i][jb.j].Versions = sharedList(doc, dep.Name, gate, a.nodeFor(project, dep))
			if len(unread) > 0 {
				for _, b := range a.beside(project, dep) {
					if err := unread[[2]string{b.dep.Source, b.dep.Name}]; err != nil {
						out[jb.i][jb.j].Unanswered = append(out[jb.i][jb.j].Unanswered, ecosystem.SourceProblem{
							Source: b.dep.Source, Err: fmt.Sprintf("%v (%s, beside it in %s)", err, b.dep.Name, b.project.Name)})
						break
					}
				}
			}
			if refuses := a.besideRefuses(project, dep, doc); refuses != nil {
				out[jb.i][jb.j].Versions = slices.Clone(out[jb.i][jb.j].Versions)
				for i := range out[jb.i][jb.j].Versions {
					v := &out[jb.i][jb.j].Versions[i]
					if why := refuses(v.Version); why != "" && v.Compat != ecosystem.Incompatible {
						v.Compat, v.Reason, v.WarnOnly = ecosystem.Incompatible, why, true
					}
				}
			}
			out[jb.i][jb.j].Recommended = recommended(doc)
			if movable(project, dep) {
				a.picks.Set(project, dep, updatePick(out[jb.i][jb.j].Versions, out[jb.i][jb.j].Recommended, dep.EffectiveSpec))
			}
			if dep.Resolved == "" && dep.Role != ecosystem.RoleTransitive {
				out[jb.i][jb.j].AdvisoryVersion = installPick(out[jb.i][jb.j].Versions, doc.DistTags, dep.EffectiveSpec)
			}
		}(jb)
	}
	wg.Wait()
	a.readLockedPeers(ctx, projects)
	a.assessAdvisories(ctx, projects, out)
	return out
}

// fetchBeside reads the documents besideRefuses needs, as many at once as
// sem lets, and returns why it could not read some, by source and name.
func (a *Adapter) fetchBeside(ctx context.Context, projects []ecosystem.Project, sem chan struct{}) map[[2]string]error {
	seen := map[[2]string]bool{}
	unread := map[[2]string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, project := range projects {
		for _, dep := range project.Dependencies {
			for _, b := range a.beside(project, dep) {
				key := [2]string{b.dep.Source, b.dep.Name}
				cfg := a.client.projectConfig(b.project)
				if seen[key] || cfg.peers.legacy {
					continue
				}
				seen[key] = true
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					wg.Wait()
					return unread
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					if _, err := a.client.packument(ctx, cfg, b.dep.Source, b.dep.Name, false); err != nil {
						mu.Lock()
						unread[key] = err
						mu.Unlock()
					}
				}()
			}
		}
	}
	wg.Wait()
	return unread
}

// assessFromPackument fills Deprecated, the resolved version's deprecation.
func assessFromPackument(result *ecosystem.Assessment, dep ecosystem.Dependency, doc *packument) {
	if dep.Resolved != "" {
		if meta, ok := doc.Versions[dep.Resolved]; ok {
			result.Deprecated = meta.deprecation()
		}
	}
}

// publishedList is every version of doc that node-semver reads, newest
// first, as npm view lists them. Versions a release-age gate holds back
// are kept and marked Unlisted, with the reason, since the package manager would refuse to
// install them now. Deprecated versions stay listed: npm still installs
// them when nothing else matches. Publish times are known only from the
// full document. With node, the project's engines.node, Compat says
// whether each version's own engines.node allows the oldest Node.js the
// project declares; without it, Compat is left unknown.
func publishedList(doc *packument, name string, gate *releaseGate, now time.Time, node *nodeFloor) []ecosystem.PublishedVersion {
	allowed := gateFilter(doc, name, gate, now)
	type entry struct {
		v   npmsemver.Version
		raw string
	}
	entries := make([]entry, 0, len(doc.Versions))
	for raw := range doc.Versions {
		if v, err := npmsemver.Parse(raw); err == nil {
			entries = append(entries, entry{v, raw})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if c := npmsemver.Compare(entries[i].v, entries[j].v); c != 0 {
			return c > 0
		}
		return entries[i].raw < entries[j].raw
	})
	out := make([]ecosystem.PublishedVersion, len(entries))
	for i, e := range entries {
		meta := doc.Versions[e.raw]
		out[i] = ecosystem.PublishedVersion{
			Version: e.raw, Published: doc.publishTime(e.raw), Deprecated: meta.deprecation(),
			Prerelease: e.v.IsPrerelease(), Unlisted: !allowed(e.raw),
		}
		out[i].Compat, out[i].Reason = node.compat(e.raw, nodeEngine(meta.Engines))
		// npm installs such a version with an EBADENGINE warning (unless
		// engine-strict is set): u passes it over, but an installed one
		// stays usable.
		out[i].WarnOnly = out[i].Compat == ecosystem.Incompatible
		if out[i].Unlisted {
			out[i].Reason = gate.reason(e.raw)
		}
	}
	return out
}

// recommended is the version npm installs for a new dependency and shows
// as npm outdated's Latest: doc's latest dist-tag, or, when that version is
// deprecated, what npm-pick-manifest picks for "*" instead: the highest
// stable version, preferring versions that are not deprecated. Empty when
// the tag names no published version.
func recommended(doc *packument) string {
	latest := doc.DistTags["latest"]
	meta, ok := doc.Versions[latest]
	if !ok {
		return ""
	}
	if _, err := npmsemver.Parse(latest); err != nil {
		return ""
	}
	if !meta.isDeprecated() {
		return latest
	}
	var best npmsemver.Version
	bestRaw, bestDeprecated := "", true
	for raw, m := range doc.Versions {
		v, err := npmsemver.Parse(raw)
		if err != nil || v.IsPrerelease() {
			continue
		}
		deprecated := m.isDeprecated()
		switch {
		case bestRaw == "",
			bestDeprecated && !deprecated,
			bestDeprecated == deprecated && npmsemver.Compare(v, best) > 0:
			best, bestRaw, bestDeprecated = v, raw, deprecated
		}
	}
	if bestRaw == "" {
		return latest
	}
	return bestRaw
}

// gateFilter reports which versions of name a release-age gate lets the
// package manager install now. Versions with no recorded publish time pass.
func gateFilter(doc *packument, name string, gate *releaseGate, now time.Time) func(string) bool {
	return func(version string) bool {
		if gate == nil || len(doc.Time) == 0 || gate.exempt(name, version) {
			return true
		}
		published := doc.publishTime(version)
		return published.IsZero() || now.Sub(published) >= gate.min
	}
}

// installPick is the version an install without a lockfile takes for spec:
// a dist-tag's, or npm update's choice.
func installPick(versions []ecosystem.PublishedVersion, tags map[string]string, spec string) string {
	if spec == "" {
		spec = "latest"
	}
	if tagged, ok := tags[spec]; ok {
		return tagged
	}
	return updatePick(versions, tags["latest"], spec)
}

// assessAdvisories sends one bulk advisory request per registry for every
// resolved version, or a declaration's AdvisoryVersion where no lockfile
// has one, then attaches each advisory whose range covers it.
//
// When a registry's bulk endpoint fails or does not exist (Verdaccio, GitHub
// Packages, most private registries), only packages from npm's public
// registry are asked about through OSV instead: package names are private
// information, and a private registry's names must not leave the network.
// Every other package of that registry is left unchecked: with a NotChecked
// AdvisoryErr when the registry has no such endpoint, a deliberate skip as
// for dependencies with no registry or no version, and with the
// failure itself when the registry failed to answer, which leaves the
// result incomplete.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment) {
	type registryBatch struct {
		auth     string
		versions map[string][]string
	}
	type ref struct{ i, j int }
	batches := map[string]*registryBatch{}
	shareable := map[ref]bool{}
	version := func(i, j int) string { return cmp.Or(projects[i].Dependencies[j].Resolved, out[i][j].AdvisoryVersion) }
	for i, project := range projects {
		cfg := a.client.projectConfig(project)
		for j, dep := range project.Dependencies {
			switch {
			case dep.Source == "":
				out[i][j].AdvisoryErr = ecosystem.NotChecked + "not installed from a registry"
				continue
			case version(i, j) == "":
				out[i][j].AdvisoryErr = ecosystem.NoVersion
				continue
			}
			shareable[ref{i, j}] = publicPackage(cfg, dep.Source, dep.Name)
			b := batches[dep.Source]
			if b == nil {
				b = &registryBatch{auth: cfg.authorization(dep.Source), versions: map[string][]string{}}
				batches[dep.Source] = b
			}
			if v := version(i, j); !containsString(b.versions[dep.Name], v) {
				b.versions[dep.Name] = append(b.versions[dep.Name], v)
			}
		}
	}
	for registry, batch := range batches {
		var refs []ref
		for i, project := range projects {
			for j, dep := range project.Dependencies {
				if dep.Source == registry && version(i, j) != "" {
					refs = append(refs, ref{i, j})
				}
			}
		}
		if err := ctx.Err(); err != nil {
			for _, r := range refs {
				out[r.i][r.j].AdvisoryErr = err.Error()
			}
			continue
		}
		found, err := a.client.advisories(ctx, registry, batch.auth, batch.versions)
		if err == nil {
			for _, r := range refs {
				dep := projects[r.i].Dependencies[r.j]
				auth := a.client.projectConfig(projects[r.i]).authFor(registry, dep.Name)
				out[r.i][r.j].Advisories = matchAdvisories(found[dep.Name], version(r.i, r.j), a.client.cachedDoc(registry, auth, dep.Name))
			}
			continue
		}
		var public []ref
		var queries []osv.Query
		for _, r := range refs {
			if !shareable[r] {
				out[r.i][r.j].AdvisoryErr = unshared(registry, err)
				continue
			}
			dep := projects[r.i].Dependencies[r.j]
			public = append(public, r)
			queries = append(queries, osv.Query{Ecosystem: osv.EcosystemNPM, Name: dep.Name, Version: version(r.i, r.j)})
		}
		if len(queries) == 0 {
			continue
		}
		var results [][]ecosystem.Advisory
		var osvErr error
		if ctx.Err() != nil {
			osvErr = ctx.Err()
		} else {
			results, osvErr = a.osv.Advisories(ctx, queries, Versioning{}.Compare)
		}
		for k, r := range public {
			if osvErr != nil {
				out[r.i][r.j].AdvisoryErr = fmt.Sprintf("%v; %v", err, osvErr)
				continue
			}
			out[r.i][r.j].Advisories = results[k]
		}
	}
}

// unshared is the AdvisoryErr of a package only registry may be asked about,
// after its bulk endpoint failed with err.
func unshared(registry string, err error) string {
	if noAdvisoryEndpoint(err) {
		return ecosystem.NotChecked + fetch.Host(registry) + " has no advisory endpoint, and its packages are not sent to a public advisory service"
	}
	return err.Error()
}

// publicRegistryHosts serve npm's public registry; registry.yarnpkg.com is
// the same registry under yarn's domain. Mirrors are not listed: some also
// host private packages.
var publicRegistryHosts = map[string]bool{"registry.npmjs.org": true, "registry.yarnpkg.com": true}

// publicPackage reports whether name, served by registry, may be sent to a
// public service such as OSV. The registry must be npm's public one, and a
// scoped name must not be fetched with a credential, because npm also hosts
// private scoped packages for signed-in users.
func publicPackage(cfg *registryConfig, registry, name string) bool {
	return isPublicRegistry(registry) && (scopeOf(name) == "" || !cfg.hasCredential(registry, name))
}

// matchAdvisories keeps the advisories whose vulnerable range includes
// version. The bulk endpoint answers for the batch, so each row checks its
// own version. With the package's document, each advisory's Fixed is the
// lowest stable version at or above version outside the vulnerable range.
func matchAdvisories(advisories []bulkAdvisory, version string, doc *packument) []ecosystem.Advisory {
	out := []ecosystem.Advisory{}
	v, err := npmsemver.Parse(version)
	if err != nil {
		return out
	}
	for _, adv := range advisories {
		r, err := npmsemver.ParseRange(adv.VulnerableVersions)
		if err != nil || !r.Satisfies(v) {
			continue
		}
		out = append(out, ecosystem.Advisory{Title: adv.Title, Severity: adv.Severity, URL: adv.URL,
			Range: adv.VulnerableVersions, Fixed: fixedVersion(doc, v, r)})
	}
	return out
}

func fixedVersion(doc *packument, resolved npmsemver.Version, vulnerable npmsemver.Range) string {
	if doc == nil {
		return ""
	}
	var best npmsemver.Version
	found := false
	for raw := range doc.Versions {
		c, err := npmsemver.Parse(raw)
		if err != nil || len(c.Prerelease) > 0 || npmsemver.Compare(c, resolved) < 0 || vulnerable.Satisfies(c) {
			continue
		}
		if !found || npmsemver.Compare(c, best) < 0 {
			best, found = c, true
		}
	}
	if !found {
		return ""
	}
	return best.String()
}

func containsString(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

// Registry exposes npm-registry lookups to other adapters whose packages are
// published to npm, such as LibMan's jsDelivr and unpkg providers.
type Registry struct {
	client *registryClient
	osv    *osv.Client
}

// Registry returns the adapter's registry client, sharing its cache.
func (a *Adapter) Registry() *Registry { return &Registry{client: a.client, osv: a.osv} }

// Package is what the registry says about one package.
type Package struct {
	Latest   string
	Versions []string
	// Deprecated maps a version to its deprecation message.
	Deprecated map[string]string
	// Registry is the registry that answered.
	Registry string
	// Public reports whether that is npm's public registry
	// (registry.npmjs.org or registry.yarnpkg.com). Only then is the name
	// known to be a public package that may be sent to OSV or linked to
	// npmjs.com.
	Public bool
}

// ResetConfig forgets the registry configuration read so far, so the next
// lookup reads .npmrc again. Call it when reloading a workspace.
func (r *Registry) ResetConfig() { r.client.resetConfig() }

// ConfigInputs lists the .npmrc files Lookup and Audit read for dir,
// including ones that do not exist yet.
func (r *Registry) ConfigInputs(dir string) []string { return r.client.configInputs(dir, flavorNPM) }

// RegistryFor is the registry .npmrc in dir names for name: the one Lookup
// asks.
func (r *Registry) RegistryFor(dir, name string) string {
	return r.client.config(dir, flavorNPM).registryFor(name)
}

// Lookup fetches name from the registry configured for dir by .npmrc.
func (r *Registry) Lookup(ctx context.Context, dir, name string) (*Package, error) {
	cfg := r.client.config(dir, flavorNPM)
	registry := cfg.registryFor(name)
	doc, err := r.client.packument(ctx, cfg, registry, name, false)
	if err != nil {
		return nil, err
	}
	pkg := &Package{Latest: doc.DistTags["latest"], Deprecated: map[string]string{}, Registry: registry, Public: isPublicRegistry(registry)}
	for version, meta := range doc.Versions {
		pkg.Versions = append(pkg.Versions, version)
		var message string
		if len(meta.Deprecated) > 0 && json.Unmarshal(meta.Deprecated, &message) == nil && message != "" {
			pkg.Deprecated[version] = message
		}
	}
	return pkg, nil
}

// Audit asks the default registry configured for dir which of the given
// package versions have advisories, in one request, or OSV when that
// registry has no bulk advisory endpoint. Every name may go to OSV, so
// callers must pass only names known to be public: a library from a public
// CDN, or a package Lookup found with Public set. The returned function
// lists the advisories affecting one name and version.
func (r *Registry) Audit(ctx context.Context, dir string, versions map[string][]string) (func(name, version string) []ecosystem.Advisory, error) {
	cfg := r.client.config(dir, flavorNPM)
	auth := cfg.authorization(cfg.registry)
	found, err := r.client.advisories(ctx, cfg.registry, auth, versions)
	if err == nil {
		return func(name, version string) []ecosystem.Advisory {
			return matchAdvisories(found[name], version, r.client.cachedDoc(cfg.registry, auth, name))
		}, nil
	}
	if ctx.Err() != nil || r.osv == nil {
		return nil, err
	}
	var queries []osv.Query
	for name, list := range versions {
		for _, version := range list {
			queries = append(queries, osv.Query{Ecosystem: osv.EcosystemNPM, Name: name, Version: version})
		}
	}
	results, osvErr := r.osv.Advisories(ctx, queries, Versioning{}.Compare)
	if osvErr != nil {
		return nil, fmt.Errorf("%v; %v", err, osvErr)
	}
	byKey := map[string][]ecosystem.Advisory{}
	for k, q := range queries {
		byKey[q.Name+"@"+q.Version] = results[k]
	}
	return func(name, version string) []ecosystem.Advisory {
		if list := byKey[name+"@"+version]; list != nil {
			return list
		}
		return []ecosystem.Advisory{}
	}, nil
}
