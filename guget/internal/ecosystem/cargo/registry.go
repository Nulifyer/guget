package cargo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/toml"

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
	auth     string // Authorization header value, or empty
	err      string // why the registry cannot be asked, when index is empty
	cratesIO bool
	// label names a registry other than crates.io for messages: "registry
	// acme", "source vendored-sources".
	label string
}

// sourceFor is the Source of a registry dependency declared in dir: the
// crates.io index, an alternate registry's sparse index from Cargo's
// configuration (after any source replacement), or the registry's name
// when it cannot be reached.
func (a *Adapter) sourceFor(dir string, d *depEntry) string {
	if d.registryIndex != "" {
		info := a.sparseInfo(d.registryIndex, "", "registry-index "+d.registryIndex)
		return a.remember(info, d.registryIndex, "a registry-index URL")
	}
	name := d.registry
	if name == "" {
		name = "crates-io"
	}
	cfg := a.cargoConfig(dir)
	// [source.crates-io] replace-with = "mirror" sends Cargo, and guget,
	// to the replacement instead. A replaced crates.io is a private source:
	// its crates are never reported as crates.io's.
	if target, replaced := cfg.replacement(name); replaced {
		if src := cfg.Sources[target]; src.Registry != "" {
			return a.remember(a.sparseInfo(src.Registry, "", "source "+target), target, "source "+target)
		}
		if a.registryIndexOf(cfg, target) == "" {
			return a.remember(registryInfo{err: fmt.Sprintf("%s is replaced by source %s, which guget cannot read", registryLabel(name), target)}, target, "source "+target)
		}
		name = target
	} else if name == "crates-io" {
		return a.index
	}
	index := a.registryIndexOf(cfg, name)
	token := a.registryToken(cfg, name)
	if index == "" {
		return a.remember(registryInfo{err: fmt.Sprintf("alternate registry %s is not configured in .cargo/config.toml", name)}, name, "registry "+name)
	}
	return a.remember(a.sparseInfo(index, token, "alternate registry "+name), name, "registry "+name)
}

// registryToken is the token Cargo sends to a named registry: from
// CARGO_REGISTRIES_<NAME>_TOKEN, the configuration, or credentials.toml.
func (a *Adapter) registryToken(cfg cargoConfig, name string) string {
	if token := a.env("CARGO_REGISTRIES_" + envName(name) + "_TOKEN"); token != "" {
		return token
	}
	if token := cfg.Registries[name].Token; token != "" {
		return token
	}
	return a.credentials()[name]
}

