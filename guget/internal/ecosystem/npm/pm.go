package npm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

var _ ecosystem.PackageManager = (*Adapter)(nil)

// Registries lists the registries project's configuration names: the
// default registry, one per configured scope, and, for pnpm 11 and later,
// one per configured named-registry prefix ("work:"), public ones first. A
// registry is authenticated when guget found a usable credential for it: a
// token that does not wait on an unset environment variable, or a pnpm
// token helper that has not failed.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	cfg := a.client.projectConfig(project)
	out := []ecosystem.Registry{{
		URL: cfg.registry, Scope: "all", Public: isPublicRegistry(cfg.registry),
		Authenticated: cfg.hasCredential(cfg.registry, ""), ConfiguredIn: cfg.origin[""],
	}}
	scopes := make([]string, 0, len(cfg.scopes))
	for scope := range cfg.scopes {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)
	for _, scope := range scopes {
		reg := cfg.scopes[scope]
		out = append(out, ecosystem.Registry{
			Name: scope, URL: reg, Scope: scope + "/*", Public: isPublicRegistry(reg),
			Authenticated: cfg.hasCredential(reg, scope+"/x"), ConfiguredIn: cfg.origin[scope],
		})
	}
	prefixes := make([]string, 0, len(cfg.named))
	for prefix := range cfg.named {
		if cfg.origin[prefix+":"] != "" {
			prefixes = append(prefixes, prefix)
		}
	}
	sort.Strings(prefixes)
	for _, prefix := range prefixes {
		reg := cfg.named[prefix]
		out = append(out, ecosystem.Registry{
			Name: prefix, URL: reg, Scope: prefix + ":", Public: isPublicRegistry(reg),
			Authenticated: cfg.hasCredential(reg, ""), ConfiguredIn: cfg.origin[prefix+":"],
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Public && !out[j].Public })
	return out
}

// AddPlaces are the package.json sections every package manager's add
// command can write: dependencies (the default), devDependencies (-D),
// peerDependencies (--save-peer, --peer, -P), and optionalDependencies (-O,
// --optional).
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, dependencySections...)
}

// searchResponse is the registry's /-/v1/search answer.
type searchResponse struct {
	Objects []struct {
		Package struct {
			Name        string          `json:"name"`
			Version     string          `json:"version"`
			Description string          `json:"description"`
			Deprecated  json.RawMessage `json:"deprecated"`
		} `json:"package"`
		Downloads struct {
			Monthly int64 `json:"monthly"`
			Weekly  int64 `json:"weekly"`
		} `json:"downloads"`
		Flags struct {
			Deprecated json.RawMessage `json:"deprecated"`
		} `json:"flags"`
	} `json:"objects"`
}

// Search asks the registry that serves query's scope, the way npm search
// does: an "@corp/..." query goes to the registry configured for @corp, and
// any other query to the default registry. A query is never sent to a
// registry other than the one that would install the package, so a private
// scope's names stay on its registry. A private registry without the search
// endpoint (GitHub Packages, Azure Artifacts) is asked for query as an
// exact package name instead.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("search needs a query")
	}
	if limit <= 0 {
		limit = 20
	}
	cfg := a.client.projectConfig(project)
	registry := searchRegistry(cfg, query)
	auth := cfg.authFor(registry, query)
	size := min(limit, 250) // the registry's largest page
	resp, err := a.client.fetch.Do(ctx, fetch.Request{
		URL:  registry + "-/v1/search?text=" + url.QueryEscape(query) + "&size=" + strconv.Itoa(size),
		Auth: auth, Header: map[string][]string{"Accept": {"application/json"}},
	})
	if err != nil {
		if fetch.IsContext(err) || isPublicRegistry(registry) {
			return nil, accessProblem(err, auth != "") // "host: reason"
		}
		return a.exactSearch(ctx, cfg, registry, query)
	}
	var body searchResponse
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, fmt.Errorf("%s: unreadable search answer", fetch.Host(registry))
	}
	out := []ecosystem.SearchResult{}
	for _, obj := range body.Objects {
		if len(out) == limit {
			break
		}
		deprecated := jsonText(obj.Package.Deprecated)
		if deprecated == "" {
			deprecated = jsonText(obj.Flags.Deprecated)
		}
		out = append(out, ecosystem.SearchResult{
			Name: obj.Package.Name, Description: obj.Package.Description, Latest: obj.Package.Version,
			Downloads: max(obj.Downloads.Monthly, obj.Downloads.Weekly), Source: registry, Deprecated: deprecated,
		})
	}
	return a.exactFirst(ctx, cfg, registry, query, out, limit), nil
}

