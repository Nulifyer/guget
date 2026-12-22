package cargo

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"bytes"
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

const (
	// maxConcurrentFetches bounds simultaneous index requests.
	maxConcurrentFetches = 8
	// cacheTTL is how long a crate's index file is trusted before it is
	// asked for again (with its ETag).
	cacheTTL = 15 * time.Minute
	// maxIndexFile bounds one index file; the largest crates.io files are
	// a few megabytes.
	maxIndexFile = 64 << 20
)

// registryInfo is how to reach the registry a Dependency.Source names.
type registryInfo struct {
	index    string // sparse index base URL, ending in /
	err      string // why the registry cannot be asked, when index is empty
	cratesIO bool
	// label names a registry other than crates.io for messages: "registry
	// acme", "source vendored-sources".
	label string
	// cred is how to get a credential should the registry require one; nil
	// for crates.io, which never does.
	cred *credentialPlan
	// client sends the registry's requests through Cargo's http.proxy and
	// http.cainfo; nil uses the adapter's own client.
	client *fetch.Client
}

// sourceFor is the Source of a registry dependency declared in dir: the
// crates.io index, an alternate registry's sparse index from Cargo's
// configuration (after any source replacement), or the registry's name
// when it cannot be reached.
func (a *Adapter) sourceFor(dir string, d *depEntry) string {
	cfg := a.cargoConfig(dir)
	if d.registryIndex != "" {
		info := a.sparseInfo(cfg, dir, d.registryIndex, "", "registry-index "+d.registryIndex)
		return a.remember(info, d.registryIndex, "a registry-index URL")
	}
	name := d.registry
	if name == "" {
		name = "crates-io"
	}
	// [source.crates-io] replace-with = "mirror" sends Cargo, and guget,
	// to the replacement instead. A replaced crates.io is a private source:
	// its crates are never reported as crates.io's.
	if target, replaced := cfg.replacement(name); replaced {
		if src := cfg.Sources[target]; src.Registry != "" {
			return a.remember(a.sparseInfo(cfg, dir, src.Registry, "", "source "+target), target, "source "+target)
		}
		if a.registryIndexOf(cfg, target) == "" {
			return a.remember(registryInfo{err: fmt.Sprintf("%s is replaced by source %s, which guget cannot read", registryLabel(name), target)}, target, "source "+target)
		}
		name = target
	} else if name == "crates-io" {
		return a.remember(registryInfo{index: a.index, cratesIO: true, client: a.clientFor(cfg)}, a.index, "")
	}
	index := a.registryIndexOf(cfg, name)
	if index == "" {
		return a.remember(registryInfo{err: fmt.Sprintf("alternate registry %s is not configured in .cargo/config.toml", name)}, name, "registry "+name)
	}
	return a.remember(a.sparseInfo(cfg, dir, index, name, "alternate registry "+name), name, "registry "+name)
}

func registryLabel(name string) string {
	if name == "crates-io" {
		return "crates.io"
	}
	return "registry " + name
}

// sparseInfo checks that index is a sparse index Cargo would read over
// HTTP; git indexes need a clone, which guget does not do. name is the
// registry's name in the configuration, or empty to find it by index URL,
// as Cargo does to look up credentials.
func (a *Adapter) sparseInfo(cfg cargoConfig, dir, index, name, what string) registryInfo {
	if !strings.HasPrefix(index, "sparse+") {
		return registryInfo{err: what + " uses a git index; guget reads only sparse indexes"}
	}
	if name == "" {
		name = a.registryNameOf(cfg, index)
	}
	return registryInfo{
		index:  withSlash(strings.TrimPrefix(index, "sparse+")),
		cred:   a.credentialPlan(cfg, dir, index, name),
		client: a.clientFor(cfg),
	}
}

// remember records how to reach a source and returns the Source to report:
// the index URL, or fallback when there is none. The latest Load wins, so
// that a configuration change takes effect.
func (a *Adapter) remember(info registryInfo, fallback, label string) string {
	info.label = label
	source := info.index
	if source == "" {
		source = fallback
	}
	a.mu.Lock()
	a.registries[source] = info
	a.mu.Unlock()
	return source
}