// envName is a registry name as Cargo spells it in environment variables.
func envName(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// registryIndexOf is the index URL configured for a named registry.
func (a *Adapter) registryIndexOf(cfg cargoConfig, name string) string {
	if index := a.env("CARGO_REGISTRIES_" + envName(name) + "_INDEX"); index != "" {
		return index
	}
	return cfg.Registries[name].Index
}

func registryLabel(name string) string {
	if name == "crates-io" {
		return "crates.io"
	}
	return "registry " + name
}

// sparseInfo checks that index is a sparse index Cargo would read over
// HTTP; git indexes need a clone, which guget does not do.
func (a *Adapter) sparseInfo(index, token, what string) registryInfo {
	if !strings.HasPrefix(index, "sparse+") {
		return registryInfo{err: what + " uses a git index; guget reads only sparse indexes"}
	}
	return registryInfo{index: withSlash(strings.TrimPrefix(index, "sparse+")), auth: token}
}

// remember records how to reach a source and returns the Source to report:
// the index URL, or fallback when there is none.
func (a *Adapter) remember(info registryInfo, fallback, label string) string {
	info.label = label
	source := info.index
	if source == "" {
		source = fallback
	}
	a.mu.Lock()
	if prev, ok := a.registries[source]; !ok || (prev.auth == "" && info.auth != "") {
		a.registries[source] = info
	}
	a.mu.Unlock()
	return source
}

type registryConfig struct {
	Index string `toml:"index"`
	Token string `toml:"token"`
}

type sourceConfig struct {
	ReplaceWith   string `toml:"replace-with"`
	Registry      string `toml:"registry"`
	Directory     string `toml:"directory"`
	LocalRegistry string `toml:"local-registry"`
}

// cargoConfig is the part of Cargo's configuration guget reads.
type cargoConfig struct {
	Registries map[string]registryConfig `toml:"registries"`
	Sources    map[string]sourceConfig   `toml:"source"`
	Registry   struct {
		// Default is the registry cargo add, cargo search, and cargo
		// publish use when none is named.
		Default string `toml:"default"`
	} `toml:"registry"`
	// origin records the file each registry, source, and registry.default
	// came from, for Registries; keys are "registries.NAME",
	// "source.NAME", and "registry.default".
	origin map[string]string
}

// replacement follows name's replace-with chain to the source Cargo uses.
func (c cargoConfig) replacement(name string) (string, bool) {
	current := name
	for range 16 { // a cycle is a configuration error; stop rather than spin
		next := c.Sources[current].ReplaceWith
		if next == "" {
			break
		}
		current = next
	}
	return current, current != name
}

// cargoHome is $CARGO_HOME, or ~/.cargo.
func (a *Adapter) cargoHome() string {
	if home := a.env("CARGO_HOME"); home != "" {
		return home
	}
	if a.home == "" {
		return ""
	}
	return filepath.Join(a.home, ".cargo")
}

// cargoConfig merges the .cargo/config.toml files that apply in dir as
// Cargo does: a directory's file overrides its parents', and every one
// overrides $CARGO_HOME's.
func (a *Adapter) cargoConfig(dir string) cargoConfig {
	var files []string
	for d := dir; ; d = filepath.Dir(d) {
		for _, name := range []string{"config.toml", "config"} {
			if path := filepath.Join(d, ".cargo", name); fileExists(path) {
				files = append(files, path)
				break
			}
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if home := a.cargoHome(); home != "" {
		for _, name := range []string{"config.toml", "config"} {
			if path := filepath.Join(home, name); fileExists(path) {
				files = append(files, path)
				break
			}
		}
	}
	merged := cargoConfig{Registries: map[string]registryConfig{}, Sources: map[string]sourceConfig{}, origin: map[string]string{}}
	for i := len(files) - 1; i >= 0; i-- {
		data, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		var cfg cargoConfig
		if toml.Decode(data, &cfg) != nil {
			continue
		}
		for name, r := range cfg.Registries {
			prev := merged.Registries[name]
			if r.Index != "" {
				prev.Index = r.Index
				merged.origin["registries."+name] = files[i]
			}
			if r.Token != "" {
				prev.Token = r.Token
			}
			merged.Registries[name] = prev
		}
		for name, src := range cfg.Sources {
			merged.Sources[name] = src // a nearer file's definition wins whole
			merged.origin["source."+name] = files[i]
		}
		if cfg.Registry.Default != "" {
			merged.Registry.Default = cfg.Registry.Default
			merged.origin["registry.default"] = files[i]
		}
	}
	return merged
}

// credentials reads registry tokens from $CARGO_HOME/credentials.toml.
func (a *Adapter) credentials() map[string]string {
	out := map[string]string{}
	home := a.cargoHome()
	if home == "" {
		return out
	}
	for _, name := range []string{"credentials.toml", "credentials"} {
		data, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			continue
		}
		var cfg cargoConfig
		if toml.Decode(data, &cfg) == nil {
			for registry, r := range cfg.Registries {
				out[registry] = r.Token
			}
		}
		break
	}
	return out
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
}

// indexDep is one dependency of a version, as the index lists it.
type indexDep struct {
	Name     string `json:"name"`
	Req      string `json:"req"`
	Optional bool   `json:"optional"`
	Target   string `json:"target"`
	Kind     string `json:"kind"`
	// Package is the crate's real name when the dependency renames it.
	Package string `json:"package"`
}

// crate returns the versions the registry lists for name, from the cache
// while it is fresh, revalidating with the file's ETag once it is not.
// Callers asking at once share one request; a failure is not cached.
func (a *Adapter) crate(ctx context.Context, info registryInfo, name string) ([]indexVersion, error) {
	path := indexPath(name)
	if path == "" {
		return nil, errors.New("empty crate name")
	}
	req := fetch.Request{URL: info.index + path, Auth: info.auth, MaxBody: maxIndexFile}
	file, err := a.crates.Get(ctx, fetch.Key(req), func(ctx context.Context, stale *crateFile) (crateFile, error) {
		return a.fetchCrate(ctx, req, name, stale)
	})
	return file.versions, err
}

var errNotFound = errors.New("not found")

func (a *Adapter) fetchCrate(ctx context.Context, req fetch.Request, name string, stale *crateFile) (crateFile, error) {
	if stale != nil && stale.etag != "" {
		req.Header = http.Header{"If-None-Match": {stale.etag}}
	}
	resp, err := a.fetch.Do(ctx, req)
	if err != nil {
		switch code := fetch.StatusCode(err); {
		case fetch.IsContext(err):
			return crateFile{}, err
		case code == http.StatusNotFound || code == http.StatusGone || code == http.StatusUnavailableForLegalReasons:
			return crateFile{}, fmt.Errorf("no crate named %s in the registry: %w", name, errNotFound)
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			return crateFile{}, fmt.Errorf("the registry refused access to %s (%s)", name, reason(err))
		case code != 0:
			return crateFile{}, fmt.Errorf("the registry answered %s for %s", reason(err), name)
		}
		return crateFile{}, fmt.Errorf("couldn't reach the registry index for %s", name)
	}
	if resp.StatusCode == http.StatusNotModified {
		if stale == nil {
			return crateFile{}, fmt.Errorf("the registry answered %d for %s", resp.StatusCode, name)
		}
		return *stale, nil
	}
	versions, err := parseIndexFile(bytes.NewReader(resp.Body))
	if err != nil {
		return crateFile{}, fmt.Errorf("couldn't read the index file for %s: %v", name, err)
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

// parseIndexFile reads a sparse index file: one JSON object per line.
// Lines guget cannot read are skipped, as Cargo skips them.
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
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		v, err := parseVersion(entry.Vers)
		if err != nil {
			continue
		}
		iv := indexVersion{name: entry.Name, raw: entry.Vers, v: v, yanked: entry.Yanked, deps: entry.Deps}
		if t, err := time.Parse(time.RFC3339, entry.Pubtime); err == nil {
			iv.pubtime = t
		}
		out = append(out, iv)
	}
	return out, scanner.Err()
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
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

	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if dep.Source == "" || out[i][j].Err != "" {
				continue
			}
			info := a.registryFor(dep.Source)
			got := results[info.index+strings.ToLower(dep.Name)]
			if got.err != nil {
				out[i][j].Err = got.err.Error()
				if errors.Is(got.err, errNotFound) {
					out[i][j].Err = strings.TrimSuffix(got.err.Error(), ": "+errNotFound.Error())
				}
				continue
			}
			assessVersions(&out[i][j], dep, got.versions)
		}
	}
	a.assessAdvisories(ctx, projects, out)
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

// assessVersions fills Wanted, Latest, and Deprecated from the index.
func assessVersions(result *ecosystem.Assessment, dep ecosystem.Dependency, versions []indexVersion) {
	spec := dep.EffectiveSpec
	if strings.TrimSpace(spec) == "" {
		spec = "*" // Cargo reads a missing version as any version
	}
	r, rerr := parseReq(spec)
	var wanted, latest, latestPre *indexVersion
	for i := range versions {
		iv := &versions[i]
		if iv.raw == dep.Resolved && iv.yanked {
			result.Deprecated = "version " + iv.raw + " is yanked"
		}
		if iv.yanked {
			continue
		}
		if rerr == nil && r.matches(iv.v) && (wanted == nil || compareVersions(iv.v, wanted.v) > 0) {
			wanted = iv
		}
		if len(iv.v.pre) == 0 {
			if latest == nil || compareVersions(iv.v, latest.v) > 0 {
				latest = iv
			}
		} else if latestPre == nil || compareVersions(iv.v, latestPre.v) > 0 {
			latestPre = iv
		}
	}
	if wanted != nil {
		result.Wanted = wanted.raw
	}
	switch {
	case latest != nil:
		result.Latest = latest.raw
	case latestPre != nil:
		result.Latest = latestPre.raw // only prereleases are published
	}
}

// assessAdvisories asks OSV, in one batch, about the locked version of
// every crates.io dependency. A row it does not check says why in
// AdvisoryErr, so that no one reads it as clean: a crate from another
// registry is private and never sent, and without a locked version there
// is nothing to check (the requirement's floor is not what Cargo installs).
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment) {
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
			if info := a.registryFor(dep.Source); !info.cratesIO {
				out[i][j].AdvisoryErr = "not checked: crate comes from " + info.label
				continue
			}
			v := dep.Resolved
			if v == "" {
				out[i][j].AdvisoryErr = "not checked: no Cargo.lock pins a version"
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
			result.AdvisoryErr = "couldn't check advisories: " + shortErr(ctx, err)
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