// exactFirst puts the package named query first in out. The registry's
// search can rank it low or leave it out ("left-pad" returns "pad-left"
// and others first), and the exact name is most likely what was meant.
// When out lacks it, query is looked up as a name on the registry the
// search went to, which is the one that would install it: no name reaches
// a registry the search did not already ask. A failed lookup keeps out
// as it is.
func (a *Adapter) exactFirst(ctx context.Context, cfg *registryConfig, registry, query string, out []ecosystem.SearchResult, limit int) []ecosystem.SearchResult {
	if validatePackageName(query) != nil {
		return out
	}
	for i, result := range out {
		if result.Name == query {
			return slices.Concat([]ecosystem.SearchResult{result}, out[:i], out[i+1:])
		}
	}
	if registry != cfg.registryFor(query) {
		return out
	}
	found, err := a.exactSearch(ctx, cfg, registry, query)
	if err != nil || len(found) == 0 {
		return out
	}
	out = slices.Concat(found, out)
	return out[:min(len(out), limit)]
}

// declaredRegistry is the registry name comes from in project: the source
// of its declaration when project declares it (a pnpm named registry such as
// "work:^2.0.0" names its own), otherwise the registry its scope routes to.
func declaredRegistry(project ecosystem.Project, cfg *registryConfig, name string) string {
	for _, dep := range project.Dependencies {
		if dep.Name == name && dep.Source != "" {
			return dep.Source
		}
	}
	return cfg.registryFor(name)
}

// searchRegistry is the registry that serves query: the registry of its
// scope when it starts with one ("@corp" or "@corp/name"), otherwise the
// default.
func searchRegistry(cfg *registryConfig, query string) string {
	if strings.HasPrefix(query, "@") {
		scope, _, _ := strings.Cut(query, "/")
		return cfg.registryFor(scope + "/x")
	}
	return cfg.registry
}

// exactSearch answers a search on a registry without the search endpoint
// by looking query up as a package name. It finds that package or nothing.
// A failed lookup is the error: it names the registry's host and says why,
// as a refused search would.
func (a *Adapter) exactSearch(ctx context.Context, cfg *registryConfig, registry, query string) ([]ecosystem.SearchResult, error) {
	if registry != cfg.registryFor(query) {
		// "@corp" alone names a scope, not a package.
		return []ecosystem.SearchResult{}, nil
	}
	doc, err := a.client.packument(ctx, cfg, registry, query, false)
	switch {
	case fetch.IsNotFound(err):
		return []ecosystem.SearchResult{}, nil
	case err != nil:
		return nil, err
	}
	result := ecosystem.SearchResult{Name: query, Latest: doc.DistTags["latest"], Source: registry}
	if meta, ok := doc.Versions[result.Latest]; ok {
		result.Description = meta.Description
		result.Deprecated = meta.deprecation()
	}
	return []ecosystem.SearchResult{result}, nil
}

// Package fetches the full document for name from the registry that serves
// it, the way npm view does. Versions are newest first. Under a release-age
// gate (npm's min-release-age, pnpm's minimumReleaseAge, yarn's
// npmMinimalAgeGate, bun's minimumReleaseAge), versions the package manager
// would refuse to install yet are left out.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	cfg := a.client.projectConfig(project)
	registry := declaredRegistry(project, cfg, name)
	doc, err := a.client.packument(ctx, cfg, registry, name, true)
	if err != nil {
		if fetch.IsNotFound(err) {
			return ecosystem.PackageInfo{}, ecosystem.NotFound(fmt.Sprintf("%s has no package %s", fetch.Host(registry), name))
		}
		return ecosystem.PackageInfo{}, err
	}
	var gate *releaseGate
	if cfg.gate.active() {
		gate = &cfg.gate
	}
	info := ecosystem.PackageInfo{Name: name, Source: registry, Recommended: recommended(doc), Versions: []ecosystem.PublishedVersion{}}
	now := timeNow()
	allowed := gateFilter(doc, name, gate, now)
	allDeprecated := len(doc.Versions) > 0
	for raw, meta := range doc.Versions {
		if _, err := npmsemver.Parse(raw); err == nil && allowed(raw) {
			allDeprecated = allDeprecated && meta.isDeprecated()
		}
	}
	for _, pv := range publishedList(doc, name, gate, now, projectNode(project)) {
		if pv.Unlisted {
			info.LeftOut = append(info.LeftOut, pv)
		} else {
			info.Versions = append(info.Versions, pv)
		}
	}

	// Package-level fields, falling back to the latest version's manifest.
	latest := doc.Versions[doc.DistTags["latest"]]
	info.Description = firstNonEmpty(doc.Description, latest.Description)
	info.License = firstNonEmpty(licenseText(doc.License), licenseText(latest.License))
	info.Repository = firstNonEmpty(repositoryURL(doc.Repository), repositoryURL(latest.Repository))
	if home := firstNonEmpty(jsonText(doc.Homepage), jsonText(latest.Homepage)); home != "" && !sameURL(home, info.Repository) {
		info.Homepage = home
	}
	info.Authors = people(doc.Author, latest.Author)
	if len(info.Authors) == 0 {
		info.Authors = maintainers(doc.Maintainers)
	}
	switch {
	case len(doc.Versions) == 0 && doc.Time["unpublished"] != nil:
		info.Deprecated = "unpublished from the registry"
	case allDeprecated:
		info.Deprecated = firstNonEmpty(latest.deprecation(), "every version is deprecated")
	}
	return info, nil
}