// clientOf is the client that reaches info's registry.
func (a *Adapter) clientOf(info registryInfo) *fetch.Client {
	if info.client != nil {
		return info.client
	}
	return a.fetch
}

// indexPath is where a crate's file lives in a sparse index.
func indexPath(name string) string {
	name = strings.ToLower(name)
	switch len(name) {
	case 0:
		return ""
	case 1:
		return "1/" + name
	case 2:
		return "2/" + name
	case 3:
		return "3/" + name[:1] + "/" + name
	}
	return name[:2] + "/" + name[2:4] + "/" + name
}

// crateFile is one crate's parsed index file and the ETag it came with.
type crateFile struct {
	versions []indexVersion
	etag     string
}

type indexVersion struct {
	name   string // the crate's name as published, which may differ in case
	raw    string
	v      version
	yanked bool
	// pubtime is when the version was published, for indexes that say.
	pubtime time.Time
	deps    []indexDep
	// rustVersion is the Rust version the version needs, nil when the
	// index does not say.
	rustVersion *rustVersion
	// cksum is the .crate file's SHA-256, which Cargo.lock records.
	cksum string
	// features are the version's features, features2 merged in.
	features map[string][]string
	links    string
	// schema is the entry's index format (v), 1 when unset.
	schema int
}

// indexDep is one dependency of a version, as the index lists it.
type indexDep struct {
	Name     string `json:"name"`
	Req      string `json:"req"`
	Optional bool   `json:"optional"`
	Target   string `json:"target"`
	Kind     string `json:"kind"`
	// Package is the crate's real name when the dependency renames it.
	Package         string   `json:"package"`
	Features        []string `json:"features"`
	DefaultFeatures *bool    `json:"default_features"`
	// Registry is the index of the registry the dependency comes from,
	// when it is not the one listing it.
	Registry *string `json:"registry"`
}

// crate returns the versions the registry lists for name, from the cache
// while it is fresh, revalidating with the file's ETag once it is not.
// Callers asking at once share one request; a failure is not cached.
func (a *Adapter) crate(ctx context.Context, info registryInfo, name string) ([]indexVersion, error) {
	path := indexPath(name)
	if path == "" {
		return nil, errors.New("empty crate name")
	}
	auth, err := a.authFor(ctx, info)
	if err != nil {
		return nil, credentialProblem(err, info)
	}
	req := fetch.Request{URL: info.index + path, Auth: auth, MaxBody: maxIndexFile}
	file, err := a.crates.Get(ctx, fetch.Key(req), func(ctx context.Context, stale *crateFile) (crateFile, error) {
		return a.fetchCrate(ctx, a.clientOf(info), req, name, stale)
	})
	return file.versions, err
}

var errNotFound = errors.New("not found")

