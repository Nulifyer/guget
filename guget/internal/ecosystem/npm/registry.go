package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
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

	mu      sync.Mutex
	configs map[string]*registryConfig // dir + flavor -> configuration
	berry   map[string]bool            // manifest -> uses yarn 2+
	// docs holds package documents by request (registry, name, abbreviated
	// or full, credential).
	docs *fetch.Cache[*packument]
}

// packument is the part of a package document guget reads. The abbreviated
// document the install endpoint serves has no publish times; the full one,
// fetched only when a release-age gate needs them, has Time.
type packument struct {
	DistTags map[string]string `json:"dist-tags"`
	Versions map[string]struct {
		Deprecated json.RawMessage `json:"deprecated"`
	} `json:"versions"`
	// Time maps each version (and "created", "modified") to its publish time.
	Time map[string]string `json:"time"`
}

func newRegistryClient(opts Options) *registryClient {
	c := &registryClient{fetch: fetch.New(fetch.Options{HTTP: opts.HTTP}), home: opts.Home, env: opts.Env,
		configs: map[string]*registryConfig{}, berry: map[string]bool{}, docs: fetch.NewCache[*packument](docTTL)}
	if c.env == nil {
		c.env = os.Getenv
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

// packument fetches the document for name once per registry and credential,
// however many callers ask concurrently. A document is reused for docTTL; a
// failure is not kept, so the next caller asks again.
func (c *registryClient) packument(ctx context.Context, cfg *registryConfig, name string, full bool) (*packument, error) {
	registry := cfg.registryFor(name)
	doc, err := fetch.Get(ctx, c.fetch, c.docs, docRequest(registry, cfg.authorization(registry), name, full), func(resp *fetch.Response) (*packument, error) {
		var doc packument
		if err := json.Unmarshal(resp.Body, &doc); err != nil {
			return nil, err
		}
		return &doc, nil
	})
	if err != nil && !fetch.IsContext(err) {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return doc, err
}

// resetConfig forgets the configuration read from .npmrc, .yarnrc,
// .yarnrc.yml, and bunfig.toml, so the next lookup reads them again.
func (c *registryClient) resetConfig() {
	c.mu.Lock()
	c.configs = map[string]*registryConfig{}
	c.berry = map[string]bool{}
	c.mu.Unlock()
}

// cachedDoc returns a document already fetched for name from registry with
// auth, or nil. It does not wait for a fetch in flight.
func (c *registryClient) cachedDoc(registry, auth, name string) *packument {
	for _, full := range []bool{false, true} {
		if doc, ok := c.docs.Peek(fetch.Key(docRequest(registry, auth, name, full))); ok && doc != nil {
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
	body, err := json.Marshal(versions)
	if err != nil {
		return nil, err
	}
	resp, err := c.fetch.Do(ctx, fetch.Request{
		Method: http.MethodPost, URL: registry + "-/npm/v1/security/advisories/bulk", Auth: auth, Body: body,
		Header: http.Header{"Content-Type": {"application/json"}},
	})
	if err != nil {
		if fetch.IsContext(err) {
			return nil, err
		}
		return nil, fmt.Errorf("advisories: %w", err)
	}
	var out map[string][]bulkAdvisory
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("advisories: %w", err)
	}
	return out, nil
}

// maxConcurrentFetches bounds simultaneous registry requests.
const maxConcurrentFetches = 16

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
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
			var gate *releaseGate
			if cfg.gate.active() && !cfg.gate.exempt(dep.Name, "") {
				gate = &cfg.gate
			}
			doc, err := a.client.packument(ctx, cfg, dep.Name, gate != nil)
			if err != nil {
				out[jb.i][jb.j].Err = err.Error()
				return
			}
			assessFromPackument(&out[jb.i][jb.j], dep, doc, gate, now)
		}(jb)
	}
	wg.Wait()
	a.assessAdvisories(ctx, projects, out)
	return out
}

// assessFromPackument fills Wanted, Latest, and Deprecated. Under a release
// gate, versions published less than the gate's age before now are not
// offered, because the package manager would refuse to install them: Wanted
// skips them, and a too-new latest falls back to the newest older version
// that passes. Versions with no recorded publish time pass.
func assessFromPackument(result *ecosystem.Assessment, dep ecosystem.Dependency, doc *packument, gate *releaseGate, now time.Time) {
	allowed := func(version string) bool {
		if gate == nil || len(doc.Time) == 0 || gate.exempt(dep.Name, version) {
			return true
		}
		published, err := time.Parse(time.RFC3339, doc.Time[version])
		return err != nil || now.Sub(published) >= gate.min
	}
	var versions []npmsemver.Version
	for raw := range doc.Versions {
		if v, err := npmsemver.Parse(raw); err == nil && allowed(raw) {
			versions = append(versions, v)
		}
	}
	result.Latest = doc.DistTags["latest"]
	if result.Latest != "" && !allowed(result.Latest) {
		result.Latest = ""
		if tag, err := npmsemver.Parse(doc.DistTags["latest"]); err == nil {
			var best npmsemver.Version
			for _, v := range versions {
				if npmsemver.Compare(v, tag) < 0 && (len(v.Prerelease) == 0 || len(tag.Prerelease) > 0) &&
					(result.Latest == "" || npmsemver.Compare(v, best) > 0) {
					best, result.Latest = v, v.String()
				}
			}
		}
	}
	if r, err := npmsemver.ParseRange(dep.EffectiveSpec); err == nil {
		if best, ok := npmsemver.MaxSatisfying(versions, r); ok {
			result.Wanted = best.String()
		}
	}
	if dep.Resolved != "" {
		if meta, ok := doc.Versions[dep.Resolved]; ok && len(meta.Deprecated) > 0 {
			var message string
			if json.Unmarshal(meta.Deprecated, &message) == nil && message != "" {
				result.Deprecated = message
			}
		}
	}
}

// assessAdvisories sends one bulk advisory request per registry for every
// resolved version, then attaches each advisory whose range covers it.
//
// When a registry's bulk endpoint fails or does not exist (Verdaccio, GitHub
// Packages, most private registries), only packages from npm's public
// registry are asked about through OSV instead: package names are private
// information, and a private registry's names must not leave the network.
// Every other package of that registry gets a NotChecked AdvisoryErr, as do
// dependencies with no registry or no locked version.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment) {
	type registryBatch struct {
		auth     string
		versions map[string][]string
	}
	type ref struct{ i, j int }
	batches := map[string]*registryBatch{}
	shareable := map[ref]bool{}
	for i, project := range projects {
		cfg := a.client.projectConfig(project)
		for j, dep := range project.Dependencies {
			switch {
			case dep.Source == "":
				out[i][j].AdvisoryErr = ecosystem.NotChecked + "not installed from a registry"
				continue
			case dep.Resolved == "":
				out[i][j].AdvisoryErr = ecosystem.NotChecked + "no lockfile pins a version"
				continue
			}
			shareable[ref{i, j}] = publicPackage(cfg, dep.Source, dep.Name)
			b := batches[dep.Source]
			if b == nil {
				b = &registryBatch{auth: cfg.authorization(dep.Source), versions: map[string][]string{}}
				batches[dep.Source] = b
			}
			if !containsString(b.versions[dep.Name], dep.Resolved) {
				b.versions[dep.Name] = append(b.versions[dep.Name], dep.Resolved)
			}
		}
	}
	for registry, batch := range batches {
		var refs []ref
		for i, project := range projects {
			for j, dep := range project.Dependencies {
				if dep.Source == registry && dep.Resolved != "" {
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
				out[r.i][r.j].Advisories = matchAdvisories(found[dep.Name], dep.Resolved, a.client.cachedDoc(registry, batch.auth, dep.Name))
			}
			continue
		}
		var public []ref
		var queries []osv.Query
		for _, r := range refs {
			if !shareable[r] {
				out[r.i][r.j].AdvisoryErr = fmt.Sprintf("%s%s gave no advisories (%v), and a package from a private registry is not sent to a public advisory service", ecosystem.NotChecked, registry, err)
				continue
			}
			dep := projects[r.i].Dependencies[r.j]
			public = append(public, r)
			queries = append(queries, osv.Query{Ecosystem: osv.EcosystemNPM, Name: dep.Name, Version: dep.Resolved})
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
				out[r.i][r.j].AdvisoryErr = fmt.Sprintf("%v; OSV: %v", err, osvErr)
				continue
			}
			out[r.i][r.j].Advisories = results[k]
		}
	}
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
	return isPublicRegistry(registry) && (scopeOf(name) == "" || cfg.authorization(registry) == "")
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

// Lookup fetches name from the registry configured for dir by .npmrc.
func (r *Registry) Lookup(ctx context.Context, dir, name string) (*Package, error) {
	cfg := r.client.config(dir, flavorNPM)
	doc, err := r.client.packument(ctx, cfg, name, false)
	if err != nil {
		return nil, err
	}
	registry := cfg.registryFor(name)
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
		return nil, fmt.Errorf("%v; OSV: %v", err, osvErr)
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