// Dependencies lists what version of name declares, from the registry's
// install document: dependencies, optionalDependencies, and
// peerDependencies (with Condition "optional" for an optional peer). npm
// publishes optional dependencies in dependencies too; each is listed once,
// as optional.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	cfg := a.client.projectConfig(project)
	registry := declaredRegistry(project, cfg, name)
	doc, err := a.client.packument(ctx, cfg, registry, name, false)
	if err != nil {
		if fetch.IsNotFound(err) {
			return nil, fmt.Errorf("%s has no package %s", fetch.Host(registry), name)
		}
		return nil, err
	}
	meta, ok := doc.Versions[version]
	if !ok {
		return nil, fmt.Errorf("%s has no version %s of %s", fetch.Host(registry), version, name)
	}
	out := []ecosystem.DeclaredDependency{}
	add := func(kind string, deps map[string]string, skip map[string]string, condition func(string) string) {
		names := make([]string, 0, len(deps))
		for dep := range deps {
			if _, dup := skip[dep]; !dup {
				names = append(names, dep)
			}
		}
		sort.Strings(names)
		for _, dep := range names {
			out = append(out, ecosystem.DeclaredDependency{Name: dep, Spec: deps[dep], Kind: kind, Condition: condition(dep)})
		}
	}
	none := func(string) string { return "" }
	optional := meta.OptionalDependencies.strings()
	add("dependencies", meta.Dependencies.strings(), optional, none)
	add("optionalDependencies", optional, nil, none)
	add("peerDependencies", meta.PeerDependencies.strings(), nil, func(dep string) string {
		if meta.PeerDependenciesMeta[dep].Optional {
			return "optional"
		}
		return ""
	})
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// jsonText is a JSON string's value, or empty for any other JSON.
func jsonText(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// licenseText reads the license field: an SPDX string, or the legacy
// {"type": "MIT"} object.
func licenseText(raw json.RawMessage) string {
	if s := jsonText(raw); s != "" {
		return s
	}
	var obj struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.Type
	}
	return ""
}

// people reads author fields, each a "Name <email> (url)" string or a
// {"name": ...} object, keeping the names.
func people(raws ...json.RawMessage) []string {
	for _, raw := range raws {
		if name := personName(raw); name != "" {
			return []string{name}
		}
	}
	return nil
}

func personName(raw json.RawMessage) string {
	if s := jsonText(raw); s != "" {
		if cut := strings.IndexAny(s, "<("); cut >= 0 {
			s = s[:cut]
		}
		return strings.TrimSpace(s)
	}
	var obj struct {
		Name string `json:"name"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.Name)
	}
	return ""
}

func maintainers(raw json.RawMessage) []string {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var out []string
	for _, item := range list {
		if name := personName(item); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// repositoryURL turns a package.json repository field into a browsable
// URL: "git+https://github.com/o/r.git", "git@github.com:o/r.git",
// "github:o/r", and the "o/r" shorthand all become
// "https://github.com/o/r". It is empty when the field names no host.
func repositoryURL(raw json.RawMessage) string {
	text := jsonText(raw)
	if text == "" {
		var obj struct {
			URL string `json:"url"`
		}
		if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil {
			return ""
		}
		text = strings.TrimSpace(obj.URL)
	}
	if text == "" {
		return ""
	}
	shorthand := map[string]string{"github:": "https://github.com/", "gitlab:": "https://gitlab.com/", "bitbucket:": "https://bitbucket.org/", "gist:": "https://gist.github.com/"}
	for prefix, host := range shorthand {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			return host + strings.TrimSuffix(rest, ".git")
		}
	}
	if !strings.Contains(text, ":") && strings.Count(text, "/") == 1 {
		return "https://github.com/" + strings.TrimSuffix(text, ".git")
	}
	text = strings.TrimPrefix(text, "git+")
	if rest, ok := strings.CutPrefix(text, "git@"); ok {
		// scp-like: git@github.com:o/r.git
		host, path, found := strings.Cut(rest, ":")
		if !found {
			return ""
		}
		text = "https://" + host + "/" + path
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "git", "ssh", "git+ssh", "http", "https":
		u.Scheme = "https"
	default:
		return ""
	}
	u.User = nil
	u.Path = strings.TrimSuffix(u.Path, ".git")
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

// sameURL reports whether a and b differ only in a trailing slash, a
// "#readme" fragment, or a .git suffix.
func sameURL(a, b string) bool {
	norm := func(s string) string {
		s, _, _ = strings.Cut(s, "#")
		s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
		return strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	}
	return norm(a) == norm(b)
}