// credentialProblem words a failure to get a registry's credential as every
// ecosystem words a refused request: the host, then "credentials missing"
// and, when a credential provider was set up, what it said.
func credentialProblem(err error, info registryInfo) error {
	var ce *credentialError
	if !errors.As(err, &ce) {
		return err
	}
	host := fetch.Host(info.index)
	if info.cred == nil || !info.cred.configured {
		return fmt.Errorf("%s: 401 Unauthorized (credentials missing; no Cargo credential provider is set up)", host)
	}
	detail := ce.msg
	if _, after, ok := strings.Cut(detail, " requires authentication, and "); ok {
		detail = after
	}
	return fmt.Errorf("%s: 401 Unauthorized (credentials missing; %s)", host, detail)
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

func (a *Adapter) fetchCrate(ctx context.Context, client *fetch.Client, req fetch.Request, name string, stale *crateFile) (crateFile, error) {
	if stale != nil && stale.etag != "" {
		req.Header = http.Header{"If-None-Match": {stale.etag}}
	}
	host := fetch.Host(req.URL)
	resp, err := client.Do(ctx, req)
	if err != nil {
		switch code := fetch.StatusCode(err); {
		case fetch.IsContext(err):
			return crateFile{}, err
		case code == http.StatusNotFound || code == http.StatusGone || code == http.StatusUnavailableForLegalReasons:
			return crateFile{}, fmt.Errorf("no crate named %s on %s: %w", name, host, errNotFound)
		}
		// Already "host: reason".
		return crateFile{}, accessProblem(err, req.Auth != "")
	}
	if resp.StatusCode == http.StatusNotModified {
		if stale == nil {
			return crateFile{}, fmt.Errorf("%s: unreadable answer for %s (%d without a cached copy)", host, name, resp.StatusCode)
		}
		return *stale, nil
	}
	versions, err := parseIndexFile(bytes.NewReader(resp.Body))
	if err != nil {
		return crateFile{}, fmt.Errorf("%s: unreadable answer for %s", host, name)
	}
	return crateFile{versions: versions, etag: resp.Header.Get("ETag")}, nil
}

// reason is the status or failure a fetch error reports, without its host.
func reason(err error) string {
	var fe *fetch.Error
	if errors.As(err, &fe) {
		return fe.Reason
	}
	return err.Error()
}

// errUnreadable is an index file with no line guget can read: a login
// page or a captive portal's HTML in place of the crate's file.
var errUnreadable = errors.New("no readable index entries")

// parseIndexFile reads a sparse index file: one JSON object per line.
// Lines guget cannot read are skipped, as Cargo skips them, but a file
// with no readable line is not an index file (errUnreadable): a registry
// lists a crate it has with at least one version.
func parseIndexFile(r io.Reader) ([]indexVersion, error) {
	var out []indexVersion
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxIndexFile)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var entry struct {
			Name    string     `json:"name"`
			Vers    string     `json:"vers"`
			Yanked  bool       `json:"yanked"`
			Pubtime string     `json:"pubtime"`
			Deps    []indexDep `json:"deps"`
			// RustVersion is the version's package.rust-version.
			RustVersion string              `json:"rust_version"`
			Cksum       string              `json:"cksum"`
			Features    map[string][]string `json:"features"`
			Features2   map[string][]string `json:"features2"`
			Links       string              `json:"links"`
			V           int                 `json:"v"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		v, err := parseVersion(entry.Vers)
		if err != nil {
			continue
		}
		iv := indexVersion{name: entry.Name, raw: entry.Vers, v: v, yanked: entry.Yanked, deps: entry.Deps,
			cksum: entry.Cksum, features: entry.Features, links: entry.Links, schema: entry.V}
		if iv.schema == 0 {
			iv.schema = 1
		}
		for name, values := range entry.Features2 {
			if iv.features == nil {
				iv.features = map[string][]string{}
			}
			iv.features[name] = append(iv.features[name], values...)
		}
		if rv, ok := parseRustVersion(entry.RustVersion); ok {
			iv.rustVersion = &rv
		}
		if t, err := time.Parse(time.RFC3339, entry.Pubtime); err == nil {
			iv.pubtime = t
		}
		out = append(out, iv)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errUnreadable
	}
	return out, nil
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	type want struct {
		info registryInfo
		name string
	}
	wants := map[string]want{}
	var order []string
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source == "" {
				continue
			}
			info := a.registryFor(dep.Source)
			if info.index == "" {
				out[i][j].Err = info.err
				continue
			}
			key := info.index + strings.ToLower(dep.Name)
			if _, ok := wants[key]; !ok {
				wants[key] = want{info, dep.Name}
				order = append(order, key)
			}
		}
	}

	// OSV needs only the locked versions: ask it while the index answers.
	var advisories sync.WaitGroup
	advisories.Go(func() { a.assessAdvisories(ctx, projects, out, false) })

	type fetched struct {
		versions []indexVersion
		err      error
	}
	results := make(map[string]fetched, len(order))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)
	for _, key := range order {
		w := wants[key]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				results[key] = fetched{err: ctx.Err()}
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			versions, err := a.crate(ctx, w.info, w.name)
			mu.Lock()
			results[key] = fetched{versions, err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	advisories.Wait()

	// Every dependency on the same crate shares one version list, unless
	// its project's rust-version makes the Compat flags differ.
	lists := map[string][]ecosystem.PublishedVersion{}
	for i, project := range projects {
		rust := a.rustVersionsOf(project)
		for j, dep := range project.Dependencies {
			if dep.Source == "" || out[i][j].Err != "" {
				continue
			}
			info := a.registryFor(dep.Source)
			key := info.index + strings.ToLower(dep.Name)
			got := results[key]
			if got.err != nil {
				out[i][j].Err = got.err.Error()
				if errors.Is(got.err, errNotFound) {
					out[i][j].Err = strings.TrimSuffix(got.err.Error(), ": "+errNotFound.Error())
				}
				continue
			}
			assessVersions(&out[i][j], dep, got.versions)
			if _, ok := lists[key]; !ok {
				lists[key] = publishedVersions(got.versions)
			}
			out[i][j].Versions = lists[key]
			if len(rust) > 0 {
				out[i][j].Versions = withRustCompat(lists[key], got.versions, rust, requirementAllows(dep))
			}
			if out[i][j].Deprecated != "" && info.cratesIO {
				if msg := a.yankMessage(dep.Name, dep.Resolved); msg != "" {
					out[i][j].Deprecated += ": " + msg
				}
			}
			if dep.Resolved == "" && dep.Role != ecosystem.RoleTransitive {
				out[i][j].AdvisoryVersion = ecosystem.NewestMatching(Versioning{}, dep.EffectiveSpec, out[i][j].Versions)
			}
		}
	}
	a.assessAdvisories(ctx, projects, out, true)
	return out
}

// registryFor looks up how to reach a Source. A Source this adapter did not
// produce is used as a sparse index URL when it is one.
func (a *Adapter) registryFor(source string) registryInfo {
	a.mu.Lock()
	info, ok := a.registries[source]
	a.mu.Unlock()
	if ok {
		return info
	}
	if strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "http://") {
		return registryInfo{index: withSlash(source), label: "an unrecognized registry"}
	}
	return registryInfo{err: fmt.Sprintf("alternate registry %s is not supported yet", source), label: "registry " + source}
}

// assessVersions fills Deprecated from the index: whether the resolved
// version is yanked.
func assessVersions(result *ecosystem.Assessment, dep ecosystem.Dependency, versions []indexVersion) {
	for i := range versions {
		if iv := &versions[i]; iv.raw == dep.Resolved && iv.yanked {
			result.Deprecated = "version " + iv.raw + " is yanked"
		}
	}
}

// publishedVersions is every version the index lists, newest first.
// Yanked versions are Unlisted, as Cargo never picks one for a new
// resolution, and say so in Deprecated.
func publishedVersions(versions []indexVersion) []ecosystem.PublishedVersion {
	sorted := make([]*indexVersion, len(versions))
	for i := range versions {
		sorted[i] = &versions[i]
	}
	sort.SliceStable(sorted, func(i, j int) bool { return compareVersions(sorted[i].v, sorted[j].v) > 0 })
	out := make([]ecosystem.PublishedVersion, len(sorted))
	for i, iv := range sorted {
		out[i] = ecosystem.PublishedVersion{Version: iv.raw, Published: iv.pubtime, Prerelease: len(iv.v.pre) > 0, Unlisted: iv.yanked}
		if iv.yanked {
			out[i].Deprecated = "yanked"
		}
	}
	return out
}

// withRustCompat is list with each version's Compat judged against the
// rust-version of every package in the workspace (rust), as Cargo's
// resolver 3 weighs them: Incompatible when the version's rust-version
// does not fit every one of them, with a Reason that names both;
// Compatible when it states one that fits; CompatUnknown when it states
// none, since it may still need a newer Rust. Cargo applies the
// workspace's rust-versions to every dependency, including those of a
// member that declares none (see resolve_with_previous in cargo's
// ops/resolve.rs).
//
// The resolver only prefers versions that fit: when none of the versions
// allows lets in fits, Cargo falls back to the newest of them
// (incompatible-rust-versions = "fallback"). Those versions then stay
// CompatUnknown, so that updates.Choose offers what Cargo would lock.
// allows reports whether the requirement lets a version in.
//
// It returns list itself, shared, when no version states a rust-version.
func withRustCompat(list []ecosystem.PublishedVersion, versions []indexVersion, rust []rustVersion, allows func(version string) bool) []ecosystem.PublishedVersion {
	tooNew := map[string]string{}
	fits := map[string]bool{}
	for i := range versions {
		need := versions[i].rustVersion
		if need == nil {
			continue
		}
		if misfit, ok := firstMisfit(*need, rust); ok {
			tooNew[versions[i].raw] = fmt.Sprintf("%s needs Rust %s, but this workspace's rust-version is %s.", versions[i].raw, need, misfit)
		} else {
			fits[versions[i].raw] = true
		}
	}
	if len(tooNew) == 0 && len(fits) == 0 {
		return list
	}
	fallback := true
	for _, pv := range list {
		if _, needsNewer := tooNew[pv.Version]; !pv.Unlisted && !needsNewer && allows(pv.Version) {
			fallback = false
			break
		}
	}
	out := make([]ecosystem.PublishedVersion, len(list))
	copy(out, list)
	for i := range out {
		if reason, needsNewer := tooNew[out[i].Version]; needsNewer && !(fallback && allows(out[i].Version)) {
			out[i].Compat, out[i].Reason = ecosystem.Incompatible, reason
		} else if fits[out[i].Version] {
			out[i].Compat = ecosystem.Compatible
		}
	}
	return out
}

// firstMisfit is the first toolchain in rust that a package needing need
// does not build with, if any.
func firstMisfit(need rustVersion, rust []rustVersion) (rustVersion, bool) {
	for _, r := range rust {
		if !need.compatibleWith(r) {
			return r, true
		}
	}
	return rustVersion{}, false
}

// assessAdvisories asks OSV, in one batch, about the locked version of
// every crates.io dependency, or with unlocked, the AdvisoryVersion of
// those without one. A row it does not check says why in AdvisoryErr, so
// that no one reads it as clean: a crate from another registry is private
// and never sent.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment, unlocked bool) {
	type at struct{ i, j int }
	var queries []osv.Query
	index := map[osv.Query]int{}
	var rows []at
	var rowQuery []int
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if dep.Source == "" {
				continue // path and git dependencies
			}
			if (dep.Resolved == "") != unlocked {
				continue
			}
			if info := a.registryFor(dep.Source); !info.cratesIO {
				out[i][j].AdvisoryErr = "not checked: crate comes from " + info.label
				continue
			}
			v := cmp.Or(dep.Resolved, out[i][j].AdvisoryVersion)
			if v == "" {
				out[i][j].AdvisoryErr = ecosystem.NoVersion
				continue
			}
			q := osv.Query{Ecosystem: osv.EcosystemCargo, Name: dep.Name, Version: v}
			k, ok := index[q]
			if !ok {
				k = len(queries)
				index[q] = k
				queries = append(queries, q)
			}
			rows = append(rows, at{i, j})
			rowQuery = append(rowQuery, k)
		}
	}
	if len(queries) == 0 {
		return
	}
	found, err := a.osv.Advisories(ctx, queries, Versioning{}.Compare)
	for n, row := range rows {
		result := &out[row.i][row.j]
		if err != nil {
			result.AdvisoryErr = shortErr(ctx, err)
			continue
		}
		if list := found[rowQuery[n]]; list != nil {
			result.Advisories = list
		}
	}
}

func shortErr(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return ctx.Err().Error()
	}
	return err.Error()
}

// requirementAllows is the test withRustCompat falls back within: the
// versions dep's requirement matches, or every version for an exact pin,
// whose requirement updates.Choose does not hold an update to.
func requirementAllows(dep ecosystem.Dependency) func(string) bool {
	if dep.Pinned {
		return func(string) bool { return true }
	}
	return func(version string) bool {
		m, ok := Versioning{}.Matches(dep.EffectiveSpec, version)
		return ok && m
	}
}
